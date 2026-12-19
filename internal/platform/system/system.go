// Package system provides the machine's own metrics: CPU, memory, disk, network, load, uptime,
// temperatures, process count, and host facts as text sensors. Everything comes from gopsutil, so it
// works on Linux (including Raspberry Pi), Windows and macOS.
package system

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
	"github.com/shirou/gopsutil/v4/sensors"
	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
)

func init() {
	core.RegisterPlatform(core.Sensor, "cpu", newCPU)
	core.RegisterPlatform(core.Sensor, "memory", newMemory)
	core.RegisterPlatform(core.Sensor, "disk", newDisk)
	core.RegisterPlatform(core.Sensor, "network", newNetwork)
	core.RegisterPlatform(core.Sensor, "load", newLoad)
	core.RegisterPlatform(core.Sensor, "uptime", newUptime)
	core.RegisterPlatform(core.Sensor, "temperature", newTemperature)
	core.RegisterPlatform(core.Sensor, "processes", newProcesses)
	core.RegisterPlatform(core.TextSensor, "host_info", newHostInfo)
}

const mib = 1024 * 1024
const gib = 1024 * mib

type basic struct {
	core.SensorConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
}

// sensorWith registers a sensor and polls read, publishing its value or marking it missing on error.
func sensorWith(s *core.Setup, c core.SensorConfig, p core.Polling, defaults core.Info, every time.Duration, read func(ctx context.Context) (float64, error)) error {
	e, err := s.NewSensor(c, defaults)
	if err != nil {
		return err
	}
	var warned bool
	s.Poll(p.Every(every), func(ctx context.Context) {
		v, err := read(ctx)
		if err != nil {
			if !warned {
				s.Log.Warn("read failed", "entity", e.Info().ID, "err", err)
				warned = true
			}
			e.PublishMissing()
			return
		}
		warned = false
		e.PublishFloat(v)
	})
	return nil
}

// --- cpu ---

func newCPU(s *core.Setup, n *yaml.Node) error {
	var c basic
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	var last *cpu.TimesStat
	return sensorWith(s, c.SensorConfig, c.Polling,
		core.Info{Unit: "%", Icon: "mdi:cpu-64-bit", StateClass: "measurement", AccuracyDecimals: 1},
		10*time.Second, func(ctx context.Context) (float64, error) {
			ts, err := cpu.TimesWithContext(ctx, false)
			if err != nil || len(ts) == 0 {
				return 0, fmt.Errorf("cpu times: %v", err)
			}
			now := ts[0]
			prev := last
			last = &now
			if prev == nil {
				// First reading: wait briefly for a second sample rather than report the boot average.
				select {
				case <-ctx.Done():
					return 0, ctx.Err()
				case <-time.After(time.Second):
				}
				if ts, err = cpu.TimesWithContext(ctx, false); err != nil || len(ts) == 0 {
					return 0, fmt.Errorf("cpu times: %v", err)
				}
				prev, now = &now, ts[0]
				last = &now
			}
			total := cpuTotal(now) - cpuTotal(*prev)
			idle := (now.Idle + now.Iowait) - (prev.Idle + prev.Iowait)
			if total <= 0 {
				return 0, nil
			}
			return clamp((total-idle)/total*100, 0, 100), nil
		})
}

func cpuTotal(t cpu.TimesStat) float64 {
	// Guest time is already counted in User on Linux.
	return t.User + t.System + t.Idle + t.Nice + t.Iowait + t.Irq + t.Softirq + t.Steal
}

func clamp(v, lo, hi float64) float64 { return max(lo, min(hi, v)) }

// --- memory ---

type memoryConfig struct {
	basic `yaml:",inline"`
	Type  string `yaml:"type"`
}

func newMemory(s *core.Setup, n *yaml.Node) error {
	var c memoryConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	pct := core.Info{Unit: "%", Icon: "mdi:memory", StateClass: "measurement", AccuracyDecimals: 1}
	size := core.Info{Unit: "MiB", Icon: "mdi:memory", DeviceClass: "data_size", StateClass: "measurement", AccuracyDecimals: 0}
	var info core.Info
	var read func(ctx context.Context) (float64, error)
	switch c.Type {
	case "", "percent":
		info, read = pct, func(ctx context.Context) (float64, error) {
			m, err := mem.VirtualMemoryWithContext(ctx)
			if err != nil {
				return 0, err
			}
			return m.UsedPercent, nil
		}
	case "used", "available", "total":
		info, read = size, func(ctx context.Context) (float64, error) {
			m, err := mem.VirtualMemoryWithContext(ctx)
			if err != nil {
				return 0, err
			}
			return float64(map[string]uint64{"used": m.Used, "available": m.Available, "total": m.Total}[c.Type]) / mib, nil
		}
	case "swap_percent":
		info, read = pct, func(ctx context.Context) (float64, error) {
			m, err := mem.SwapMemoryWithContext(ctx)
			if err != nil {
				return 0, err
			}
			return m.UsedPercent, nil
		}
	default:
		return fmt.Errorf("type %q: use percent, used, available, total or swap_percent", c.Type)
	}
	return sensorWith(s, c.SensorConfig, c.Polling, info, 30*time.Second, read)
}

// --- disk ---

type diskConfig struct {
	basic `yaml:",inline"`
	Path  string `yaml:"path"`
	Type  string `yaml:"type"`
}

func newDisk(s *core.Setup, n *yaml.Node) error {
	var c diskConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Path == "" {
		return fmt.Errorf("path is required (a mount point such as / or a drive such as C:\\)")
	}
	info := core.Info{Unit: "GiB", Icon: "mdi:harddisk", DeviceClass: "data_size", StateClass: "measurement", AccuracyDecimals: 1}
	switch c.Type {
	case "", "percent":
		info = core.Info{Unit: "%", Icon: "mdi:harddisk", StateClass: "measurement", AccuracyDecimals: 1}
	case "used", "free", "total":
	default:
		return fmt.Errorf("type %q: use percent, used, free or total", c.Type)
	}
	return sensorWith(s, c.SensorConfig, c.Polling, info, 5*time.Minute, func(ctx context.Context) (float64, error) {
		u, err := disk.UsageWithContext(ctx, c.Path)
		if err != nil {
			return 0, err
		}
		switch c.Type {
		case "used":
			return float64(u.Used) / gib, nil
		case "free":
			return float64(u.Free) / gib, nil
		case "total":
			return float64(u.Total) / gib, nil
		}
		return u.UsedPercent, nil
	})
}

// --- network ---

type networkConfig struct {
	basic     `yaml:",inline"`
	Interface string `yaml:"interface"`
	Type      string `yaml:"type"`
}

func newNetwork(s *core.Setup, n *yaml.Node) error {
	var c networkConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	rate := core.Info{Unit: "kB/s", Icon: "mdi:network", DeviceClass: "data_rate", StateClass: "measurement", AccuracyDecimals: 1}
	total := core.Info{Unit: "MiB", Icon: "mdi:network", DeviceClass: "data_size", StateClass: "total_increasing", AccuracyDecimals: 1}
	var info core.Info
	rx := strings.HasPrefix(c.Type, "rx")
	switch c.Type {
	case "rx_rate", "tx_rate":
		info = rate
	case "rx_total", "tx_total":
		info = total
	case "":
		return fmt.Errorf("type is required: rx_rate, tx_rate, rx_total or tx_total")
	default:
		return fmt.Errorf("type %q: use rx_rate, tx_rate, rx_total or tx_total", c.Type)
	}
	var lastBytes uint64
	var lastTime time.Time
	return sensorWith(s, c.SensorConfig, c.Polling, info, 30*time.Second, func(ctx context.Context) (float64, error) {
		b, err := netBytes(ctx, c.Interface, rx)
		if err != nil {
			return 0, err
		}
		if info.StateClass == "total_increasing" {
			return float64(b) / mib, nil
		}
		now := time.Now()
		if lastTime.IsZero() || b < lastBytes {
			// No earlier sample (or the counter wrapped): take a second one a moment later.
			lastBytes, lastTime = b, now
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(time.Second):
			}
			if b, err = netBytes(ctx, c.Interface, rx); err != nil {
				return 0, err
			}
			now = time.Now()
		}
		v := float64(b-lastBytes) / 1000 / now.Sub(lastTime).Seconds()
		lastBytes, lastTime = b, now
		return v, nil
	})
}

// netBytes sums received or sent bytes over one interface, or over every interface but loopback.
func netBytes(ctx context.Context, iface string, rx bool) (uint64, error) {
	counters, err := net.IOCountersWithContext(ctx, true)
	if err != nil {
		return 0, err
	}
	var sum uint64
	found := false
	for _, c := range counters {
		if iface != "" && c.Name != iface {
			continue
		}
		if iface == "" && isLoopback(c.Name) {
			continue
		}
		found = true
		if rx {
			sum += c.BytesRecv
		} else {
			sum += c.BytesSent
		}
	}
	if !found {
		names := make([]string, 0, len(counters))
		for _, c := range counters {
			names = append(names, c.Name)
		}
		return 0, fmt.Errorf("no interface %q (have: %s)", iface, strings.Join(names, ", "))
	}
	return sum, nil
}

func isLoopback(name string) bool {
	n := strings.ToLower(name)
	return n == "lo" || strings.HasPrefix(n, "lo0") || strings.Contains(n, "loopback")
}

// --- load ---

type loadConfig struct {
	basic  `yaml:",inline"`
	Period int `yaml:"period"`
}

func newLoad(s *core.Setup, n *yaml.Node) error {
	var c loadConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Period == 0 {
		c.Period = 1
	}
	if !slices.Contains([]int{1, 5, 15}, c.Period) {
		return fmt.Errorf("period %d: use 1, 5 or 15 (minutes)", c.Period)
	}
	return sensorWith(s, c.SensorConfig, c.Polling, core.Info{Icon: "mdi:gauge", StateClass: "measurement", AccuracyDecimals: 2},
		30*time.Second, func(ctx context.Context) (float64, error) {
			a, err := load.AvgWithContext(ctx)
			if err != nil {
				return 0, err
			}
			return map[int]float64{1: a.Load1, 5: a.Load5, 15: a.Load15}[c.Period], nil
		})
}

// --- uptime ---

func newUptime(s *core.Setup, n *yaml.Node) error {
	var c basic
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	return sensorWith(s, c.SensorConfig, c.Polling,
		core.Info{Unit: "s", Icon: "mdi:timer-outline", DeviceClass: "duration", StateClass: "total_increasing", EntityCategory: "diagnostic"},
		time.Minute, func(ctx context.Context) (float64, error) {
			u, err := host.UptimeWithContext(ctx)
			return float64(u), err
		})
}

// --- temperature ---

type temperatureConfig struct {
	basic     `yaml:",inline"`
	SensorKey string `yaml:"sensor_key"`
}

// Sensor keys tried in order when none is configured: Raspberry Pi SoC, Intel package, AMD.
var preferredTemps = []string{"cpu_thermal", "cpu-thermal", "coretemp_package_id_0", "k10temp_tctl", "k10temp_tdie", "zenpower_tdie", "acpitz"}

func newTemperature(s *core.Setup, n *yaml.Node) error {
	var c temperatureConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	return sensorWith(s, c.SensorConfig, c.Polling,
		core.Info{Unit: "°C", DeviceClass: "temperature", StateClass: "measurement", AccuracyDecimals: 1},
		30*time.Second, func(ctx context.Context) (float64, error) {
			temps, err := Temperatures(ctx)
			if len(temps) == 0 {
				if err == nil {
					err = fmt.Errorf("this system reports no temperature sensors")
				}
				return 0, err
			}
			return pickTemperature(temps, c.SensorKey)
		})
}

// Temperatures lists the temperature sensors gopsutil finds; partial results come with an error on
// some systems, so the list is used when it isn't empty.
func Temperatures(ctx context.Context) ([]sensors.TemperatureStat, error) {
	return sensors.TemperaturesWithContext(ctx)
}

func pickTemperature(temps []sensors.TemperatureStat, key string) (float64, error) {
	if key != "" {
		for _, t := range temps {
			if t.SensorKey == key {
				return t.Temperature, nil
			}
		}
		for _, t := range temps {
			if strings.Contains(strings.ToLower(t.SensorKey), strings.ToLower(key)) {
				return t.Temperature, nil
			}
		}
		keys := make([]string, 0, len(temps))
		for _, t := range temps {
			keys = append(keys, t.SensorKey)
		}
		return 0, fmt.Errorf("no temperature sensor %q (have: %s)", key, strings.Join(keys, ", "))
	}
	for _, p := range preferredTemps {
		for _, t := range temps {
			if strings.HasPrefix(strings.ToLower(t.SensorKey), p) && t.Temperature > 0 {
				return t.Temperature, nil
			}
		}
	}
	for _, t := range temps {
		if t.Temperature > 0 {
			return t.Temperature, nil
		}
	}
	return 0, fmt.Errorf("no temperature sensor reports a value")
}

// --- processes ---

func newProcesses(s *core.Setup, n *yaml.Node) error {
	var c basic
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	return sensorWith(s, c.SensorConfig, c.Polling, core.Info{Icon: "mdi:application-cog", StateClass: "measurement"},
		time.Minute, func(ctx context.Context) (float64, error) {
			p, err := process.PidsWithContext(ctx)
			return float64(len(p)), err
		})
}

// --- host_info (text) ---

type hostInfoConfig struct {
	core.EntityConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	Info              string `yaml:"info"`
	Interface         string `yaml:"interface"`
}

var hostInfoOnce = sync.OnceValues(func() (*host.InfoStat, error) { return host.Info() })

func newHostInfo(s *core.Setup, n *yaml.Node) error {
	var c hostInfoConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	defaults := core.Info{EntityCategory: "diagnostic"}
	var read func(ctx context.Context) (string, error)
	every := time.Hour
	static := func(f func(*host.InfoStat) string) func(context.Context) (string, error) {
		return func(context.Context) (string, error) {
			i, err := hostInfoOnce()
			if err != nil {
				return "", err
			}
			return f(i), nil
		}
	}
	switch c.Info {
	case "hostname":
		defaults.Icon, every = "mdi:dns", 10*time.Minute
		read = func(ctx context.Context) (string, error) {
			i, err := host.InfoWithContext(ctx)
			if err != nil {
				return "", err
			}
			return i.Hostname, nil
		}
	case "os":
		defaults.Icon = "mdi:desktop-classic"
		read = static(func(i *host.InfoStat) string {
			return strings.TrimSpace(fmt.Sprintf("%s %s", i.Platform, i.PlatformVersion))
		})
	case "kernel":
		defaults.Icon = "mdi:penguin"
		read = static(func(i *host.InfoStat) string { return i.KernelVersion })
	case "arch":
		defaults.Icon = "mdi:chip"
		read = static(func(i *host.InfoStat) string { return i.KernelArch })
	case "boot_time":
		defaults.Icon, defaults.DeviceClass, every = "mdi:clock-start", "timestamp", 10*time.Minute
		read = func(ctx context.Context) (string, error) {
			b, err := host.BootTimeWithContext(ctx)
			if err != nil {
				return "", err
			}
			return time.Unix(int64(b), 0).UTC().Format(time.RFC3339), nil
		}
	case "ip_address":
		defaults.Icon, every = "mdi:ip-network", 5*time.Minute
		read = func(ctx context.Context) (string, error) { return ipAddress(ctx, c.Interface) }
	case "":
		return fmt.Errorf("info is required: hostname, os, kernel, arch, boot_time or ip_address")
	default:
		return fmt.Errorf("info %q: use hostname, os, kernel, arch, boot_time or ip_address", c.Info)
	}
	e, err := s.NewEntity(c.EntityConfig, defaults)
	if err != nil {
		return err
	}
	var w core.WarnOnce
	s.Poll(c.Every(every), func(ctx context.Context) {
		v, err := read(ctx)
		if err != nil {
			w.Warn(s.Log, "read failed", "entity", e.Info().ID, "err", err)
			e.PublishMissing()
			return
		}
		w.Clear()
		e.PublishText(v)
	})
	return nil
}

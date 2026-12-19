// Package onewire reads 1-Wire temperature sensors (DS18B20 and relatives) through the Linux w1
// driver. On a Raspberry Pi, enable it with `dtoverlay=w1-gpio` (data on GPIO4 by default).
package onewire

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
)

func init() { core.RegisterPlatform(core.Sensor, "onewire", newSensor) }

const devices = "/sys/bus/w1/devices"

type sensorConfig struct {
	core.SensorConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	Address           string `yaml:"address"`
}

func newSensor(s *core.Setup, n *yaml.Node) error {
	var c sensorConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	e, err := s.NewSensor(c.SensorConfig, core.Info{Unit: "°C", DeviceClass: "temperature", StateClass: "measurement", AccuracyDecimals: 1})
	if err != nil {
		return err
	}
	var warned bool
	s.Poll(c.Every(time.Minute), func(context.Context) {
		v, err := read(c.Address)
		if err != nil {
			if !warned {
				s.Log.Warn("1-Wire read failed", "entity", e.Info().ID, "err", err)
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

// Sensors lists the temperature sensors on the bus (family codes 10, 22, 28, 3b, 42).
func Sensors() []string {
	var out []string
	for _, fam := range []string{"10", "22", "28", "3b", "42"} {
		m, _ := filepath.Glob(filepath.Join(devices, fam+"-*"))
		for _, p := range m {
			out = append(out, filepath.Base(p))
		}
	}
	return out
}

func read(addr string) (float64, error) {
	if addr == "" {
		found := Sensors()
		switch len(found) {
		case 0:
			return 0, errors.New("no 1-Wire temperature sensor found (is the w1-gpio overlay enabled?)")
		case 1:
			addr = found[0]
		default:
			return 0, fmt.Errorf("several sensors (%s): set address", strings.Join(found, ", "))
		}
	}
	dir := filepath.Join(devices, addr)
	// Newer kernels: millidegrees in "temperature".
	if b, err := os.ReadFile(filepath.Join(dir, "temperature")); err == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); err == nil {
			return v / 1000, nil
		}
	}
	// Older: w1_slave, two lines; the first ends YES when the CRC matched, the second ends t=<millidegrees>.
	b, err := os.ReadFile(filepath.Join(dir, "w1_slave"))
	if err != nil {
		return 0, fmt.Errorf("sensor %s: %w", addr, err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) < 2 || !strings.HasSuffix(strings.TrimSpace(lines[0]), "YES") {
		return 0, fmt.Errorf("sensor %s: CRC check failed", addr)
	}
	_, t, ok := strings.Cut(lines[1], "t=")
	if !ok {
		return 0, fmt.Errorf("sensor %s: no reading", addr)
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil {
		return 0, err
	}
	if v == 85000 {
		// 85 °C is the DS18B20's power-on value: a conversion didn't happen.
		return 0, fmt.Errorf("sensor %s: power-on value (85 °C), check wiring and pull-up", addr)
	}
	return v / 1000, nil
}

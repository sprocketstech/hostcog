// Package raspberrypi reports the Raspberry Pi firmware's throttling flags: under-voltage, frequency
// capping, throttling and the soft temperature limit, now or since boot.
package raspberrypi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/execx"
)

func init() { core.RegisterPlatform(core.BinarySensor, "raspberry_pi", newFlag) }

// Bits of the firmware's get_throttled value: 0-3 now, 16-19 since boot.
var flags = map[string]uint{
	"under_voltage":   0,
	"freq_capped":     1,
	"throttled":       2,
	"soft_temp_limit": 3,
}

var names = map[string]string{
	"under_voltage": "mdi:flash-alert", "freq_capped": "mdi:speedometer-slow",
	"throttled": "mdi:speedometer-slow", "soft_temp_limit": "mdi:thermometer-alert",
}

type flagConfig struct {
	core.EntityConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	Flag              string `yaml:"flag"`
	SinceBoot         bool   `yaml:"since_boot"`
}

func newFlag(s *core.Setup, n *yaml.Node) error {
	var c flagConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	bit, ok := flags[c.Flag]
	if !ok {
		return fmt.Errorf("flag %q: use under_voltage, freq_capped, throttled or soft_temp_limit", c.Flag)
	}
	if c.SinceBoot {
		bit += 16
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{DeviceClass: "problem", EntityCategory: "diagnostic", Icon: names[c.Flag]})
	if err != nil {
		return err
	}
	var warned bool
	s.Poll(c.Every(30*time.Second), func(ctx context.Context) {
		v, err := Throttled(ctx)
		if err != nil {
			if !warned {
				s.Log.Warn("reading throttling flags", "err", err)
				warned = true
			}
			e.PublishMissing()
			return
		}
		e.PublishBool(v&(1<<bit) != 0)
	})
	return nil
}

// Throttled reads get_throttled from sysfs (recent kernels) or from vcgencmd.
func Throttled(ctx context.Context) (uint64, error) {
	paths, _ := filepath.Glob("/sys/devices/platform/soc/soc:firmware/get_throttled")
	more, _ := filepath.Glob("/sys/devices/platform/*/*firmware*/get_throttled")
	for _, p := range append(paths, more...) {
		if b, err := os.ReadFile(p); err == nil {
			return strconv.ParseUint(strings.TrimSpace(string(b)), 16, 32)
		}
	}
	res, err := execx.Run(ctx, config.Command{Args: []string{"vcgencmd", "get_throttled"}}, 5*time.Second)
	if err != nil {
		return 0, fmt.Errorf("no get_throttled in sysfs and vcgencmd failed (is this a Raspberry Pi?): %w", err)
	}
	// Output: throttled=0x50005
	_, hex, ok := strings.Cut(strings.TrimSpace(res.Stdout), "=")
	if !ok || res.ExitCode != 0 {
		return 0, fmt.Errorf("vcgencmd get_throttled: unexpected output %q", res.Stdout)
	}
	return strconv.ParseUint(strings.TrimPrefix(hex, "0x"), 16, 32)
}

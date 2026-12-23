// Package gpio reads and drives GPIO lines through the Linux GPIO character device (/dev/gpiochipN):
// binary sensors for inputs, switches for outputs. On a Raspberry Pi, lines can be named as on the
// header (GPIO17); that also works on the Pi 5, whose header sits on a different chip.
package gpio

import (
	"fmt"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
)

func init() {
	core.RegisterPlatform(core.BinarySensor, "gpio", newInput)
	core.RegisterPlatform(core.Switch, "gpio", newOutput)
}

// Pin selects a line. Written as `pin: 17`, `pin: GPIO17`, or a mapping.
type Pin struct {
	Number   *int   `yaml:"number"`
	Name     string `yaml:"name"`
	Chip     string `yaml:"chip"`
	Inverted bool   `yaml:"inverted"`
	Mode     string `yaml:"mode"`
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (p *Pin) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if v, err := strconv.Atoi(n.Value); err == nil {
			*p = Pin{Number: &v}
		} else {
			*p = Pin{Name: n.Value}
		}
		return nil
	}
	type plain Pin
	var q plain
	if err := config.Decode(n, &q); err != nil {
		return err
	}
	*p = Pin(q)
	return nil
}

func (p Pin) String() string {
	var s string
	if p.Name != "" {
		s = p.Name
	} else if p.Number != nil {
		s = "GPIO" + strconv.Itoa(*p.Number)
	}
	if p.Chip != "" {
		s = p.Chip + "/" + s
	}
	return s
}

func (p Pin) check(modes ...string) error {
	if p.Name == "" && p.Number == nil {
		return fmt.Errorf("pin: give a number (17), a line name (GPIO17), or number/name with chip")
	}
	if p.Name != "" && p.Number != nil {
		return fmt.Errorf("pin: give number or name, not both")
	}
	if p.Mode != "" {
		ok := false
		for _, m := range modes {
			ok = ok || p.Mode == m
		}
		if !ok {
			return fmt.Errorf("pin mode %q: use %s", p.Mode, strings.Join(modes, ", "))
		}
	}
	return nil
}

type inputConfig struct {
	core.EntityConfig `yaml:",inline"`
	Pin               Pin             `yaml:"pin"`
	Debounce          config.Duration `yaml:"debounce"`
}

type outputConfig struct {
	core.EntityConfig `yaml:",inline"`
	Pin               Pin    `yaml:"pin"`
	RestoreMode       string `yaml:"restore_mode"`
}

var inputModes = []string{"input", "input_pullup", "input_pulldown"}
var outputModes = []string{"output", "output_open_drain"}

func newInput(s *core.Setup, n *yaml.Node) error {
	var c inputConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if err := c.Pin.check(inputModes...); err != nil {
		return err
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{})
	if err != nil {
		return err
	}
	return setupInput(s, e, c)
}

func newOutput(s *core.Setup, n *yaml.Node) error {
	var c outputConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if err := c.Pin.check(outputModes...); err != nil {
		return err
	}
	switch strings.ToLower(c.RestoreMode) {
	case "", "always_off", "always_on":
	default:
		return fmt.Errorf("restore_mode %q: use always_off or always_on", c.RestoreMode)
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{})
	if err != nil {
		return err
	}
	return setupOutput(s, e, c)
}

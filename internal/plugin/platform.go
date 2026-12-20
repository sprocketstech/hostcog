package plugin

import (
	"context"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
)

func init() {
	for _, d := range core.Domains {
		core.RegisterPlatform(d, "plugin", newEntity)
	}
}

// bindConfig names the plugin serving the entity, the key the plugin knows it by, and settings passed
// through to the plugin untouched.
type bindConfig struct {
	Plugin string         `yaml:"plugin"`
	Key    string         `yaml:"key"`
	Config map[string]any `yaml:"config"`
}

type sensorConfig struct {
	core.SensorConfig `yaml:",inline"`
	bindConfig        `yaml:",inline"`
}

type numberConfig struct {
	core.NumberConfig `yaml:",inline"`
	bindConfig        `yaml:",inline"`
}

type selectConfig struct {
	core.SelectConfig `yaml:",inline"`
	bindConfig        `yaml:",inline"`
}

type entityConfig struct {
	core.EntityConfig `yaml:",inline"`
	bindConfig        `yaml:",inline"`
}

func newEntity(s *core.Setup, n *yaml.Node) error {
	var (
		e   *core.Entity
		bc  bindConfig
		err error
	)
	switch s.Domain {
	case core.Sensor:
		var c sensorConfig
		if err = config.Decode(n, &c); err != nil {
			return err
		}
		bc = c.bindConfig
		e, err = s.NewSensor(c.SensorConfig, core.Info{StateClass: "measurement", AccuracyDecimals: 2})
	case core.Number:
		var c numberConfig
		if err = config.Decode(n, &c); err != nil {
			return err
		}
		bc = c.bindConfig
		e, err = s.NewNumber(c.NumberConfig, core.Info{})
	case core.Select:
		var c selectConfig
		if err = config.Decode(n, &c); err != nil {
			return err
		}
		bc = c.bindConfig
		e, err = s.NewSelect(c.SelectConfig, core.Info{})
	default:
		var c entityConfig
		if err = config.Decode(n, &c); err != nil {
			return err
		}
		bc = c.bindConfig
		e, err = s.NewEntity(c.EntityConfig, core.Info{})
	}
	if err != nil {
		return err
	}
	set, _ := s.Shared[SharedKey].(*Set)
	if bc.Plugin == "" {
		return fmt.Errorf("plugin is required: the id of an entry in plugins")
	}
	if set == nil || set.Get(bc.Plugin) == nil {
		var ids []string
		if set != nil {
			ids = set.IDs()
		}
		return fmt.Errorf("no plugin %q in the plugins section (defined: %s)", bc.Plugin, strings.Join(ids, ", "))
	}
	p := set.Get(bc.Plugin)
	key := bc.Key
	if key == "" {
		key = e.Info().ID
	}
	b, err := p.bind(e, key, bc.Config)
	if err != nil {
		return err
	}
	switch s.Domain {
	case core.Switch, core.Button, core.Number, core.Select:
		e.OnCommand(func(ctx context.Context, cmd core.Command) error { return p.command(ctx, b, cmd) })
	}
	if s.Domain != core.Button {
		e.PublishMissing()
	}
	return nil
}

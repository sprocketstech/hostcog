// Package services reports and controls system services: systemd units on Linux, Windows services.
package services

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
)

func init() {
	core.RegisterPlatform(core.BinarySensor, "service", newBinary)
	core.RegisterPlatform(core.Switch, "service", newSwitch)
}

// manager is implemented per OS.
type manager interface {
	running(ctx context.Context, name string) (bool, error)
	start(ctx context.Context, name string) error
	stop(ctx context.Context, name string) error
}

type serviceConfig struct {
	core.EntityConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	Service           string `yaml:"service"`
}

func decode(n *yaml.Node) (serviceConfig, manager, error) {
	var c serviceConfig
	if err := config.Decode(n, &c); err != nil {
		return c, nil, err
	}
	if c.Service == "" {
		return c, nil, fmt.Errorf("service is required (a systemd unit or Windows service name)")
	}
	m, err := newManager()
	return c, m, err
}

func newBinary(s *core.Setup, n *yaml.Node) error {
	c, m, err := decode(n)
	if err != nil {
		return err
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{DeviceClass: "running", Icon: "mdi:cog"})
	if err != nil {
		return err
	}
	var warned bool
	s.Poll(c.Every(30*time.Second), func(ctx context.Context) { publish(ctx, s, e, m, c.Service, &warned) })
	return nil
}

// publish reads the service state. A failure is logged once until a read succeeds again.
func publish(ctx context.Context, s *core.Setup, e *core.Entity, m manager, name string, warned *bool) {
	on, err := m.running(ctx, name)
	if err != nil {
		if !*warned {
			s.Log.Warn("service state", "entity", e.Info().ID, "service", name, "err", err)
			*warned = true
		}
		e.PublishMissing()
		return
	}
	*warned = false
	e.PublishBool(on)
}

func newSwitch(s *core.Setup, n *yaml.Node) error {
	c, m, err := decode(n)
	if err != nil {
		return err
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{Icon: "mdi:cog"})
	if err != nil {
		return err
	}
	var mu sync.Mutex
	var warned bool
	e.OnCommand(func(ctx context.Context, cmd core.Command) error {
		mu.Lock()
		defer mu.Unlock()
		var err error
		if cmd.Bool {
			err = m.start(ctx, c.Service)
		} else {
			err = m.stop(ctx, c.Service)
		}
		publish(ctx, s, e, m, c.Service, &warned)
		return err
	})
	s.Poll(c.Every(30*time.Second), func(ctx context.Context) {
		mu.Lock()
		defer mu.Unlock()
		publish(ctx, s, e, m, c.Service, &warned)
	})
	return nil
}

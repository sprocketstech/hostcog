// Package command turns command lines into entities: a sensor or text sensor reads a command's output,
// a binary sensor its exit code, a switch runs one command to turn on and another to turn off, a button
// runs a command, and a number or select runs a command with the chosen value. Only commands written in the configuration ever run; transports can't send any.
package command

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/execx"
)

func init() {
	core.RegisterPlatform(core.Sensor, "command", newSensor)
	core.RegisterPlatform(core.TextSensor, "command", newText)
	core.RegisterPlatform(core.BinarySensor, "command", newBinary)
	core.RegisterPlatform(core.Switch, "command", newSwitch)
	core.RegisterPlatform(core.Button, "command", newButton)
	core.RegisterPlatform(core.Number, "command", newNumber)
	core.RegisterPlatform(core.Select, "command", newSelect)
}

type runOpts struct {
	Command config.Command  `yaml:"command"`
	Timeout config.Duration `yaml:"timeout"`
}

func (r runOpts) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout.D()
	}
	return 30 * time.Second
}

// run runs a polled command. Failures are logged once until the command works again.
func run(ctx context.Context, s *core.Setup, w *core.WarnOnce, id string, c config.Command, timeout time.Duration) (execx.Result, bool) {
	res, err := execx.Run(ctx, c, timeout)
	if err != nil {
		w.Warn(s.Log, "command failed", "entity", id, "command", c.String(), "err", err)
		return res, false
	}
	return res, true
}

var number = regexp.MustCompile(`[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?`)

// --- sensor: the first number in the output ---

type sensorConfig struct {
	core.SensorConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	runOpts           `yaml:",inline"`
}

func newSensor(s *core.Setup, n *yaml.Node) error {
	var c sensorConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Command.IsZero() {
		return fmt.Errorf("command is required")
	}
	e, err := s.NewSensor(c.SensorConfig, core.Info{Icon: "mdi:console", StateClass: "measurement", AccuracyDecimals: 2})
	if err != nil {
		return err
	}
	var w core.WarnOnce
	s.Poll(c.Every(time.Minute), func(ctx context.Context) {
		res, ok := run(ctx, s, &w, e.Info().ID, c.Command, c.timeout())
		if !ok || res.ExitCode != 0 {
			if ok {
				w.Warn(s.Log, "command exited non-zero", "entity", e.Info().ID, "code", res.ExitCode, "stderr", res.Stderr)
			}
			e.PublishMissing()
			return
		}
		m := number.FindString(res.Stdout)
		v, err := strconv.ParseFloat(m, 64)
		if err != nil {
			w.Warn(s.Log, "no number in the output", "entity", e.Info().ID, "output", strings.TrimSpace(res.Stdout))
			e.PublishMissing()
			return
		}
		w.Clear()
		e.PublishFloat(v)
	})
	return nil
}

// --- text sensor: the trimmed output ---

type textConfig struct {
	core.EntityConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	runOpts           `yaml:",inline"`
}

func newText(s *core.Setup, n *yaml.Node) error {
	var c textConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Command.IsZero() {
		return fmt.Errorf("command is required")
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{Icon: "mdi:console"})
	if err != nil {
		return err
	}
	var w core.WarnOnce
	s.Poll(c.Every(time.Minute), func(ctx context.Context) {
		res, ok := run(ctx, s, &w, e.Info().ID, c.Command, c.timeout())
		if !ok {
			e.PublishMissing()
			return
		}
		w.Clear()
		e.PublishText(strings.TrimSpace(res.Stdout))
	})
	return nil
}

// --- binary sensor: on when the command exits 0 ---

type binaryConfig struct {
	core.EntityConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	runOpts           `yaml:",inline"`
	Inverted          bool `yaml:"inverted"`
}

func newBinary(s *core.Setup, n *yaml.Node) error {
	var c binaryConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Command.IsZero() {
		return fmt.Errorf("command is required")
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{})
	if err != nil {
		return err
	}
	var w core.WarnOnce
	s.Poll(c.Every(time.Minute), func(ctx context.Context) {
		res, ok := run(ctx, s, &w, e.Info().ID, c.Command, c.timeout())
		if !ok {
			e.PublishMissing()
			return
		}
		w.Clear()
		e.PublishBool((res.ExitCode == 0) != c.Inverted)
	})
	return nil
}

// --- switch ---

type switchConfig struct {
	core.EntityConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	TurnOn            config.Command  `yaml:"turn_on"`
	TurnOff           config.Command  `yaml:"turn_off"`
	State             config.Command  `yaml:"state"`
	Timeout           config.Duration `yaml:"timeout"`
}

func newSwitch(s *core.Setup, n *yaml.Node) error {
	var c switchConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.TurnOn.IsZero() || c.TurnOff.IsZero() {
		return fmt.Errorf("turn_on and turn_off are required")
	}
	timeout := runOpts{Timeout: c.Timeout}.timeout()
	// Without a state command the switch reports what it was last told: Home Assistant shows it as
	// assumed state, with both on and off buttons.
	e, err := s.NewEntity(c.EntityConfig, core.Info{Icon: "mdi:console", AssumedState: c.State.IsZero()})
	if err != nil {
		return err
	}
	var mu sync.Mutex
	var w core.WarnOnce
	poll := func(ctx context.Context) {
		if c.State.IsZero() {
			return
		}
		res, ok := run(ctx, s, &w, e.Info().ID, c.State, timeout)
		if !ok {
			e.PublishMissing()
			return
		}
		w.Clear()
		e.PublishBool(res.ExitCode == 0)
	}
	e.OnCommand(func(ctx context.Context, cmd core.Command) error {
		mu.Lock()
		defer mu.Unlock()
		which := c.TurnOff
		if cmd.Bool {
			which = c.TurnOn
		}
		res, err := execx.Run(ctx, which, timeout)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			poll(ctx)
			return fmt.Errorf("%s exited with %d: %s", which, res.ExitCode, res.Stderr)
		}
		if c.State.IsZero() {
			e.PublishBool(cmd.Bool)
		} else {
			poll(ctx)
		}
		return nil
	})
	if c.State.IsZero() {
		e.PublishBool(false)
		return nil
	}
	s.Poll(c.Every(time.Minute), func(ctx context.Context) {
		mu.Lock()
		defer mu.Unlock()
		poll(ctx)
	})
	return nil
}

// --- button ---

type buttonConfig struct {
	core.EntityConfig `yaml:",inline"`
	runOpts           `yaml:",inline"`
}

func newButton(s *core.Setup, n *yaml.Node) error {
	var c buttonConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Command.IsZero() {
		return fmt.Errorf("command is required")
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{Icon: "mdi:console"})
	if err != nil {
		return err
	}
	e.OnCommand(func(ctx context.Context, _ core.Command) error {
		res, err := execx.Run(ctx, c.Command, c.timeout())
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("exited with %d: %s", res.ExitCode, res.Stderr)
		}
		return nil
	})
	return nil
}

// --- number and select: a set command given the value, an optional state command reading it back ---

type valueConfig struct {
	core.Polling `yaml:",inline"`
	Set          config.Command  `yaml:"set"`
	State        config.Command  `yaml:"state"`
	Timeout      config.Duration `yaml:"timeout"`
}

type numberConfig struct {
	core.NumberConfig `yaml:",inline"`
	valueConfig       `yaml:",inline"`
}

type selectConfig struct {
	core.SelectConfig `yaml:",inline"`
	valueConfig       `yaml:",inline"`
}

func newNumber(s *core.Setup, n *yaml.Node) error {
	var c numberConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Set.IsZero() {
		return fmt.Errorf("set is required: the command that applies {value}")
	}
	e, err := s.NewNumber(c.NumberConfig, core.Info{Icon: "mdi:console"})
	if err != nil {
		return err
	}
	read := func(out string) (core.State, error) {
		v, err := strconv.ParseFloat(number.FindString(out), 64)
		if err != nil {
			return core.State{}, fmt.Errorf("no number in the output %q", strings.TrimSpace(out))
		}
		return core.State{Float: v}, nil
	}
	format := func(cmd core.Command) (string, core.State) {
		return strconv.FormatFloat(cmd.Float, 'f', -1, 64), core.State{Float: cmd.Float}
	}
	valueEntity(s, e, c.valueConfig, read, format)
	return nil
}

func newSelect(s *core.Setup, n *yaml.Node) error {
	var c selectConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Set.IsZero() {
		return fmt.Errorf("set is required: the command that applies {value}")
	}
	e, err := s.NewSelect(c.SelectConfig, core.Info{Icon: "mdi:console"})
	if err != nil {
		return err
	}
	opts := c.Options
	read := func(out string) (core.State, error) {
		v := strings.TrimSpace(out)
		for _, o := range opts {
			if strings.EqualFold(o, v) {
				return core.State{Text: o}, nil
			}
		}
		return core.State{}, fmt.Errorf("output %q is not one of the options", v)
	}
	format := func(cmd core.Command) (string, core.State) {
		return cmd.Text, core.State{Text: cmd.Text}
	}
	valueEntity(s, e, c.valueConfig, read, format)
	return nil
}

// valueEntity wires a number or select: commands run set with the value; state, if given, is polled and
// run after each set. Without state the entity reports the last value set (unknown until then).
func valueEntity(s *core.Setup, e *core.Entity, c valueConfig,
	read func(string) (core.State, error), format func(core.Command) (string, core.State)) {
	timeout := runOpts{Timeout: c.Timeout}.timeout()
	var mu sync.Mutex
	var w core.WarnOnce
	poll := func(ctx context.Context) {
		if c.State.IsZero() {
			return
		}
		res, ok := run(ctx, s, &w, e.Info().ID, c.State, timeout)
		if !ok || res.ExitCode != 0 {
			if ok {
				w.Warn(s.Log, "state command exited non-zero", "entity", e.Info().ID, "code", res.ExitCode, "stderr", res.Stderr)
			}
			e.PublishMissing()
			return
		}
		st, err := read(res.Stdout)
		if err != nil {
			w.Warn(s.Log, "state command output not understood", "entity", e.Info().ID, "err", err)
			e.PublishMissing()
			return
		}
		w.Clear()
		e.Publish(st)
	}
	e.OnCommand(func(ctx context.Context, cmd core.Command) error {
		mu.Lock()
		defer mu.Unlock()
		v, st := format(cmd)
		res, err := execx.RunEnv(ctx, c.Set.With(v), timeout, []string{"HOSTCOG_VALUE=" + v})
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			poll(ctx)
			return fmt.Errorf("set exited with %d: %s", res.ExitCode, res.Stderr)
		}
		if c.State.IsZero() {
			e.Publish(st)
		} else {
			poll(ctx)
		}
		return nil
	})
	if c.State.IsZero() {
		e.PublishMissing()
		return
	}
	s.Poll(c.Every(time.Minute), func(ctx context.Context) {
		mu.Lock()
		defer mu.Unlock()
		poll(ctx)
	})
}

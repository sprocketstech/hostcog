//go:build linux

package gpio

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/warthog618/go-gpiocdev"
	"sprockets.tech/hostcog/internal/core"
)

const consumer = "hostcog"

// resolve finds the chip and offset of a pin. A bare number is tried as the line named GPIO<n> first
// (Raspberry Pi header names, on whichever chip carries them), then as an offset on gpiochip0.
func resolve(p Pin) (string, int, error) {
	if p.Name != "" {
		if p.Chip != "" {
			c, err := gpiocdev.NewChip(p.Chip)
			if err != nil {
				return "", 0, err
			}
			defer c.Close()
			off, err := c.FindLine(p.Name)
			if err != nil {
				return "", 0, fmt.Errorf("no line %q on %s", p.Name, p.Chip)
			}
			return p.Chip, off, nil
		}
		chip, off, err := gpiocdev.FindLine(p.Name)
		if err != nil {
			return "", 0, fmt.Errorf("no GPIO line named %q (see `gpioinfo`)", p.Name)
		}
		return chip, off, nil
	}
	if p.Chip != "" {
		return p.Chip, *p.Number, nil
	}
	if chip, off, err := gpiocdev.FindLine(fmt.Sprintf("GPIO%d", *p.Number)); err == nil {
		return chip, off, nil
	}
	return "gpiochip0", *p.Number, nil
}

func setupInput(s *core.Setup, e *core.Entity, c inputConfig) error {
	opts := []gpiocdev.LineReqOption{gpiocdev.WithConsumer(consumer), gpiocdev.AsInput, gpiocdev.WithBothEdges}
	switch c.Pin.Mode {
	case "input_pullup":
		opts = append(opts, gpiocdev.WithPullUp)
	case "input_pulldown":
		opts = append(opts, gpiocdev.WithPullDown)
	}
	if c.Pin.Inverted {
		opts = append(opts, gpiocdev.AsActiveLow)
	}
	if c.Debounce > 0 {
		opts = append(opts, gpiocdev.WithDebounce(c.Debounce.D()))
	}
	s.Run(func(ctx context.Context) {
		for {
			err := watchInput(ctx, e, c.Pin, opts)
			if ctx.Err() != nil {
				return
			}
			s.Log.Error("gpio input", "entity", e.Info().ID, "pin", c.Pin.String(), "err", err)
			e.PublishMissing()
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second): // the line may be busy; try again
			}
		}
	})
	return nil
}

func watchInput(ctx context.Context, e *core.Entity, p Pin, opts []gpiocdev.LineReqOption) error {
	chip, off, err := resolve(p)
	if err != nil {
		return err
	}
	opts = append(opts, gpiocdev.WithEventHandler(func(ev gpiocdev.LineEvent) {
		e.PublishBool(ev.Type == gpiocdev.LineEventRisingEdge)
	}))
	l, err := gpiocdev.RequestLine(chip, off, opts...)
	if err != nil {
		return fmt.Errorf("%s line %d: %w", chip, off, permissionHint(err))
	}
	defer l.Close()
	v, err := l.Value()
	if err != nil {
		return err
	}
	e.PublishBool(v == 1)
	<-ctx.Done()
	return nil
}

func setupOutput(s *core.Setup, e *core.Entity, c outputConfig) error {
	initial := 0
	if strings.EqualFold(c.RestoreMode, "always_on") {
		initial = 1
	}
	var mu sync.Mutex
	var line *gpiocdev.Line
	open := func() error {
		if line != nil {
			return nil
		}
		chip, off, err := resolve(c.Pin)
		if err != nil {
			return err
		}
		opts := []gpiocdev.LineReqOption{gpiocdev.WithConsumer(consumer), gpiocdev.AsOutput(initial)}
		if c.Pin.Mode == "output_open_drain" {
			opts = append(opts, gpiocdev.AsOpenDrain)
		}
		if c.Pin.Inverted {
			opts = append(opts, gpiocdev.AsActiveLow)
		}
		l, err := gpiocdev.RequestLine(chip, off, opts...)
		if err != nil {
			return fmt.Errorf("%s line %d: %w", chip, off, permissionHint(err))
		}
		line = l
		e.PublishBool(initial == 1)
		return nil
	}
	e.OnCommand(func(_ context.Context, cmd core.Command) error {
		mu.Lock()
		defer mu.Unlock()
		if err := open(); err != nil {
			return err
		}
		v := 0
		if cmd.Bool {
			v = 1
		}
		if err := line.SetValue(v); err != nil {
			return err
		}
		e.PublishBool(cmd.Bool)
		return nil
	})
	s.Run(func(ctx context.Context) {
		mu.Lock()
		if err := open(); err != nil {
			s.Log.Error("gpio output", "entity", e.Info().ID, "pin", c.Pin.String(), "err", err)
			e.PublishMissing()
		}
		mu.Unlock()
		<-ctx.Done()
		mu.Lock()
		if line != nil {
			line.Close() // the kernel keeps the last value
			line = nil
		}
		mu.Unlock()
	})
	return nil
}

func permissionHint(err error) error {
	if errors.Is(err, errPermission) || strings.Contains(err.Error(), "permission denied") {
		return fmt.Errorf("%w (the user running hostcog needs the gpio group)", err)
	}
	if strings.Contains(err.Error(), "busy") {
		return fmt.Errorf("%w (another program, or a device-tree overlay, holds this line)", err)
	}
	return err
}

var errPermission = errors.New("permission denied")

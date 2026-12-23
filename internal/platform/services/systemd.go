//go:build linux

package services

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/execx"
)

type systemd struct{}

func newManager() (manager, error) {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return nil, fmt.Errorf("systemctl not found: the service platform needs systemd")
	}
	return systemd{}, nil
}

func systemctl(ctx context.Context, args ...string) (execx.Result, error) {
	return execx.Run(ctx, config.Command{Args: append([]string{"systemctl"}, args...)}, 90*time.Second)
}

func (systemd) running(ctx context.Context, name string) (bool, error) {
	// is-active calls an unknown unit "inactive"; show tells them apart through LoadState.
	res, err := systemctl(ctx, "show", "--property=LoadState,ActiveState", "--", name)
	if err != nil {
		return false, err
	}
	if res.ExitCode != 0 {
		return false, fmt.Errorf("systemctl show %s: %s", name, res.Stderr)
	}
	props := map[string]string{}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			props[k] = v
		}
	}
	if props["LoadState"] == "not-found" {
		return false, fmt.Errorf("no unit %q", name)
	}
	state := props["ActiveState"]
	return state == "active" || state == "reloading", nil
}

func (systemd) start(ctx context.Context, name string) error { return act(ctx, "start", name) }
func (systemd) stop(ctx context.Context, name string) error  { return act(ctx, "stop", name) }

func act(ctx context.Context, verb, name string) error {
	res, err := systemctl(ctx, verb, name)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("systemctl %s %s: %s (hostcog needs root, or polkit rights, to control units)", verb, name, res.Stderr)
	}
	return nil
}

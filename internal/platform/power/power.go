// Package power provides buttons that reboot, shut down, suspend or lock the machine, and one that
// restarts hostcog itself.
package power

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/execx"
)

func init() {
	core.RegisterPlatform(core.Button, "power", newPower)
	core.RegisterPlatform(core.Button, "restart", newRestart)
}

// Commands per OS. Locking on Windows works only when hostcog runs in the user's session, not as a
// service (services can't reach the desktop).
var actions = map[string]map[string][]string{
	"linux": {
		"reboot":    {"systemctl", "reboot"},
		"shutdown":  {"systemctl", "poweroff"},
		"sleep":     {"systemctl", "suspend"},
		"hibernate": {"systemctl", "hibernate"},
		"lock":      {"loginctl", "lock-sessions"},
	},
	"windows": {
		"reboot":    {"shutdown.exe", "/r", "/t", "0"},
		"shutdown":  {"shutdown.exe", "/s", "/t", "0"},
		"sleep":     {"rundll32.exe", "powrprof.dll,SetSuspendState", "0,1,0"},
		"hibernate": {"shutdown.exe", "/h"},
		"lock":      {"rundll32.exe", "user32.dll,LockWorkStation"},
	},
	"darwin": {
		"reboot":   {"shutdown", "-r", "now"},
		"shutdown": {"shutdown", "-h", "now"},
		"sleep":    {"pmset", "sleepnow"},
		"lock":     {"pmset", "displaysleepnow"},
	},
}

var icons = map[string]string{
	"reboot": "mdi:restart", "shutdown": "mdi:power", "sleep": "mdi:power-sleep",
	"hibernate": "mdi:power-sleep", "lock": "mdi:lock",
}

type powerConfig struct {
	core.EntityConfig `yaml:",inline"`
	Action            string `yaml:"action"`
}

func newPower(s *core.Setup, n *yaml.Node) error {
	var c powerConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	cmds := actions[runtime.GOOS]
	args, ok := cmds[c.Action]
	if !ok {
		var have []string
		for a := range cmds {
			have = append(have, a)
		}
		return fmt.Errorf("action %q isn't available on %s (have: %s)", c.Action, runtime.GOOS, strings.Join(have, ", "))
	}
	defaults := core.Info{Icon: icons[c.Action]}
	if c.Action == "reboot" {
		defaults.DeviceClass = "restart"
	}
	e, err := s.NewEntity(c.EntityConfig, defaults)
	if err != nil {
		return err
	}
	e.OnCommand(func(ctx context.Context, _ core.Command) error {
		// Answer the transport first, then act a moment later.
		time.AfterFunc(time.Second, func() {
			res, err := execx.Run(context.Background(), config.Command{Args: args}, 30*time.Second)
			if err != nil || res.ExitCode != 0 {
				s.Log.Error("power action failed", "action", c.Action, "err", err, "code", res.ExitCode, "stderr", res.Stderr)
			}
		})
		return nil
	})
	return nil
}

func newRestart(s *core.Setup, n *yaml.Node) error {
	var c core.EntityConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	e, err := s.NewEntity(c, core.Info{DeviceClass: "restart", EntityCategory: "config", Icon: "mdi:restart"})
	if err != nil {
		return err
	}
	e.OnCommand(func(context.Context, core.Command) error {
		time.AfterFunc(500*time.Millisecond, func() { core.RequestStop(true) })
		return nil
	})
	return nil
}

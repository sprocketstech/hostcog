// Package process reports whether a program is running.
package process

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"
	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
)

func init() { core.RegisterPlatform(core.BinarySensor, "process", newProcess) }

type processConfig struct {
	core.EntityConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	Process           string `yaml:"process"`
}

func newProcess(s *core.Setup, n *yaml.Node) error {
	var c processConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Process == "" {
		return fmt.Errorf("process is required (the program name, e.g. nginx or chrome.exe)")
	}
	want := normalize(c.Process)
	e, err := s.NewEntity(c.EntityConfig, core.Info{DeviceClass: "running", Icon: "mdi:application"})
	if err != nil {
		return err
	}
	s.Poll(c.Every(30*time.Second), func(ctx context.Context) {
		procs, err := process.ProcessesWithContext(ctx)
		if err != nil {
			s.Log.Warn("listing processes", "err", err)
			e.PublishMissing()
			return
		}
		found := false
		for _, p := range procs {
			name, err := p.NameWithContext(ctx)
			if err == nil && normalize(name) == want {
				found = true
				break
			}
		}
		e.PublishBool(found)
	})
	return nil
}

// normalize compares Windows names case-insensitively and without .exe.
func normalize(name string) string {
	if runtime.GOOS == "windows" {
		return strings.TrimSuffix(strings.ToLower(name), ".exe")
	}
	return name
}

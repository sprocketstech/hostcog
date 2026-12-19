// Package netcheck provides connectivity binary sensors: a TCP port check and ICMP ping (through the
// system's ping command, which needs no privileges).
package netcheck

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/execx"
)

func init() {
	core.RegisterPlatform(core.BinarySensor, "tcp", newTCP)
	core.RegisterPlatform(core.BinarySensor, "ping", newPing)
}

type checkConfig struct {
	core.EntityConfig `yaml:",inline"`
	core.Polling      `yaml:",inline"`
	Host              string          `yaml:"host"`
	Port              int             `yaml:"port"`
	Timeout           config.Duration `yaml:"timeout"`
}

func (c checkConfig) timeout(def time.Duration) time.Duration {
	if c.Timeout > 0 {
		return c.Timeout.D()
	}
	return def
}

func newTCP(s *core.Setup, n *yaml.Node) error {
	var c checkConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Host == "" || c.Port <= 0 || c.Port > 65535 {
		return fmt.Errorf("host and port are required")
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{DeviceClass: "connectivity"})
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	timeout := c.timeout(3 * time.Second)
	s.Poll(c.Every(30*time.Second), func(ctx context.Context) {
		d := net.Dialer{Timeout: timeout}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			conn.Close()
		}
		e.PublishBool(err == nil)
	})
	return nil
}

func newPing(s *core.Setup, n *yaml.Node) error {
	var c checkConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	if c.Host == "" {
		return fmt.Errorf("host is required")
	}
	if c.Port != 0 {
		return fmt.Errorf("ping has no port; use platform: tcp to check a port")
	}
	e, err := s.NewEntity(c.EntityConfig, core.Info{DeviceClass: "connectivity"})
	if err != nil {
		return err
	}
	timeout := c.timeout(2 * time.Second)
	args := pingArgs(c.Host, timeout)
	s.Poll(c.Every(30*time.Second), func(ctx context.Context) {
		res, err := execx.Run(ctx, config.Command{Args: args}, timeout+3*time.Second)
		if err != nil && res.ExitCode == -1 && !strings.Contains(err.Error(), "timed out") {
			s.Log.Warn("ping failed to run", "entity", e.Info().ID, "err", err)
			e.PublishMissing()
			return
		}
		ok := err == nil && res.ExitCode == 0
		// Windows ping exits 0 for "Destination host unreachable" from a router; a real reply has a TTL.
		if runtime.GOOS == "windows" {
			ok = ok && strings.Contains(strings.ToUpper(res.Stdout), "TTL=")
		}
		e.PublishBool(ok)
	})
	return nil
}

func pingArgs(host string, timeout time.Duration) []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"ping", "-n", "1", "-w", strconv.Itoa(int(timeout.Milliseconds())), host}
	case "darwin":
		return []string{"ping", "-c", "1", "-t", strconv.Itoa(max(1, int(timeout.Seconds()))), host}
	default:
		return []string{"ping", "-c", "1", "-W", strconv.Itoa(max(1, int(timeout.Seconds()))), host}
	}
}

//go:build !windows

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// DefaultConfigPath is /etc/hostcog/hostcog.yaml.
func DefaultConfigPath() string { return "/etc/hostcog/hostcog.yaml" }

// IsWindowsService is always false here.
func IsWindowsService() bool { return false }

// RunWindowsService is never called here.
func RunWindowsService(func(ctx context.Context) error) error {
	return errors.New("not a Windows service")
}

const (
	unitPath  = "/etc/systemd/system/hostcog.service"
	plistPath = "/Library/LaunchDaemons/tech.sprockets.hostcog.plist"
)

// Install writes a systemd unit (Linux) or launchd daemon (macOS) and starts it. It needs root.
func Install(configPath string, opts Options) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if configPath, err = filepath.Abs(configPath); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		return installLaunchd(exe, configPath)
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemctl not found: only systemd is supported; run `hostcog run` from your init system")
	}
	if _, err := os.Stat(unitPath); err == nil {
		return fmt.Errorf("%s already exists; run `hostcog service uninstall` first", unitPath)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `[Unit]
Description=hostcog: report this computer to Home Assistant and run its commands
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=%s run -c %s
Restart=always
RestartSec=5
`, quoteArg(exe), quoteArg(configPath))
	if opts.User != "" {
		fmt.Fprintf(&b, "User=%s\n", opts.User)
		if groups := hardwareGroups(); len(groups) > 0 {
			fmt.Fprintf(&b, "SupplementaryGroups=%s\n", strings.Join(groups, " "))
		}
	}
	b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	if err := os.WriteFile(unitPath, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("writing %s (run as root): %w", unitPath, err)
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", "--now", Name}} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	fmt.Printf("installed and started %s (config %s)\n", unitPath, configPath)
	return nil
}

// hardwareGroups returns those of gpio, i2c and spi (the groups Raspberry Pi OS uses for hardware
// access) that exist here. systemd refuses to start a unit that names a missing group.
func hardwareGroups() []string {
	var have []string
	for _, g := range []string{"gpio", "i2c", "spi"} {
		if _, err := user.LookupGroup(g); err == nil {
			have = append(have, g)
		}
	}
	return have
}

// Uninstall stops and removes the service.
func Uninstall() error {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("launchctl", "unload", "-w", plistPath).Run()
		if err := os.Remove(plistPath); err != nil {
			return err
		}
		fmt.Println("removed", plistPath)
		return nil
	}
	_ = exec.Command("systemctl", "disable", "--now", Name).Run()
	if err := os.Remove(unitPath); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "daemon-reload").Run()
	fmt.Println("removed", unitPath)
	return nil
}

func installLaunchd(exe, configPath string) error {
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>tech.sprockets.hostcog</string>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>run</string><string>-c</string><string>%s</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
</dict>
</plist>
`, xmlEscape(exe), xmlEscape(configPath))
	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return fmt.Errorf("writing %s (run with sudo): %w", plistPath, err)
	}
	if out, err := exec.Command("launchctl", "load", "-w", plistPath).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl load: %v: %s", err, out)
	}
	fmt.Printf("installed and started %s (config %s)\n", plistPath, configPath)
	return nil
}

func quoteArg(s string) string {
	if strings.ContainsAny(s, " \t\"'\\") {
		return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
	}
	return s
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

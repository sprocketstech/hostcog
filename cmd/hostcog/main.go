// Command hostcog monitors and controls a computer from Home Assistant (ESPHome native API), MQTT or
// Prometheus, configured in YAML.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"sprockets.tech/hostcog/internal/app"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/logging"
	"sprockets.tech/hostcog/internal/service"

	_ "sprockets.tech/hostcog/internal/platform/all"
	_ "sprockets.tech/hostcog/internal/transport/esphomeapi"
	_ "sprockets.tech/hostcog/internal/transport/mqtt"
	_ "sprockets.tech/hostcog/internal/transport/prometheus"
)

const usage = `hostcog: monitor and control this computer from Home Assistant, MQTT or Prometheus.

Usage:
  hostcog run       [-c FILE]   run the agent in the foreground
  hostcog validate  [-c FILE]   check a configuration and list its entities
  hostcog keygen                print a new encryption key for esphome_api
  hostcog platforms             list the platforms and transports available on this system
  hostcog service install   [-c FILE] [-user NAME]   install and start as a system service
  hostcog service uninstall             stop and remove the service
  hostcog version

The default configuration is %s.
`

func main() {
	if service.IsWindowsService() {
		// Started by the Windows service manager: run the configured file under its control.
		cfg := service.ServiceConfigArg(os.Args[1:], service.DefaultConfigPath())
		if err := service.RunWindowsService(func(ctx context.Context) error { return runAgent(ctx, cfg) }); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, service.DefaultConfigPath())
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "run":
		path := configFlag("run", args)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err = runAgent(ctx, path)
		if errors.Is(err, core.ErrRestart) {
			os.Exit(3) // the service manager starts it again
		}
	case "validate":
		err = validate(configFlag("validate", args))
	case "keygen":
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		fmt.Println(base64.StdEncoding.EncodeToString(key))
	case "platforms":
		listPlatforms()
	case "service":
		err = serviceCmd(args)
	case "version", "--version", "-v":
		fmt.Printf("hostcog %s (%s/%s)\n", app.Version, runtime.GOOS, runtime.GOARCH)
	case "help", "-h", "--help":
		fmt.Printf(usage, service.DefaultConfigPath())
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		fmt.Fprintf(os.Stderr, usage, service.DefaultConfigPath())
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func configFlag(name string, args []string) string {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	path := fs.String("c", service.DefaultConfigPath(), "configuration file")
	_ = fs.Parse(args)
	return *path
}

func build(path string) (*app.Agent, error) {
	doc, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	logs := logging.NewHub(os.Stderr, slog.LevelInfo)
	return app.Build(doc, logs)
}

func runAgent(ctx context.Context, path string) error {
	a, err := build(path)
	if err != nil {
		return err
	}
	return a.Run(ctx)
}

func validate(path string) error {
	a, err := build(path)
	if err != nil {
		return err
	}
	d := a.Device
	fmt.Printf("%s (%s), mac %s, model %s\n", d.Name, d.FriendlyName, d.MAC, d.Model)
	fmt.Printf("transports: %s\n", strings.Join(a.TransportIDs(), ", "))
	for _, e := range a.Registry.Entities() {
		i := e.Info()
		extra := ""
		if e.Internal() {
			extra = " [internal]"
		} else if ts := e.TransportIDs(); ts != nil {
			extra = " [" + strings.Join(ts, ", ") + " only]"
		}
		if e.Commandable() {
			extra += " [controllable]"
		}
		fmt.Printf("  %-13s %-28s %q%s\n", i.Domain, i.ID, i.Name, extra)
	}
	fmt.Println("configuration is valid")
	return nil
}

func listPlatforms() {
	fmt.Printf("hostcog %s on %s/%s\n\n", app.Version, runtime.GOOS, runtime.GOARCH)
	for _, d := range core.Domains {
		fmt.Printf("%-14s %s\n", d+":", strings.Join(core.PlatformNames(d), ", "))
	}
	fmt.Printf("%-14s %s\n", "transports:", strings.Join(core.TransportNames(), ", "))
}

func serviceCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("service: install or uninstall")
	}
	switch args[0] {
	case "install":
		fs := flag.NewFlagSet("service install", flag.ExitOnError)
		path := fs.String("c", service.DefaultConfigPath(), "configuration file")
		user := fs.String("user", "", "Linux: run as this user instead of root")
		_ = fs.Parse(args[1:])
		// Check the configuration before installing something that would fail at every start.
		if _, err := build(*path); err != nil {
			return fmt.Errorf("the configuration has errors, so the service was not installed: %w", err)
		}
		return service.Install(*path, service.Options{User: *user})
	case "uninstall":
		return service.Uninstall()
	}
	return fmt.Errorf("service: unknown action %q (install, uninstall)", args[0])
}

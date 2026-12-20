// Package app builds the agent from a configuration and runs it.
package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/host"
	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/logging"
	"sprockets.tech/hostcog/internal/plugin"
)

// Version is set at build time with -ldflags "-X sprockets.tech/hostcog/internal/app.Version=...".
// Without it, the module version Go records in the binary is used (`go install ...@v0.1.0` gives
// 0.1.0), and failing that "dev".
var Version = ""

func init() {
	if Version != "" {
		return
	}
	Version = "dev"
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		Version = strings.TrimPrefix(bi.Main.Version, "v")
	}
}

// Project is the project name announced to ESPHome clients.
const Project = "sprocketstech.hostcog"

type hostSection struct {
	Name         string `yaml:"name"`
	FriendlyName string `yaml:"friendly_name"`
	Area         string `yaml:"area"`
	MAC          string `yaml:"mac"`
}

type loggerSection struct {
	Level string `yaml:"level"`
	File  string `yaml:"file"`
}

type transportEntry struct {
	id   string
	line int
	t    core.Transport
}

// Agent is a configured, not yet running agent.
type Agent struct {
	Device     core.Device
	Registry   *core.Registry
	Logs       *logging.Hub
	Log        *slog.Logger
	transports []transportEntry
	runners    []func(context.Context)
	logFile    io.Closer
	shared     map[string]any
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
var macPattern = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$`)

var sections = []string{"hostcog", "logger", "transports", "sensor", "binary_sensor", "text_sensor", "switch", "button", "number", "select", "plugins"}

// Build reads a configuration and sets up every platform and transport. Nothing runs yet.
func Build(doc *config.Document, logs *logging.Hub) (*Agent, error) {
	for _, s := range doc.Order {
		if !slices.Contains(sections, s) {
			return nil, fmt.Errorf("unknown section %q (valid: %s)", s, strings.Join(sections, ", "))
		}
	}
	a := &Agent{Registry: core.NewRegistry(), Logs: logs, Log: logs.Logger()}

	var hs hostSection
	if err := config.Decode(doc.Section("hostcog"), &hs); err != nil {
		return nil, fmt.Errorf("hostcog: %w", err)
	}
	if doc.Section("hostcog") == nil || hs.Name == "" {
		return nil, errors.New("hostcog: name is required (lower case letters, digits and dashes, at most 31)")
	}
	if !namePattern.MatchString(hs.Name) {
		return nil, fmt.Errorf("hostcog: name %q: use lower case letters, digits and dashes, at most 31", hs.Name)
	}
	if hs.MAC != "" && !macPattern.MatchString(hs.MAC) {
		return nil, fmt.Errorf("hostcog: mac %q: write it as AA:BB:CC:DD:EE:FF", hs.MAC)
	}
	if hs.FriendlyName == "" {
		hs.FriendlyName = hs.Name
	}
	mac := strings.ToUpper(hs.MAC)
	if mac == "" {
		var err error
		if mac, err = machineMAC(); err != nil {
			return nil, fmt.Errorf("hostcog: cannot derive a stable mac (%v); set hostcog.mac", err)
		}
	}
	a.Device = core.Device{
		Name: hs.Name, FriendlyName: hs.FriendlyName, MAC: mac, Area: hs.Area,
		Model: machineModel(), Manufacturer: "hostcog", Version: Version, Project: Project,
	}

	var ls loggerSection
	if err := config.Decode(doc.Section("logger"), &ls); err != nil {
		return nil, fmt.Errorf("logger: %w", err)
	}
	level, err := logging.ParseLevel(ls.Level)
	if err != nil {
		return nil, fmt.Errorf("logger: %w", err)
	}
	var out io.Writer = os.Stderr
	if ls.File != "" {
		f, err := os.OpenFile(ls.File, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			return nil, fmt.Errorf("logger: %w", err)
		}
		out, a.logFile = f, f
	}
	logs.SetOutput(out, level)

	plugins, err := plugin.Parse(doc.Section("plugins"), a.Log, Version)
	if err != nil {
		return nil, err
	}
	a.shared = map[string]any{plugin.SharedKey: plugins}
	for _, d := range core.Domains {
		if err := a.buildEntities(doc, d); err != nil {
			return nil, err
		}
	}
	for _, p := range plugins.Processes() {
		if p.Entities() == 0 {
			a.Log.Warn("plugin serves no entities; not starting it", "plugin", p.ID())
			continue
		}
		a.runners = append(a.runners, p.Run)
	}
	if err := a.buildTransports(doc); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *Agent) buildEntities(doc *config.Document, d core.Domain) error {
	sec := doc.Section(string(d))
	if sec == nil {
		return nil
	}
	if sec.Kind != yaml.SequenceNode {
		return fmt.Errorf("line %d: %s: expected a list of entities", sec.Line, d)
	}
	for _, n := range sec.Content {
		var common core.EntityConfig
		if err := config.DecodeLoose(n, &common); err != nil {
			return fmt.Errorf("line %d: %s: %w", n.Line, d, err)
		}
		if common.Platform == "" {
			return fmt.Errorf("line %d: %s: platform is required (available: %s)", n.Line, d, strings.Join(core.PlatformNames(d), ", "))
		}
		f, ok := core.LookupPlatform(d, common.Platform)
		if !ok {
			return fmt.Errorf("line %d: %s: unknown platform %q (available here: %s)", n.Line, d, common.Platform, strings.Join(core.PlatformNames(d), ", "))
		}
		s := core.NewSetup(a.Registry, a.Log, d, common.Platform, n.Line, &a.runners)
		s.Shared = a.shared
		if err := f(s, n); err != nil {
			if strings.HasPrefix(err.Error(), "line ") {
				return err
			}
			return s.Errorf("%v", err)
		}
	}
	return nil
}

func (a *Agent) buildTransports(doc *config.Document) error {
	sec := doc.Section("transports")
	if sec == nil {
		return errors.New("transports: none configured; add esphome_api, mqtt or prometheus")
	}
	if sec.Kind != yaml.SequenceNode {
		return fmt.Errorf("line %d: transports: expected a list", sec.Line)
	}
	ids := map[string]bool{}
	for _, n := range sec.Content {
		var common core.TransportConfig
		if err := config.DecodeLoose(n, &common); err != nil {
			return fmt.Errorf("line %d: transports: %w", n.Line, err)
		}
		f, ok := core.LookupTransport(common.Platform)
		if !ok {
			return fmt.Errorf("line %d: transports: unknown platform %q (available: %s)", n.Line, common.Platform, strings.Join(core.TransportNames(), ", "))
		}
		id := common.ID
		if id == "" {
			id = common.Platform
		}
		if ids[id] {
			return fmt.Errorf("line %d: transports: id %q is used twice; give each transport its own id", n.Line, id)
		}
		ids[id] = true
		for _, eid := range common.Control.IDs() {
			e := a.Registry.Get(eid)
			if e == nil {
				return fmt.Errorf("line %d: transports: %s: control names %q, which is no entity's id", n.Line, id, eid)
			}
		}
		view := core.NewView(a.Registry, id, common.Control, a.Log)
		s := &core.TransportSetup{ID: id, View: view, Device: a.Device, Log: a.Log.With("transport", id), Logs: a.Logs, Line: n.Line}
		t, err := f(s, n)
		if err != nil {
			if strings.HasPrefix(err.Error(), "line ") {
				return err
			}
			return s.Errorf("%v", err)
		}
		a.transports = append(a.transports, transportEntry{id: id, line: n.Line, t: t})
	}
	// Entities may name transports; check they exist.
	for _, e := range a.Registry.Entities() {
		for t := range transportsOf(e) {
			if !ids[t] {
				return fmt.Errorf("%s: transports names %q, which is no transport's id", e, t)
			}
		}
	}
	return nil
}

func transportsOf(e *core.Entity) map[string]bool {
	m := map[string]bool{}
	for _, t := range e.TransportIDs() {
		m[t] = true
	}
	return m
}

// TransportIDs lists the configured transports.
func (a *Agent) TransportIDs() []string {
	var ids []string
	for _, t := range a.transports {
		ids = append(ids, t.id)
	}
	return ids
}

// Run runs the agent until ctx ends, a transport fails, or a restart is requested.
func (a *Agent) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if a.logFile != nil {
		defer a.logFile.Close()
	}
	var restart bool
	var mu sync.Mutex
	core.SetStopper(func(r bool) {
		mu.Lock()
		restart = restart || r
		mu.Unlock()
		cancel()
	})
	defer core.SetStopper(nil)

	a.Log.Info("starting", "name", a.Device.Name, "version", Version, "mac", a.Device.MAC, "entities", len(a.Registry.Entities()), "os", runtime.GOOS+"/"+runtime.GOARCH)
	var wg sync.WaitGroup
	for _, r := range a.runners {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer recoverPanic(a.Log)
			r(ctx)
		}()
	}
	errs := make(chan error, len(a.transports))
	for _, t := range a.transports {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := t.t.Run(ctx); err != nil && ctx.Err() == nil {
				errs <- fmt.Errorf("transport %s: %w", t.id, err)
				cancel()
			}
		}()
	}
	<-ctx.Done()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		a.Log.Warn("some tasks did not stop within 10 s")
	}
	select {
	case err := <-errs:
		a.Log.Error("stopped", "err", err)
		return err
	default:
	}
	mu.Lock()
	defer mu.Unlock()
	if restart {
		a.Log.Info("restarting")
		return core.ErrRestart
	}
	a.Log.Info("stopped")
	return nil
}

func recoverPanic(log *slog.Logger) {
	if r := recover(); r != nil {
		log.Error("platform task crashed", "panic", r)
	}
}

// machineMAC derives a locally administered MAC from the machine's ID, so the device keeps its identity
// in Home Assistant across network changes and reinstalls of hostcog.
func machineMAC() (string, error) {
	id, err := host.HostID()
	if err != nil || id == "" {
		return "", fmt.Errorf("no machine id: %v", err)
	}
	sum := sha256.Sum256([]byte("hostcog-mac:" + id))
	b := sum[:6]
	b[0] = (b[0] &^ 0x01) | 0x02 // unicast, locally administered
	return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", b[0], b[1], b[2], b[3], b[4], b[5]), nil
}

func machineModel() string {
	if m := platformModel(); m != "" {
		return m
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}

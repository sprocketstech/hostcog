package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/core"
)

// The test binary doubles as a plugin when HOSTCOG_TEST_PLUGIN is set.
func TestMain(m *testing.M) {
	if os.Getenv("HOSTCOG_TEST_PLUGIN") == "1" {
		fakePlugin()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakePlugin() {
	in := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	if !in.Scan() {
		return
	}
	var hello struct {
		Protocol int
		Plugin   string
		Entities []entityDesc
	}
	_ = json.Unmarshal(in.Bytes(), &hello)
	fmt.Println("this line is not JSON")
	fmt.Fprintln(os.Stderr, "starting up")
	_ = out.Encode(map[string]any{"type": "log", "level": "info", "message": fmt.Sprintf("hello protocol %d, %d entities, greeting %v",
		hello.Protocol, len(hello.Entities), hello.Entities[0].Config["greeting"])})
	for _, e := range hello.Entities {
		var v any
		switch e.Domain {
		case "sensor":
			v = 21.5
		case "binary_sensor":
			v = true
		case "text_sensor":
			v = os.Getenv("HOSTCOG_PLUGIN") // the plugin's id
		case "switch":
			v = false
		case "number":
			v = *e.Min
		case "select":
			v = e.Options[len(e.Options)-1]
		default:
			continue
		}
		_ = out.Encode(map[string]any{"type": "state", "key": e.Key, "value": v})
	}
	_ = out.Encode(map[string]any{"type": "state", "key": "stranger", "value": 1})
	for in.Scan() {
		var c struct {
			ID    uint64
			Key   string
			Value any
		}
		_ = json.Unmarshal(in.Bytes(), &c)
		switch c.Key {
		case "crash":
			os.Exit(2)
		case "fail":
			_ = out.Encode(map[string]any{"type": "result", "id": c.ID, "error": "boom"})
		default:
			_ = out.Encode(map[string]any{"type": "result", "id": c.ID})
			_ = out.Encode(map[string]any{"type": "state", "key": c.Key, "value": c.Value})
		}
	}
}

// logRec keeps log messages for checking.
type logRec struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logRec) Enabled(context.Context, slog.Level) bool { return true }
func (l *logRec) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	line := r.Message
	r.Attrs(func(a slog.Attr) bool { line += " " + a.String(); return true })
	l.msgs = append(l.msgs, line)
	return nil
}
func (l *logRec) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logRec) WithGroup(string) slog.Handler      { return l }
func (l *logRec) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range l.msgs {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

func node(t *testing.T, src string) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(src), &n); err != nil {
		t.Fatal(err)
	}
	return n.Content[0]
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPlugin(t *testing.T) {
	rec := &logRec{}
	log := slog.New(rec)
	exe, _ := os.Executable()
	exeYAML, _ := json.Marshal(exe)
	set, err := Parse(node(t, fmt.Sprintf(`
- id: fake
  command: [%s]
  command_timeout: 5s
  env: {HOSTCOG_TEST_PLUGIN: "1"}
`, exeYAML)), log, "test")
	if err != nil {
		t.Fatal(err)
	}
	reg := core.NewRegistry()
	var runners []func(context.Context)
	ents := map[string]*core.Entity{}
	add := func(d core.Domain, src string) {
		s := core.NewSetup(reg, log, d, "plugin", 1, &runners)
		s.Shared = map[string]any{SharedKey: set}
		if err := newEntity(s, node(t, src)); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		e := reg.Entities()[len(reg.Entities())-1]
		ents[e.Info().ID] = e
	}
	add(core.Sensor, "{platform: plugin, plugin: fake, name: Temp, config: {greeting: hi}}")
	add(core.BinarySensor, "{platform: plugin, plugin: fake, name: Door}")
	add(core.TextSensor, "{platform: plugin, plugin: fake, name: Who}")
	add(core.Switch, "{platform: plugin, plugin: fake, name: Pump}")
	add(core.Number, "{platform: plugin, plugin: fake, name: Level, min_value: 10, max_value: 20}")
	add(core.Select, "{platform: plugin, plugin: fake, name: Mode, options: [a, b]}")
	add(core.Button, "{platform: plugin, plugin: fake, name: Fail, key: fail}")
	add(core.Button, "{platform: plugin, plugin: fake, name: Crash, key: crash}")

	// Configuration errors.
	s := core.NewSetup(reg, log, core.Sensor, "plugin", 1, &runners)
	s.Shared = map[string]any{SharedKey: set}
	if err := newEntity(s, node(t, "{platform: plugin, plugin: nope, name: X}")); err == nil || !strings.Contains(err.Error(), "defined: fake") {
		t.Errorf("unknown plugin: %v", err)
	}
	if err := newEntity(s, node(t, "{platform: plugin, plugin: fake, name: Y, key: temp}")); err == nil {
		t.Error("duplicate key accepted")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { set.Get("fake").Run(ctx); close(done) }()

	st := func(id string) core.State { s, _ := ents[id].State(); return s }
	waitFor(t, "states", func() bool { return !st("mode").Missing })
	if st("temp").Float != 21.5 || !st("door").Bool || st("who").Text != "fake" || st("pump").Bool || st("level").Float != 10 || st("mode").Text != "b" {
		t.Errorf("states: temp %+v door %+v who %+v pump %+v level %+v mode %+v",
			st("temp"), st("door"), st("who"), st("pump"), st("level"), st("mode"))
	}
	waitFor(t, "plugin log line", func() bool { return rec.has("hello protocol 1, 8 entities, greeting hi") })
	for _, want := range []string{"not JSON", "starting up", "does not give this plugin"} {
		if !rec.has(want) {
			t.Errorf("no log line with %q", want)
		}
	}

	v := core.NewView(reg, "t", core.ControlPolicy{Enabled: true}, log)
	if err := v.Command(ctx, ents["pump"], core.Command{Bool: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "pump on", func() bool { return st("pump").Bool })
	if err := v.Command(ctx, ents["level"], core.Command{Float: 15}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "level 15", func() bool { return st("level").Float == 15 })
	if err := v.Command(ctx, ents["level"], core.Command{Float: 25}); err == nil {
		t.Error("out-of-range number reached the plugin")
	}
	if err := v.Command(ctx, ents["fail"], core.Command{}); err == nil || err.Error() != "boom" {
		t.Errorf("failing command: %v", err)
	}

	// A crash fails the command, makes the entities unknown, and the plugin comes back.
	if err := v.Command(ctx, ents["crash"], core.Command{}); err == nil {
		t.Error("crash reported success")
	}
	waitFor(t, "unknown after crash", func() bool { return st("temp").Missing })
	waitFor(t, "restart", func() bool { return !st("temp").Missing && st("temp").Float == 21.5 })
	if !rec.has("plugin stopped; restarting") {
		t.Error("restart not logged")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if err := v.Command(context.Background(), ents["pump"], core.Command{Bool: false}); err == nil {
		t.Error("command succeeded with the plugin stopped")
	}
}

func TestParseErrors(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, src := range []string{
		"{id: x}",
		"[{id: Bad, command: x}]",
		"[{id: a, command: x}, {id: a, command: y}]",
		"[{id: a}]",
		"[{id: a, command: x, colour: red}]",
	} {
		if _, err := Parse(node(t, src), log, "t"); err == nil {
			t.Errorf("accepted: %s", src)
		}
	}
}

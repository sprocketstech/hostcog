package core

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"CPU load": "cpu_load", "  Disk (C:) free ": "disk_c_free", "Ünïcode": "n_code", "a--b": "a_b",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q; want %q", in, got, want)
		}
	}
}

func policy(t *testing.T, src string) ControlPolicy {
	t.Helper()
	var v struct {
		Control ControlPolicy `yaml:"control"`
	}
	if err := yaml.Unmarshal([]byte(src), &v); err != nil {
		t.Fatal(err)
	}
	return v.Control
}

func TestPolicy(t *testing.T) {
	if p := policy(t, "x: 1"); p.Permits("a") {
		t.Error("absent control should refuse")
	}
	if p := policy(t, "control: true"); !p.Permits("a") {
		t.Error("control: true should allow")
	}
	p := policy(t, "control: {allow: [a, b], deny: [b]}")
	if !p.Permits("a") || p.Permits("b") || p.Permits("c") {
		t.Errorf("allow/deny: %+v", p)
	}
	if p := policy(t, "control: {deny: [x]}"); !p.Permits("a") || p.Permits("x") {
		t.Error("deny only")
	}
	var v struct {
		Control ControlPolicy `yaml:"control"`
	}
	if err := yaml.Unmarshal([]byte("control: {permit: [a]}"), &v); err == nil {
		t.Error("unknown key accepted")
	}
}

func TestFilters(t *testing.T) {
	var fs []Filter
	if err := yaml.Unmarshal([]byte("[{multiply: 2}, {offset: 1}, {round: 1}, {delta: 1}]"), &fs); err != nil {
		t.Fatal(err)
	}
	if v, ok := applyFilters(fs, 1.234); !ok || v != 3.5 {
		t.Errorf("got %v %v", v, ok)
	}
	if _, ok := applyFilters(fs, 1.4); ok { // 3.8: within delta of 3.5
		t.Error("delta should drop")
	}
	if v, ok := applyFilters(fs, 2); !ok || v != 5 {
		t.Errorf("got %v %v", v, ok)
	}
}

func setup(reg *Registry, d Domain) *Setup {
	var runners []func(context.Context)
	return NewSetup(reg, slog.New(slog.NewTextHandler(io.Discard, nil)), d, "test", 1, &runners)
}

func TestRegistryAndView(t *testing.T) {
	reg := NewRegistry()
	s := setup(reg, Switch)
	a, err := s.NewEntity(EntityConfig{Name: "Pump"}, Info{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.NewEntity(EntityConfig{Name: "Fan", Transports: []string{"mqtt"}}, Info{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.NewEntity(EntityConfig{Name: "Pump", ID: "other"}, Info{}); err == nil {
		t.Error("duplicate name accepted")
	}
	if _, err := setup(reg, Sensor).NewEntity(EntityConfig{Name: "x", ID: "pump"}, Info{}); err == nil {
		t.Error("duplicate id accepted")
	}
	var calls int
	a.OnCommand(func(context.Context, Command) error { calls++; return nil })
	b.OnCommand(func(context.Context, Command) error { calls++; return nil })

	ha := NewView(reg, "ha", ControlPolicy{Enabled: true, Allow: map[string]bool{"pump": true}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if got := len(ha.Entities()); got != 1 {
		t.Errorf("ha sees %d entities; want 1 (fan is mqtt-only)", got)
	}
	if err := ha.Command(context.Background(), a, Command{Bool: true}); err != nil || calls != 1 {
		t.Errorf("allowed command: %v, calls %d", err, calls)
	}
	if err := ha.Command(context.Background(), b, Command{}); !errors.Is(err, ErrNotPermitted) {
		t.Errorf("command to hidden entity: %v", err)
	}
	ro := NewView(reg, "mqtt", ControlPolicy{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := ro.Command(context.Background(), b, Command{}); !errors.Is(err, ErrNotPermitted) {
		t.Errorf("read-only transport: %v", err)
	}

	var seen []bool
	cancel := ha.Subscribe(func(_ *Entity, s State) { seen = append(seen, s.Bool) })
	a.PublishBool(true)
	a.PublishBool(true) // unchanged: not repeated
	b.PublishBool(true) // not exposed to ha
	a.PublishBool(false)
	cancel()
	a.PublishBool(true)
	if len(seen) != 2 || !seen[0] || seen[1] {
		t.Errorf("subscriber saw %v", seen)
	}
}

func TestSensorDefaultsAndOverrides(t *testing.T) {
	reg := NewRegistry()
	dec := 3
	e, err := setup(reg, Sensor).NewSensor(SensorConfig{EntityConfig: EntityConfig{Name: "T"}, AccuracyDecimals: &dec, Unit: "K"},
		Info{Unit: "°C", AccuracyDecimals: 1, StateClass: "measurement", DeviceClass: "temperature"})
	if err != nil {
		t.Fatal(err)
	}
	i := e.Info()
	if i.Unit != "K" || i.AccuracyDecimals != 3 || i.DeviceClass != "temperature" || i.StateClass != "measurement" {
		t.Errorf("got %+v", i)
	}
	if _, err := setup(reg, Sensor).NewSensor(SensorConfig{EntityConfig: EntityConfig{Name: "U"}, StateClass: "bogus"}, Info{}); err == nil {
		t.Error("bad state_class accepted")
	}
}

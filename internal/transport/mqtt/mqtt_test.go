package mqtt

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/core"
)

type recorder struct {
	mu  sync.Mutex
	got map[string]string
	ch  chan string
}

func (r *recorder) handler(_ *mochi.Client, _ packets.Subscription, pk packets.Packet) {
	r.mu.Lock()
	r.got[pk.TopicName] = string(pk.Payload)
	r.mu.Unlock()
	select {
	case r.ch <- pk.TopicName:
	default:
	}
}

func (r *recorder) wait(t *testing.T, topic, want string) string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		r.mu.Lock()
		v, ok := r.got[topic]
		r.mu.Unlock()
		if ok && (want == "" || v == want) {
			return v
		}
		select {
		case <-r.ch:
		case <-deadline:
			t.Fatalf("no message on %s (want %q, have %q)", topic, want, v)
		}
	}
}

func TestDiscoveryStatesAndCommands(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	broker := mochi.New(&mochi.Options{InlineClient: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_ = broker.AddHook(new(auth.AllowHook), nil)
	if err := broker.AddListener(listeners.NewTCP(listeners.Config{ID: "t", Address: addr})); err != nil {
		t.Fatal(err)
	}
	go func() { _ = broker.Serve() }()
	defer broker.Close()
	rec := &recorder{got: map[string]string{}, ch: make(chan string, 100)}
	if err := broker.Subscribe("#", 1, rec.handler); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	var runners []func(context.Context)
	temp, _ := core.NewSetup(reg, log, core.Sensor, "x", 1, &runners).NewSensor(
		core.SensorConfig{EntityConfig: core.EntityConfig{Name: "Temp"}}, core.Info{Unit: "°C", AccuracyDecimals: 1})
	pump, _ := core.NewSetup(reg, log, core.Switch, "x", 1, &runners).NewEntity(core.EntityConfig{Name: "Pump"}, core.Info{})
	fan, _ := core.NewSetup(reg, log, core.Switch, "x", 1, &runners).NewEntity(core.EntityConfig{Name: "Fan"}, core.Info{})
	cmds := make(chan bool, 2)
	pump.OnCommand(func(_ context.Context, c core.Command) error { cmds <- c.Bool; pump.PublishBool(c.Bool); return nil })
	fan.OnCommand(func(context.Context, core.Command) error { t.Error("fan is not controllable over mqtt"); return nil })
	lo, hi := 0.0, 100.0
	vol, _ := core.NewSetup(reg, log, core.Number, "x", 1, &runners).NewNumber(
		core.NumberConfig{EntityConfig: core.EntityConfig{Name: "Volume"}, Min: &lo, Max: &hi, Step: 5, Mode: "slider"}, core.Info{})
	prof, _ := core.NewSetup(reg, log, core.Select, "x", 1, &runners).NewSelect(
		core.SelectConfig{EntityConfig: core.EntityConfig{Name: "Profile"}, Options: []string{"Quiet", "Loud"}}, core.Info{})
	vals := make(chan core.Command, 4)
	vol.OnCommand(func(_ context.Context, c core.Command) error { vals <- c; vol.PublishFloat(c.Float); return nil })
	prof.OnCommand(func(_ context.Context, c core.Command) error { vals <- c; prof.PublishText(c.Text); return nil })
	temp.PublishFloat(21.26)
	pump.PublishBool(false)

	var n yaml.Node
	_ = yaml.Unmarshal([]byte(fmt.Sprintf("platform: mqtt\nbroker: tcp://%s\ncontrol: {allow: [pump, volume, profile]}\n", addr)), &n)
	var common core.TransportConfig
	_ = n.Content[0].Decode(&common)
	s := &core.TransportSetup{ID: "mqtt", View: core.NewView(reg, "mqtt", common.Control, log), Log: log,
		Device: core.Device{Name: "box", FriendlyName: "Box", MAC: "02:00:00:00:00:01", Version: "0.0.0", Manufacturer: "hostcog"}}
	tr, err := newTransport(s, n.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = tr.Run(ctx); close(done) }()

	rec.wait(t, "hostcog/box/status", "online")
	rec.wait(t, "hostcog/box/sensor/temp/state", "21.3")
	disc := rec.wait(t, "homeassistant/sensor/box/temp/config", "")
	var cfg map[string]any
	if err := json.Unmarshal([]byte(disc), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["unique_id"] != "hostcog_020000000001_temp" || cfg["unit_of_measurement"] != "°C" || cfg["state_topic"] != "hostcog/box/sensor/temp/state" {
		t.Errorf("discovery: %v", cfg)
	}
	sw := rec.wait(t, "homeassistant/switch/box/pump/config", "")
	if err := json.Unmarshal([]byte(sw), &cfg); err != nil || cfg["command_topic"] != "hostcog/box/switch/pump/set" {
		t.Errorf("switch discovery: %s", sw)
	}
	// Fan is not allowed: announced as a read-only binary sensor.
	rec.wait(t, "homeassistant/binary_sensor/box/fan/config", "")

	_ = broker.Publish("hostcog/box/switch/pump/set", []byte("ON"), false, 1)
	select {
	case v := <-cmds:
		if !v {
			t.Error("pump got OFF")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("command not delivered")
	}
	rec.wait(t, "hostcog/box/switch/pump/state", "ON")
	_ = broker.Publish("hostcog/box/switch/fan/set", []byte("ON"), false, 1)
	time.Sleep(300 * time.Millisecond)

	num := rec.wait(t, "homeassistant/number/box/volume/config", "")
	if err := json.Unmarshal([]byte(num), &cfg); err != nil || cfg["min"] != 0.0 || cfg["max"] != 100.0 || cfg["step"] != 5.0 ||
		cfg["mode"] != "slider" || cfg["command_topic"] != "hostcog/box/number/volume/set" {
		t.Errorf("number discovery: %s", num)
	}
	sel := rec.wait(t, "homeassistant/select/box/profile/config", "")
	if err := json.Unmarshal([]byte(sel), &cfg); err != nil || fmt.Sprint(cfg["options"]) != "[Quiet Loud]" {
		t.Errorf("select discovery: %s", sel)
	}
	_ = broker.Publish("hostcog/box/number/volume/set", []byte("150"), false, 1) // out of range: refused
	_ = broker.Publish("hostcog/box/number/volume/set", []byte("35"), false, 1)
	_ = broker.Publish("hostcog/box/select/profile/set", []byte("Loud"), false, 1)
	for i := 0; i < 2; i++ {
		select {
		case c := <-vals:
			if c.Float != 35 && c.Text != "Loud" {
				t.Errorf("unexpected command %+v", c)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("number/select command not delivered")
		}
	}
	rec.wait(t, "hostcog/box/number/volume/state", "35")
	rec.wait(t, "hostcog/box/select/profile/state", "Loud")

	temp.PublishMissing()
	rec.wait(t, "hostcog/box/sensor/temp/state", "None")

	cancel()
	<-done
	rec.wait(t, "hostcog/box/status", "offline")
}

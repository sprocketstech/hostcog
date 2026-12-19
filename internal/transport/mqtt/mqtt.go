// Package mqtt publishes entities to an MQTT broker, with optional Home Assistant discovery, and takes
// commands from it.
//
// Topics, under topic_prefix (default hostcog/<name>):
//
//	<prefix>/status                  online / offline (retained, offline is the last will)
//	<prefix>/<domain>/<id>/state     the state: a number, ON/OFF, or text; None when unknown
//	<prefix>/<domain>/<id>/set       commands: ON/OFF for switches, PRESS for buttons
package mqtt

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
)

func init() { core.RegisterTransport("mqtt", newTransport) }

type mqttConfig struct {
	core.TransportConfig `yaml:",inline"`
	Broker               string `yaml:"broker"`
	Username             string `yaml:"username"`
	Password             string `yaml:"password"`
	ClientID             string `yaml:"client_id"`
	TopicPrefix          string `yaml:"topic_prefix"`
	Discovery            *bool  `yaml:"discovery"`
	DiscoveryPrefix      string `yaml:"discovery_prefix"`
	QoS                  byte   `yaml:"qos"`
	Retain               *bool  `yaml:"retain"`
	CAFile               string `yaml:"ca_file"`
	TLSInsecure          bool   `yaml:"tls_insecure"`
}

type transport struct {
	cfg    mqttConfig
	view   *core.View
	device core.Device
	s      *core.TransportSetup
	client paho.Client
	retain bool
}

var brokerPattern = regexp.MustCompile(`^(tcp|ssl|tls|mqtt|mqtts|ws|wss)://`)

func newTransport(s *core.TransportSetup, n *yaml.Node) (core.Transport, error) {
	var c mqttConfig
	if err := config.Decode(n, &c); err != nil {
		return nil, s.Errorf("%v", err)
	}
	if c.Broker == "" {
		return nil, s.Errorf("broker is required, e.g. tcp://192.168.1.10:1883")
	}
	if !brokerPattern.MatchString(c.Broker) {
		c.Broker = "tcp://" + c.Broker
	}
	if c.QoS > 1 {
		return nil, s.Errorf("qos: use 0 or 1")
	}
	if c.TopicPrefix == "" {
		c.TopicPrefix = "hostcog/" + s.Device.Name
	}
	c.TopicPrefix = strings.TrimSuffix(c.TopicPrefix, "/")
	if c.DiscoveryPrefix == "" {
		c.DiscoveryPrefix = "homeassistant"
	}
	if c.ClientID == "" {
		c.ClientID = "hostcog-" + s.Device.Name
	}
	t := &transport{cfg: c, view: s.View, device: s.Device, s: s, retain: c.Retain == nil || *c.Retain}
	opts := paho.NewClientOptions().
		AddBroker(c.Broker).
		SetClientID(c.ClientID).
		SetUsername(c.Username).
		SetPassword(c.Password).
		SetWill(t.topic("status"), "offline", 1, true).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(10 * time.Second).
		SetMaxReconnectInterval(time.Minute).
		SetKeepAlive(30 * time.Second).
		SetOrderMatters(false).
		SetOnConnectHandler(t.onConnect).
		SetConnectionLostHandler(func(_ paho.Client, err error) { s.Log.Warn("connection lost", "err", err) })
	if strings.HasPrefix(c.Broker, "ssl") || strings.HasPrefix(c.Broker, "tls") || strings.HasPrefix(c.Broker, "mqtts") || strings.HasPrefix(c.Broker, "wss") {
		tc := &tls.Config{InsecureSkipVerify: c.TLSInsecure} //nolint:gosec // opt-in
		if c.CAFile != "" {
			pem, err := os.ReadFile(c.CAFile)
			if err != nil {
				return nil, s.Errorf("ca_file: %v", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, s.Errorf("ca_file: no certificates in %s", c.CAFile)
			}
			tc.RootCAs = pool
		}
		opts.SetTLSConfig(tc)
	}
	t.client = paho.NewClient(opts)
	return t, nil
}

func (t *transport) topic(parts ...string) string {
	return t.cfg.TopicPrefix + "/" + strings.Join(parts, "/")
}

func (t *transport) stateTopic(e *core.Entity) string {
	i := e.Info()
	return t.topic(string(i.Domain), i.ID, "state")
}

func (t *transport) commandTopic(e *core.Entity) string {
	i := e.Info()
	return t.topic(string(i.Domain), i.ID, "set")
}

// Run implements core.Transport.
func (t *transport) Run(ctx context.Context) error {
	t.s.Log.Info("connecting", "broker", t.cfg.Broker, "prefix", t.cfg.TopicPrefix)
	t.client.Connect() // retries in the background until it succeeds
	cancel := t.view.Subscribe(func(e *core.Entity, s core.State) {
		if t.client.IsConnectionOpen() {
			t.publishState(e, s)
		}
	})
	defer cancel()
	<-ctx.Done()
	if t.client.IsConnectionOpen() {
		t.client.Publish(t.topic("status"), 1, true, "offline").WaitTimeout(2 * time.Second)
	}
	t.client.Disconnect(500)
	return nil
}

func (t *transport) onConnect(c paho.Client) {
	t.s.Log.Info("connected", "broker", t.cfg.Broker)
	c.Subscribe(t.topic("+", "+", "set"), 1, t.onCommand)
	if t.discovery() {
		c.Subscribe(t.cfg.DiscoveryPrefix+"/status", 1, func(_ paho.Client, m paho.Message) {
			if string(m.Payload()) == "online" {
				// Home Assistant restarted: announce again once it has settled.
				time.AfterFunc(5*time.Second, t.announceAll)
			}
		})
	}
	t.announceAll()
}

func (t *transport) discovery() bool { return t.cfg.Discovery == nil || *t.cfg.Discovery }

func (t *transport) announceAll() {
	t.client.Publish(t.topic("status"), 1, true, "online")
	for _, e := range t.view.Entities() {
		if t.discovery() {
			t.announce(e)
		}
		s, ok := e.State()
		if !ok {
			s = core.State{Missing: true}
		}
		t.publishState(e, s)
	}
}

func (t *transport) publishState(e *core.Entity, s core.State) {
	i := e.Info()
	if i.Domain == core.Button {
		return
	}
	var payload string
	switch {
	case s.Missing:
		payload = "None" // Home Assistant's MQTT entities read this as unknown
	case i.Domain == core.Sensor:
		payload = strconv.FormatFloat(s.Float, 'f', max(i.AccuracyDecimals, 0), 64)
	case i.Domain == core.Number:
		payload = strconv.FormatFloat(s.Float, 'f', -1, 64)
	case i.Domain == core.TextSensor, i.Domain == core.Select:
		payload = s.Text
	case s.Bool:
		payload = "ON"
	default:
		payload = "OFF"
	}
	t.client.Publish(t.stateTopic(e), t.cfg.QoS, t.retain, payload)
}

func (t *transport) onCommand(_ paho.Client, m paho.Message) {
	// <prefix>/<domain>/<id>/set
	rest := strings.TrimPrefix(m.Topic(), t.cfg.TopicPrefix+"/")
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		return
	}
	e := t.view.Get(parts[1])
	if e == nil || string(e.Info().Domain) != parts[0] {
		t.s.Log.Warn("command for an unknown entity", "topic", m.Topic())
		return
	}
	raw := strings.TrimSpace(string(m.Payload()))
	payload := strings.ToUpper(raw)
	var cmd core.Command
	switch e.Info().Domain {
	case core.Number:
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			t.s.Log.Warn("number command must be a number", "topic", m.Topic(), "payload", raw)
			return
		}
		cmd.Float = v
	case core.Select:
		cmd.Text = raw
	case core.Switch:
		switch payload {
		case "ON", "1", "TRUE":
			cmd.Bool = true
		case "OFF", "0", "FALSE":
		default:
			t.s.Log.Warn("switch command must be ON or OFF", "topic", m.Topic(), "payload", payload)
			return
		}
	case core.Button:
	default:
		t.s.Log.Warn("entity takes no commands", "topic", m.Topic())
		return
	}
	go func() { _ = t.view.Command(context.Background(), e, cmd) }()
}

// announce publishes the Home Assistant discovery config of one entity.
func (t *transport) announce(e *core.Entity) {
	i := e.Info()
	d := t.device
	control := t.view.CanControl(e)
	component := string(i.Domain)
	switch i.Domain {
	case core.TextSensor:
		component = "sensor"
	case core.Switch:
		if !control {
			component = "binary_sensor" // read-only here: show it as a state, not a toggle
		}
	case core.Button:
		if !control {
			return
		}
	case core.Number, core.Select:
		if !control {
			component = "sensor" // read-only here: show the value only
		}
	}
	cfg := map[string]any{
		"name":               i.Name,
		"unique_id":          "hostcog_" + d.MACPlain() + "_" + i.ID,
		"availability_topic": t.topic("status"),
		"device": map[string]any{
			"identifiers":  []string{"hostcog_" + d.MACPlain()},
			"name":         d.FriendlyName,
			"model":        d.Model,
			"manufacturer": d.Manufacturer,
			"sw_version":   d.Version,
		},
		"origin": map[string]any{"name": "hostcog", "sw_version": d.Version},
	}
	if d.Area != "" {
		cfg["device"].(map[string]any)["suggested_area"] = d.Area
	}
	set := func(k, v string) {
		if v != "" {
			cfg[k] = v
		}
	}
	set("icon", i.Icon)
	set("device_class", i.DeviceClass)
	set("entity_category", i.EntityCategory)
	if i.DisabledByDefault {
		cfg["enabled_by_default"] = false
	}
	if i.Domain != core.Button {
		cfg["state_topic"] = t.stateTopic(e)
	}
	switch i.Domain {
	case core.Sensor:
		set("unit_of_measurement", i.Unit)
		set("state_class", i.StateClass)
		cfg["suggested_display_precision"] = i.AccuracyDecimals
	case core.BinarySensor:
		cfg["payload_on"], cfg["payload_off"] = "ON", "OFF"
	case core.Switch:
		cfg["payload_on"], cfg["payload_off"] = "ON", "OFF"
		if control {
			cfg["command_topic"] = t.commandTopic(e)
			cfg["state_on"], cfg["state_off"] = "ON", "OFF"
			if i.AssumedState {
				cfg["optimistic"] = false
			}
		}
	case core.Button:
		cfg["command_topic"] = t.commandTopic(e)
		cfg["payload_press"] = "PRESS"
	case core.Number:
		set("unit_of_measurement", i.Unit)
		if control {
			cfg["command_topic"] = t.commandTopic(e)
			cfg["min"], cfg["max"], cfg["step"] = i.Min, i.Max, i.Step
			cfg["mode"] = i.Mode
		} else {
			delete(cfg, "device_class") // number device classes needn't be valid sensor ones
		}
	case core.Select:
		if control {
			cfg["command_topic"] = t.commandTopic(e)
			cfg["options"] = i.Options
		}
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.s.Log.Error("discovery", "entity", i.ID, "err", err)
		return
	}
	topic := fmt.Sprintf("%s/%s/%s/%s/config", t.cfg.DiscoveryPrefix, component, d.Name, i.ID)
	t.client.Publish(topic, 1, true, b)
}

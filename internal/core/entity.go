// Package core holds hostcog's entity model: entities and their states, the registry that platforms
// fill and transports read, and the per-transport views that apply the control policy.
package core

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"sync"
	"unicode"
)

// Domain is an entity type, named as in Home Assistant.
type Domain string

const (
	Sensor       Domain = "sensor"
	BinarySensor Domain = "binary_sensor"
	TextSensor   Domain = "text_sensor"
	Switch       Domain = "switch"
	Button       Domain = "button"
	Number       Domain = "number"
	Select       Domain = "select"
)

// Domains lists every domain, in the order the config sections are read.
var Domains = []Domain{Sensor, BinarySensor, TextSensor, Switch, Button, Number, Select}

// Info describes an entity. Transports turn it into their own announcement format.
type Info struct {
	Domain            Domain
	ID                string // unique across the configuration
	ObjectID          string // snake_case of the name, as ESPHome derives it
	Name              string
	Icon              string
	DeviceClass       string
	EntityCategory    string // "", "config" or "diagnostic"
	DisabledByDefault bool

	// Sensors
	Unit             string
	AccuracyDecimals int
	StateClass       string // "", "measurement", "total", "total_increasing"
	ForceUpdate      bool

	// Switches
	AssumedState bool

	// Numbers (Unit above applies too)
	Min, Max, Step float64
	Mode           string // "auto", "box" or "slider"

	// Selects
	Options []string
}

// State is an entity's value. Sensors and numbers use Float, binary sensors and switches Bool, text
// sensors and selects Text.
type State struct {
	Float   float64
	Bool    bool
	Text    string
	Missing bool // the value is unknown (a failed read, or not read yet)
}

// Command is a request from a transport. Switches read Bool, numbers Float, selects Text; buttons
// ignore it.
type Command struct {
	Bool  bool
	Float float64
	Text  string
}

// CommandFunc carries out a command on an entity.
type CommandFunc func(ctx context.Context, cmd Command) error

// Entity is one sensor, switch, button... and its latest state.
type Entity struct {
	info       Info
	key        uint32
	internal   bool
	transports map[string]bool // nil: every transport
	filters    []Filter

	mu       sync.Mutex
	state    State
	hasState bool
	command  CommandFunc

	reg *Registry
}

// Info returns the entity's description.
func (e *Entity) Info() Info { return e.info }

// Key is a stable 32-bit identifier derived from the ID (FNV-1a).
func (e *Entity) Key() uint32 { return e.key }

// State returns the latest state and whether there is one yet.
func (e *Entity) State() (State, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state, e.hasState
}

// Commandable reports whether the entity accepts commands.
func (e *Entity) Commandable() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.command != nil
}

// OnCommand sets the function that carries out commands. Call it during setup.
func (e *Entity) OnCommand(f CommandFunc) {
	e.mu.Lock()
	e.command = f
	e.mu.Unlock()
}

func (e *Entity) commandFunc() CommandFunc {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.command
}

// Publish records a new state and tells every subscriber. Sensor states pass through the filters
// first; a filter can drop the value.
func (e *Entity) Publish(s State) {
	e.mu.Lock()
	if e.info.Domain == Number && !s.Missing && (math.IsNaN(s.Float) || math.IsInf(s.Float, 0)) {
		s = State{Missing: true}
	}
	if e.info.Domain == Sensor && !s.Missing {
		if math.IsNaN(s.Float) || math.IsInf(s.Float, 0) {
			s = State{Missing: true}
		} else {
			v, keep := applyFilters(e.filters, s.Float)
			if !keep {
				e.mu.Unlock()
				return
			}
			s.Float = v
		}
	}
	changed := !e.hasState || e.state != s
	e.state, e.hasState = s, true
	e.mu.Unlock()
	if changed || e.info.ForceUpdate {
		e.reg.notify(e, s)
	}
}

// PublishFloat publishes a sensor value.
func (e *Entity) PublishFloat(v float64) { e.Publish(State{Float: v}) }

// PublishBool publishes a binary sensor or switch value.
func (e *Entity) PublishBool(v bool) { e.Publish(State{Bool: v}) }

// PublishText publishes a text sensor value.
func (e *Entity) PublishText(v string) { e.Publish(State{Text: v}) }

// PublishMissing marks the state unknown.
func (e *Entity) PublishMissing() { e.Publish(State{Missing: true}) }

// Exposed reports whether a transport may see the entity.
func (e *Entity) Exposed(transportID string) bool {
	if e.internal {
		return false
	}
	return e.transports == nil || e.transports[transportID]
}

// TransportIDs lists the transports the config limits the entity to; nil means all.
func (e *Entity) TransportIDs() []string {
	var ids []string
	for id := range e.transports {
		ids = append(ids, id)
	}
	return ids
}

// Internal reports whether the entity is hidden from every transport.
func (e *Entity) Internal() bool { return e.internal }

func (e *Entity) String() string {
	return fmt.Sprintf("%s %q (%s)", e.info.Domain, e.info.Name, e.info.ID)
}

func keyOf(id string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(id))
	return h.Sum32()
}

// Slug turns a name into an ID the way ESPHome derives object IDs: lower case, runs of anything other
// than letters and digits become one underscore.
func Slug(name string) string {
	var b strings.Builder
	under := false
	for _, r := range strings.ToLower(name) {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
			under = false
		} else if !under && b.Len() > 0 {
			b.WriteByte('_')
			under = true
		}
	}
	return strings.TrimRight(b.String(), "_")
}

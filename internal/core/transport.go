package core

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/logging"
)

// Device describes the machine hostcog runs on, as transports announce it.
type Device struct {
	Name         string // host name in the config: lower case, digits and dashes
	FriendlyName string
	MAC          string // AA:BB:CC:DD:EE:FF, stable for the machine
	Area         string
	Model        string
	Manufacturer string
	Version      string // hostcog version
	Project      string // project name for ESPHome-style announcements
}

// MACPlain is the MAC without colons, lower case.
func (d Device) MACPlain() string {
	out := make([]byte, 0, 12)
	for i := 0; i < len(d.MAC); i++ {
		c := d.MAC[i]
		if c == ':' {
			continue
		}
		if c >= 'A' && c <= 'F' {
			c += 'a' - 'A'
		}
		out = append(out, c)
	}
	return string(out)
}

// TransportConfig holds the options every transport accepts. Transports embed it with `yaml:",inline"`.
type TransportConfig struct {
	Platform string        `yaml:"platform"`
	ID       string        `yaml:"id"`
	Control  ControlPolicy `yaml:"control"`
}

// Transport exposes entities to the outside world.
type Transport interface {
	// Run serves until ctx ends. An error stops the agent.
	Run(ctx context.Context) error
}

// TransportSetup is handed to a transport factory.
type TransportSetup struct {
	ID     string
	View   *View
	Device Device
	Log    *slog.Logger
	Logs   *logging.Hub
	Line   int
}

// Errorf formats a setup error with the block's location.
func (s *TransportSetup) Errorf(format string, args ...any) error {
	return fmt.Errorf("line %d: transport %s: %s", s.Line, s.ID, fmt.Sprintf(format, args...))
}

// TransportFactory reads a transport block.
type TransportFactory func(s *TransportSetup, n *yaml.Node) (Transport, error)

var (
	transportsMu sync.Mutex
	transports   = map[string]TransportFactory{}
)

// RegisterTransport makes a transport available. Transport packages call it from init().
func RegisterTransport(name string, f TransportFactory) {
	transportsMu.Lock()
	defer transportsMu.Unlock()
	if _, dup := transports[name]; dup {
		panic("transport " + name + " registered twice")
	}
	transports[name] = f
}

// LookupTransport finds a transport.
func LookupTransport(name string) (TransportFactory, bool) {
	transportsMu.Lock()
	defer transportsMu.Unlock()
	f, ok := transports[name]
	return f, ok
}

// TransportNames lists the transports.
func TransportNames() []string {
	transportsMu.Lock()
	defer transportsMu.Unlock()
	var names []string
	for n := range transports {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

package core

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
)

// EntityConfig holds the options every entity accepts. Platforms embed it with `yaml:",inline"`.
type EntityConfig struct {
	Platform          string   `yaml:"platform"`
	Name              string   `yaml:"name"`
	ID                string   `yaml:"id"`
	Icon              string   `yaml:"icon"`
	DeviceClass       string   `yaml:"device_class"`
	EntityCategory    string   `yaml:"entity_category"`
	DisabledByDefault bool     `yaml:"disabled_by_default"`
	Internal          bool     `yaml:"internal"`
	Transports        []string `yaml:"transports"`
}

// SensorConfig adds the options of numeric sensors.
type SensorConfig struct {
	EntityConfig     `yaml:",inline"`
	Unit             string   `yaml:"unit_of_measurement"`
	AccuracyDecimals *int     `yaml:"accuracy_decimals"`
	StateClass       string   `yaml:"state_class"`
	ForceUpdate      bool     `yaml:"force_update"`
	Filters          []Filter `yaml:"filters"`
}

// NumberConfig adds the options of number entities: the range, step, unit and how Home Assistant
// shows it.
type NumberConfig struct {
	EntityConfig `yaml:",inline"`
	Min          *float64 `yaml:"min_value"`
	Max          *float64 `yaml:"max_value"`
	Step         float64  `yaml:"step"`
	Unit         string   `yaml:"unit_of_measurement"`
	Mode         string   `yaml:"mode"`
}

// SelectConfig adds the options a select offers.
type SelectConfig struct {
	EntityConfig `yaml:",inline"`
	Options      []string `yaml:"options"`
}

// Polling adds update_interval. Platforms that poll embed it.
type Polling struct {
	UpdateInterval config.Duration `yaml:"update_interval"`
}

// Every returns the interval, or def when none was configured.
func (p Polling) Every(def time.Duration) time.Duration {
	if p.UpdateInterval > 0 {
		return p.UpdateInterval.D()
	}
	return def
}

// PlatformFactory reads one entity block and registers its entities.
type PlatformFactory func(s *Setup, n *yaml.Node) error

var (
	platformsMu sync.Mutex
	platforms   = map[Domain]map[string]PlatformFactory{}
)

// RegisterPlatform makes a platform available. Platform packages call it from init().
func RegisterPlatform(d Domain, name string, f PlatformFactory) {
	platformsMu.Lock()
	defer platformsMu.Unlock()
	if platforms[d] == nil {
		platforms[d] = map[string]PlatformFactory{}
	}
	if _, dup := platforms[d][name]; dup {
		panic(fmt.Sprintf("platform %s.%s registered twice", d, name))
	}
	platforms[d][name] = f
}

// LookupPlatform finds a platform.
func LookupPlatform(d Domain, name string) (PlatformFactory, bool) {
	platformsMu.Lock()
	defer platformsMu.Unlock()
	f, ok := platforms[d][name]
	return f, ok
}

// PlatformNames lists the platforms of a domain.
func PlatformNames(d Domain) []string {
	platformsMu.Lock()
	defer platformsMu.Unlock()
	var names []string
	for n := range platforms[d] {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Setup is handed to a platform factory for one config block.
type Setup struct {
	Registry *Registry
	Log      *slog.Logger
	Domain   Domain
	Platform string
	Line     int
	// Shared carries agent-wide services set up before the entities, by name (for example the
	// "plugins" set). Nil in tests that don't need any.
	Shared map[string]any

	runners *[]func(context.Context)
}

// NewSetup is used by the app to prepare a block for its factory.
func NewSetup(reg *Registry, log *slog.Logger, d Domain, platform string, line int, runners *[]func(context.Context)) *Setup {
	return &Setup{Registry: reg, Log: log.With("platform", string(d)+"."+platform), Domain: d, Platform: platform, Line: line, runners: runners}
}

// Errorf formats a setup error with the block's location.
func (s *Setup) Errorf(format string, args ...any) error {
	return fmt.Errorf("line %d: %s.%s: %s", s.Line, s.Domain, s.Platform, fmt.Sprintf(format, args...))
}

var idPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

var entityCategories = []string{"", "config", "diagnostic"}
var stateClasses = []string{"", "measurement", "total", "total_increasing"}

// NewEntity registers an entity of the setup's domain. defaults carries the platform's suggestions
// (icon, device class, unit...); options set in the config win.
func (s *Setup) NewEntity(c EntityConfig, defaults Info) (*Entity, error) {
	return s.newEntity(c, nil, defaults)
}

// NewSensor registers a numeric sensor, applying unit, accuracy, state class and filters.
func (s *Setup) NewSensor(c SensorConfig, defaults Info) (*Entity, error) {
	return s.newEntity(c.EntityConfig, &c, defaults)
}

func (s *Setup) newEntity(c EntityConfig, sc *SensorConfig, info Info) (*Entity, error) {
	if c.Name == "" {
		return nil, s.Errorf("name is required")
	}
	info.Domain = s.Domain
	info.Name = c.Name
	info.ObjectID = Slug(c.Name)
	info.ID = c.ID
	if info.ID == "" {
		info.ID = info.ObjectID
	}
	if !idPattern.MatchString(info.ID) {
		return nil, s.Errorf("id %q: use lower-case letters, digits and underscores", info.ID)
	}
	if c.Icon != "" {
		info.Icon = c.Icon
	}
	if c.DeviceClass != "" {
		info.DeviceClass = c.DeviceClass
	}
	if c.EntityCategory != "" {
		info.EntityCategory = c.EntityCategory
	}
	if !slices.Contains(entityCategories, info.EntityCategory) {
		return nil, s.Errorf("entity_category %q: use config or diagnostic", info.EntityCategory)
	}
	info.DisabledByDefault = info.DisabledByDefault || c.DisabledByDefault
	e := &Entity{info: info, key: keyOf(info.ID), internal: c.Internal}
	if c.Transports != nil {
		e.transports = set(c.Transports)
	}
	if sc != nil {
		if sc.Unit != "" {
			e.info.Unit = sc.Unit
		}
		if sc.AccuracyDecimals != nil {
			e.info.AccuracyDecimals = *sc.AccuracyDecimals
		}
		if sc.StateClass != "" {
			e.info.StateClass = sc.StateClass
		}
		if !slices.Contains(stateClasses, e.info.StateClass) {
			return nil, s.Errorf("state_class %q: use measurement, total or total_increasing", e.info.StateClass)
		}
		e.info.ForceUpdate = sc.ForceUpdate
		e.filters = sc.Filters
	}
	if err := s.Registry.add(e); err != nil {
		return nil, s.Errorf("%v", err)
	}
	return e, nil
}

var numberModes = []string{"auto", "box", "slider"}

// NewNumber registers a number entity. min_value and max_value are required; step defaults to 1.
func (s *Setup) NewNumber(c NumberConfig, defaults Info) (*Entity, error) {
	if c.Min == nil || c.Max == nil {
		return nil, s.Errorf("min_value and max_value are required")
	}
	if *c.Max <= *c.Min {
		return nil, s.Errorf("max_value must be greater than min_value")
	}
	if c.Step < 0 {
		return nil, s.Errorf("step must be positive")
	}
	defaults.Min, defaults.Max, defaults.Step = *c.Min, *c.Max, c.Step
	if defaults.Step == 0 {
		defaults.Step = 1
	}
	if c.Unit != "" {
		defaults.Unit = c.Unit
	}
	if c.Mode != "" {
		defaults.Mode = c.Mode
	}
	if defaults.Mode == "" {
		defaults.Mode = "auto"
	}
	if !slices.Contains(numberModes, defaults.Mode) {
		return nil, s.Errorf("mode %q: use auto, box or slider", defaults.Mode)
	}
	return s.newEntity(c.EntityConfig, nil, defaults)
}

// NewSelect registers a select entity with at least one option.
func (s *Setup) NewSelect(c SelectConfig, defaults Info) (*Entity, error) {
	if len(c.Options) == 0 {
		return nil, s.Errorf("options is required: the list of choices")
	}
	seen := map[string]bool{}
	for _, o := range c.Options {
		if o == "" || seen[o] {
			return nil, s.Errorf("options must be distinct and not empty (%q)", o)
		}
		seen[o] = true
	}
	defaults.Options = slices.Clone(c.Options)
	return s.newEntity(c.EntityConfig, nil, defaults)
}

// Run starts fn when the agent starts. fn returns when ctx ends.
func (s *Setup) Run(fn func(ctx context.Context)) {
	*s.runners = append(*s.runners, fn)
}

// Poll calls fn now and then every interval until the agent stops.
func (s *Setup) Poll(every time.Duration, fn func(ctx context.Context)) {
	s.Run(func(ctx context.Context) {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			fn(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
}

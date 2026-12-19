package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"
)

// Registry holds every entity. Platforms add entities during setup; afterwards the set is fixed and
// only states change.
type Registry struct {
	mu       sync.RWMutex
	entities []*Entity
	byID     map[string]*Entity
	byKey    map[uint32]*Entity
	subs     map[int]func(*Entity, State)
	nextSub  int
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{byID: map[string]*Entity{}, byKey: map[uint32]*Entity{}, subs: map[int]func(*Entity, State){}}
}

func (r *Registry) add(e *Entity) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, dup := r.byID[e.info.ID]; dup {
		return fmt.Errorf("id %q is already used by %s; give one of them another id", e.info.ID, old)
	}
	for _, o := range r.entities {
		if o.info.Domain == e.info.Domain && o.info.Name == e.info.Name {
			return fmt.Errorf("two %s entities are named %q; names must differ within a domain", e.info.Domain, e.info.Name)
		}
	}
	if old, dup := r.byKey[e.key]; dup {
		return fmt.Errorf("ids %q and %q hash to the same key; rename one", e.info.ID, old.info.ID)
	}
	e.reg = r
	r.entities = append(r.entities, e)
	r.byID[e.info.ID] = e
	r.byKey[e.key] = e
	return nil
}

// Entities returns every entity in the order they were added.
func (r *Registry) Entities() []*Entity {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]*Entity(nil), r.entities...)
}

// Get finds an entity by ID.
func (r *Registry) Get(id string) *Entity {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.byID[id]
}

// ByKey finds an entity by key.
func (r *Registry) ByKey(key uint32) *Entity {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.byKey[key]
}

// Subscribe calls fn for every state change until cancel is called. fn must not block: queue the work.
func (r *Registry) Subscribe(fn func(*Entity, State)) (cancel func()) {
	r.mu.Lock()
	id := r.nextSub
	r.nextSub++
	r.subs[id] = fn
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.subs, id)
		r.mu.Unlock()
	}
}

func (r *Registry) notify(e *Entity, s State) {
	r.mu.RLock()
	fns := make([]func(*Entity, State), 0, len(r.subs))
	for _, fn := range r.subs {
		fns = append(fns, fn)
	}
	r.mu.RUnlock()
	for _, fn := range fns {
		fn(e, s)
	}
}

// View is what one transport sees: the entities exposed to it, and commands checked against its
// control policy. Transports never reach platforms except through a View.
type View struct {
	reg       *Registry
	transport string
	policy    ControlPolicy
	log       *slog.Logger
}

// NewView makes the view for a transport.
func NewView(reg *Registry, transportID string, policy ControlPolicy, log *slog.Logger) *View {
	return &View{reg: reg, transport: transportID, policy: policy, log: log}
}

// TransportID names the transport the view belongs to.
func (v *View) TransportID() string { return v.transport }

// Entities returns the entities exposed to this transport.
func (v *View) Entities() []*Entity {
	var out []*Entity
	for _, e := range v.reg.Entities() {
		if e.Exposed(v.transport) {
			out = append(out, e)
		}
	}
	return out
}

// Get finds an exposed entity by ID.
func (v *View) Get(id string) *Entity {
	if e := v.reg.Get(id); e != nil && e.Exposed(v.transport) {
		return e
	}
	return nil
}

// ByKey finds an exposed entity by key.
func (v *View) ByKey(key uint32) *Entity {
	if e := v.reg.ByKey(key); e != nil && e.Exposed(v.transport) {
		return e
	}
	return nil
}

// CanControl reports whether this transport may send commands to the entity.
func (v *View) CanControl(e *Entity) bool {
	return e.Exposed(v.transport) && e.Commandable() && v.policy.Permits(e.info.ID)
}

// ErrNotPermitted is returned for commands the control policy refuses.
var ErrNotPermitted = errors.New("not permitted by this transport's control policy")

// CommandTimeout bounds how long one command may run.
const CommandTimeout = 2 * time.Minute

// Command carries out a command after checking the policy. Every attempt is logged.
func (v *View) Command(ctx context.Context, e *Entity, cmd Command) error {
	log := v.log.With("transport", v.transport, "entity", e.info.ID)
	if !v.CanControl(e) {
		log.Warn("command refused", "reason", ErrNotPermitted)
		return ErrNotPermitted
	}
	if err := e.checkCommand(cmd); err != nil {
		log.Warn("command refused", "reason", err)
		return err
	}
	fn := e.commandFunc()
	switch e.info.Domain {
	case Switch:
		log.Info("command", "state", onOff(cmd.Bool))
	case Number:
		log.Info("command", "value", cmd.Float)
	case Select:
		log.Info("command", "option", cmd.Text)
	default:
		log.Info("command", "action", "press")
	}
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()
	if err := fn(ctx, cmd); err != nil {
		log.Error("command failed", "err", err)
		return err
	}
	return nil
}

// Subscribe calls fn for state changes of exposed entities.
func (v *View) Subscribe(fn func(*Entity, State)) (cancel func()) {
	return v.reg.Subscribe(func(e *Entity, s State) {
		if e.Exposed(v.transport) {
			fn(e, s)
		}
	})
}

// checkCommand refuses values outside a number's range or a select's options, whatever the transport.
func (e *Entity) checkCommand(cmd Command) error {
	switch e.info.Domain {
	case Number:
		if math.IsNaN(cmd.Float) || cmd.Float < e.info.Min || cmd.Float > e.info.Max {
			return fmt.Errorf("%v is outside %v to %v", cmd.Float, e.info.Min, e.info.Max)
		}
	case Select:
		if !slices.Contains(e.info.Options, cmd.Text) {
			return fmt.Errorf("%q is not one of the options", cmd.Text)
		}
	}
	return nil
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// Package plugin runs external programs that provide entities. A plugin is any program that speaks
// hostcog's plugin protocol: JSON objects, one per line, on its standard input and output. The
// configuration declares the plugin (`plugins:`) and every entity it serves (`platform: plugin`), so
// a plugin can never add entities or commands of its own. See docs/plugins.md for the protocol.
package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/execx"
)

// Protocol is the version hostcog sends in its hello message.
const Protocol = 1

// SharedKey is the name the plugin set has in core.Setup.Shared.
const SharedKey = "plugins"

type pluginConfig struct {
	ID             string            `yaml:"id"`
	Command        config.Command    `yaml:"command"`
	CommandTimeout config.Duration   `yaml:"command_timeout"`
	Env            map[string]string `yaml:"env"`
}

var idPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

// Set is every plugin of a configuration.
type Set struct {
	byID  map[string]*Process
	order []*Process
}

// Parse reads the `plugins:` section (nil for none).
func Parse(n *yaml.Node, log *slog.Logger, version string) (*Set, error) {
	s := &Set{byID: map[string]*Process{}}
	if n == nil {
		return s, nil
	}
	if n.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("line %d: plugins: expected a list", n.Line)
	}
	for _, item := range n.Content {
		var c pluginConfig
		if err := config.Decode(item, &c); err != nil {
			return nil, fmt.Errorf("line %d: plugins: %w", item.Line, err)
		}
		switch {
		case !idPattern.MatchString(c.ID):
			return nil, fmt.Errorf("line %d: plugins: id %q: use lower-case letters, digits and underscores", item.Line, c.ID)
		case s.byID[c.ID] != nil:
			return nil, fmt.Errorf("line %d: plugins: id %q used twice", item.Line, c.ID)
		case c.Command.IsZero():
			return nil, fmt.Errorf("line %d: plugins: %s: command is required", item.Line, c.ID)
		}
		timeout := 10 * time.Second
		if c.CommandTimeout > 0 {
			timeout = c.CommandTimeout.D()
		}
		env := []string{"HOSTCOG_PLUGIN=" + c.ID, fmt.Sprintf("HOSTCOG_PLUGIN_PROTOCOL=%d", Protocol)}
		keys := make([]string, 0, len(c.Env))
		for k := range c.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			env = append(env, k+"="+c.Env[k])
		}
		p := &Process{
			id: c.ID, cmd: c.Command, timeout: timeout, env: env, version: version,
			log: log.With("plugin", c.ID), byKey: map[string]*binding{}, pending: map[uint64]chan string{},
		}
		s.byID[c.ID] = p
		s.order = append(s.order, p)
	}
	return s, nil
}

// Get finds a plugin by ID.
func (s *Set) Get(id string) *Process { return s.byID[id] }

// IDs lists the plugin IDs.
func (s *Set) IDs() []string {
	ids := make([]string, 0, len(s.order))
	for _, p := range s.order {
		ids = append(ids, p.id)
	}
	return ids
}

// Processes lists the plugins in configuration order.
func (s *Set) Processes() []*Process { return s.order }

type binding struct {
	e      *core.Entity
	key    string
	config map[string]any
}

// Process is one plugin program and the entities it serves.
type Process struct {
	id      string
	cmd     config.Command
	timeout time.Duration
	env     []string
	version string
	log     *slog.Logger

	byKey map[string]*binding
	keys  []string // in configuration order

	wmu sync.Mutex // serializes lines to the plugin
	mu  sync.Mutex
	w   io.Writer // the plugin's stdin while it runs
	seq uint64
	// pending commands by request id; each gets the plugin's error text, "" for success
	pending map[uint64]chan string
	// one warning per kind of bad message, until the plugin restarts
	badJSON, badKey, badState core.WarnOnce
}

// ID names the plugin.
func (p *Process) ID() string { return p.id }

// Entities is the number of entities bound to the plugin.
func (p *Process) Entities() int { return len(p.keys) }

func (p *Process) bind(e *core.Entity, key string, cfg map[string]any) (*binding, error) {
	if b := p.byKey[key]; b != nil {
		return nil, fmt.Errorf("key %q of plugin %s is already used by %s", key, p.id, b.e.Info().ID)
	}
	b := &binding{e: e, key: key, config: cfg}
	p.byKey[key] = b
	p.keys = append(p.keys, key)
	return b, nil
}

// Run keeps the plugin running until ctx ends, restarting it with a growing delay when it exits.
func (p *Process) Run(ctx context.Context) {
	backoff := time.Second
	for {
		start := time.Now()
		err := p.runOnce(ctx)
		p.down()
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		p.log.Warn("plugin stopped; restarting", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (p *Process) runOnce(ctx context.Context) error {
	cmd := execx.Command(ctx, p.cmd, p.env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	// Stopping: close stdin so the plugin can exit cleanly, then kill it 3 s later if it hasn't. The
	// delay also stops Wait hanging on grandchildren that keep the pipes open.
	cmd.Cancel = stdin.Close
	cmd.WaitDelay = 3 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	p.log.Info("plugin started", "pid", cmd.Process.Pid, "command", p.cmd.String())
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			p.log.Info("plugin stderr", "line", sc.Text())
		}
	}()
	p.mu.Lock()
	p.w = stdin
	p.mu.Unlock()
	if err := p.send(p.hello()); err != nil {
		p.log.Warn("sending hello", "err", err)
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		p.handle(sc.Bytes())
	}
	if err := sc.Err(); err != nil {
		p.log.Warn("reading plugin output", "err", err)
	}
	return cmd.Wait()
}

// down marks the plugin stopped: its entities become unknown and waiting commands fail.
func (p *Process) down() {
	p.badJSON.Clear()
	p.badKey.Clear()
	p.badState.Clear()
	p.mu.Lock()
	p.w = nil
	for id, ch := range p.pending {
		ch <- "the plugin stopped"
		delete(p.pending, id)
	}
	p.mu.Unlock()
	for _, k := range p.keys {
		if b := p.byKey[k]; b.e.Info().Domain != core.Button {
			b.e.PublishMissing()
		}
	}
}

// --- protocol ---

type entityDesc struct {
	Key     string         `json:"key"`
	Domain  string         `json:"domain"`
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Unit    string         `json:"unit,omitempty"`
	Min     *float64       `json:"min,omitempty"`
	Max     *float64       `json:"max,omitempty"`
	Step    *float64       `json:"step,omitempty"`
	Options []string       `json:"options,omitempty"`
	Config  map[string]any `json:"config,omitempty"`
}

func (p *Process) hello() map[string]any {
	ents := make([]entityDesc, 0, len(p.keys))
	for _, k := range p.keys {
		b := p.byKey[k]
		i := b.e.Info()
		d := entityDesc{Key: k, Domain: string(i.Domain), ID: i.ID, Name: i.Name, Unit: i.Unit, Options: i.Options, Config: b.config}
		if i.Domain == core.Number {
			d.Min, d.Max, d.Step = &i.Min, &i.Max, &i.Step
		}
		ents = append(ents, d)
	}
	return map[string]any{"type": "hello", "protocol": Protocol, "hostcog": p.version, "plugin": p.id, "entities": ents}
}

func (p *Process) send(msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	p.mu.Lock()
	w := p.w
	p.mu.Unlock()
	if w == nil {
		return errors.New("the plugin is not running")
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, err = w.Write(append(b, '\n'))
	return err
}

type inMsg struct {
	Type    string          `json:"type"`
	Key     string          `json:"key"`
	Value   json.RawMessage `json:"value"`
	Missing bool            `json:"missing"`
	ID      uint64          `json:"id"`
	Error   string          `json:"error"`
	Level   string          `json:"level"`
	Message string          `json:"message"`
}

func (p *Process) handle(line []byte) {
	if len(strings.TrimSpace(string(line))) == 0 {
		return
	}
	var m inMsg
	if err := json.Unmarshal(line, &m); err != nil {
		p.badJSON.Warn(p.log, "plugin wrote a line that is not JSON", "line", truncate(string(line), 200))
		return
	}
	switch m.Type {
	case "state":
		p.state(m)
	case "result":
		p.mu.Lock()
		ch := p.pending[m.ID]
		delete(p.pending, m.ID)
		p.mu.Unlock()
		if ch != nil {
			ch <- m.Error
		}
	case "log":
		switch m.Level {
		case "debug":
			p.log.Debug(m.Message)
		case "warn", "warning":
			p.log.Warn(m.Message)
		case "error":
			p.log.Error(m.Message)
		default:
			p.log.Info(m.Message)
		}
	default:
		p.log.Debug("ignoring plugin message", "type", m.Type)
	}
}

func (p *Process) state(m inMsg) {
	b := p.byKey[m.Key]
	if b == nil {
		p.badKey.Warn(p.log, "state for a key the configuration does not give this plugin", "key", m.Key)
		return
	}
	if m.Missing || len(m.Value) == 0 || string(m.Value) == "null" {
		b.e.PublishMissing()
		return
	}
	i := b.e.Info()
	var err error
	switch i.Domain {
	case core.Sensor, core.Number:
		var v float64
		if err = json.Unmarshal(m.Value, &v); err == nil {
			b.e.PublishFloat(v)
		}
	case core.BinarySensor, core.Switch:
		var v bool
		if err = json.Unmarshal(m.Value, &v); err == nil {
			b.e.PublishBool(v)
		}
	case core.TextSensor, core.Select:
		var v string
		if err = json.Unmarshal(m.Value, &v); err == nil {
			if i.Domain == core.Select && !slices.Contains(i.Options, v) {
				err = fmt.Errorf("%q is not one of the options", v)
			} else {
				b.e.PublishText(v)
			}
		}
	case core.Button:
		err = errors.New("buttons have no state")
	}
	if err != nil {
		p.badState.Warn(p.log, "state not understood", "key", m.Key, "domain", i.Domain, "value", truncate(string(m.Value), 100), "err", err)
	}
}

// command sends a command to the plugin and waits for its result.
func (p *Process) command(ctx context.Context, b *binding, cmd core.Command) error {
	var value any
	switch b.e.Info().Domain {
	case core.Switch:
		value = cmd.Bool
	case core.Number:
		value = cmd.Float
	case core.Select:
		value = cmd.Text
	}
	ch := make(chan string, 1)
	p.mu.Lock()
	if p.w == nil {
		p.mu.Unlock()
		return errors.New("the plugin is not running")
	}
	p.seq++
	id := p.seq
	p.pending[id] = ch
	p.mu.Unlock()
	forget := func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}
	if err := p.send(map[string]any{"type": "command", "id": id, "key": b.key, "value": value}); err != nil {
		forget()
		return err
	}
	t := time.NewTimer(p.timeout)
	defer t.Stop()
	select {
	case msg := <-ch:
		if msg != "" {
			return errors.New(msg)
		}
		return nil
	case <-t.C:
		forget()
		return fmt.Errorf("no result from the plugin within %s", p.timeout)
	case <-ctx.Done():
		forget()
		return ctx.Err()
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

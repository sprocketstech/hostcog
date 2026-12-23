package core

import (
	"fmt"
	"math"

	"go.yaml.in/yaml/v3"
)

// ControlPolicy says which entities a transport may command. Written in YAML as `control: true`,
// `control: false` (the default), or a mapping with `allow:` or `deny:` lists of entity IDs.
type ControlPolicy struct {
	Enabled bool
	Allow   map[string]bool // when set, only these
	Deny    map[string]bool
}

// Permits reports whether commands to the entity are allowed.
func (p ControlPolicy) Permits(id string) bool {
	if !p.Enabled || p.Deny[id] {
		return false
	}
	return p.Allow == nil || p.Allow[id]
}

// IDs returns every entity ID the policy names, for checking against the registry.
func (p ControlPolicy) IDs() []string {
	var ids []string
	for id := range p.Allow {
		ids = append(ids, id)
	}
	for id := range p.Deny {
		ids = append(ids, id)
	}
	return ids
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (p *ControlPolicy) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		var b bool
		if err := n.Decode(&b); err != nil {
			return fmt.Errorf("line %d: control is true, false, or a mapping with allow/deny", n.Line)
		}
		*p = ControlPolicy{Enabled: b}
		return nil
	case yaml.MappingNode:
		var m struct {
			Allow []string `yaml:"allow"`
			Deny  []string `yaml:"deny"`
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i].Value; k != "allow" && k != "deny" {
				return fmt.Errorf("line %d: unknown control option %q (valid: allow, deny)", n.Content[i].Line, k)
			}
		}
		if err := n.Decode(&m); err != nil {
			return err
		}
		*p = ControlPolicy{Enabled: true}
		if m.Allow != nil {
			p.Allow = set(m.Allow)
		}
		p.Deny = set(m.Deny)
		return nil
	}
	return fmt.Errorf("line %d: control is true, false, or a mapping with allow/deny", n.Line)
}

func set(ids []string) map[string]bool {
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

// Filter changes or drops sensor values. Written in YAML as a list of one-key mappings, applied in
// order: multiply, offset, round (decimals), delta (drop changes smaller than this), clamp_min,
// clamp_max.
type Filter struct {
	Kind  string
	Value float64
	last  *float64
}

func applyFilters(fs []Filter, v float64) (float64, bool) {
	for i := range fs {
		f := &fs[i]
		switch f.Kind {
		case "multiply":
			v *= f.Value
		case "offset":
			v += f.Value
		case "round":
			p := math.Pow(10, f.Value)
			v = math.Round(v*p) / p
		case "clamp_min":
			v = math.Max(v, f.Value)
		case "clamp_max":
			v = math.Min(v, f.Value)
		case "delta":
			if f.last != nil && math.Abs(v-*f.last) < f.Value {
				return 0, false
			}
			x := v
			f.last = &x
		}
	}
	return v, true
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (f *Filter) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode || len(n.Content) != 2 {
		return fmt.Errorf("line %d: a filter is one mapping, e.g. `- multiply: 0.001`", n.Line)
	}
	kind := n.Content[0].Value
	switch kind {
	case "multiply", "offset", "round", "delta", "clamp_min", "clamp_max":
	default:
		return fmt.Errorf("line %d: unknown filter %q (valid: multiply, offset, round, delta, clamp_min, clamp_max)", n.Line, kind)
	}
	var v float64
	if err := n.Content[1].Decode(&v); err != nil {
		return fmt.Errorf("line %d: filter %s needs a number", n.Line, kind)
	}
	*f = Filter{Kind: kind, Value: v}
	return nil
}

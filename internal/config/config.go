// Package config loads hostcog's YAML configuration: secrets, environment values, strict decoding of
// platform options and ESPHome-style durations.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Document is a loaded configuration: the top-level sections in file order.
type Document struct {
	Path     string
	Sections map[string]*yaml.Node
	Order    []string
}

// Section returns a top-level section, or nil when it is absent.
func (d *Document) Section(name string) *yaml.Node { return d.Sections[name] }

// Load reads a configuration file and resolves !secret (from secrets.yaml next to it) and !env tags.
func Load(path string) (*Document, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, data)
}

// Parse is Load for data already in memory; path locates secrets.yaml and labels errors.
func Parse(path string, data []byte) (*Document, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(root.Content) == 0 {
		return nil, fmt.Errorf("%s: the file is empty", path)
	}
	top := root.Content[0]
	if top.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: line %d: expected a mapping of sections", path, top.Line)
	}
	secrets := &secretStore{path: filepath.Join(filepath.Dir(path), "secrets.yaml")}
	if err := resolveTags(top, secrets); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	doc := &Document{Path: path, Sections: map[string]*yaml.Node{}}
	for i := 0; i+1 < len(top.Content); i += 2 {
		key, value := top.Content[i], top.Content[i+1]
		if _, dup := doc.Sections[key.Value]; dup {
			return nil, fmt.Errorf("%s: line %d: section %q appears twice", path, key.Line, key.Value)
		}
		doc.Sections[key.Value] = value
		doc.Order = append(doc.Order, key.Value)
	}
	return doc, nil
}

type secretStore struct {
	path   string
	loaded bool
	values map[string]string
}

func (s *secretStore) get(name string) (string, error) {
	if !s.loaded {
		s.loaded = true
		data, err := os.ReadFile(s.path)
		if err != nil {
			return "", fmt.Errorf("!secret %s: cannot read %s: %w", name, s.path, err)
		}
		if err := yaml.Unmarshal(data, &s.values); err != nil {
			return "", fmt.Errorf("%s: %w", s.path, err)
		}
	}
	v, ok := s.values[name]
	if !ok {
		return "", fmt.Errorf("!secret %s: not in %s", name, s.path)
	}
	return v, nil
}

func resolveTags(n *yaml.Node, secrets *secretStore) error {
	switch n.Tag {
	case "!secret":
		v, err := secrets.get(n.Value)
		if err != nil {
			return fmt.Errorf("line %d: %w", n.Line, err)
		}
		setString(n, v)
	case "!env":
		name, def, hasDef := strings.Cut(n.Value, ":-")
		v, ok := os.LookupEnv(name)
		if !ok {
			if !hasDef {
				return fmt.Errorf("line %d: !env %s: the variable is not set", n.Line, name)
			}
			v = def
		}
		setString(n, v)
	}
	for _, c := range n.Content {
		if err := resolveTags(c, secrets); err != nil {
			return err
		}
	}
	return nil
}

func setString(n *yaml.Node, v string) {
	n.Kind = yaml.ScalarNode
	n.Tag = "!!str"
	n.Style = yaml.DoubleQuotedStyle
	n.Value = v
}

// Decode decodes a mapping node into out (a pointer to a struct), refusing keys the struct doesn't
// declare. Embedded structs tagged `yaml:",inline"` count as part of the struct.
func Decode(n *yaml.Node, out any) error {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.MappingNode {
		known := map[string]bool{}
		collectKeys(reflect.TypeOf(out).Elem(), known)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if !known[k.Value] {
				return fmt.Errorf("line %d: unknown option %q (valid: %s)", k.Line, k.Value, keyList(known))
			}
		}
	}
	if err := n.Decode(out); err != nil {
		return cleanYAMLError(err)
	}
	return nil
}

// DecodeLoose decodes without checking for unknown keys: used to read the common fields of a block
// before the block's platform decodes it strictly.
func DecodeLoose(n *yaml.Node, out any) error {
	if err := n.Decode(out); err != nil {
		return cleanYAMLError(err)
	}
	return nil
}

func collectKeys(t reflect.Type, known map[string]bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		name, opts, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		if strings.Contains(opts, "inline") {
			collectKeys(f.Type, known)
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		known[name] = true
	}
}

func keyList(known map[string]bool) string {
	keys := make([]string, 0, len(known))
	for k := range known {
		keys = append(keys, k)
	}
	sortStrings(keys)
	return strings.Join(keys, ", ")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func cleanYAMLError(err error) error {
	var te *yaml.TypeError
	if errors.As(err, &te) {
		return errors.New(strings.Join(te.Errors, "; "))
	}
	return err
}

// Line returns a node's line for error messages.
func Line(n *yaml.Node) int {
	if n == nil {
		return 0
	}
	return n.Line
}

// Duration is a time.Duration written the ESPHome way: "500ms", "10s", "5min", "1h", "1d", or a bare
// number of seconds.
type Duration time.Duration

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*d = Duration(v)
	return nil
}

// ParseDuration parses a Duration's text form.
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty duration")
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Duration(f * float64(time.Second)), nil
	}
	units := []struct {
		suffix string
		unit   time.Duration
	}{{"min", time.Minute}, {"ms", time.Millisecond}, {"us", time.Microsecond}, {"h", time.Hour}, {"d", 24 * time.Hour}, {"s", time.Second}}
	for _, u := range units {
		if num, ok := strings.CutSuffix(s, u.suffix); ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
			if err != nil {
				break
			}
			return time.Duration(f * float64(u.unit)), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	return 0, fmt.Errorf("invalid duration %q (use e.g. 500ms, 10s, 5min, 1h)", s)
}

// Command is a command line: a string runs through the system shell, a list runs directly.
type Command struct {
	Args  []string
	Shell bool
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (c *Command) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		if strings.TrimSpace(n.Value) == "" {
			return fmt.Errorf("line %d: empty command", n.Line)
		}
		*c = Command{Args: []string{n.Value}, Shell: true}
	case yaml.SequenceNode:
		var args []string
		if err := n.Decode(&args); err != nil {
			return err
		}
		if len(args) == 0 {
			return fmt.Errorf("line %d: empty command", n.Line)
		}
		*c = Command{Args: args}
	default:
		return fmt.Errorf("line %d: a command is a string or a list", n.Line)
	}
	return nil
}

// IsZero reports whether no command was given.
func (c Command) IsZero() bool { return len(c.Args) == 0 }

// With returns a copy with every "{value}" in its arguments replaced by v.
func (c Command) With(v string) Command {
	args := make([]string, len(c.Args))
	for i, a := range c.Args {
		args[i] = strings.ReplaceAll(a, "{value}", v)
	}
	return Command{Args: args, Shell: c.Shell}
}

func (c Command) String() string {
	if c.Shell {
		return c.Args[0]
	}
	return strings.Join(c.Args, " ")
}

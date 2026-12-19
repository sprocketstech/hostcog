package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseDuration(t *testing.T) {
	cases := map[string]time.Duration{
		"10s": 10 * time.Second, "5min": 5 * time.Minute, "500ms": 500 * time.Millisecond,
		"1h": time.Hour, "2d": 48 * time.Hour, "30": 30 * time.Second, "1.5s": 1500 * time.Millisecond,
		"1h30m": 90 * time.Minute,
	}
	for in, want := range cases {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("ParseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "soon", "5 parsecs"} {
		if _, err := ParseDuration(bad); err == nil {
			t.Errorf("ParseDuration(%q) succeeded", bad)
		}
	}
}

func TestSecretsAndEnv(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "secrets.yaml"), []byte("key: s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTCOG_TEST_HOST", "broker.lan")
	doc, err := Parse(filepath.Join(dir, "x.yaml"), []byte(`
a:
  password: !secret key
  host: !env HOSTCOG_TEST_HOST
  port: !env HOSTCOG_UNSET:-1883
`))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Password string `yaml:"password"`
		Host     string `yaml:"host"`
		Port     string `yaml:"port"`
	}
	if err := Decode(doc.Section("a"), &v); err != nil {
		t.Fatal(err)
	}
	if v.Password != "s3cret" || v.Host != "broker.lan" || v.Port != "1883" {
		t.Errorf("got %+v", v)
	}
	if _, err := Parse(filepath.Join(dir, "x.yaml"), []byte("a: !secret missing\n")); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("missing secret: %v", err)
	}
}

type inner struct {
	Name string `yaml:"name"`
}

func TestDecodeStrict(t *testing.T) {
	doc, err := Parse("x.yaml", []byte("a:\n  name: x\n  nmae: y\n"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		inner `yaml:",inline"`
		Other int `yaml:"other"`
	}
	err = Decode(doc.Section("a"), &v)
	if err == nil || !strings.Contains(err.Error(), `line 3: unknown option "nmae"`) {
		t.Errorf("got %v", err)
	}
}

func TestCommand(t *testing.T) {
	doc, err := Parse("x.yaml", []byte("a:\n  s: echo hi\n  l: [ls, -l]\n"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		S Command `yaml:"s"`
		L Command `yaml:"l"`
	}
	if err := Decode(doc.Section("a"), &v); err != nil {
		t.Fatal(err)
	}
	if !v.S.Shell || v.S.Args[0] != "echo hi" || v.L.Shell || len(v.L.Args) != 2 {
		t.Errorf("got %+v", v)
	}
}

// Package prometheus serves entity states as Prometheus metrics. It is read-only.
//
//	hostcog_sensor{id, name, unit}       value
//	hostcog_binary_sensor{id, name}      0 or 1 (switches too, as hostcog_switch)
//	hostcog_text_sensor_info{id, name, value} 1
//	hostcog_info{name, version, model}   1
package prometheus

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
)

func init() { core.RegisterTransport("prometheus", newTransport) }

type promConfig struct {
	core.TransportConfig `yaml:",inline"`
	Listen               string `yaml:"listen"`
	Path                 string `yaml:"path"`
}

type transport struct {
	cfg  promConfig
	view *core.View
	dev  core.Device
	s    *core.TransportSetup
}

func newTransport(s *core.TransportSetup, n *yaml.Node) (core.Transport, error) {
	var c promConfig
	if err := config.Decode(n, &c); err != nil {
		return nil, s.Errorf("%v", err)
	}
	if c.Control.Enabled {
		return nil, s.Errorf("prometheus is read-only; remove control")
	}
	if c.Listen == "" {
		c.Listen = ":9273"
	}
	if c.Path == "" {
		c.Path = "/metrics"
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return nil, s.Errorf("listen %q: use host:port or :port", c.Listen)
	}
	return &transport{cfg: c, view: s.View, dev: s.Device, s: s}, nil
}

// Run implements core.Transport.
func (t *transport) Run(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc(t.cfg.Path, t.serve)
	srv := &http.Server{Addr: t.cfg.Listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ln, err := net.Listen("tcp", t.cfg.Listen)
	if err != nil {
		return err
	}
	t.s.Log.Info("serving metrics", "address", t.cfg.Listen, "path", t.cfg.Path)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (t *transport) serve(w http.ResponseWriter, _ *http.Request) {
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP hostcog_info hostcog agent.\n# TYPE hostcog_info gauge\nhostcog_info{name=%s,version=%s,model=%s} 1\n",
		q(t.dev.Name), q(t.dev.Version), q(t.dev.Model))
	groups := map[core.Domain][]string{}
	for _, e := range t.view.Entities() {
		i := e.Info()
		s, ok := e.State()
		if !ok || s.Missing {
			continue
		}
		var line string
		switch i.Domain {
		case core.Sensor:
			line = fmt.Sprintf("hostcog_sensor{id=%s,name=%s,unit=%s} %s", q(i.ID), q(i.Name), q(i.Unit), num(s.Float))
		case core.BinarySensor, core.Switch:
			v := 0
			if s.Bool {
				v = 1
			}
			line = fmt.Sprintf("hostcog_%s{id=%s,name=%s} %d", i.Domain, q(i.ID), q(i.Name), v)
		case core.TextSensor:
			line = fmt.Sprintf("hostcog_text_sensor_info{id=%s,name=%s,value=%s} 1", q(i.ID), q(i.Name), q(s.Text))
		case core.Number:
			line = fmt.Sprintf("hostcog_number{id=%s,name=%s,unit=%s} %s", q(i.ID), q(i.Name), q(i.Unit), num(s.Float))
		case core.Select:
			line = fmt.Sprintf("hostcog_select_info{id=%s,name=%s,option=%s} 1", q(i.ID), q(i.Name), q(s.Text))
		default:
			continue
		}
		groups[i.Domain] = append(groups[i.Domain], line)
	}
	help := map[core.Domain]string{
		core.Sensor:       "hostcog_sensor Numeric sensor values.",
		core.BinarySensor: "hostcog_binary_sensor Binary sensor states (1 on, 0 off).",
		core.Switch:       "hostcog_switch Switch states (1 on, 0 off).",
		core.TextSensor:   "hostcog_text_sensor_info Text sensor values, as labels.",
		core.Number:       "hostcog_number Number entity values.",
		core.Select:       "hostcog_select_info Selected options, as labels.",
	}
	for _, d := range core.Domains {
		lines := groups[d]
		if len(lines) == 0 {
			continue
		}
		name := strings.Fields(help[d])[0]
		fmt.Fprintf(&b, "# HELP %s\n# TYPE %s gauge\n", help[d], name)
		for _, l := range lines {
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

// q quotes a label value with the exposition format's escapes.
func q(s string) string {
	r := strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

func num(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

package prometheus

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"sprockets.tech/hostcog/internal/core"
)

func TestExposition(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	var runners []func(context.Context)
	s, _ := core.NewSetup(reg, log, core.Sensor, "x", 1, &runners).NewSensor(
		core.SensorConfig{EntityConfig: core.EntityConfig{Name: `Odd "name"`}}, core.Info{Unit: "%"})
	b, _ := core.NewSetup(reg, log, core.BinarySensor, "x", 1, &runners).NewEntity(core.EntityConfig{Name: "Up"}, core.Info{})
	tx, _ := core.NewSetup(reg, log, core.TextSensor, "x", 1, &runners).NewEntity(core.EntityConfig{Name: "OS"}, core.Info{})
	m, _ := core.NewSetup(reg, log, core.Sensor, "x", 1, &runners).NewSensor(core.SensorConfig{EntityConfig: core.EntityConfig{Name: "Gone"}}, core.Info{})
	s.PublishFloat(12.5)
	b.PublishBool(true)
	tx.PublishText("Linux\nx")
	m.PublishMissing()

	tr := &transport{view: core.NewView(reg, "p", core.ControlPolicy{}, log), dev: core.Device{Name: "h", Version: "1"}}
	w := httptest.NewRecorder()
	tr.serve(w, nil)
	out := w.Body.String()
	for _, want := range []string{
		`hostcog_sensor{id="odd_name",name="Odd \"name\"",unit="%"} 12.5`,
		`hostcog_binary_sensor{id="up",name="Up"} 1`,
		`hostcog_text_sensor_info{id="os",name="OS",value="Linux\nx"} 1`,
		"# TYPE hostcog_sensor gauge",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, "gone") {
		t.Error("missing state was exported")
	}
}

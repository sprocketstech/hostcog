package bme280

import (
	"encoding/binary"
	"math"
	"testing"
	"time"
)

// fakeChip is a register file behind the i2c.Device interface.
type fakeChip struct {
	regs   [256]byte
	writes [][]byte
}

func (f *fakeChip) Tx(w, r []byte) error {
	switch {
	case len(w) == 1 && len(r) > 0:
		copy(r, f.regs[w[0]:])
	case len(w) == 2:
		f.writes = append(f.writes, append([]byte(nil), w...))
	}
	return nil
}

func (f *fakeChip) Close() error { return nil }

// The worked example in Bosch's BMP280 datasheet (section 3.12): these calibration words and ADC
// values give 25.08 °C and 100653.27 Pa.
var bmpExample = calib{T1: 27504, T2: 26435, T3: -1000,
	P1: 36477, P2: -10685, P3: 3024, P4: 2855, P5: 140, P6: -7, P7: 15500, P8: -14600, P9: 6000}

const exampleT, exampleP = 519888, 415148

func load(f *fakeChip, id byte, k calib, adcP, adcT, adcH int32) {
	f.regs[regID] = id
	b := f.regs[regCalib1:]
	le := binary.LittleEndian
	le.PutUint16(b[0:], k.T1)
	for i, v := range []int16{k.T2, k.T3} {
		le.PutUint16(b[2+2*i:], uint16(v))
	}
	le.PutUint16(b[6:], k.P1)
	for i, v := range []int16{k.P2, k.P3, k.P4, k.P5, k.P6, k.P7, k.P8, k.P9} {
		le.PutUint16(b[8+2*i:], uint16(v))
	}
	b[25] = k.H1
	h := f.regs[regCalib2:]
	le.PutUint16(h[0:], uint16(k.H2))
	h[2] = k.H3
	h[3] = byte(k.H4 >> 4)
	h[4] = byte(k.H4&0x0F) | byte(k.H5&0x0F)<<4
	h[5] = byte(k.H5 >> 4)
	h[6] = byte(k.H6)
	d := f.regs[regData:]
	d[0], d[1], d[2] = byte(adcP>>12), byte(adcP>>4), byte(adcP<<4)
	d[3], d[4], d[5] = byte(adcT>>12), byte(adcT>>4), byte(adcT<<4)
	d[6], d[7] = byte(adcH>>8), byte(adcH)
}

func init() { sleep = func(time.Duration) {} }

func TestBMP280DatasheetExample(t *testing.T) {
	f := &fakeChip{}
	load(f, 0x58, bmpExample, exampleP, exampleT, 0)
	c := &chip{dev: f}
	if err := c.init(); err != nil {
		t.Fatal(err)
	}
	if c.humidity {
		t.Error("BMP280 taken for a BME280")
	}
	if c.cal != bmpExample {
		t.Errorf("calibration parsed as %+v", c.cal)
	}
	r, err := c.measure()
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(r.Temperature-25.08) > 0.005 {
		t.Errorf("temperature %.4f, want 25.08", r.Temperature)
	}
	if math.Abs(r.Pressure*100-100653.27) > 0.5 {
		t.Errorf("pressure %.2f Pa, want 100653.27", r.Pressure*100)
	}
	if !math.IsNaN(r.Humidity) {
		t.Errorf("BMP280 humidity %v, want NaN", r.Humidity)
	}
	// Reset, then config, then ctrl_meas with x16/x16/forced; no ctrl_hum on a BMP280.
	want := [][]byte{{regReset, resetCmd}, {regConfig, 0}, {regCtrlMeas, 0xB5}}
	if len(f.writes) != len(want) {
		t.Fatalf("writes %x", f.writes)
	}
	for i := range want {
		if string(f.writes[i]) != string(want[i]) {
			t.Errorf("write %d: %x, want %x", i, f.writes[i], want[i])
		}
	}
}

// humidityInt is the datasheet's 32-bit integer formula (BME280 section 4.2.3), an independent check
// on the floating-point one.
func humidityInt(k calib, adcT, adcH int32) float64 {
	v1 := (((adcT >> 3) - int32(k.T1)<<1) * int32(k.T2)) >> 11
	d := (adcT >> 4) - int32(k.T1)
	v2 := (((d * d) >> 12) * int32(k.T3)) >> 14
	tFine := v1 + v2
	x := tFine - 76800
	x = (((adcH << 14) - (int32(k.H4) << 20) - (int32(k.H5) * x) + 16384) >> 15) *
		(((((((x*int32(k.H6))>>10)*(((x*int32(k.H3))>>11)+32768))>>10)+2097152)*int32(k.H2) + 8192) >> 14)
	x = x - (((((x >> 15) * (x >> 15)) >> 7) * int32(k.H1)) >> 4)
	x = min(max(x, 0), 419430400)
	return float64(x>>12) / 1024
}

func TestBME280Humidity(t *testing.T) {
	k := bmpExample
	// Typical humidity trimming values of a production BME280.
	k.H1, k.H2, k.H3, k.H4, k.H5, k.H6 = 75, 362, 0, 324, 50, 30
	for _, adcH := range []int32{24000, 30000, 36000} {
		f := &fakeChip{}
		load(f, idBME280, k, exampleP, exampleT, adcH)
		c := &chip{dev: f}
		if err := c.init(); err != nil {
			t.Fatal(err)
		}
		if !c.humidity || c.cal != k {
			t.Fatalf("BME280 calibration parsed as %+v", c.cal)
		}
		r, err := c.measure()
		if err != nil {
			t.Fatal(err)
		}
		want := humidityInt(k, exampleT, adcH)
		if math.Abs(r.Humidity-want) > 0.05 || r.Humidity <= 0 || r.Humidity >= 100 {
			t.Errorf("adc %d: humidity %.3f, integer formula %.3f", adcH, r.Humidity, want)
		}
		if string(f.writes[2]) != string([]byte{regCtrlHum, osrs16}) {
			t.Errorf("ctrl_hum not written before ctrl_meas: %x", f.writes)
		}
	}
}

func TestNegativeH4H5(t *testing.T) {
	k := bmpExample
	k.H4, k.H5 = -300, -7
	f := &fakeChip{}
	load(f, idBME280, k, exampleP, exampleT, 30000)
	c := &chip{dev: f}
	if err := c.init(); err != nil {
		t.Fatal(err)
	}
	if c.cal.H4 != -300 || c.cal.H5 != -7 {
		t.Errorf("H4 %d H5 %d, want -300 -7", c.cal.H4, c.cal.H5)
	}
}

func TestUnknownChip(t *testing.T) {
	f := &fakeChip{}
	f.regs[regID] = 0x61 // a BME680
	if err := (&chip{dev: f}).init(); err == nil {
		t.Error("BME680 accepted")
	}
}

package sht3xd

import (
	"math"
	"testing"
	"time"
)

func init() { sleep = func(time.Duration) {} }

// The datasheet's example (table 19): CRC of 0xBEEF is 0x92.
func TestCRC(t *testing.T) {
	if c := crc8([]byte{0xBE, 0xEF}); c != 0x92 {
		t.Errorf("crc8(BEEF) = %02x, want 92", c)
	}
}

type fake struct {
	out []byte
	cmd []byte
}

func (f *fake) Tx(w, r []byte) error {
	if len(w) > 0 {
		f.cmd = append([]byte(nil), w...)
	}
	copy(r, f.out)
	return nil
}
func (f *fake) Close() error { return nil }

func frame(st, srh uint16) []byte {
	b := []byte{byte(st >> 8), byte(st), 0, byte(srh >> 8), byte(srh), 0}
	b[2], b[5] = crc8(b[0:2]), crc8(b[3:5])
	return b
}

func TestMeasure(t *testing.T) {
	// 0x6666 is 40% of full scale: -45 + 175*0.4 = 25 °C; 0x8000 is about 50 %RH.
	f := &fake{out: frame(0x6666, 0x8000)}
	temp, hum, err := measure(f)
	if err != nil {
		t.Fatal(err)
	}
	if string(f.cmd) != "\x24\x00" {
		t.Errorf("command %x", f.cmd)
	}
	if math.Abs(temp-25) > 0.001 || math.Abs(hum-50.0008) > 0.001 {
		t.Errorf("got %.4f °C %.4f %%RH", temp, hum)
	}
	bad := frame(0x6666, 0x8000)
	bad[5] ^= 1
	if _, _, err := measure(&fake{out: bad}); err == nil {
		t.Error("bad checksum accepted")
	}
}

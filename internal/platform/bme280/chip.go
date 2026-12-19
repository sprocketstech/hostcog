package bme280

// The Bosch BME280 (temperature, pressure, humidity) and BMP280 (no humidity). Register map,
// calibration layout and compensation formulas: Bosch BME280 datasheet sections 5.3, 4.2.2 and 8.1
// (floating-point versions); the BMP280 shares them without the humidity parts.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"sprockets.tech/hostcog/internal/i2c"
)

const (
	regCalib1   = 0x88 // 26 bytes: dig_T1..dig_P9, (0xA0 unused), dig_H1
	regID       = 0xD0
	regReset    = 0xE0
	regCalib2   = 0xE1 // 7 bytes: dig_H2..dig_H6
	regCtrlHum  = 0xF2
	regStatus   = 0xF3
	regCtrlMeas = 0xF4
	regConfig   = 0xF5
	regData     = 0xF7 // press[3] temp[3] hum[2]

	idBME280 = 0x60
	resetCmd = 0xB6

	osrs16  = 5 // oversampling x16, as ESPHome defaults to
	forced  = 1
	skipped = 0x80000 // the ADC value of a measurement that was skipped
)

// chip IDs of the BMP280: engineering samples 0x56, 0x57; production 0x58.
var bmpIDs = map[byte]bool{0x56: true, 0x57: true, 0x58: true}

type calib struct {
	T1             uint16
	T2, T3         int16
	P1             uint16
	P2, P3, P4, P5 int16
	P6, P7, P8, P9 int16
	H1             uint8
	H2             int16
	H3             uint8
	H4, H5         int16
	H6             int8
}

type chip struct {
	dev      i2c.Device
	humidity bool // a BME280
	cal      calib
}

// Reading is one measurement. Humidity is NaN on a BMP280.
type Reading struct {
	Temperature float64 // °C
	Pressure    float64 // hPa
	Humidity    float64 // %RH
}

var sleep = time.Sleep

func (c *chip) reg(r byte, n int) ([]byte, error) {
	b := make([]byte, n)
	return b, c.dev.Tx([]byte{r}, b)
}

// init identifies the chip, resets it and reads its calibration.
func (c *chip) init() error {
	id, err := c.reg(regID, 1)
	if err != nil {
		return err
	}
	switch {
	case id[0] == idBME280:
		c.humidity = true
	case bmpIDs[id[0]]:
		c.humidity = false
	default:
		return fmt.Errorf("chip ID 0x%02x is neither a BME280 (0x60) nor a BMP280 (0x58)", id[0])
	}
	if err := c.dev.Tx([]byte{regReset, resetCmd}, nil); err != nil {
		return err
	}
	// After reset the chip copies its calibration from NVM; status bit 0 (im_update) clears when done.
	sleep(3 * time.Millisecond)
	for i := 0; ; i++ {
		st, err := c.reg(regStatus, 1)
		if err != nil {
			return err
		}
		if st[0]&0x01 == 0 {
			break
		}
		if i == 10 {
			return errors.New("still copying calibration 20 ms after reset")
		}
		sleep(2 * time.Millisecond)
	}
	b, err := c.reg(regCalib1, 26)
	if err != nil {
		return err
	}
	le := binary.LittleEndian
	s16 := func(i int) int16 { return int16(le.Uint16(b[i:])) }
	c.cal = calib{
		T1: le.Uint16(b[0:]), T2: s16(2), T3: s16(4),
		P1: le.Uint16(b[6:]), P2: s16(8), P3: s16(10), P4: s16(12), P5: s16(14),
		P6: s16(16), P7: s16(18), P8: s16(20), P9: s16(22),
		H1: b[25],
	}
	if c.humidity {
		h, err := c.reg(regCalib2, 7)
		if err != nil {
			return err
		}
		c.cal.H2 = int16(le.Uint16(h[0:]))
		c.cal.H3 = h[2]
		// dig_H4 = 0xE4[7:0] / 0xE5[3:0], dig_H5 = 0xE6[7:0] / 0xE5[7:4]; both signed 12-bit.
		c.cal.H4 = int16(int8(h[3]))<<4 | int16(h[4]&0x0F)
		c.cal.H5 = int16(int8(h[5]))<<4 | int16(h[4]>>4)
		c.cal.H6 = int8(h[6])
	}
	// Filter off, standby irrelevant in forced mode.
	return c.dev.Tx([]byte{regConfig, 0}, nil)
}

// measure runs one forced-mode measurement.
func (c *chip) measure() (Reading, error) {
	if c.humidity {
		// ctrl_hum only takes effect after the following write to ctrl_meas.
		if err := c.dev.Tx([]byte{regCtrlHum, osrs16}, nil); err != nil {
			return Reading{}, err
		}
	}
	if err := c.dev.Tx([]byte{regCtrlMeas, osrs16<<5 | osrs16<<2 | forced}, nil); err != nil {
		return Reading{}, err
	}
	// x16 on all three takes at most 112.8 ms (datasheet 9.1); poll status bit 3 (measuring).
	sleep(100 * time.Millisecond)
	for i := 0; ; i++ {
		st, err := c.reg(regStatus, 1)
		if err != nil {
			return Reading{}, err
		}
		if st[0]&0x08 == 0 {
			break
		}
		if i == 20 {
			return Reading{}, errors.New("measurement did not finish within 300 ms")
		}
		sleep(10 * time.Millisecond)
	}
	n := 6
	if c.humidity {
		n = 8
	}
	d, err := c.reg(regData, n)
	if err != nil {
		return Reading{}, err
	}
	adcP := int32(d[0])<<12 | int32(d[1])<<4 | int32(d[2])>>4
	adcT := int32(d[3])<<12 | int32(d[4])<<4 | int32(d[5])>>4
	if adcT == skipped {
		return Reading{}, errors.New("temperature measurement skipped")
	}
	r := Reading{Humidity: nan()}
	var tFine float64
	r.Temperature, tFine = c.cal.temperature(adcT)
	if adcP == skipped {
		r.Pressure = nan()
	} else {
		r.Pressure = c.cal.pressure(adcP, tFine) / 100
	}
	if c.humidity {
		adcH := int32(d[6])<<8 | int32(d[7])
		if adcH != 0x8000 {
			r.Humidity = c.cal.humidityRH(adcH, tFine)
		}
	}
	return r, nil
}

// temperature returns °C and t_fine, which the other two formulas need.
func (k calib) temperature(adc int32) (float64, float64) {
	a := float64(adc)
	v1 := (a/16384.0 - float64(k.T1)/1024.0) * float64(k.T2)
	d := a/131072.0 - float64(k.T1)/8192.0
	v2 := d * d * float64(k.T3)
	tFine := v1 + v2
	return tFine / 5120.0, tFine
}

// pressure returns Pa.
func (k calib) pressure(adc int32, tFine float64) float64 {
	v1 := tFine/2.0 - 64000.0
	v2 := v1 * v1 * float64(k.P6) / 32768.0
	v2 = v2 + v1*float64(k.P5)*2.0
	v2 = v2/4.0 + float64(k.P4)*65536.0
	v1 = (float64(k.P3)*v1*v1/524288.0 + float64(k.P2)*v1) / 524288.0
	v1 = (1.0 + v1/32768.0) * float64(k.P1)
	if v1 == 0 {
		return nan() // avoid dividing by zero
	}
	p := 1048576.0 - float64(adc)
	p = (p - v2/4096.0) * 6250.0 / v1
	v1 = float64(k.P9) * p * p / 2147483648.0
	v2 = p * float64(k.P8) / 32768.0
	return p + (v1+v2+float64(k.P7))/16.0
}

// humidityRH returns %RH, clamped to 0..100.
func (k calib) humidityRH(adc int32, tFine float64) float64 {
	h := tFine - 76800.0
	h = (float64(adc) - (float64(k.H4)*64.0 + float64(k.H5)/16384.0*h)) *
		(float64(k.H2) / 65536.0 * (1.0 + float64(k.H6)/67108864.0*h*(1.0+float64(k.H3)/67108864.0*h)))
	h = h * (1.0 - float64(k.H1)*h/524288.0)
	return min(max(h, 0), 100)
}

// Package sht3xd reads Sensirion SHT30, SHT31 and SHT35 temperature and humidity sensors over I2C
// (platform name as in ESPHome). Commands, timing, CRC and conversions: Sensirion SHT3x-DIS datasheet,
// sections 4.3, 4.4, 4.12 and 4.13.
package sht3xd

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/i2c"
)

func init() { core.RegisterPlatform(core.Sensor, "sht3xd", newSensor) }

// Single shot, high repeatability, clock stretching disabled; at most 15.5 ms.
var cmdMeasure = []byte{0x24, 0x00}

const measureTime = 20 * time.Millisecond

var sleep = time.Sleep

// crc8 is the datasheet's checksum: polynomial 0x31, initial value 0xFF, no reflection.
func crc8(b []byte) byte {
	c := byte(0xFF)
	for _, v := range b {
		c ^= v
		for i := 0; i < 8; i++ {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x31
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// measure returns °C and %RH.
func measure(dev i2c.Device) (float64, float64, error) {
	if err := dev.Tx(cmdMeasure, nil); err != nil {
		return 0, 0, err
	}
	sleep(measureTime)
	b := make([]byte, 6)
	if err := dev.Tx(nil, b); err != nil {
		return 0, 0, err
	}
	if crc8(b[0:2]) != b[2] || crc8(b[3:5]) != b[5] {
		return 0, 0, errors.New("checksum mismatch (noise on the bus?)")
	}
	st := float64(uint16(b[0])<<8 | uint16(b[1]))
	srh := float64(uint16(b[3])<<8 | uint16(b[4]))
	return -45 + 175*st/65535, 100 * srh / 65535, nil
}

type sensorConfig struct {
	Platform     string `yaml:"platform"`
	i2c.Config   `yaml:",inline"`
	core.Polling `yaml:",inline"`
	Temperature  *core.SensorConfig `yaml:"temperature"`
	Humidity     *core.SensorConfig `yaml:"humidity"`
}

func newSensor(s *core.Setup, n *yaml.Node) error {
	var c sensorConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	bus, addr, err := c.Resolve(0x44)
	if err != nil {
		return err
	}
	if c.Temperature == nil && c.Humidity == nil {
		return s.Errorf("give temperature, humidity or both")
	}
	if !i2c.Supported {
		_, err := i2c.Open(bus, addr)
		return err
	}
	var temp, hum *core.Entity
	if c.Temperature != nil {
		if temp, err = s.NewSensor(*c.Temperature, core.Info{Unit: "°C", DeviceClass: "temperature", StateClass: "measurement", AccuracyDecimals: 1}); err != nil {
			return err
		}
	}
	if c.Humidity != nil {
		if hum, err = s.NewSensor(*c.Humidity, core.Info{Unit: "%", DeviceClass: "humidity", StateClass: "measurement", AccuracyDecimals: 1}); err != nil {
			return err
		}
	}
	var dev i2c.Device
	var w core.WarnOnce
	s.Poll(c.Every(time.Minute), func(context.Context) {
		t, h := math.NaN(), math.NaN()
		err := func() error {
			if dev == nil {
				d, err := i2c.Open(bus, addr)
				if err != nil {
					return err
				}
				dev = d
			}
			var err error
			t, h, err = measure(dev)
			if err != nil {
				dev.Close()
				dev = nil
			}
			return err
		}()
		if err != nil {
			w.Warn(s.Log, "SHT3x read failed", "bus", i2c.Path(bus), "address", fmt.Sprintf("0x%02x", addr), "err", err)
			t, h = math.NaN(), math.NaN()
		} else {
			w.Clear()
		}
		if temp != nil {
			temp.PublishFloat(t)
		}
		if hum != nil {
			hum.PublishFloat(h)
		}
	})
	return nil
}

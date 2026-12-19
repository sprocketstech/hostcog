// Package bme280 reads Bosch BME280 (temperature, pressure, humidity) and BMP280 (temperature,
// pressure) sensors over I2C. The chip is identified by its ID register.
package bme280

import (
	"context"
	"fmt"
	"math"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/i2c"
)

func init() { core.RegisterPlatform(core.Sensor, "bme280", newSensor) }

type sensorConfig struct {
	Platform     string `yaml:"platform"`
	i2c.Config   `yaml:",inline"`
	core.Polling `yaml:",inline"`
	Temperature  *core.SensorConfig `yaml:"temperature"`
	Pressure     *core.SensorConfig `yaml:"pressure"`
	Humidity     *core.SensorConfig `yaml:"humidity"`
}

func nan() float64 { return math.NaN() }

func newSensor(s *core.Setup, n *yaml.Node) error {
	var c sensorConfig
	if err := config.Decode(n, &c); err != nil {
		return err
	}
	bus, addr, err := c.Resolve(0x76)
	if err != nil {
		return err
	}
	if c.Temperature == nil && c.Pressure == nil && c.Humidity == nil {
		return s.Errorf("give at least one of temperature, pressure, humidity")
	}
	if !i2c.Supported {
		_, err := i2c.Open(bus, addr)
		return err
	}
	add := func(sc *core.SensorConfig, def core.Info) (*core.Entity, error) {
		if sc == nil {
			return nil, nil
		}
		def.StateClass, def.AccuracyDecimals = "measurement", 1
		return s.NewSensor(*sc, def)
	}
	temp, err := add(c.Temperature, core.Info{Unit: "°C", DeviceClass: "temperature"})
	if err != nil {
		return err
	}
	press, err := add(c.Pressure, core.Info{Unit: "hPa", DeviceClass: "atmospheric_pressure"})
	if err != nil {
		return err
	}
	hum, err := add(c.Humidity, core.Info{Unit: "%", DeviceClass: "humidity"})
	if err != nil {
		return err
	}
	publish := func(e *core.Entity, v float64) {
		if e != nil {
			e.PublishFloat(v) // NaN publishes as unknown
		}
	}
	var ch *chip
	var w core.WarnOnce
	s.Poll(c.Every(time.Minute), func(context.Context) {
		r, err := func() (Reading, error) {
			if ch == nil {
				dev, err := i2c.Open(bus, addr)
				if err != nil {
					return Reading{}, err
				}
				nc := &chip{dev: dev}
				if err := nc.init(); err != nil {
					dev.Close()
					return Reading{}, err
				}
				ch = nc
				if !ch.humidity && hum != nil {
					s.Log.Warn("this is a BMP280, which has no humidity sensor", "entity", hum.Info().ID)
				}
			}
			r, err := ch.measure()
			if err != nil {
				ch.dev.Close()
				ch = nil // identify and calibrate again next time: it may have been swapped
			}
			return r, err
		}()
		if err != nil {
			w.Warn(s.Log, "BME280 read failed", "bus", i2c.Path(bus), "address", fmt.Sprintf("0x%02x", addr), "err", err)
			r = Reading{Temperature: nan(), Pressure: nan(), Humidity: nan()}
		} else {
			w.Clear()
		}
		publish(temp, r.Temperature)
		publish(press, r.Pressure)
		publish(hum, r.Humidity)
	})
	return nil
}

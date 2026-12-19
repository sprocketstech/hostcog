// Package i2c talks to I2C chips through Linux's i2c-dev driver (/dev/i2c-N). On a Raspberry Pi the
// header bus is 1 (pins 3 and 5); enable it with `dtparam=i2c_arm=on` or raspi-config.
package i2c

import (
	"fmt"
	"sync"
)

// Device is one chip on a bus.
type Device interface {
	// Tx writes w, then reads len(r) bytes into r, holding the bus so that no other chip's transfer
	// comes in between. Either may be empty.
	Tx(w, r []byte) error
	Close() error
}

// Config is the bus and address options every I2C platform takes.
type Config struct {
	Bus     *int `yaml:"bus"`     // default 1, the Raspberry Pi header bus
	Address *int `yaml:"address"` // 7-bit; written 0x76
}

// Resolve returns the bus (default 1) and the address (default def), checking the address.
func (c Config) Resolve(def int) (bus, addr int, err error) {
	bus, addr = 1, def
	if c.Bus != nil {
		bus = *c.Bus
	}
	if c.Address != nil {
		addr = *c.Address
	}
	if bus < 0 {
		return 0, 0, fmt.Errorf("bus %d: must be 0 or more", bus)
	}
	if addr < 0x03 || addr > 0x77 {
		return 0, 0, fmt.Errorf("address 0x%02x: 7-bit addresses run from 0x03 to 0x77", addr)
	}
	return bus, addr, nil
}

// Path is the device file of a bus.
func Path(bus int) string { return fmt.Sprintf("/dev/i2c-%d", bus) }

var (
	locksMu sync.Mutex
	locks   = map[int]*sync.Mutex{}
)

// busLock serializes the transfers of every device on one bus in this process.
func busLock(bus int) *sync.Mutex {
	locksMu.Lock()
	defer locksMu.Unlock()
	if locks[bus] == nil {
		locks[bus] = &sync.Mutex{}
	}
	return locks[bus]
}

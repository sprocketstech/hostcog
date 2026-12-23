//go:build !linux

package i2c

import (
	"fmt"
	"runtime"
)

// Open fails: hostcog reaches I2C through Linux's i2c-dev.
func Open(bus, addr int) (Device, error) {
	return nil, fmt.Errorf("i2c needs Linux (/dev/i2c-N); this is %s", runtime.GOOS)
}

// Supported reports whether this system can open I2C buses.
const Supported = false

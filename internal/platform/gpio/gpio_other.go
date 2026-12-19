//go:build !linux

package gpio

import (
	"fmt"
	"runtime"

	"sprockets.tech/hostcog/internal/core"
)

func setupInput(*core.Setup, *core.Entity, inputConfig) error {
	return fmt.Errorf("gpio needs Linux (the GPIO character device); this is %s", runtime.GOOS)
}

func setupOutput(*core.Setup, *core.Entity, outputConfig) error {
	return fmt.Errorf("gpio needs Linux (the GPIO character device); this is %s", runtime.GOOS)
}

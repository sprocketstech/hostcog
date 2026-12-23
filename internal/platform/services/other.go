//go:build !linux && !windows

package services

import (
	"fmt"
	"runtime"
)

func newManager() (manager, error) {
	return nil, fmt.Errorf("the service platform isn't available on %s yet (Linux with systemd, Windows)", runtime.GOOS)
}

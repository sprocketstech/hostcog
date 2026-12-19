//go:build !windows

package app

import (
	"os"
	"strings"
)

// platformModel reads the board model (Raspberry Pi and other device-tree boards) or the DMI product.
func platformModel() string {
	for _, p := range []string{"/proc/device-tree/model", "/sys/class/dmi/id/product_name"} {
		if b, err := os.ReadFile(p); err == nil {
			if s := strings.TrimSpace(strings.Trim(string(b), "\x00")); s != "" && !strings.EqualFold(s, "To Be Filled By O.E.M.") {
				return s
			}
		}
	}
	return ""
}

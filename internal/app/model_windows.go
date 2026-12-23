package app

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// platformModel reads the system product name the BIOS reports.
func platformModel() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	s, _, err := k.GetStringValue("SystemProductName")
	if err != nil {
		return ""
	}
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, "To Be Filled By O.E.M.") || strings.EqualFold(s, "System Product Name") {
		return ""
	}
	return s
}

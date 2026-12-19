package system

import (
	"context"
	"fmt"
	"net"
	"strings"
)

// ipAddress returns the first IPv4 address of the named interface, or of the interface the default
// route uses.
func ipAddress(_ context.Context, iface string) (string, error) {
	if iface == "" {
		// The local end of a UDP "connection" is the address the default route uses; nothing is sent.
		c, err := net.Dial("udp4", "192.0.2.1:9")
		if err == nil {
			defer c.Close()
			return c.LocalAddr().(*net.UDPAddr).IP.String(), nil
		}
	}
	ifs, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	var names []string
	for _, i := range ifs {
		names = append(names, i.Name)
		if (iface != "" && i.Name != iface) || i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				return ipn.IP.String(), nil
			}
		}
	}
	if iface != "" {
		return "", fmt.Errorf("no IPv4 address on %q (interfaces: %s)", iface, strings.Join(names, ", "))
	}
	return "", fmt.Errorf("no IPv4 address")
}

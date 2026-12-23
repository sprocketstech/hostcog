package esphomeapi

import (
	"fmt"
	"net"
	"runtime"
	"strings"

	"github.com/grandcat/zeroconf"
)

// announce advertises _esphomelib._tcp with the TXT records Home Assistant's ESPHome discovery reads.
func (s *Server) announce() (stop func(), err error) {
	d := s.device
	txt := []string{
		"friendly_name=" + d.FriendlyName,
		"version=" + d.Version,
		"mac=" + d.MACPlain(),
		"platform=" + runtime.GOOS,
		"board=" + d.Model,
		"network=ethernet",
		"project_name=" + d.Project,
		"project_version=" + d.Version,
	}
	if s.psk != nil {
		txt = append(txt, "api_encryption=Noise_NNpsk0_25519_ChaChaPoly_SHA256")
	}
	ifaces, err := mdnsInterfaces(s.cfg.MDNSInterfaces)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, i := range ifaces {
		names = append(names, i.Name)
	}
	srv, err := zeroconf.Register(d.Name, "_esphomelib._tcp", "local.", s.cfg.Port, txt, ifaces)
	if err != nil {
		return nil, err
	}
	if names == nil {
		names = []string{"all"}
	}
	s.log.Info("announced over mDNS", "name", d.Name+"._esphomelib._tcp.local", "interfaces", strings.Join(names, ","))
	return srv.Shutdown, nil
}

// mdnsInterfaces picks the interfaces to announce on: the configured names, or else the one the default
// route uses. Announcing on every interface would also publish addresses of virtual adapters (Hyper-V,
// WSL, Docker) that Home Assistant can't reach. nil means all interfaces.
func mdnsInterfaces(names []string) ([]net.Interface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	if len(names) == 1 && names[0] == "all" {
		return nil, nil
	}
	if len(names) > 0 {
		var out []net.Interface
		for _, n := range names {
			found := false
			for _, i := range all {
				if i.Name == n {
					out, found = append(out, i), true
				}
			}
			if !found {
				var have []string
				for _, i := range all {
					have = append(have, i.Name)
				}
				return nil, fmt.Errorf("mdns_interfaces: no interface %q (have: %s)", n, strings.Join(have, ", "))
			}
		}
		return out, nil
	}
	c, err := net.Dial("udp4", "192.0.2.1:9") // nothing is sent; this only picks the route
	if err != nil {
		return nil, nil
	}
	local := c.LocalAddr().(*net.UDPAddr).IP
	c.Close()
	for _, i := range all {
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.Equal(local) {
				return []net.Interface{i}, nil
			}
		}
	}
	return nil, nil
}

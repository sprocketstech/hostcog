// Package service installs hostcog as a system service: a Windows service, a systemd unit, or a
// launchd daemon.
package service

import "flag"

// Name is the service's name on every system.
const Name = "hostcog"

// Options adjust an installation.
type Options struct {
	User string // Linux: run as this user instead of root
}

// ServiceConfigArg finds -c in the arguments the service manager passed.
func ServiceConfigArg(args []string, def string) string {
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	path := fs.String("c", def, "")
	_ = fs.Parse(args)
	return *path
}

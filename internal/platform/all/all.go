// Package all links every built-in platform into the binary.
package all

import (
	_ "sprockets.tech/hostcog/internal/platform/bme280"
	_ "sprockets.tech/hostcog/internal/platform/command"
	_ "sprockets.tech/hostcog/internal/platform/gpio"
	_ "sprockets.tech/hostcog/internal/platform/netcheck"
	_ "sprockets.tech/hostcog/internal/platform/onewire"
	_ "sprockets.tech/hostcog/internal/platform/power"
	_ "sprockets.tech/hostcog/internal/platform/process"
	_ "sprockets.tech/hostcog/internal/platform/raspberrypi"
	_ "sprockets.tech/hostcog/internal/platform/services"
	_ "sprockets.tech/hostcog/internal/platform/sht3xd"
	_ "sprockets.tech/hostcog/internal/platform/system"
)

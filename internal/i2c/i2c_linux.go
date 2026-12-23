package i2c

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

const ioctlSlave = 0x0703 // I2C_SLAVE, linux/i2c-dev.h

type device struct {
	f    *os.File
	bus  int
	addr int
}

// Open opens the chip at addr on /dev/i2c-<bus>.
func Open(bus, addr int) (Device, error) {
	f, err := os.OpenFile(Path(bus), os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("%w (is I2C enabled, and is the user in the i2c group?)", err)
	}
	if err := unix.IoctlSetInt(int(f.Fd()), ioctlSlave, addr); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: set address 0x%02x: %w (is a kernel driver using it?)", Path(bus), addr, err)
	}
	return &device{f: f, bus: bus, addr: addr}, nil
}

func (d *device) Tx(w, r []byte) error {
	l := busLock(d.bus)
	l.Lock()
	defer l.Unlock()
	if len(w) > 0 {
		if _, err := d.f.Write(w); err != nil {
			return d.wrap(err)
		}
	}
	if len(r) > 0 {
		if _, err := d.f.Read(r); err != nil {
			return d.wrap(err)
		}
	}
	return nil
}

func (d *device) wrap(err error) error {
	return fmt.Errorf("%s 0x%02x: %w (nothing answering at this address?)", Path(d.bus), d.addr, err)
}

func (d *device) Close() error { return d.f.Close() }

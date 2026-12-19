//go:build windows

package services

import (
	"context"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

type scm struct{}

func newManager() (manager, error) { return scm{}, nil }

// open asks only for the rights needed, so reading a service's state works without administrator
// rights. (mgr.Connect asks for full access.)
func open(name string, access uint32) (*mgr.Service, func(), error) {
	h, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, nil, fmt.Errorf("service manager: %w", err)
	}
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		windows.CloseServiceHandle(h)
		return nil, nil, err
	}
	sh, err := windows.OpenService(h, p, access)
	if err != nil {
		windows.CloseServiceHandle(h)
		if err == windows.ERROR_SERVICE_DOES_NOT_EXIST {
			return nil, nil, fmt.Errorf("no service %q (use the service name, not the display name)", name)
		}
		return nil, nil, fmt.Errorf("service %q: %w", name, err)
	}
	s := &mgr.Service{Name: name, Handle: sh}
	return s, func() { s.Close(); windows.CloseServiceHandle(h) }, nil
}

func (scm) running(_ context.Context, name string) (bool, error) {
	s, closeFn, err := open(name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false, err
	}
	defer closeFn()
	st, err := s.Query()
	if err != nil {
		return false, err
	}
	return st.State == svc.Running, nil
}

func (scm) start(ctx context.Context, name string) error {
	s, closeFn, err := open(name, windows.SERVICE_START|windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := s.Start(); err != nil && err != windows.ERROR_SERVICE_ALREADY_RUNNING {
		return fmt.Errorf("start %s: %w", name, err)
	}
	return wait(ctx, s, svc.Running)
}

func (scm) stop(ctx context.Context, name string) error {
	s, closeFn, err := open(name, windows.SERVICE_STOP|windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return err
	}
	defer closeFn()
	if _, err := s.Control(svc.Stop); err != nil && err != windows.ERROR_SERVICE_NOT_ACTIVE {
		return fmt.Errorf("stop %s: %w", name, err)
	}
	return wait(ctx, s, svc.Stopped)
}

func wait(ctx context.Context, s *mgr.Service, want svc.State) error {
	for {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not reach the wanted state in time", s.Name)
		case <-time.After(300 * time.Millisecond):
		}
	}
}

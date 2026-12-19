package core

import (
	"errors"
	"log/slog"
	"sync"
)

// ErrRestart is returned by the agent when something asked it to restart. The service manager starts
// it again (systemd Restart=always, Windows service recovery).
var ErrRestart = errors.New("restart requested")

var (
	stopMu sync.Mutex
	stopFn func(restart bool)
)

// SetStopper is called by the app with the function that stops the agent.
func SetStopper(fn func(restart bool)) {
	stopMu.Lock()
	stopFn = fn
	stopMu.Unlock()
}

// RequestStop stops the agent; with restart it exits so the service manager starts it again.
func RequestStop(restart bool) {
	stopMu.Lock()
	fn := stopFn
	stopMu.Unlock()
	if fn != nil {
		fn(restart)
	}
}

// WarnOnce logs a failure the first time it happens and stays quiet until Clear: polled reads that keep
// failing would otherwise repeat the same warning at every interval.
type WarnOnce struct {
	mu     sync.Mutex
	warned bool
}

// Warn logs at warning level unless it already did since the last Clear.
func (w *WarnOnce) Warn(log *slog.Logger, msg string, args ...any) {
	w.mu.Lock()
	first := !w.warned
	w.warned = true
	w.mu.Unlock()
	if first {
		log.Warn(msg, args...)
	}
}

// Clear re-arms the warning after a success.
func (w *WarnOnce) Clear() {
	w.mu.Lock()
	w.warned = false
	w.mu.Unlock()
}

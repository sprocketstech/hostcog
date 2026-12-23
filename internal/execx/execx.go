// Package execx runs configured commands with a timeout and no console window.
package execx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"sprockets.tech/hostcog/internal/config"
)

// Result is what a command produced.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int // -1 when the command could not start or was killed
}

// Run runs c, killing it after timeout. err is set only when the command could not run or timed out;
// a non-zero exit is reported in ExitCode.
func Run(ctx context.Context, c config.Command, timeout time.Duration) (Result, error) {
	return RunEnv(ctx, c, timeout, nil)
}

// RunEnv is Run with extra environment variables ("NAME=value") added to hostcog's own.
func RunEnv(ctx context.Context, c config.Command, timeout time.Duration, env []string) (Result, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := Command(ctx, c, env)
	var out, errb bytes.Buffer
	cmd.Stdout = &limitWriter{b: &out, n: 64 << 10}
	cmd.Stderr = &limitWriter{b: &errb, n: 16 << 10}
	err := cmd.Run()
	res := Result{Stdout: out.String(), Stderr: strings.TrimSpace(errb.String()), ExitCode: -1}
	if ctx.Err() == context.DeadlineExceeded {
		return res, errors.New("timed out after " + timeout.String())
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
		res.ExitCode = 0
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
	default:
		return res, err
	}
	return res, nil
}

// Command prepares c to run (through the shell for a string), with extra environment variables and no
// console window. The caller wires up its input and output and starts it; ctx ending kills it.
func Command(ctx context.Context, c config.Command, env []string) *exec.Cmd {
	var cmd *exec.Cmd
	if c.Shell {
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(ctx, "cmd.exe", "/C", c.Args[0])
		} else {
			cmd = exec.CommandContext(ctx, "/bin/sh", "-c", c.Args[0])
		}
	} else {
		cmd = exec.CommandContext(ctx, c.Args[0], c.Args[1:]...)
	}
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	hideWindow(cmd)
	return cmd
}

// limitWriter keeps the first n bytes and discards the rest.
type limitWriter struct {
	b *bytes.Buffer
	n int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if room := w.n - w.b.Len(); room > 0 {
		if len(p) > room {
			w.b.Write(p[:room])
		} else {
			w.b.Write(p)
		}
	}
	return len(p), nil
}

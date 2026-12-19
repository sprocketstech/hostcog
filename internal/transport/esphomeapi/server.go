// Package esphomeapi serves hostcog's entities over the ESPHome native API, so Home Assistant adopts
// the machine like an ESPHome device: discovered over mDNS, no broker, optional Noise encryption.
package esphomeapi

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/config"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/logging"
)

func init() { core.RegisterTransport("esphome_api", newServer) }

type serverConfig struct {
	core.TransportConfig `yaml:",inline"`
	Port                 int      `yaml:"port"`
	Address              string   `yaml:"address"`
	MDNS                 *bool    `yaml:"mdns"`
	MDNSInterfaces       []string `yaml:"mdns_interfaces"`
	Encryption           *struct {
		Key string `yaml:"key"`
	} `yaml:"encryption"`
	MaxConnections int `yaml:"max_connections"`
}

// Server is the esphome_api transport.
type Server struct {
	cfg    serverConfig
	psk    []byte
	view   *core.View
	device core.Device
	log    *slog.Logger
	logs   *logging.Hub
	conns  atomic.Int32
}

func newServer(s *core.TransportSetup, n *yaml.Node) (core.Transport, error) {
	var c serverConfig
	if err := config.Decode(n, &c); err != nil {
		return nil, s.Errorf("%v", err)
	}
	if c.Port == 0 {
		c.Port = 6053
	}
	if c.MaxConnections == 0 {
		c.MaxConnections = 8
	}
	srv := &Server{cfg: c, view: s.View, device: s.Device, log: s.Log, logs: s.Logs}
	if c.Encryption != nil {
		psk, err := base64.StdEncoding.DecodeString(c.Encryption.Key)
		if err != nil || len(psk) != 32 {
			return nil, s.Errorf("encryption.key must be 32 bytes in base64 (make one with `hostcog keygen`)")
		}
		srv.psk = psk
	} else if c.Control.Enabled {
		return nil, s.Errorf("control needs encryption: add `encryption: {key: ...}` (make a key with `hostcog keygen`), or set control: false")
	}
	return srv, nil
}

// Run implements core.Transport.
func (s *Server) Run(ctx context.Context) error {
	addr := net.JoinHostPort(s.cfg.Address, strconv.Itoa(s.cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.log.Info("listening", "address", addr, "encrypted", s.psk != nil)
	if s.cfg.MDNS == nil || *s.cfg.MDNS {
		stop, err := s.announce()
		if err != nil {
			s.log.Warn("mDNS announcement failed; add the device in Home Assistant by address", "err", err)
		} else {
			defer stop()
		}
	}
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		if int(s.conns.Load()) >= s.cfg.MaxConnections {
			s.log.Warn("too many connections; refusing", "remote", nc.RemoteAddr())
			nc.Close()
			continue
		}
		s.conns.Add(1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer s.conns.Add(-1)
			c := &conn{srv: s, nc: nc, log: s.log.With("remote", nc.RemoteAddr().String())}
			c.serve(ctx)
		}()
	}
}

// --- connection ---

const (
	readTimeout = 3 * time.Minute // clients ping every 20 s or so
	queueSize   = 1024
)

type outMsg struct {
	typ     uint16
	payload []byte
}

type conn struct {
	srv *Server
	nc  net.Conn
	fr  framer
	log *slog.Logger

	out       chan outMsg
	closeOnce sync.Once
	done      chan struct{}

	mu     sync.Mutex
	cancel []func()
	client string
}

func (c *conn) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		c.nc.Close()
	})
}

func (c *conn) serve(ctx context.Context) {
	defer c.close()
	c.done = make(chan struct{})
	c.out = make(chan outMsg, queueSize)
	stop := context.AfterFunc(ctx, c.close)
	defer stop()
	defer func() {
		c.mu.Lock()
		for _, f := range c.cancel {
			f()
		}
		c.mu.Unlock()
	}()

	_ = c.nc.SetReadDeadline(time.Now().Add(30 * time.Second))
	r := bufio.NewReader(c.nc)
	first, err := r.Peek(1)
	if err != nil {
		return
	}
	switch {
	case first[0] == 0x01 && c.srv.psk != nil:
		fr, err := noiseHandshake(c.nc, r, c.srv.psk, c.srv.device.Name, c.srv.device.MACPlain())
		if err != nil {
			c.log.Warn("encrypted handshake failed", "err", err)
			return
		}
		c.fr = fr
	case first[0] == 0x00 && c.srv.psk == nil:
		c.fr = &plainFramer{r: r, w: c.nc}
	case first[0] == 0x00:
		// The client speaks plaintext; tell it encryption is required, in the encrypted framing.
		_ = writeNoiseFrame(c.nc, append([]byte{0x01}, "Bad indicator byte"...))
		c.log.Warn("refused a plaintext client: this transport requires encryption")
		return
	default:
		c.log.Warn("refused an encrypted client: this transport has no encryption key")
		return
	}

	go c.writer()
	authed := false
	for {
		_ = c.nc.SetReadDeadline(time.Now().Add(readTimeout))
		typ, payload, err := c.fr.read()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				c.log.Debug("connection closed", "err", err)
			}
			return
		}
		if !authed && typ != msgHelloRequest {
			c.log.Warn("message before hello; closing", "type", typ)
			return
		}
		if typ == msgHelloRequest {
			authed = true
		}
		if quit := c.handle(ctx, typ, payload); quit {
			return
		}
	}
}

func (c *conn) writer() {
	for {
		select {
		case <-c.done:
			return
		case m := <-c.out:
			_ = c.nc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if err := c.fr.write(m.typ, m.payload); err != nil {
				c.log.Debug("write failed", "err", err)
				c.close()
				return
			}
		}
	}
}

// send queues a message. A client that falls far behind is dropped rather than slowing everything.
func (c *conn) send(typ uint16, payload []byte) {
	select {
	case <-c.done:
	case c.out <- outMsg{typ, payload}:
	default:
		c.log.Warn("client is not keeping up; closing the connection")
		c.close()
	}
}

func (c *conn) handle(ctx context.Context, typ uint16, payload []byte) (quit bool) {
	switch typ {
	case msgHelloRequest:
		_ = decode(payload, func(f field) {
			if f.num == 1 {
				c.client = string(f.bytes)
			}
		})
		c.log.Info("client connected", "client", c.client)
		var e enc
		e.u32(1, apiVersionMajor)
		e.u32(2, apiVersionMinor)
		e.str(3, "hostcog "+c.srv.device.Version)
		e.str(4, c.srv.device.Name)
		c.send(msgHelloResponse, e.b)
	case msgAuthenticationRequest:
		c.send(msgAuthenticationResponse, nil) // passwords are gone from ESPHome; accept
	case msgDisconnectRequest:
		c.send(msgDisconnectResponse, nil)
		// Let the writer flush the reply before closing.
		time.AfterFunc(100*time.Millisecond, c.close)
	case msgDisconnectResponse:
		return true
	case msgPingRequest:
		c.send(msgPingResponse, nil)
	case msgPingResponse:
	case msgDeviceInfoRequest:
		c.send(msgDeviceInfoResponse, c.deviceInfo())
	case msgListEntitiesRequest:
		for _, e := range c.srv.view.Entities() {
			if t, p, ok := c.listEntity(e); ok {
				c.send(t, p)
			}
		}
		c.send(msgListEntitiesDoneResponse, nil)
	case msgSubscribeStatesRequest:
		c.subscribeStates()
	case msgSubscribeLogsRequest:
		var level uint64 = logInfo
		_ = decode(payload, func(f field) {
			if f.num == 1 {
				level = f.v
			}
		})
		c.subscribeLogs(level)
	case msgSwitchCommandRequest:
		var key uint32
		var state bool
		_ = decode(payload, func(f field) {
			switch f.num {
			case 1:
				key = uint32(f.v)
			case 2:
				state = f.v != 0
			}
		})
		c.command(ctx, key, core.Command{Bool: state})
	case msgButtonCommandRequest:
		var key uint32
		_ = decode(payload, func(f field) {
			if f.num == 1 {
				key = uint32(f.v)
			}
		})
		c.command(ctx, key, core.Command{})
	case msgNumberCommandRequest:
		var key uint32
		var v float32
		_ = decode(payload, func(f field) {
			switch f.num {
			case 1:
				key = uint32(f.v)
			case 2:
				v = math.Float32frombits(uint32(f.v))
			}
		})
		c.command(ctx, key, core.Command{Float: float64(v)})
	case msgSelectCommandRequest:
		var key uint32
		var v string
		_ = decode(payload, func(f field) {
			switch f.num {
			case 1:
				key = uint32(f.v)
			case 2:
				v = string(f.bytes)
			}
		})
		c.command(ctx, key, core.Command{Text: v})
	case msgDeviceCapabilitiesRequest:
		c.send(msgDeviceCapabilitiesResponse, nil) // no proxies, no voice
	case msgSubscribeHomeassistantServices, msgSubscribeHomeAssistantStates, msgGetTimeResponse:
		// hostcog doesn't call Home Assistant actions or read its states.
	default:
		c.log.Debug("ignoring message", "type", typ)
	}
	return false
}

func (c *conn) deviceInfo() []byte {
	d := c.srv.device
	var e enc
	e.str(2, d.Name)
	e.str(3, d.MAC)
	e.str(4, d.Version)
	e.str(5, buildTime)
	e.str(6, d.Model)
	e.str(8, d.Project)
	e.str(9, d.Version)
	e.str(12, d.Manufacturer)
	e.str(13, d.FriendlyName)
	e.str(16, d.Area)
	e.boolean(19, c.srv.psk != nil)
	return e.b
}

var buildTime = time.Now().UTC().Format("Jan 02 2006, 15:04:05")

func (c *conn) listEntity(ent *core.Entity) (uint16, []byte, bool) {
	i := ent.Info()
	var e enc
	e.str(1, i.ObjectID)
	e.fixed32(2, ent.Key())
	e.str(3, i.Name)
	switch i.Domain {
	case core.BinarySensor:
		e.str(5, i.DeviceClass)
		e.boolean(7, i.DisabledByDefault)
		e.str(8, i.Icon)
		e.u32(9, entityCategory(i.EntityCategory))
		return msgListEntitiesBinarySensorResponse, e.b, true
	case core.Sensor:
		e.str(5, i.Icon)
		e.str(6, i.Unit)
		e.i32(7, int32(i.AccuracyDecimals))
		e.boolean(8, i.ForceUpdate)
		e.str(9, i.DeviceClass)
		e.u32(10, stateClass(i.StateClass))
		e.boolean(12, i.DisabledByDefault)
		e.u32(13, entityCategory(i.EntityCategory))
		return msgListEntitiesSensorResponse, e.b, true
	case core.Switch:
		e.str(5, i.Icon)
		e.boolean(6, i.AssumedState)
		e.boolean(7, i.DisabledByDefault)
		e.u32(8, entityCategory(i.EntityCategory))
		e.str(9, i.DeviceClass)
		return msgListEntitiesSwitchResponse, e.b, true
	case core.TextSensor:
		e.str(5, i.Icon)
		e.boolean(6, i.DisabledByDefault)
		e.u32(7, entityCategory(i.EntityCategory))
		e.str(8, i.DeviceClass)
		return msgListEntitiesTextSensorResponse, e.b, true
	case core.Button:
		e.str(5, i.Icon)
		e.boolean(6, i.DisabledByDefault)
		e.u32(7, entityCategory(i.EntityCategory))
		e.str(8, i.DeviceClass)
		return msgListEntitiesButtonResponse, e.b, true
	case core.Number:
		e.str(5, i.Icon)
		e.float(6, float32(i.Min))
		e.float(7, float32(i.Max))
		e.float(8, float32(i.Step))
		e.boolean(9, i.DisabledByDefault)
		e.u32(10, entityCategory(i.EntityCategory))
		e.str(11, i.Unit)
		e.u32(12, numberMode(i.Mode))
		e.str(13, i.DeviceClass)
		return msgListEntitiesNumberResponse, e.b, true
	case core.Select:
		e.str(5, i.Icon)
		e.strs(6, i.Options)
		e.boolean(7, i.DisabledByDefault)
		e.u32(8, entityCategory(i.EntityCategory))
		return msgListEntitiesSelectResponse, e.b, true
	}
	return 0, nil, false
}

func stateMessage(ent *core.Entity, s core.State) (uint16, []byte, bool) {
	var e enc
	e.fixed32(1, ent.Key())
	switch ent.Info().Domain {
	case core.Sensor:
		v := float32(s.Float)
		if s.Missing {
			v = float32(math.NaN())
		}
		e.float(2, v)
		e.boolean(3, s.Missing)
		return msgSensorStateResponse, e.b, true
	case core.BinarySensor:
		e.boolean(2, s.Bool && !s.Missing)
		e.boolean(3, s.Missing)
		return msgBinarySensorStateResponse, e.b, true
	case core.Switch:
		e.boolean(2, s.Bool && !s.Missing)
		e.boolean(4, s.Missing) // field 4 here, not 3
		return msgSwitchStateResponse, e.b, true
	case core.TextSensor:
		if !s.Missing {
			e.str(2, truncate(s.Text, 255))
		}
		e.boolean(3, s.Missing)
		return msgTextSensorStateResponse, e.b, true
	case core.Number:
		v := float32(s.Float)
		if s.Missing {
			v = float32(math.NaN())
		}
		e.float(2, v)
		e.boolean(3, s.Missing)
		return msgNumberStateResponse, e.b, true
	case core.Select:
		if !s.Missing {
			e.str(2, s.Text)
		}
		e.boolean(3, s.Missing)
		return msgSelectStateResponse, e.b, true
	}
	return 0, nil, false
}

func (c *conn) subscribeStates() {
	cancel := c.srv.view.Subscribe(func(ent *core.Entity, s core.State) {
		if t, p, ok := stateMessage(ent, s); ok {
			c.send(t, p)
		}
	})
	c.mu.Lock()
	c.cancel = append(c.cancel, cancel)
	c.mu.Unlock()
	for _, ent := range c.srv.view.Entities() {
		s, ok := ent.State()
		if !ok {
			s = core.State{Missing: true}
		}
		if t, p, ok := stateMessage(ent, s); ok {
			c.send(t, p)
		}
	}
}

func (c *conn) subscribeLogs(level uint64) {
	if level == logNone {
		return
	}
	var min slog.Level
	switch {
	case level >= logDebug:
		min = slog.LevelDebug
	case level >= logInfo:
		min = slog.LevelInfo
	case level == logWarn:
		min = slog.LevelWarn
	default:
		min = slog.LevelError
	}
	limit := c.fr.maxPayload() - 16
	cancel := c.srv.logs.Subscribe(min, func(l logging.Line) {
		var e enc
		lv := uint32(logInfo)
		switch {
		case l.Level >= slog.LevelError:
			lv = logError
		case l.Level >= slog.LevelWarn:
			lv = logWarn
		case l.Level < slog.LevelInfo:
			lv = logDebug
		}
		e.u32(1, lv)
		e.bytes(3, []byte(truncate(l.Text, limit)))
		c.send(msgSubscribeLogsResponse, e.b)
	})
	c.mu.Lock()
	c.cancel = append(c.cancel, cancel)
	c.mu.Unlock()
}

func (c *conn) command(ctx context.Context, key uint32, cmd core.Command) {
	ent := c.srv.view.ByKey(key)
	if ent == nil {
		c.log.Warn("command for an unknown entity", "key", fmt.Sprintf("0x%08x", key))
		return
	}
	// Commands can take a while (a service starting); don't hold up the connection.
	go func() { _ = c.srv.view.Command(ctx, ent, cmd) }()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

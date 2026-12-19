package esphomeapi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/flynn/noise"
	"go.yaml.in/yaml/v3"
	"sprockets.tech/hostcog/internal/core"
	"sprockets.tech/hostcog/internal/logging"
)

// testClient speaks the client side of the protocol, plaintext or Noise, like aioesphomeapi.
type testClient struct {
	t   *testing.T
	nc  net.Conn
	r   *bufio.Reader
	enc *noise.CipherState
	dec *noise.CipherState
}

func (c *testClient) send(typ uint16, payload []byte) {
	if c.enc == nil {
		b := []byte{0}
		b = binary.AppendUvarint(b, uint64(len(payload)))
		b = binary.AppendUvarint(b, uint64(typ))
		_, _ = c.nc.Write(append(b, payload...))
		return
	}
	pt := binary.BigEndian.AppendUint16(nil, typ)
	pt = binary.BigEndian.AppendUint16(pt, uint16(len(payload)))
	ct, err := c.enc.Encrypt(nil, nil, append(pt, payload...))
	if err != nil {
		c.t.Fatal(err)
	}
	_ = writeNoiseFrame(c.nc, ct)
}

func (c *testClient) recv() (uint16, []byte) {
	c.t.Helper()
	_ = c.nc.SetReadDeadline(time.Now().Add(5 * time.Second))
	if c.enc == nil {
		f := &plainFramer{r: c.r}
		typ, p, err := f.read()
		if err != nil {
			c.t.Fatal(err)
		}
		return typ, p
	}
	frame, err := readNoiseFrame(c.r)
	if err != nil {
		c.t.Fatal(err)
	}
	pt, err := c.dec.Decrypt(nil, nil, frame)
	if err != nil {
		c.t.Fatal(err)
	}
	return binary.BigEndian.Uint16(pt), pt[4:]
}

// expect reads until a message of the wanted type arrives.
func (c *testClient) expect(typ uint16) []byte {
	c.t.Helper()
	for i := 0; i < 100; i++ {
		got, p := c.recv()
		if got == typ {
			return p
		}
	}
	c.t.Fatalf("no message of type %d", typ)
	return nil
}

func dial(t *testing.T, port int, psk []byte) *testClient {
	t.Helper()
	nc := dialRaw(t, port)
	c := &testClient{t: t, nc: nc, r: bufio.NewReader(nc)}
	if psk == nil {
		return c
	}
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite: noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256),
		Pattern:     noise.HandshakeNN, Initiator: true, Prologue: noisePrologue,
		PresharedKey: psk, PresharedKeyPlacement: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	msg, _, _, err := hs.WriteMessage(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = writeNoiseFrame(nc, nil)
	_ = writeNoiseFrame(nc, append([]byte{0}, msg...))
	hello, err := readNoiseFrame(c.r)
	if err != nil {
		t.Fatal(err)
	}
	if want := "\x01test-host\x00026b8a3c0001\x00"; string(hello) != want {
		t.Fatalf("server hello %q; want %q", hello, want)
	}
	reply, err := readNoiseFrame(c.r)
	if err != nil {
		t.Fatal(err)
	}
	if reply[0] != 0 {
		t.Fatalf("handshake refused: %q", reply[1:])
	}
	_, c.enc, c.dec, err = hs.ReadMessage(nil, reply[1:])
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// dialRaw connects, retrying while the server starts.
func dialRaw(t *testing.T, port int) net.Conn {
	t.Helper()
	var nc net.Conn
	var err error
	for i := 0; i < 100; i++ {
		if nc, err = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			t.Cleanup(func() { nc.Close() })
			return nc
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(err)
	return nil
}

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

type fixture struct {
	reg   *core.Registry
	temp  *core.Entity
	pump  *core.Entity
	pumpC chan bool
	port  int
}

func start(t *testing.T, cfg string) *fixture {
	t.Helper()
	logs := logging.NewHub(io.Discard, slog.LevelInfo)
	log := logs.Logger()
	reg := core.NewRegistry()
	var runners []func(context.Context)
	f := &fixture{reg: reg, pumpC: make(chan bool, 4), port: freePort(t)}
	var err error
	f.temp, err = core.NewSetup(reg, log, core.Sensor, "x", 1, &runners).NewSensor(
		core.SensorConfig{EntityConfig: core.EntityConfig{Name: "Water temp"}},
		core.Info{Unit: "°C", AccuracyDecimals: 1, StateClass: "measurement", DeviceClass: "temperature"})
	if err != nil {
		t.Fatal(err)
	}
	f.pump, err = core.NewSetup(reg, log, core.Switch, "x", 1, &runners).NewEntity(core.EntityConfig{Name: "Pump"}, core.Info{})
	if err != nil {
		t.Fatal(err)
	}
	f.pump.OnCommand(func(_ context.Context, c core.Command) error {
		f.pumpC <- c.Bool
		f.pump.PublishBool(c.Bool)
		return nil
	})
	f.temp.PublishFloat(21.5)

	var n yaml.Node
	if err := yaml.Unmarshal([]byte(fmt.Sprintf("platform: esphome_api\nport: %d\nmdns: false\n%s", f.port, cfg)), &n); err != nil {
		t.Fatal(err)
	}
	var common core.TransportConfig
	_ = n.Content[0].Decode(&common)
	s := &core.TransportSetup{
		ID: "ha", View: core.NewView(reg, "ha", common.Control, log), Log: log, Logs: logs,
		Device: core.Device{Name: "test-host", FriendlyName: "Test", MAC: "02:6B:8A:3C:00:01", Version: "0.0.0", Project: "p"},
	}
	tr, err := newServer(s, n.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = tr.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return f
}

func session(t *testing.T, f *fixture, c *testClient) {
	var e enc
	e.str(1, "test")
	e.u32(2, 1)
	e.u32(3, 10)
	c.send(msgHelloRequest, e.b)
	p := c.expect(msgHelloResponse)
	var major, minor uint64
	var name string
	_ = decode(p, func(f field) {
		switch f.num {
		case 1:
			major = f.v
		case 2:
			minor = f.v
		case 4:
			name = string(f.bytes)
		}
	})
	if major != 1 || minor != apiVersionMinor || name != "test-host" {
		t.Fatalf("hello: %d.%d %q", major, minor, name)
	}

	c.send(msgDeviceInfoRequest, nil)
	var mac string
	_ = decode(c.expect(msgDeviceInfoResponse), func(f field) {
		if f.num == 3 {
			mac = string(f.bytes)
		}
	})
	if mac != "02:6B:8A:3C:00:01" {
		t.Errorf("device mac %q", mac)
	}

	c.send(msgListEntitiesRequest, nil)
	var sensorKey uint32
	var unit string
	_ = decode(c.expect(msgListEntitiesSensorResponse), func(f field) {
		switch f.num {
		case 2:
			sensorKey = uint32(f.v)
		case 6:
			unit = string(f.bytes)
		}
	})
	if sensorKey != f.temp.Key() || unit != "°C" {
		t.Errorf("sensor key %x unit %q", sensorKey, unit)
	}
	c.expect(msgListEntitiesSwitchResponse)
	c.expect(msgListEntitiesDoneResponse)

	c.send(msgSubscribeStatesRequest, nil)
	var temp float32
	_ = decode(c.expect(msgSensorStateResponse), func(f field) {
		if f.num == 2 {
			temp = math.Float32frombits(uint32(f.v))
		}
	})
	if temp != 21.5 {
		t.Errorf("temp %v", temp)
	}
	c.expect(msgSwitchStateResponse) // initial (missing) state

	f.temp.PublishFloat(22)
	_ = decode(c.expect(msgSensorStateResponse), func(f field) {
		if f.num == 2 {
			temp = math.Float32frombits(uint32(f.v))
		}
	})
	if temp != 22 {
		t.Errorf("update %v", temp)
	}

	c.send(msgPingRequest, nil)
	c.expect(msgPingResponse)
}

func TestNoiseSessionAndControl(t *testing.T) {
	psk := make([]byte, 32)
	for i := range psk {
		psk[i] = byte(i)
	}
	f := start(t, "control: true\nencryption:\n  key: "+base64.StdEncoding.EncodeToString(psk)+"\n")
	c := dial(t, f.port, psk)
	session(t, f, c)

	var e enc
	e.fixed32(1, f.pump.Key())
	e.boolean(2, true)
	c.send(msgSwitchCommandRequest, e.b)
	select {
	case v := <-f.pumpC:
		if !v {
			t.Error("pump command off; want on")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("switch command not delivered")
	}
	var on bool
	_ = decode(c.expect(msgSwitchStateResponse), func(f field) {
		if f.num == 2 {
			on = f.v != 0
		}
	})
	if !on {
		t.Error("pump state not reported on")
	}
}

func TestPlaintextReadOnly(t *testing.T) {
	f := start(t, "")
	c := dial(t, f.port, nil)
	session(t, f, c)
	var e enc
	e.fixed32(1, f.pump.Key())
	e.boolean(2, true)
	c.send(msgSwitchCommandRequest, e.b)
	select {
	case <-f.pumpC:
		t.Fatal("read-only transport delivered a command")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestWrongKeyRefused(t *testing.T) {
	psk := make([]byte, 32)
	f := start(t, "encryption:\n  key: "+base64.StdEncoding.EncodeToString(psk)+"\n")
	other := make([]byte, 32)
	other[0] = 1
	nc := dialRaw(t, f.port)
	hs, _ := noise.NewHandshakeState(noise.Config{
		CipherSuite: noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256),
		Pattern:     noise.HandshakeNN, Initiator: true, Prologue: noisePrologue, PresharedKey: other,
	})
	msg, _, _, _ := hs.WriteMessage(nil, nil)
	_ = writeNoiseFrame(nc, nil)
	_ = writeNoiseFrame(nc, append([]byte{0}, msg...))
	r := bufio.NewReader(nc)
	_ = nc.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := readNoiseFrame(r); err != nil { // server hello
		t.Fatal(err)
	}
	reply, err := readNoiseFrame(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(reply) != "\x01Handshake MAC failure" {
		t.Errorf("reply %q", reply)
	}
}

func TestControlNeedsEncryption(t *testing.T) {
	var n yaml.Node
	_ = yaml.Unmarshal([]byte("platform: esphome_api\ncontrol: true\n"), &n)
	s := &core.TransportSetup{ID: "ha", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var common core.TransportConfig
	_ = n.Content[0].Decode(&common)
	s.View = core.NewView(core.NewRegistry(), "ha", common.Control, s.Log)
	if _, err := newServer(s, n.Content[0]); err == nil {
		t.Error("control without encryption accepted")
	}
}

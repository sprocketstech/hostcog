package esphomeapi

// Framing of the ESPHome native API, server side.
//
// Plaintext: each message is 0x00, varint length, varint type, payload.
//
// Noise (Noise_NNpsk0_25519_ChaChaPoly_SHA256, prologue "NoiseAPIInit\0\0"): each frame is 0x01, a
// 16-bit big-endian length, then the frame. The client opens with an empty frame (its hello) and a frame
// holding 0x00 + the first handshake message. The server answers with a hello frame (0x01, its name, NUL,
// its MAC, NUL) and a frame holding 0x00 + the second handshake message, or 0x01 + an error text. After
// the handshake each frame is encrypted; its plaintext is a 16-bit type, a 16-bit length and the payload.
// This follows aioesphomeapi's client (aioesphomeapi/_frame_helper/noise.py, plain_text.py).

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"

	"github.com/flynn/noise"
)

const (
	maxPlainFrame = 1 << 20
	maxNoiseFrame = 0xFFFF
	noiseOverhead = 16 // ChaChaPoly tag
)

var noisePrologue = []byte("NoiseAPIInit\x00\x00")

// errEncryptionMismatch reports a client using the other protocol (plaintext vs encrypted).
var errEncryptionMismatch = errors.New("client and server disagree on encryption")

type framer interface {
	read() (typ uint16, payload []byte, err error)
	write(typ uint16, payload []byte) error
	maxPayload() int
}

// --- plaintext ---

type plainFramer struct {
	r *bufio.Reader
	w io.Writer
}

func (f *plainFramer) read() (uint16, []byte, error) {
	pre, err := f.r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	if pre != 0x00 {
		return 0, nil, fmt.Errorf("bad preamble 0x%02x", pre)
	}
	length, err := binary.ReadUvarint(f.r)
	if err != nil {
		return 0, nil, err
	}
	typ, err := binary.ReadUvarint(f.r)
	if err != nil {
		return 0, nil, err
	}
	if length > maxPlainFrame || typ > 0xFFFF {
		return 0, nil, fmt.Errorf("frame too large (%d bytes, type %d)", length, typ)
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(f.r, buf); err != nil {
		return 0, nil, err
	}
	return uint16(typ), buf, nil
}

func (f *plainFramer) write(typ uint16, payload []byte) error {
	b := make([]byte, 0, len(payload)+8)
	b = append(b, 0x00)
	b = binary.AppendUvarint(b, uint64(len(payload)))
	b = binary.AppendUvarint(b, uint64(typ))
	b = append(b, payload...)
	_, err := f.w.Write(b)
	return err
}

func (f *plainFramer) maxPayload() int { return maxPlainFrame }

// --- noise ---

type noiseFramer struct {
	r       *bufio.Reader
	w       io.Writer
	decrypt *noise.CipherState
	encrypt *noise.CipherState
}

func readNoiseFrame(r *bufio.Reader) ([]byte, error) {
	var hdr [3]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	if hdr[0] != 0x01 {
		return nil, fmt.Errorf("bad noise preamble 0x%02x", hdr[0])
	}
	buf := make([]byte, int(hdr[1])<<8|int(hdr[2]))
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func writeNoiseFrame(w io.Writer, data []byte) error {
	if len(data) > maxNoiseFrame {
		return fmt.Errorf("frame too large (%d bytes)", len(data))
	}
	b := make([]byte, 0, len(data)+3)
	b = append(b, 0x01, byte(len(data)>>8), byte(len(data)))
	b = append(b, data...)
	_, err := w.Write(b)
	return err
}

// noiseHandshake runs the server side of the handshake. name and mac go in the server hello.
func noiseHandshake(nc net.Conn, r *bufio.Reader, psk []byte, name, mac string) (*noiseFramer, error) {
	// Client hello: an empty frame (its content is ignored, as ESPHome does).
	if _, err := readNoiseFrame(r); err != nil {
		return nil, fmt.Errorf("client hello: %w", err)
	}
	hello := append([]byte{0x01}, name...)
	hello = append(hello, 0)
	hello = append(hello, mac...)
	hello = append(hello, 0)
	if err := writeNoiseFrame(nc, hello); err != nil {
		return nil, err
	}

	msg, err := readNoiseFrame(r)
	if err != nil {
		return nil, fmt.Errorf("client handshake: %w", err)
	}
	if len(msg) == 0 || msg[0] != 0x00 {
		_ = writeNoiseFrame(nc, append([]byte{0x01}, "Bad handshake frame"...))
		return nil, errors.New("bad handshake frame")
	}
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:           noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256),
		Pattern:               noise.HandshakeNN,
		Initiator:             false,
		Prologue:              noisePrologue,
		PresharedKey:          psk,
		PresharedKeyPlacement: 0,
	})
	if err != nil {
		return nil, err
	}
	if _, _, _, err := hs.ReadMessage(nil, msg[1:]); err != nil {
		// aioesphomeapi reports this exact text as "Invalid encryption key".
		_ = writeNoiseFrame(nc, append([]byte{0x01}, "Handshake MAC failure"...))
		return nil, fmt.Errorf("handshake failed (wrong encryption key?): %w", err)
	}
	reply, toServer, toClient, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return nil, err
	}
	if toServer == nil || toClient == nil {
		return nil, errors.New("handshake did not complete")
	}
	if err := writeNoiseFrame(nc, append([]byte{0x00}, reply...)); err != nil {
		return nil, err
	}
	// flynn/noise: the first CipherState carries initiator-to-responder traffic.
	return &noiseFramer{r: r, w: nc, decrypt: toServer, encrypt: toClient}, nil
}

func (f *noiseFramer) read() (uint16, []byte, error) {
	frame, err := readNoiseFrame(f.r)
	if err != nil {
		return 0, nil, err
	}
	pt, err := f.decrypt.Decrypt(nil, nil, frame)
	if err != nil {
		return 0, nil, fmt.Errorf("decrypt: %w", err)
	}
	if len(pt) < 4 {
		return 0, nil, errors.New("decrypted frame too short")
	}
	typ := binary.BigEndian.Uint16(pt[0:2])
	n := int(binary.BigEndian.Uint16(pt[2:4]))
	if n > len(pt)-4 {
		return 0, nil, errors.New("frame length mismatch")
	}
	return typ, pt[4 : 4+n], nil
}

func (f *noiseFramer) write(typ uint16, payload []byte) error {
	if len(payload) > f.maxPayload() {
		return fmt.Errorf("message too large (%d bytes)", len(payload))
	}
	pt := make([]byte, 4, 4+len(payload))
	binary.BigEndian.PutUint16(pt[0:2], typ)
	binary.BigEndian.PutUint16(pt[2:4], uint16(len(payload)))
	pt = append(pt, payload...)
	ct, err := f.encrypt.Encrypt(nil, nil, pt)
	if err != nil {
		return err
	}
	return writeNoiseFrame(f.w, ct)
}

func (f *noiseFramer) maxPayload() int { return maxNoiseFrame - noiseOverhead - 4 }

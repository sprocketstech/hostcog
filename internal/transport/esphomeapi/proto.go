package esphomeapi

// The messages hostcog speaks, encoded by hand with protowire. Field numbers and message IDs are from
// ESPHome's esphome/components/api/api.proto (dev branch, December 2026). Only what hostcog needs is
// here; unknown fields of incoming messages are skipped, as protobuf requires.

import (
	"errors"
	"math"

	"google.golang.org/protobuf/encoding/protowire"
)

// Message type IDs (api.proto `option (id)`).
const (
	msgHelloRequest                     = 1
	msgHelloResponse                    = 2
	msgAuthenticationRequest            = 3
	msgAuthenticationResponse           = 4
	msgDisconnectRequest                = 5
	msgDisconnectResponse               = 6
	msgPingRequest                      = 7
	msgPingResponse                     = 8
	msgDeviceInfoRequest                = 9
	msgDeviceInfoResponse               = 10
	msgListEntitiesRequest              = 11
	msgListEntitiesBinarySensorResponse = 12
	msgListEntitiesSensorResponse       = 16
	msgListEntitiesSwitchResponse       = 17
	msgListEntitiesTextSensorResponse   = 18
	msgListEntitiesDoneResponse         = 19
	msgSubscribeStatesRequest           = 20
	msgBinarySensorStateResponse        = 21
	msgSensorStateResponse              = 25
	msgSwitchStateResponse              = 26
	msgTextSensorStateResponse          = 27
	msgSubscribeLogsRequest             = 28
	msgSubscribeLogsResponse            = 29
	msgSwitchCommandRequest             = 33
	msgSubscribeHomeassistantServices   = 34
	msgGetTimeResponse                  = 37
	msgSubscribeHomeAssistantStates     = 38
	msgListEntitiesNumberResponse       = 49
	msgNumberStateResponse              = 50
	msgNumberCommandRequest             = 51
	msgListEntitiesSelectResponse       = 52
	msgSelectStateResponse              = 53
	msgSelectCommandRequest             = 54
	msgListEntitiesButtonResponse       = 61
	msgButtonCommandRequest             = 62
	msgDeviceCapabilitiesRequest        = 149
	msgDeviceCapabilitiesResponse       = 150
)

// API version hostcog reports. 1.14 lets clients fill in object_id themselves; hostcog still sends it.
const (
	apiVersionMajor = 1
	apiVersionMinor = 14
)

// enc builds a message. Zero values are left out, as proto3 does.
type enc struct{ b []byte }

func (e *enc) str(n protowire.Number, s string) {
	if s == "" {
		return
	}
	e.b = protowire.AppendTag(e.b, n, protowire.BytesType)
	e.b = protowire.AppendString(e.b, s)
}

func (e *enc) bytes(n protowire.Number, s []byte) {
	if len(s) == 0 {
		return
	}
	e.b = protowire.AppendTag(e.b, n, protowire.BytesType)
	e.b = protowire.AppendBytes(e.b, s)
}

func (e *enc) boolean(n protowire.Number, v bool) {
	if !v {
		return
	}
	e.b = protowire.AppendTag(e.b, n, protowire.VarintType)
	e.b = protowire.AppendVarint(e.b, 1)
}

func (e *enc) u32(n protowire.Number, v uint32) {
	if v == 0 {
		return
	}
	e.b = protowire.AppendTag(e.b, n, protowire.VarintType)
	e.b = protowire.AppendVarint(e.b, uint64(v))
}

// i32 encodes an int32 the protobuf way: negative values sign-extend to 64 bits.
func (e *enc) i32(n protowire.Number, v int32) {
	if v == 0 {
		return
	}
	e.b = protowire.AppendTag(e.b, n, protowire.VarintType)
	e.b = protowire.AppendVarint(e.b, uint64(int64(v)))
}

// strs encodes a repeated string field.
func (e *enc) strs(n protowire.Number, ss []string) {
	for _, s := range ss {
		e.b = protowire.AppendTag(e.b, n, protowire.BytesType)
		e.b = protowire.AppendString(e.b, s)
	}
}

// fixed32 is always written: ESPHome marks keys (force) = true.
func (e *enc) fixed32(n protowire.Number, v uint32) {
	e.b = protowire.AppendTag(e.b, n, protowire.Fixed32Type)
	e.b = protowire.AppendFixed32(e.b, v)
}

func (e *enc) float(n protowire.Number, v float32) {
	if v == 0 && !math.Signbit(float64(v)) {
		return
	}
	e.b = protowire.AppendTag(e.b, n, protowire.Fixed32Type)
	e.b = protowire.AppendFixed32(e.b, math.Float32bits(v))
}

// field is one decoded field of an incoming message.
type field struct {
	num   protowire.Number
	typ   protowire.Type
	v     uint64 // varint and fixed values
	bytes []byte // length-delimited values
}

var errBadMessage = errors.New("malformed protobuf message")

// decode calls fn for each field of a message.
func decode(b []byte, fn func(f field)) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return errBadMessage
		}
		b = b[n:]
		f := field{num: num, typ: typ}
		switch typ {
		case protowire.VarintType:
			f.v, n = protowire.ConsumeVarint(b)
		case protowire.Fixed32Type:
			var v uint32
			v, n = protowire.ConsumeFixed32(b)
			f.v = uint64(v)
		case protowire.Fixed64Type:
			f.v, n = protowire.ConsumeFixed64(b)
		case protowire.BytesType:
			f.bytes, n = protowire.ConsumeBytes(b)
		default:
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			return errBadMessage
		}
		b = b[n:]
		fn(f)
	}
	return nil
}

// Enum values from api.proto.
func entityCategory(c string) uint32 {
	switch c {
	case "config":
		return 1
	case "diagnostic":
		return 2
	}
	return 0
}

func numberMode(m string) uint32 {
	switch m {
	case "box":
		return 1
	case "slider":
		return 2
	}
	return 0
}

func stateClass(c string) uint32 {
	switch c {
	case "measurement":
		return 1
	case "total_increasing":
		return 2
	case "total":
		return 3
	}
	return 0
}

// ESPHome log levels: NONE 0, ERROR 1, WARN 2, INFO 3, CONFIG 4, DEBUG 5, VERBOSE 6, VERY_VERBOSE 7.
const (
	logNone  = 0
	logError = 1
	logWarn  = 2
	logInfo  = 3
	logDebug = 5
)

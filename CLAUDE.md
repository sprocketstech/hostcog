# hostcog — notes for Claude

Go agent that exposes a computer's sensors and controls to Home Assistant (ESPHome native API), MQTT and
Prometheus, configured in ESPHome-style YAML. User docs are in README.md.

## Layout

| Path | |
|------|-|
| `cmd/hostcog` | CLI: run, validate, keygen, platforms, service install/uninstall |
| `internal/config` | YAML loading, `!secret`/`!env`, strict decoding (`config.Decode` refuses unknown keys), durations, commands |
| `internal/core` | Entities, registry, per-transport `View` (exposure + control policy + audit log), platform/transport registries |
| `internal/app` | Builds an agent from a config and runs it; stable MAC from the machine ID |
| `internal/platform/*` | Platforms, registered from `init()`; linked in by `internal/platform/all` |
| `internal/plugin` | External plugin processes (JSON lines over stdio, protocol in `docs/plugins.md`) and the `plugin` platform of every domain |
| `internal/i2c` | `/dev/i2c-N` access (Linux), one lock per bus; drivers take the `i2c.Device` interface so they test against fakes |
| `internal/transport/*` | `esphomeapi`, `mqtt`, `prometheus` |
| `internal/service` | Windows service, systemd unit, launchd plist |

## Rules

- Transports reach entities only through `core.View`; never call platform code from a transport.
  Control checks live in `View.Command`.
- Platforms open hardware in `Run`/`Poll`, not at setup, so `hostcog validate` has no side effects.
- A platform that only works on some systems keeps its config parsing portable and puts the system
  calls behind build tags (`gpio_linux.go` / `gpio_other.go`).
- Polled reads that fail: publish missing and log once (`core.WarnOnce`), not at every interval.
- ESPHome API: message IDs and field numbers come from `esphome/components/api/api.proto`; cite the
  field when adding one. Framing follows `aioesphomeapi/_frame_helper/{noise,plain_text}.py`.
  `SwitchStateResponse.missing_state` is field 4, unlike the other state messages.
- Never add a transport message that runs arbitrary commands. Plugins serve only entities the config
  declares, and their commands pass `View.Command` like any other. Protocol changes: keep version 1
  readers working (new message types are ignored), or raise `plugin.Protocol` and say so in the docs.
- Chip drivers cite the datasheet section for registers, timing and formulas, and test against the
  datasheet's worked example where it has one (`bme280`: BMP280 example; `sht3xd`: CRC example).

## Checks

```sh
go vet ./... && go test ./...
CGO_ENABLED=1 go test -race ./internal/...          # needs gcc
GOOS=linux GOARCH=arm64 go build ./cmd/hostcog      # and linux/arm (GOARM 6, 7), darwin
python tools/e2e/esphome_client.py HOST --key KEY   # against a running agent, with aioesphomeapi
```

Not covered by tests: GPIO, 1-Wire, and I2C sensors on real hardware (the I2C error paths were run on a
Pi 4); Home Assistant itself (aioesphomeapi is
the library it uses); service install on each system; Windows power actions.

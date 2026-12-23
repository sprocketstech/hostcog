# hostcog

Monitor and control a computer from Home Assistant, configured in YAML the way ESPHome devices are.
One binary for Linux (including Raspberry Pi), Windows and macOS.

- **Home Assistant adopts it like an ESPHome device**: it speaks ESPHome's native API, announces itself
  over mDNS, needs no broker, and encrypts the connection (Noise, as ESPHome does).
- **Or MQTT** with Home Assistant discovery, for machines Home Assistant can't reach directly, and
  **Prometheus** for metrics. Run any combination.
- **Control is opt-in, per transport, per entity.** Only commands written in the configuration ever run.
- **Raspberry Pi**: GPIO inputs and outputs, 1-Wire temperature sensors, under-voltage and throttling
  flags, SoC temperature.

```yaml
hostcog:
  name: office-pc

transports:
  - platform: esphome_api
    encryption:
      key: !secret api_key
    control: true

sensor:
  - platform: cpu
    name: CPU load
  - platform: disk
    name: C drive free
    path: 'C:\'
    type: free

button:
  - platform: power
    name: Reboot
    action: reboot
```

More in [examples/](examples/): a Raspberry Pi, a Windows PC, a Linux server on MQTT.

## Install

Download the binary for your system (or [build it](#building)), then:

```sh
hostcog keygen                         # an encryption key for esphome_api; put it in secrets.yaml
hostcog validate -c hostcog.yaml       # check the configuration, list the entities
hostcog run -c hostcog.yaml            # run in the foreground
sudo hostcog service install -c /etc/hostcog/hostcog.yaml   # or install as a service (Linux/macOS)
```

| System | Default config | Service |
|--------|----------------|---------|
| Linux | `/etc/hostcog/hostcog.yaml` | systemd unit `hostcog.service`, restarts on failure. `-user NAME` runs it as that user, with the `gpio`, `i2c` and `spi` groups |
| Windows | `C:\ProgramData\hostcog\hostcog.yaml` | Windows service `hostcog` (LocalSystem, delayed automatic start, restarts on failure). Install from an administrator prompt |
| macOS | `/etc/hostcog/hostcog.yaml` | launchd daemon `tech.sprockets.hostcog` |

`hostcog service uninstall` removes it. `hostcog platforms` lists what's available on the system.

### Home Assistant

With `esphome_api` and mDNS on (the default), Home Assistant shows the machine under
*Settings → Devices & services → Discovered*. Add it and paste the encryption key. Without mDNS, add the
ESPHome integration by hand with the machine's address and port 6053.

### Raspberry Pi

Use `hostcog-linux-arm64` on a 64-bit OS, `hostcog-linux-armv7` on a 32-bit OS (Pi 2 and later),
`hostcog-linux-armv6` on a Pi 1 or Zero.

```sh
sudo install hostcog-linux-arm64 /usr/local/bin/hostcog
sudo mkdir -p /etc/hostcog && sudo cp raspberry-pi.yaml /etc/hostcog/hostcog.yaml
sudo hostcog service install -user pi        # GPIO needs the gpio group, which the unit adds
```

- **GPIO**: name pins by their header names (`pin: 17` or `pin: GPIO17`). hostcog finds the line by
  name, so the same configuration works on the Pi 5, whose header is on a different GPIO chip.
- **I2C**: enable it with `sudo raspi-config nonint do_i2c 0` (or `dtparam=i2c_arm=on` in
  `/boot/firmware/config.txt`) and reboot. Sensors go on bus 1: SDA on pin 3, SCL on pin 5. The unit adds
  the `i2c` group. Several sensors can share the bus; hostcog keeps their transfers apart.

  ```yaml
  sensor:
    - platform: bme280
      address: 0x76            # 0x77 when SDO is tied high
      update_interval: 30s
      temperature:
        name: Room temperature
      pressure:
        name: Room pressure
      humidity:
        name: Room humidity
  ```
- **1-Wire**: add `dtoverlay=w1-gpio` to `/boot/firmware/config.txt` (data on GPIO4) and reboot.
- **Throttling**: read from sysfs where the kernel offers it, otherwise from `vcgencmd`.
- Running as root is needed only for `power` buttons and `service` switches, unless polkit or sudoers
  grant the user those rights.

## Configuration

A configuration has these sections: `hostcog`, `logger`, `transports`, `plugins`, and one per entity domain:
`sensor`, `binary_sensor`, `text_sensor`, `switch`, `button`, `number`, `select`. `!secret name` reads `secrets.yaml` next to
the file; `!env VAR` (or `!env VAR:-default`) reads an environment variable. Durations are written
`500ms`, `10s`, `5min`, `1h`.

```yaml
hostcog:
  name: garage-pi          # required: lower case, digits, dashes, at most 31
  friendly_name: Garage Pi
  area: Garage
  mac: 02:11:22:33:44:55   # optional; by default derived from the machine ID, so it stays stable
logger:
  level: info              # debug, info, warn, error
  file: /var/log/hostcog.log   # default: standard error
```

### Options every entity takes

| Option | |
|--------|-|
| `platform` | required |
| `name` | required; unique within its domain. Home Assistant's entity ID is built from it, so keep it stable |
| `id` | defaults to the name in snake_case; unique across the file. Control lists refer to it |
| `icon`, `device_class`, `entity_category` (`config`, `diagnostic`), `disabled_by_default` | as in Home Assistant |
| `internal: true` | hidden from every transport |
| `transports: [ids]` | only these transports see it |
| `update_interval` | for polled platforms |

Sensors also take `unit_of_measurement`, `accuracy_decimals`, `state_class` (`measurement`, `total`,
`total_increasing`), `force_update`, and `filters`, applied in order:
`multiply`, `offset`, `round` (decimals), `delta` (drop changes smaller than this), `clamp_min`, `clamp_max`.

Numbers take `min_value` and `max_value` (both required), `step` (default 1), `unit_of_measurement` and
`mode` (`auto`, `box`, `slider`). Selects take `options`, the list of choices. hostcog refuses a value
outside the range or the options, whichever transport sent it.

### Platforms

| Domain | Platform | Options | Systems |
|--------|----------|---------|---------|
| sensor | `cpu` | | all |
| sensor | `memory` | `type`: `percent`, `used`, `available`, `total` (MiB), `swap_percent` | all |
| sensor | `disk` | `path` (required), `type`: `percent`, `used`, `free`, `total` (GiB) | all |
| sensor | `network` | `type`: `rx_rate`, `tx_rate` (kB/s), `rx_total`, `tx_total` (MiB); `interface` (default: all but loopback) | all |
| sensor | `load` | `period`: 1, 5, 15 | Linux, macOS |
| sensor | `uptime` | | all |
| sensor | `temperature` | `sensor_key` (default: the CPU or SoC sensor) | Linux, macOS; Windows only where WMI reports it |
| sensor | `processes` | | all |
| sensor | `onewire` | `address` (default: the only sensor on the bus) | Linux |
| sensor | `bme280` | `bus` (default 1), `address` (default `0x76`); `temperature`, `pressure`, `humidity`: each a sensor with its own `name`. Also reads the BMP280 (no humidity) | Linux |
| sensor | `sht3xd` | `bus` (default 1), `address` (default `0x44`); `temperature`, `humidity`. SHT30, SHT31, SHT35 | Linux |
| sensor | `command` | `command`, `timeout`: the first number in the output | all |
| binary_sensor | `service` | `service`: systemd unit or Windows service name | Linux, Windows |
| binary_sensor | `process` | `process`: program name | all |
| binary_sensor | `ping` | `host`, `timeout` (uses the system `ping`) | all |
| binary_sensor | `tcp` | `host`, `port`, `timeout` | all |
| binary_sensor | `gpio` | `pin`, `debounce` | Linux |
| binary_sensor | `raspberry_pi` | `flag`: `under_voltage`, `freq_capped`, `throttled`, `soft_temp_limit`; `since_boot` | Raspberry Pi |
| binary_sensor | `command` | `command`, `timeout`, `inverted`: on when the command exits 0 | all |
| text_sensor | `host_info` | `info`: `hostname`, `os`, `kernel`, `arch`, `boot_time`, `ip_address` (`interface`) | all |
| text_sensor | `command` | `command`, `timeout`: the output | all |
| switch | `service` | `service`: starts and stops it | Linux, Windows |
| switch | `gpio` | `pin`, `restore_mode`: `always_off` (default), `always_on` | Linux |
| switch | `command` | `turn_on`, `turn_off`, `state` (optional; on when it exits 0), `timeout` | all |
| button | `power` | `action`: `reboot`, `shutdown`, `sleep`, `hibernate`, `lock` | Linux, Windows, macOS |
| button | `restart` | restarts hostcog (through the service manager) | all |
| button | `command` | `command`, `timeout` | all |
| number | `command` | `set` (gets the value), `state` (optional; the first number in its output), `timeout` | all |
| select | `command` | `set` (gets the option), `state` (optional; its output, matched to an option), `timeout` | all |

A `command` is a string, run by the system shell (`/bin/sh -c`, `cmd.exe /C`), or a list, run directly:
`command: ["systemctl", "restart", "nginx"]`.

A number's or select's `set` command receives the value in two ways: `{value}` anywhere in the command
is replaced by it, and the environment variable `HOSTCOG_VALUE` holds it. Without a `state` command the
entity reports the last value set, and is unknown until then.

```yaml
number:
  - platform: command
    name: Volume
    min_value: 0
    max_value: 100
    step: 5
    unit_of_measurement: "%"
    set: amixer -q set Master {value}%
    state: amixer get Master | grep -o '[0-9]*%' | head -1
select:
  - platform: command
    name: Power profile
    options: [power-saver, balanced, performance]
    set: [powerprofilesctl, set, "{value}"]
    state: powerprofilesctl get
```

GPIO pins: `pin: 17`, `pin: GPIO17`, or

```yaml
pin:
  number: 17             # or name: GPIO17
  chip: gpiochip0        # optional
  mode: input_pullup     # input, input_pullup, input_pulldown; output, output_open_drain
  inverted: true
```

### Plugins

A plugin is a program in any language that serves entities hostcog has no platform for. It talks to
hostcog in JSON lines on its standard input and output; hostcog starts it, restarts it, and applies the
same control policy to it. The configuration still declares every entity, with `platform: plugin`.
See [docs/plugins.md](docs/plugins.md) for the protocol, and
[examples/plugins/demo.py](examples/plugins/demo.py) for a short plugin in Python that needs only the standard library.

```yaml
plugins:
  - id: weather
    command: [python3, /opt/hostcog/weather.py]
sensor:
  - platform: plugin
    plugin: weather
    key: outdoor_temp
    name: Outdoor temperature
    unit_of_measurement: °C
```

### Transports

Every transport takes `id` (default: its platform) and `control`: `false` (the default), `true`, or
`{allow: [ids]}` / `{deny: [ids]}`. Every command is logged with the transport and entity.

**`esphome_api`**: `port` (6053), `address` (listen address, default all), `encryption: {key}`,
`mdns` (true), `mdns_interfaces` (default: the interface of the default route; `[all]` for every one),
`max_connections` (8). Control requires encryption.

**`mqtt`**: `broker` (`tcp://`, `ssl://`, `ws://`, `wss://`), `username`, `password`, `client_id`,
`topic_prefix` (`hostcog/<name>`), `discovery` (true), `discovery_prefix` (`homeassistant`), `qos` (0 or 1),
`retain` (true), `ca_file`, `tls_insecure`. Topics: `<prefix>/status` (`online`/`offline`, last will),
`<prefix>/<domain>/<id>/state`, `<prefix>/<domain>/<id>/set` (`ON`/`OFF`, `PRESS`). A switch the
transport may not control is announced as a binary sensor. Don't send the same machine to one Home
Assistant over both `esphome_api` and `mqtt`: you'd get every entity twice.

**`prometheus`**: `listen` (`:9273`), `path` (`/metrics`). Read-only.

## Security

- Control is off unless a transport enables it, and `esphome_api` refuses control without encryption.
- Transports can only trigger what the configuration defines: there is no "run this command" message.
- Keep `secrets.yaml` readable only by the account hostcog runs as.
- On Windows the service runs as LocalSystem. It can't lock the screen, since services can't reach the
  desktop. Run `hostcog run` in the user's session for that.

## Building

Go 1.26 or later.

```sh
go test ./...
scripts/build.sh                 # or scripts\build.ps1: every target into dist/
scripts/build.sh linux/arm64     # one target
```

`tools/e2e/esphome_client.py` checks a running agent with aioesphomeapi, the library Home Assistant uses.

The ESPHome native API messages are encoded by hand (`internal/transport/esphomeapi/proto.go`). Message
IDs and field numbers come from ESPHome's `esphome/components/api/api.proto`; the Noise handshake
follows aioesphomeapi's client.

## License

MIT. See [LICENSE](LICENSE).

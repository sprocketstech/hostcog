# Plugins

A plugin is a program that serves entities to hostcog: a sensor hostcog has no platform for, a device
reached through a vendor library, anything you can script. Write it in any language. hostcog starts it,
restarts it if it exits, and passes its states and commands through every transport, with the same
control policy and logging as built-in entities.

The configuration stays the authority. It declares each plugin and every entity a plugin serves; a
plugin cannot add entities, and it only receives commands that passed the transport's control policy
and, for numbers and selects, the range or option check.

## Configuration

```yaml
plugins:
  - id: weather                         # lower case, digits, underscores
    command: [python3, /opt/hostcog/weather.py]   # a list runs directly; a string runs through the shell
    env: {API_URL: "https://example.invalid"}     # optional extra environment
    command_timeout: 10s                # how long hostcog waits for a command's result (default 10s)

sensor:
  - platform: plugin
    plugin: weather                     # which plugin serves it
    key: outdoor_temp                   # the plugin's name for it; default: the entity id
    name: Outdoor temperature
    unit_of_measurement: °C
    device_class: temperature
    config: {station: KBOS}             # passed to the plugin untouched
switch:
  - platform: plugin
    plugin: weather
    name: Radar heater
```

Every domain (`sensor`, `binary_sensor`, `text_sensor`, `switch`, `button`, `number`, `select`) has a
`plugin` platform. Each takes the options of its domain (filters for sensors, `min_value`/`max_value`
for numbers, `options` for selects) plus `plugin`, `key` and `config`. A plugin that serves no entity
is not started.

## Protocol (version 1)

Messages are JSON objects, one per line, UTF-8. hostcog writes to the plugin's standard input and reads
its standard output. Lines on standard error are logged as they are. Lines up to 1 MiB.

The environment holds `HOSTCOG_PLUGIN` (the plugin's id) and `HOSTCOG_PLUGIN_PROTOCOL` (`1`).

### hostcog to plugin

**hello**, once, first:

```json
{"type": "hello", "protocol": 1, "hostcog": "0.2.0", "plugin": "weather",
 "entities": [
   {"key": "outdoor_temp", "domain": "sensor", "id": "outdoor_temperature",
    "name": "Outdoor temperature", "unit": "°C", "config": {"station": "KBOS"}},
   {"key": "fan_speed", "domain": "number", "id": "fan_speed", "name": "Fan speed",
    "min": 0, "max": 100, "step": 5},
   {"key": "mode", "domain": "select", "id": "mode", "name": "Mode", "options": ["eco", "boost"]}
 ]}
```

**command**, whenever a transport sends one:

```json
{"type": "command", "id": 7, "key": "radar_heater", "value": true}
```

`value` is `true`/`false` for a switch, a number for a number, the option for a select, and `null` for a
button. Answer every command with a `result` carrying its `id`. Commands can arrive at any time,
including before the plugin has finished starting up; a plugin may handle them one at a time.

### plugin to hostcog

**state**, whenever a value changes (hostcog drops repeats):

```json
{"type": "state", "key": "outdoor_temp", "value": 21.4}
{"type": "state", "key": "outdoor_temp", "missing": true}
```

`value` is a number for sensors and numbers, `true`/`false` for binary sensors and switches, a string
for text sensors and selects (one of the options). `null` or `"missing": true` means unknown. Report
the state of a switch, number or select after carrying out a command: hostcog does not assume it.

**result**, once per command:

```json
{"type": "result", "id": 7}
{"type": "result", "id": 7, "error": "the heater did not respond"}
```

**log**:

```json
{"type": "log", "level": "warn", "message": "station KBOS did not answer"}
```

Levels: `debug`, `info`, `warn`, `error`.

hostcog ignores message types it doesn't know, so later versions can add some. It logs once per kind of
bad message (not JSON, unknown key, value of the wrong type) until the plugin restarts.

### Lifecycle

hostcog starts the plugin with the agent. When the agent stops, hostcog closes the plugin's standard
input; a plugin should exit when its input ends. hostcog kills it 3 s later if it hasn't. Prefer the
list form of `command`: a string runs through a shell, and a kill reaches only the shell. If it exits, its entities become
unknown, waiting commands fail, and hostcog starts it again after 1 s, doubling up to 1 minute while
it keeps failing.

## Example

[examples/plugins/demo.py](../examples/plugins/demo.py) serves a sensor, a switch and a select with
only the Python standard library; [examples/plugins/demo.yaml](../examples/plugins/demo.yaml) runs it.

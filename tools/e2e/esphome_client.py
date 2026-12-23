"""Check a running hostcog with aioesphomeapi, the client library Home Assistant uses.

    uv venv .venv && uv pip install --python .venv aioesphomeapi
    .venv/bin/python tools/e2e/esphome_client.py HOST [--port 6053] [--key KEY] [--press NAME] [--toggle NAME]
        [--number NAME=VALUE] [--select NAME=OPTION]

Prints the device, every entity and its state. --toggle turns a switch on and off again; --press presses
a button; --number and --select set a value and print the state that comes back. All need control
enabled on the transport.
"""
import argparse
import asyncio

from aioesphomeapi import APIClient, ButtonInfo, NumberInfo, SelectInfo, SwitchInfo


async def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("host")
    p.add_argument("--port", type=int, default=6053)
    p.add_argument("--key", help="esphome_api encryption key (base64)")
    p.add_argument("--toggle", help="name of a switch to turn on and off")
    p.add_argument("--press", help="name of a button to press")
    p.add_argument("--number", action="append", default=[], help="NAME=VALUE: set a number")
    p.add_argument("--select", action="append", default=[], help="NAME=OPTION: choose a select option")
    a = p.parse_args()

    cli = APIClient(a.host, a.port, None, noise_psk=a.key, client_info="hostcog-e2e")
    await cli.connect(login=True)
    info = await cli.device_info()
    print(f"{info.name} ({info.friendly_name}) mac {info.mac_address} model {info.model} "
          f"version {info.esphome_version} api {cli.api_version}")
    entities, _ = await cli.list_entities_services()
    states = {}
    cli.subscribe_states(lambda s: states.__setitem__(s.key, s))
    await asyncio.sleep(3)
    for e in entities:
        s = states.get(e.key)
        if s is None:
            shown = "-"
        elif getattr(s, "missing_state", False):
            shown = "unknown"
        else:
            shown = repr(s.state)
        unit = getattr(e, "unit_of_measurement", "")
        extra = ""
        if isinstance(e, NumberInfo):
            extra = f" [{e.min_value}..{e.max_value} step {e.step} mode {e.mode.name}]"
        elif isinstance(e, SelectInfo):
            extra = f" {e.options}"
        print(f"  {type(e).__name__.removesuffix('Info'):13} {e.name!r:30} {shown} {unit}{extra}")

    by_name = {e.name: e for e in entities}
    if a.toggle:
        sw = by_name[a.toggle]
        assert isinstance(sw, SwitchInfo), f"{a.toggle} is not a switch"
        for on in (True, False):
            cli.switch_command(sw.key, on)
            await asyncio.sleep(2)
            print(f"{a.toggle} -> {states[sw.key].state}")
    if a.press:
        btn = by_name[a.press]
        assert isinstance(btn, ButtonInfo), f"{a.press} is not a button"
        cli.button_command(btn.key)
        await asyncio.sleep(1)
        print(f"pressed {a.press}")
    for arg in a.number:
        name, value = arg.split("=", 1)
        num = by_name[name]
        assert isinstance(num, NumberInfo), f"{name} is not a number"
        cli.number_command(num.key, float(value))
        await asyncio.sleep(2)
        print(f"{name} = {value} -> {states[num.key].state}")
    for arg in a.select:
        name, option = arg.split("=", 1)
        sel = by_name[name]
        assert isinstance(sel, SelectInfo), f"{name} is not a select"
        cli.select_command(sel.key, option)
        await asyncio.sleep(2)
        print(f"{name} = {option} -> {states[sel.key].state!r}")
    await cli.disconnect()


if __name__ == "__main__":
    asyncio.run(main())

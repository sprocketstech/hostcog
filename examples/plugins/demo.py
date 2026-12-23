#!/usr/bin/env python3
"""A hostcog plugin: a counter sensor, a switch, and a select. Standard library only.

hostcog writes a hello line, then commands; this program answers on stdout. See docs/plugins.md.
"""
import json
import sys
import threading
import time

out_lock = threading.Lock()


def send(msg):
    with out_lock:
        sys.stdout.write(json.dumps(msg) + "\n")
        sys.stdout.flush()


def log(level, message):
    send({"type": "log", "level": level, "message": message})


def main():
    hello = json.loads(sys.stdin.readline())
    entities = {e["key"]: e for e in hello["entities"]}
    log("info", f"demo plugin serving {', '.join(entities)} for hostcog {hello['hostcog']}")

    state = {}
    for key, e in entities.items():
        if e["domain"] == "switch":
            state[key] = False
        elif e["domain"] == "select":
            state[key] = e["options"][0]
        elif e["domain"] == "number":
            state[key] = e["min"]
        if key in state:
            send({"type": "state", "key": key, "value": state[key]})

    def tick():
        # Every sensor counts up; its config may set the step.
        n = 0
        while True:
            for key, e in entities.items():
                if e["domain"] == "sensor":
                    send({"type": "state", "key": key, "value": n * e.get("config", {}).get("step", 1)})
            n += 1
            time.sleep(5)

    threading.Thread(target=tick, daemon=True).start()

    for line in sys.stdin:  # ends when hostcog stops
        cmd = json.loads(line)
        key = cmd["key"]
        if entities[key]["domain"] == "button":
            log("info", f"{key} pressed")
        else:
            state[key] = cmd["value"]
            send({"type": "state", "key": key, "value": cmd["value"]})
        send({"type": "result", "id": cmd["id"]})


if __name__ == "__main__":
    main()

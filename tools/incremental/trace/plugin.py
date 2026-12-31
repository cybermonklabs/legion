#!/usr/bin/env python3
"""The smallest plug-in: one unit runs `true`, the other reads a file, a folder and a variable."""
import json
import os
import subprocess
import sys

UNITS = {"true": ["true"], "reads": ["sh", "-c", "cat input && ls folder && echo $WORD && sleep 0.3"]}


def say(message):
    print(json.dumps(message), flush=True)


def mark(where, unit):
    try:
        os.stat(f"{os.environ['INCREMENTAL_MARK']}/{where}/{unit}")
    except OSError:
        pass


def answer(question):
    if "units" in question:
        return {"value": [{"unit": unit} for unit in UNITS]}
    if "asks" in question:
        return {"value": {"asks": [], "complete": False}}
    if "may_keep" in question:
        return "yes"
    if "parts" in question:
        return {"value": []}
    return None


say({"plugin": {"speaks": 3, "name": "reads", "version": "1"}})
for line in sys.stdin:
    request = json.loads(line)
    if "answer" in request:
        say({"answers": [answer(q) for q in request["answer"]["questions"]]})
    elif "run" in request:
        for unit in (entry["unit"] for entry in request["run"]["units"]):
            mark("begin", unit)
            ended = subprocess.run(UNITS[unit], stdout=subprocess.PIPE, stdin=subprocess.DEVNULL)
            mark("end", unit)
            say({"ran": {"unit": unit, "ended": "failed" if ended.returncode else "done",
                         "outputs": {"text": {"text": ended.stdout.decode()}}, "asked": [], "complete": True}})
        say({"done": request["run"]["id"]})

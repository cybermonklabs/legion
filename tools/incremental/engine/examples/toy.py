#!/usr/bin/env python3
"""A plug-in for a toy language. Its project is one file, lines.txt, and three units of work:

upper  writes lines.txt in capitals to upper.txt. All that it asks is known before it runs.
count  counts the lines of upper.txt, so it needs upper. Nothing is known before it runs.
first  repeats the first line of lines.txt. It asks a question of this language: ["line", "1"].
"""

import json
import pathlib
import sys

UNITS = [{"unit": "upper"}, {"unit": "count", "needs": ["upper"]}, {"unit": "first"}]


def lines():
    return pathlib.Path("lines.txt").read_text().splitlines()


def line(number):
    found = lines()
    return found[int(number) - 1] if int(number) <= len(found) else False


def answer(question):
    ((kind, of),) = question.items()
    if kind == "units":
        return {"value": UNITS}
    if kind == "may_keep":
        return "yes"
    if kind == "asks":
        return {"value": {"asks": [{"file": "lines.txt"}], "complete": True} if of == "upper" else {"asks": []}}
    if kind == "own" and of[0] == "line":
        return {"answer": line(of[1]), "rests_on": [{"file": "lines.txt"}], "complete": True}
    return None


def run(unit):
    if unit == "upper":
        pathlib.Path("upper.txt").write_text("\n".join(lines()).upper() + "\n")
        return {"outputs": {"text": {"path": "upper.txt"}}}
    if unit == "count":
        count = len(pathlib.Path("upper.txt").read_text().splitlines())
        return {"outputs": {"count": {"text": str(count)}}, "asked": [{"output": ["upper", "text"]}], "complete": True}
    found = line(1)
    if found is False:
        return {"ended": "failed", "word": "lines.txt has no line", "asked": [[{"own": ["line", "1"]}, False]]}
    return {"outputs": {"line": {"text": found}}, "asked": [[{"own": ["line", "1"]}, found]], "complete": True}


def say(reply):
    print(json.dumps(reply), flush=True)


say({"plugin": {"speaks": 2, "name": "toy", "version": "1"}})
for request in map(json.loads, sys.stdin):
    if "answer" in request:
        say({"answers": [answer(question) for question in request["answer"]["questions"]]})
    else:
        for unit in request["run"]["units"]:
            say({"ran": {"unit": unit["unit"], "ended": "done"} | run(unit["unit"])})
        say({"done": request["run"]["id"]})

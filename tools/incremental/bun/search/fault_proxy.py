#!/usr/bin/env python3
"""fault_proxy.py FAULT... -- PLUGIN...: a copy of a plug-in with a planted fault, for the control of walk.py.

It starts the real plug-in and passes every line between it and the engine, and changes some of them:

  --drop-asks UNIT_RE      the known questions of a matching unit (`{"asks": unit}`) become none, called all
  --drop-asked Q_RE        a question whose JSON matches is taken out of `ran` lines' `asked` and out of the known
                           questions; the record still says that it is complete
  --complete UNIT_RE       a `ran` line of a matching unit that says it is incomplete says complete: true
  --log FILE               writes each change it made, one line each

It follows the numbers that each side gives to questions (`names`) and to facts (`facts`).
"""

import json
import re
import subprocess
import sys
import threading


def main():
    argv = sys.argv[1:]
    if "--" not in argv:
        sys.exit("usage: fault_proxy.py FAULT... -- PLUGIN...")
    cut = argv.index("--")
    opts, plugin = argv[:cut], argv[cut + 1:]
    drop_asks = drop_asked = complete = None
    logf = None
    i = 0
    while i < len(opts):
        k, v = opts[i], opts[i + 1]
        if k == "--drop-asks":
            drop_asks = re.compile(v)
        elif k == "--drop-asked":
            drop_asked = re.compile(v)
        elif k == "--complete":
            complete = re.compile(v)
        elif k == "--log":
            logf = open(v, "a")
        else:
            sys.exit(f"fault_proxy: unknown option {k}")
        i += 2

    def log(text):
        if logf:
            logf.write(text + "\n")
            logf.flush()

    child = subprocess.Popen(plugin, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)
    engine_names, plugin_names, plugin_facts = [], [], []
    pending = []  # the questions of each `answer` request, in order, for the answers that come back
    lock = threading.Lock()

    def q_of(x, names):
        return names[x] if isinstance(x, int) and 0 <= x < len(names) else x

    def to_plugin():
        for line in sys.stdin:
            try:
                msg = json.loads(line)
            except json.JSONDecodeError:
                msg = None
            if isinstance(msg, dict):
                if "names" in msg:
                    engine_names.extend(msg["names"])
                with lock:
                    if "answer" in msg:
                        pending.append([q_of(q, engine_names) for q in msg["answer"].get("questions", [])])
                    elif "answer_many" in msg:
                        qs = []
                        for part in msg["answer_many"]:
                            qs += [q_of(q, engine_names) for q in part.get("questions", [])]
                        pending.append(qs)
            child.stdin.write(line)
            child.stdin.flush()
        child.stdin.close()

    t = threading.Thread(target=to_plugin, daemon=True)
    t.start()

    def matches(q, rx):
        return rx.search(json.dumps(q, sort_keys=True, separators=(",", ":"))) is not None

    for line in child.stdout:
        try:
            msg = json.loads(line)
        except json.JSONDecodeError:
            sys.stdout.write(line)
            sys.stdout.flush()
            continue
        changed = False
        if isinstance(msg, dict):
            if "names" in msg:
                plugin_names.extend(msg["names"])
            if "facts" in msg:
                plugin_facts.extend(msg["facts"])
            if "answers" in msg:
                with lock:
                    qs = pending.pop(0) if pending else []
                for n, (q, a) in enumerate(zip(qs, msg["answers"])):
                    if not isinstance(q, dict) or "asks" not in q or not isinstance(a, dict):
                        continue
                    value = a.get("value")
                    if drop_asks and matches(q["asks"], drop_asks):
                        a["value"] = {"asks": [], "complete": True}
                        changed = True
                        log(f"drop-asks {json.dumps(q)}: was {json.dumps(value)[:300]}")
                    elif drop_asked and isinstance(value, dict) and isinstance(value.get("asks"), list):
                        keep = [x for x in value["asks"] if not matches(q_of(x, plugin_names), drop_asked)]
                        if len(keep) != len(value["asks"]):
                            value["asks"] = keep
                            changed = True
                            log(f"drop-asked from the known questions of {json.dumps(q)}")
            if "ran" in msg and isinstance(msg["ran"], dict):
                ran = msg["ran"]
                if drop_asked and isinstance(ran.get("asked"), list):
                    keep = []
                    for x in ran["asked"]:
                        q = x[0] if isinstance(x, list) and x else x
                        if isinstance(x, int):
                            q = plugin_facts[x][0] if 0 <= x < len(plugin_facts) else x
                        q = q_of(q, plugin_names)
                        if matches(q, drop_asked):
                            log(f"drop-asked {json.dumps(q)} from the run of {ran.get('unit')}")
                            changed = True
                            continue
                        keep.append(x)
                    ran["asked"] = keep
                if complete and matches(ran.get("unit"), complete) and isinstance(ran.get("complete"), str):
                    log(f"complete: {ran.get('unit')} said {ran['complete']!r}")
                    ran["complete"] = True
                    changed = True
        sys.stdout.write((json.dumps(msg) + "\n") if changed else line)
        sys.stdout.flush()
    sys.exit(child.wait())


if __name__ == "__main__":
    main()

"""Splits one run with nothing changed into parts that add up to the whole.

`parts(kind, base)` runs `pivot repro` under pivot_timed.py and gives {part: ms}, with "whole" beside them. The whole is what
the caller waits, from before the start of Python to after its end. For the two forms with the engine each part is time on the
one thread that the run waits for at that moment. For today's Pivot, which decides on several threads at once, the parts of
the decision are the CPU time of those threads, which hold one lock (the GIL) in turn; what is not covered is `left over`.
"""
import collections, json, os, pathlib, sys, time

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import lp

COUNTS = {}  # how often the engine did what, in the last run


def segments(log, thread):
    """(begin, end, cpu, kind) of this thread, in order."""
    mine = [one for one in log if one[0] == thread]
    return [(a[1], b[1], b[2] - a[2], a[3]) for a, b in zip(mine, mine[1:])]


def parts(kind, base, form=None):
    root, home = base / "a/project", base / "home"
    out = base / "timed.json"
    prof = base / "engine.profile"
    prof.unlink(missing_ok=True)
    more = {"LP_OUT": str(out), "INCREMENTAL_PROFILE": str(prof)}
    if kind == "program":
        more["PIVOT_INCREMENTAL_ENGINE"] = str(lp.D / "bin/incremental-engine-timed")
    e = lp.env(kind, home, more)
    spawned = time.monotonic_ns()
    how, _, _ = lp.repro(e, root, command=[lp.VENV / "python", lp.D / "tools/pivot_timed.py"])
    ended = time.monotonic_ns()
    said = json.loads(out.read_text())
    written = int(pathlib.Path(f"{out}.written").read_text())
    found = collections.Counter()
    ms = lambda ns: ns / 1e6
    found["Python: start of the interpreter"] += ms(said["began"] - spawned)
    found["Python: end of the interpreter"] += ms(ended - written)
    found["measuring itself: writing the notes"] += ms(written - said["over"])
    log = said["log"]
    main = segments(log, said["main"])
    if kind == "today":
        split_today(found, log, main, said["main"], ms)
    else:
        split_trial(found, log, main, prof, ms, kind)
    whole = ms(ended - spawned)
    found["left over"] += whole - sum(found.values())
    found["whole"] = whole
    ran = sum(status == "ran" for status, _ in how.values())
    return dict(found), ran, said["missed"]


def split_today(found, log, main, ident, ms):
    # The decision lies between the end of the checks of the start and the history of runs.
    begin = max(end for _, end, _, kind in main if kind == "checks of the start")
    over = min(start for start, _, _, kind in main if kind == "history of runs")
    for start, end, _, kind in main:
        if end <= begin or start >= over:
            found["Pivot: " + ("the rest of its start and end" if kind == "rest" else kind)] += ms(end - start)
    for thread in {one[0] for one in log}:
        for start, end, cpu, kind in segments(log, thread):
            if start >= begin and end <= over:
                name = "messages between its tasks, events" if thread == ident else kind
                found["deciding, CPU: " + name] += ms(cpu)
            elif thread == ident and start < over and end > begin:
                found["deciding, CPU: messages between its tasks, events"] += ms(cpu)


def split_trial(found, log, main, prof, ms, kind):
    settle = next(one[0] for one in log if one[3] == "adapter: run")
    mine = segments(log, settle)
    mine = mine[next(i for i, one in enumerate(mine) if one[3] == "adapter: run"):]
    last = max(i for i, one in enumerate(mine) if one[3] != "rest")
    mine = mine[: last + 1]
    begin, over = mine[0][0], mine[-1][1]
    for start, end, _, what in main:
        inside = max(0, min(end, over) - max(start, begin))
        found[what if what.startswith("adapter") else "Pivot: " + ("the rest of its start and end" if what == "rest" else what)] += ms(end - start - inside)
    lines = [json.loads(line)["profile"] for line in prof.read_text().splitlines()]
    assert len(lines) == 1, f"{len(lines)} engines ran"
    engine = lines[0]
    own = {name: one["own_ns"] / 1e6 for name, one in engine["classes"].items()}
    at = {event[1]: event[2] for event in engine["events"] if event[0] == "at"}
    # The answers, on whichever thread gives them, and the text on Pivot's side.
    answers, text = collections.Counter(), 0.0
    for thread in {one[0] for one in log}:
        for start, end, cpu, what in segments(log, thread):
            if what.startswith("answer"):
                answers[what] += ms(cpu)
                answers["answer (waiting for Python's lock or for a CPU)"] += ms(end - start) - ms(cpu)
            elif what == "text":
                text += ms(end - start)
    begun = max(end for start, end, _, what in mine if what in ("start the engine", "load the library"))
    for start, end, _, what in mine:
        if what.startswith("answer") or what == "text":
            continue  # within the engine's call; counted above
        if what == "engine":
            continue
        found[what if what.startswith("adapter") else "programs: " + what] += ms(end - start)
    called = [one for one in mine if one[3] == "engine" or one[3].startswith("answer") or one[3] == "text"]
    call_begin, call_end = min(one[0] for one in called), max(one[1] for one in called)
    found["programs: until the engine's first instruction"] += ms(at["begin"] - call_begin)
    found["programs: from the engine's last instruction until Pivot goes on"] += ms(call_end - at["end"])
    greeting = engine["counts"].get("greeting_ns", 0) / 1e6
    found["programs: start of the recorder and the relay, until its first line"] += own["start"] + greeting
    found["programs: end of the relay"] += own["end"]
    read = engine["counts"].get("text_read_ns", 0) / 1e6
    found["text: questions and answers into text and back"] += own["text"] + read + text
    for name, value in answers.items():
        found["Pivot's answers: " + name.removeprefix("answer ")] += value
    found["waiting: on the way between the processes"] += own["plugin"] - greeting - sum(answers.values()) - text - read
    found["engine: look at files"] += own["look"] + own["hash"]
    found["engine: compare"] += own["compare"]
    found["engine: give out each result that holds"] += own["give"]
    found["engine: free its memory"] += own["free"]
    found["engine: order: which stage reads what another one makes"] += own["reads"]
    found["engine: order: the list of the stages"] += own["units"]
    found["engine: order, and all else"] += own["rest"]
    COUNTS.clear()
    COUNTS.update({name: one["calls"] for name, one in engine["classes"].items()}, **engine["counts"])
    found["engine: read the store"] += own["records"] + own["layers"] + own["open"]
    found["engine: write the store"] += own["write"]


if __name__ == "__main__":
    kind, base = sys.argv[1], pathlib.Path(sys.argv[2]).resolve()
    for _ in range(int(sys.argv[3]) if len(sys.argv) > 3 else 1):
        found, ran, missed = parts(kind, base)
        print(f"{kind}: {ran} ran, whole {found['whole']:.0f} ms; not found: {missed}")
    for name, value in sorted(found.items()):
        print(f"  {value:8.1f}  {name}")

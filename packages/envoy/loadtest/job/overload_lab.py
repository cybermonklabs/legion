"""What the sessions of Postgres and the goroutines of a server did, in short lines for a Job's log.

overload_lab.py sessions OUT FROM TO   each minute of a run: how many sessions stood in each state on average
overload_lab.py statements OUT FROM TO the statements with the most time between two moments
overload_lab.py session-writes OUT FROM TO the same for the statements that record a session
overload_lab.py stacks FILE            the goroutines of a profile (debug=2), grouped by where they stand
FROM and TO are seconds since 1970. OUT holds what the watcher beside the Job wrote.
"""
import collections
import re
import sys


def sessions(out, start, end):
    minutes = collections.defaultdict(lambda: collections.defaultdict(float))
    readings = collections.defaultdict(set)
    for line in open(f"{out}/watch-activity.tsv", errors="replace"):
        cells = line.rstrip("\n").split("\t")
        if len(cells) < 7 or not cells[0].isdigit() or not start <= int(cells[0]) <= end or cells[1] != "client backend":
            continue
        minute = (int(cells[0]) - start) // 60
        readings[minute].add(cells[0])
        minutes[minute][(cells[2] or "requests", cells[3], cells[4] + ":" + cells[5], cells[-1][:70])] += int(cells[6])
    for minute in sorted(minutes):
        print(f"minute {minute}, {len(readings[minute])} readings")
        ranked = sorted(minutes[minute].items(), key=lambda kv: -kv[1])
        for (app, state, wait, query), total in ranked[:9]:
            print(f"  {total / len(readings[minute]):6.1f}  {app} | {state} | {wait} | {query}")


SESSION_WRITES = r"session_owners|agent_sessions|with credential as|pg_advisory_xact_lock\(hashtext"


def statements(out, start, end, like=""):
    first, last, text = {}, {}, {}
    for line in open(f"{out}/watch-statements.tsv", errors="replace"):
        cells = line.rstrip("\n").split("\t")
        if len(cells) < 9 or not cells[0].isdigit() or not start - 25 <= int(cells[0]) <= end + 25:
            continue
        numbers = [float(x or 0) for x in cells[2:4]]
        first.setdefault(cells[1], numbers)
        last[cells[1]], text[cells[1]] = numbers, cells[-1]
    grown = {q: (last[q][0] - first[q][0], last[q][1] - first[q][1]) for q in last}
    named = {q: n for q, n in grown.items() if re.search(like, text[q])}
    for q, (calls, ms) in sorted(named.items(), key=lambda kv: -kv[1][1])[:25]:
        print(f"  {ms / 1000:8.1f} s {calls:9.0f} calls {ms / max(calls, 1):8.2f} ms  {text[q][:130]}")


def stacks(path):
    groups = collections.Counter()
    for block in open(path, errors="replace").read().split("\n\n"):
        head, *frames = block.split("\n")
        state = re.match(r"goroutine \d+ \[([^,\]]+)", head)
        if not state:
            continue
        ours = [re.sub(r"\(0x[^)]*\)|\(\.\.\.\)|\({.*", "", f).split("/")[-1] for f in frames if "sjawhar/envoy" in f and not f.startswith("\t")]
        if ours:
            groups[(state[1], " < ".join(ours[:9]))] += 1
    for (state, where), count in groups.most_common(28):
        print(f"  {count:5d} {state} | {where[:420]}")


if __name__ == "__main__":
    command, *rest = sys.argv[1:]
    {"sessions": lambda: sessions(rest[0], int(rest[1]), int(rest[2])),
     "statements": lambda: statements(rest[0], int(rest[1]), int(rest[2])),
     "session-writes": lambda: statements(rest[0], int(rest[1]), int(rest[2]), SESSION_WRITES),
     "stacks": lambda: stacks(rest[0])}[command]()

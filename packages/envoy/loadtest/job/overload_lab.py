"""What the sessions of Postgres and the goroutines of a server did, in short lines for a Job's log.

overload_lab.py sessions OUT FROM TO   each minute of a run: how many sessions stood in each state on average
overload_lab.py statements OUT FROM TO the statements with the most time between two moments
overload_lab.py session-writes OUT FROM TO the same for the statements that record a session
overload_lab.py stacks FILE            the goroutines of a profile (debug=2), grouped by where they stand
overload_lab.py windows RUN            p95 and p99 of the references list in each minute and each five minutes of a run
overload_lab.py split RUN              makes each five minutes of a run of one step a step of its own
overload_lab.py where RUN LOG...       where the slowest references reads of each five minutes of a run spent their time
overload_lab.py pods EVENTS RUN        each change of a pod during a run, and what callers got around its freeze
FROM and TO are seconds since 1970. OUT holds what the watcher beside the Job wrote.
"""
import collections
import datetime
import json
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


def moment(text):
    whole, _, rest = text.rstrip("Z").partition(".")
    return datetime.datetime.fromisoformat(whole + "+00:00").timestamp() + float("0." + (rest or "0"))


def windows(run):
    steps = json.load(open(f"{run}/overload-steps.json"))
    first, last = moment(steps[0]["from"]), moment(steps[-1]["to"])
    rows = open(f"{run}/attempts.tsv", errors="replace")
    names = next(rows).rstrip("\n").split("\t")
    sent, took, status, method, route = (names.index(n) for n in ("sent_ns", "ms", "status", "method", "route"))
    minutes = collections.defaultdict(list)
    for row in rows:
        cells = row.rstrip("\n").split("\t")
        at = int(cells[sent]) / 1e9
        if first <= at < last and cells[method] == "GET" and cells[route] == "/api/v1/references" and cells[status][:1] == "2":
            minutes[int((at - first) // 60)].append(float(cells[took]))

    def at_share(values, share):
        return round(sorted(values)[min(len(values) - 1, int(share * len(values)))]) if values else 0

    print(f"windows {run.rsplit('/', 1)[-1]} from {steps[0]['from'][11:19]}, references p95/p99 by minute: " + " ".join(f"{at_share(minutes[m], .95)}/{at_share(minutes[m], .99)}" for m in range(round((last - first) / 60))))
    for m in range(0, round((last - first) / 60) - 4, 5):
        values = [v for n in range(m, m + 5) for v in minutes[n]]
        print(f"windows {run.rsplit('/', 1)[-1]} minutes {m} to {m + 5}: {len(values)} answers, p95 {at_share(values, .95)} ms, p99 {at_share(values, .99)} ms")


def split(run):
    steps = json.load(open(f"{run}/overload-steps.json"))
    if len(steps) != 1:
        return
    whole = steps[0]
    first = datetime.datetime.fromisoformat(whole["from"].partition(".")[0].rstrip("Z") + "+00:00")
    parts = []
    for i in range(whole["minutes"] // 5):
        begin = first + datetime.timedelta(minutes=5 * i)
        parts.append(dict(whole, name=f"search-{i + 1}", minutes=5, **{"from": begin.strftime("%Y-%m-%dT%H:%M:%SZ"), "to": (begin + datetime.timedelta(minutes=5)).strftime("%Y-%m-%dT%H:%M:%SZ")}))
    json.dump(parts, open(f"{run}/overload-steps.json", "w"))


def where(run, logs):
    steps = json.load(open(f"{run}/overload-steps.json"))
    first, last = moment(steps[0]["from"]), moment(steps[-1]["to"])
    spans = collections.defaultdict(list)
    every = collections.defaultdict(lambda: [0, 0, 0])
    for log in logs:
        for line in open(log, errors="replace"):
            if '"dispatch: request"' not in line:
                continue
            try:
                e = json.loads(line)
            except ValueError:
                continue
            at = moment(e["time"])
            if not first <= at < last:
                continue
            span = int((at - first) // 300)
            for i, n in enumerate((1, e.get("db_ms", 0), e.get("db_wait_ms", 0))):
                every[span][i] += n
            if e.get("method") == "GET" and e.get("route") == "/api/v1/references" and str(e.get("status"))[:1] == "2":
                spans[span].append((e["elapsed_ms"], e.get("db_ms", 0), e.get("db_wait_ms", 0), e.get("db_first_wait_ms", 0), e.get("db_later_wait_ms", 0), e.get("db_calls", 0)))

    def means(rows):
        return " ".join(f"{name} {sum(r[i] for r in rows) / len(rows):.0f}" for i, name in enumerate(("whole", "database", "waits", "first-wait", "later-wait", "calls")))

    name = run.rsplit("/", 1)[-1]
    for span in sorted(spans):
        rows = sorted(spans[span])
        slow = rows[int(0.95 * len(rows)):]
        n, db, wait = every[span]
        print(f"where {name} minutes {span * 5} to {span * 5 + 5}: all {n} requests: database {db / n:.1f} ms and waits {wait / n:.1f} ms each, {db / 300000:.1f} connections at work on average | {len(rows)} references, ms each: {means(rows)} | their slowest 5 %: {means(slow)}")


def pods(events, run):
    steps = json.load(open(f"{run}/overload-steps.json"))
    first, last = moment(steps[0]["from"]), moment(steps[-1]["to"])
    freeze, thaw = [(moment(s["from"]), moment(s["to"])) for s in json.load(open(f"{run}/overload-stalls.json")) if s["kind"] == "database"][0]
    print(f"run {run.rsplit('/', 1)[-1]}: {steps[0]['from'][11:19]} to {steps[-1]['to'][11:19]}, the database stands still for {thaw - freeze:.1f} s from {datetime.datetime.fromtimestamp(freeze, datetime.timezone.utc):%H:%M:%S}")
    seen = 0
    for line in open(events):
        e = json.loads(line)
        if not first <= moment(e["at"]) <= last:
            continue
        seen += 1
        at = moment(e["at"])
        step = next(s["name"] for s in steps if at <= moment(s["to"]))
        since = f", failing since {moment(e['since']) - freeze:+.1f} s" if e.get("since") else ""
        print(f"  {e['at'][11:19]} {step}: {e['pod']} {e['event']} {at - freeze:+.1f} s from the freeze's start, {at - thaw:+.1f} s from its end{since} {e.get('cause', '')}")
    print(f"  {seen} changes of a pod in the whole run")
    spans = collections.defaultdict(collections.Counter)
    rows = open(f"{run}/attempts.tsv", errors="replace")
    names = next(rows).rstrip("\n").split("\t")
    sent, status, code, failure = (names.index(n) for n in ("sent_ns", "status", "code", "failure"))
    for row in rows:
        cells = row.rstrip("\n").split("\t")
        after = int(cells[sent]) / 1e9 - freeze
        if -20 <= after < 210:
            ok = cells[status][:1] in ("2", "3")
            spans[int(after // 10) * 10]["answered" if ok else " ".join(c for c in (cells[status], cells[code], cells[failure]) if c)] += 1
    for span in sorted(spans):
        print(f"  sent {span:+4d} to {span + 10:+4d} s: " + ", ".join(f"{n} {what}" for what, n in spans[span].most_common(6)))


if __name__ == "__main__":
    command, *rest = sys.argv[1:]
    {"sessions": lambda: sessions(rest[0], int(rest[1]), int(rest[2])),
     "statements": lambda: statements(rest[0], int(rest[1]), int(rest[2])),
     "session-writes": lambda: statements(rest[0], int(rest[1]), int(rest[2]), SESSION_WRITES),
     "stacks": lambda: stacks(rest[0]),
     "windows": lambda: windows(rest[0]),
     "split": lambda: split(rest[0]),
     "where": lambda: where(rest[0], rest[1:]),
     "pods": lambda: pods(rest[0], rest[1])}[command]()

"""How many requests of a server had started at the same moment, and how many a limit on them would refuse.

overload_started.py lines FROM TO LOG...   one server for each LOG, from its request lines
overload_started.py attempts FROM TO FILE  all servers together, from the load generator's attempts.tsv.gz
FROM and TO are seconds since 1970. A request has started from its first connection to the end of its answer.
"""
import csv
import datetime
import gzip
import heapq
import json
import sys

LEFT_OUT = ("/api/v1/reference-reads", "/ws/", "/stream", "/auth/whoami", "/healthz", "/livez", "/readyz", "/metrics")
WAIT = 0.5


def moment(text):
    text = text.rstrip("Z")
    whole, _, part = text.partition(".")
    at = datetime.datetime.fromisoformat(whole).replace(tzinfo=datetime.timezone.utc).timestamp()
    return at + float("0." + (part or "0"))


def from_lines(path, start, end):
    opened = gzip.open if path.endswith(".gz") else open
    for raw in opened(path, "rt", errors="replace"):
        if '"elapsed_ms"' not in raw:
            continue
        try:
            line = json.loads(raw)
        except ValueError:
            continue
        route = line.get("route") or line.get("path") or ""
        if not line.get("db_calls") or any(x in route for x in LEFT_OUT):
            continue
        ended = moment(line["time"])
        began = ended - line["elapsed_ms"] / 1000
        if line["status"] in (429, 503) and line.get("db_ms", 0) == 0:
            continue
        if began < end and ended > start:
            yield began, min(ended, began + line.get("db_first_wait_ms", 0) / 1000), ended


def from_attempts(path, start, end):
    with gzip.open(path, "rt") as text:
        for row in csv.DictReader(text, delimiter="\t"):
            if any(x in row["route"] for x in LEFT_OUT) or row["status"] in ("429", "503", "0", ""):
                continue
            began = int(row["sent_ns"]) / 1e9
            ended = began + float(row["ms"]) / 1000
            if began < end and ended > start:
                yield began, began, ended


def at_once(requests, start, end):
    edges = sorted([(s, 1) for _, s, _ in requests] + [(e, -1) for _, _, e in requests])
    spent, held, before = {}, 0, start
    for at, change in edges:
        clipped = min(max(at, start), end)
        spent[held] = spent.get(held, 0) + clipped - before
        before, held = clipped, held + change
    total, seen, marks = sum(spent.values()), 0, {}
    for held in sorted(spent):
        seen += spent[held]
        for mark in (0.5, 0.99, 0.999, 0.9999):
            if seen >= mark * total and mark not in marks:
                marks[mark] = held
    most = max(h for h, t in spent.items() if t > 0)
    return most, marks


def refused_by(requests, size):
    places, refused, waited = [], 0, 0.0
    for began, started, ended in sorted(requests):
        held = ended - started
        while len(places) >= size and places[0] <= began:
            heapq.heappop(places)
        free = began if len(places) < size else places[0]
        if free - began > WAIT:
            refused += 1
            continue
        waited = max(waited, free - began)
        if len(places) >= size:
            heapq.heappop(places)
        heapq.heappush(places, free + held)
    return refused, waited


def show(name, requests, start, end):
    requests = [r for r in requests]
    if not requests:
        print(f"{name}: no request")
        return
    most, marks = at_once(requests, start, end)
    print(f"{name}: {len(requests)} requests in {end - start:.0f} s; started at once: most {most}, "
          + ", ".join(f"{m:.2%} of the time at most {n}" for m, n in marks.items()))
    for size in (8, 12, 16, 20, 24, 28, 32, 38, 48, 64, 76):
        refused, waited = refused_by(requests, size)
        print(f"  size {size:3d}: {refused} refused ({refused / len(requests):.3%}), longest wait for a place {waited * 1000:.0f} ms")


if __name__ == "__main__":
    kind, start, end, *paths = sys.argv[1:]
    start, end = float(start), float(end)
    for path in paths:
        show(path.split("/")[-1], list({"lines": from_lines, "attempts": from_attempts}[kind](path, start, end)), start, end)

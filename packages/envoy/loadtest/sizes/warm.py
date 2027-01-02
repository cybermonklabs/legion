"""warm.py OUT LOG... -from TIME -to TIME: the size and the database time of each route's answers, from the servers' request lines of a step.

LOG is a server's final-metrics-<pod>.log, packed or not, whole or cut where the run still writes it. The one LOG "-" is a tar of them on the input, so that no line of theirs comes
onto a disk here: an address can hold a name. OUT has the form of loadgen judge's route-answers.json. Only the replay's own requests count. The medians are over the
answers with success, and bytes is the server's own count of what it sent. db_ms_total is the time that all requests of a route spent in calls of the database, waits
included. TIME is UTC, 2027-01-06T12:20:00."""
import argparse, collections, json, os, re, sys, tarfile, zlib

ap = argparse.ArgumentParser(); ap.add_argument("out"); ap.add_argument("logs", nargs="+"); ap.add_argument("-from", dest="first", required=True); ap.add_argument("-to", dest="last", required=True)
opts = ap.parse_args()
TIME = re.compile(r"20\d\d-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z?")
for t in (opts.first, opts.last):
    if not TIME.fullmatch(t):
        raise SystemExit(f"warm.py: {t} is no time like 2027-01-06T12:20:00")


def key(t):
    whole, _, part = t.rstrip("Z").partition(".")
    return whole, part.ljust(9, "0")


first, last = key(opts.first), key(opts.last)
if first >= last:
    raise SystemExit("warm.py: -from is not before -to")


def files():
    if opts.logs == ["-"]:
        with tarfile.open(fileobj=sys.stdin.buffer, mode="r|") as tar:
            for member in tar:
                if member.isfile() and os.path.basename(member.name).startswith("final-metrics-"):
                    yield os.path.basename(member.name), tar.extractfile(member)
        return
    for path in opts.logs:
        with open(path, "rb") as f:
            yield os.path.basename(path), f


def lines(f):
    rest, unzip, started = b"", None, False
    while chunk := f.read(1 << 20):
        if not started:
            started, unzip = True, zlib.decompressobj(31) if chunk[:2] == b"\x1f\x8b" else None
        if unzip:
            out = b""
            while chunk:
                out += unzip.decompress(chunk)
                chunk = unzip.unused_data
                if unzip.eof:
                    unzip = zlib.decompressobj(31)
            chunk = out
        *whole, rest = (rest + chunk).split(b"\n")
        yield from whole


tally = collections.defaultdict(lambda: [0, collections.Counter(), collections.Counter(), collections.Counter(), 0])
counted = unread = 0
ends = {}
STAMP, low, high = b'{"time":"', first[0].encode(), last[0].encode()
logs = 0
for name, f in files():
    logs, newest = logs + 1, None
    for raw in lines(f):
        if b'"route"' not in raw or b'"elapsed_ms"' not in raw:
            continue
        if raw.startswith(STAMP) and not low <= raw[9:28] <= high:
            newest = max(newest or ("", ""), (raw[9:28].decode("ascii", "replace"), ""))
            continue
        try:
            line = json.loads(raw[raw.index(b"{"):])
            at = key(line["time"])
            route, status = f"{line['method']} {line['route']}", int(line["status"])
        except (ValueError, KeyError, TypeError):
            unread += 1
            continue
        newest = max(newest or at, at)
        if not first <= at <= last or str(line.get("user_agent", "")).partition("/")[0] != "loadgen-replay":
            continue
        counted += 1
        t = tally[route]; t[0] += 1; t[4] += int(line.get("db_ms") or 0)
        if line.get("aborted") in (True, "true") or not (200 <= status < 300 or status in (101, 304)):
            continue
        for i, field in enumerate(("bytes", "db_ms", "db_calls"), 1):
            if line.get(field) is not None:
                t[i][int(line[field])] += 1
    ends[name] = newest[0] if newest else "no request line"


def median(counts, share=(1, 2)):
    rank = -(-sum(counts.values()) * share[0] // share[1])
    for value in sorted(counts):
        rank -= counts[value]
        if rank <= 0:
            return value


if not counted:
    raise SystemExit("warm.py: no request of the replay in that time; the logs end at " + ", ".join(sorted(set(ends.values()))))
newest = max(e for e in ends.values() if e != "no request line")
routes = [{"route": r, "answers": t[0], "db_ms_total": t[4], "p90_bytes": median(t[1], (9, 10)), **{n: {"run": median(t[i]), "production": None} for i, n in enumerate(("median_bytes", "median_db_ms", "median_db_calls"), 1)}} for r, t in sorted(tally.items())]
with open(opts.out, "w") as f:
    json.dump({"window": {"from": opts.first, "to": opts.last}, "routes": routes}, f, indent=1)
print(f"{counted} requests of the replay in {len(routes)} routes, {logs} logs, {unread} lines unread")
if newest < opts.last[:19]:
    print(f"NOTE: the newest request in the logs is of {newest}, before -to")

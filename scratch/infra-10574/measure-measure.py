"""Times one issue's whole comment list at the old and the new address, GETs only.

Run under `dispatch proxy --socket S -- python3 -I measure.py OUT KEY:REPS ...`.
"""
import concurrent.futures as cf
import http.client
import json
import os
import socket
import statistics
import sys
import threading
import time

SOCK = os.environ["DISPATCH_PROXY_SOCKET"]
local = threading.local()


class UnixConnection(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(120)
        self.sock.connect(SOCK)


def get(path, etag=None):
    headers = {"Accept": "application/json", "Dispatch-Trees": "1", "Accept-Encoding": "gzip"}
    if etag:
        headers["If-None-Match"] = etag
    for attempt in range(2):
        conn = getattr(local, "conn", None)
        if conn is None:
            conn = local.conn = UnixConnection("dispatch")
        try:
            started = time.perf_counter()
            conn.request("GET", path, headers=headers)
            answer = conn.getresponse()
            first = time.perf_counter()
            body = answer.read()
            ended = time.perf_counter()
            break
        except (http.client.HTTPException, OSError):
            local.conn = None
            if attempt:
                raise
    if answer.status not in (200, 304):
        raise SystemExit(f"{answer.status} {path}: {body[:300]!r}")
    return {
        "status": answer.status,
        "body": body,
        "encoding": answer.headers.get("Content-Encoding"),
        "etag": answer.headers.get("ETag"),
        "timing": answer.headers.get("Server-Timing"),
        "first": first - started,
        "ms": (ended - started) * 1000,
    }


def parsed(answer):
    body = answer["body"]
    if answer["encoding"] == "gzip":
        import gzip

        body = gzip.decompress(body)
    return json.loads(body), len(body)


def old(key, etags):
    path = f"/api/v1/issues/{key}/comments"
    answer = get(path, etags.get(path))
    return [(path, answer)]


def page_path(key, offset):
    return f"/api/v2/issues/{key}/comments?limit=200&offset={offset}"


def new(key, etags, total, workers):
    offsets = list(range(0, max(total, 1), 199)) if total > 200 else [0]
    offsets = [o for o in offsets if o == 0 or o + 1 < total]
    first_path = page_path(key, 0)
    out = [(first_path, get(first_path, etags.get(first_path)))]
    rest = [page_path(key, o) for o in offsets[1:]]
    with cf.ThreadPoolExecutor(workers) as pool:
        out += list(pool.map(lambda p: (p, get(p, etags.get(p))), rest))
    return out


def timed(call):
    started = time.perf_counter()
    answers = call()
    return (time.perf_counter() - started) * 1000, answers


def main():
    out_path, *targets = sys.argv[1:]
    records = []
    calls = [get("/api/v2/comments?limit=1")["ms"]] if False else []
    for target in targets:
        key, reps = target.split(":")
        reps = int(reps)
        total = parsed(get(f"/api/v2/issues/{key}/comments?limit=1"))[0]["total"]
        ways = {
            "old, one request": lambda e: old(key, e),
            "new, 200 a page, 4 at once": lambda e: new(key, e, total, 4),
            "new, 200 a page, one after the other": lambda e: new(key, e, total, 1),
        }
        rows = {name: {"full": [], "unchanged": []} for name in ways}
        ids, sizes, counts, sent, timings = {}, {}, {}, {}, {}
        for rep in range(reps):
            order = list(ways) if rep % 2 == 0 else list(ways)[::-1]
            for name in order:
                ms, answers = timed(lambda: ways[name]({}))
                rows[name]["full"].append(ms)
                if rep == 0:
                    seen = {}
                    raw = 0
                    for path, answer in answers:
                        value, size = parsed(answer)
                        raw += size
                        for row in value if isinstance(value, list) else value["items"]:
                            seen[row["id"]] = row
                    ids[name] = list(seen)
                    sizes[name] = raw
                    sent[name] = sum(len(a["body"]) for _, a in answers)
                    counts[name] = len(answers)
                    timings[name] = answers[0][1]["timing"]
                etags = {path: a["etag"] for path, a in answers if a["etag"]}
                ms, again = timed(lambda: ways[name](etags))
                rows[name]["unchanged"].append(ms)
                rows[name].setdefault("not_304", []).append(sum(a["status"] != 304 for _, a in again))
                time.sleep(0.5)
        for name, row in rows.items():
            record = {
                "issue": key, "comments": total, "way": name, "requests": counts[name],
                "mb": round(sizes[name] / 1e6, 2), "mb_sent": round(sent[name] / 1e6, 2),
                "full_ms": [round(x) for x in row["full"]], "full_median": round(statistics.median(row["full"])),
                "unchanged_ms": [round(x, 1) for x in row["unchanged"]],
                "unchanged_median": round(statistics.median(row["unchanged"]), 1),
                "not_304": row["not_304"],
                "same_rows_same_order_as_old": ids[name] == ids["old, one request"],
                "server_timing_first": timings[name],
            }
            records.append(record)
            print(json.dumps(record), flush=True)
    with open(out_path, "w") as handle:
        json.dump(records, handle, indent=1)


main()

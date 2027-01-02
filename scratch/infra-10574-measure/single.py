"""Times single GETs, old address beside new, in alternating order. Run under `dispatch proxy`."""
import importlib.util
import json
import statistics
import sys
import time

spec = importlib.util.spec_from_file_location("measure", "/legion/scratch/infra-10574-measure/measure.py")
source = open(spec.origin).read().rsplit("\nmain()", 1)[0]
m = {}
exec(compile(source, spec.origin, "exec"), m)
get, parsed = m["get"], m["parsed"]


def run(label, paths, reps=9):
    full = {p: [] for p in paths}
    same = {p: [] for p in paths}
    info = {}
    for rep in range(reps):
        for path in paths if rep % 2 == 0 else paths[::-1]:
            answer = get(path)
            full[path].append(answer["ms"])
            value, size = parsed(answer)
            info[path] = (size, value)
            if answer["etag"]:
                again = get(path, answer["etag"])
                same[path].append(again["ms"] if again["status"] == 304 else float("nan"))
        time.sleep(0.3)
    for path in paths:
        size, value = info[path]
        rows = value if isinstance(value, list) else value.get("items", value.get("threads"))
        print(json.dumps({
            "what": label, "path": path, "rows": None if rows is None else len(rows),
            "kb": round(size / 1e3), "first_ms": round(full[path][0], 1),
            "median_ms": round(statistics.median(full[path]), 1), "max_ms": round(max(full[path]), 1),
            "unchanged_median_ms": round(statistics.median(same[path]), 1) if same[path] else None,
        }), flush=True)
    return info


for key in sys.argv[1:]:
    run("newest 100 threads", [f"/api/v1/issues/{key}/comments?limit=100&order=activity", f"/api/v2/issues/{key}/comment-threads?limit=100"])
    info = run("whole list, one request", [f"/api/v1/issues/{key}/comments"])
    rows = next(iter(info.values()))[1]
    one = rows[-1]["id"]
    run("one comment", [f"/api/v1/comments/{one}", f"/api/v2/comments/{one}"])
    run("200 rows", [f"/api/v2/issues/{key}/comments?limit=200"])

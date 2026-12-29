"""split.py DIR ROUNDS: only the split of the runs in which nothing changed, one form after the other."""
import json, pathlib, sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import bench, lp, parts

base, rounds = pathlib.Path(sys.argv[1]).resolve(), int(sys.argv[2])
base.mkdir(parents=True)
rows = []
for kind in bench.SPLIT:
    lp.make(kind, base / kind)
    for _ in range(6):
        _, count, missed = parts.parts(kind, base / kind)
        if count == 0:
            break
    else:
        raise SystemExit("UNKNOWN: it never came to rest")
    print(kind, "functions not found:", missed)
for number in range(rounds):
    for kind in bench.SPLIT[number % 3:] + bench.SPLIT[: number % 3]:
        found, count, _ = parts.parts(kind, base / kind)
        if count:
            raise SystemExit(f"{kind}: {count} ran")
        rows.append({"kind": kind, "case": "split", "round": number, "parts": found, "counts": dict(parts.COUNTS)})
        (base / "rows.json").write_text(json.dumps(rows))
bench.table_of_parts(rows)
for kind in bench.SPLIT[1:]:
    print(kind, next(row["counts"] for row in reversed(rows) if row["kind"] == kind))

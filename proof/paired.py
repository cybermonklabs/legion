"""Read paired.sh's evidence: for each round and label its result, seconds, server start, template and cases."""
import collections, glob, json, os, re, statistics, sys, zipfile
import xml.etree.ElementTree as ET

root = sys.argv[1]
rounds = sorted(name for name in os.listdir(root) if re.match(r"\d+-", name))
table = {}


def outputs(folder, name):
    path = f"{folder}/test.outputs/{name}"
    if os.path.exists(path):
        return open(path, errors="replace").read()
    for archive in glob.glob(f"{folder}/test.outputs/*.zip"):
        with zipfile.ZipFile(archive) as z:
            if name in z.namelist():
                return z.read(name).decode(errors="replace")
    return ""


def seconds(text):
    total, units = 0.0, {"h": 3600, "m": 60, "s": 1, "ms": 1e-3, "µs": 1e-6}
    for number, unit in re.findall(r"([\d.]+)(ms|µs|h|m|s)", text):
        total += float(number) * units[unit]
    return total


for name in rounds:
    events = [json.loads(line) for line in open(f"{root}/{name}/bep.json")]
    for event in events:
        if "testResult" not in event.get("id", {}):
            continue
        label = event["id"]["testResult"]["label"]
        result = event["testResult"]
        row = {"status": result.get("status"), "seconds": float(result.get("testAttemptDuration", "0s").rstrip("s") or 0)}
        folder = f"{root}/{name}/logs/{label.split(':')[1]}"
        for line in outputs(folder, "services-start.jsonl").splitlines():
            part = json.loads(line)
            if part.get("service") == "postgres":
                row[part["part"]] = float(part["seconds"])
        log = open(f"{folder}/test.log", errors="replace").read() if os.path.exists(f"{folder}/test.log") else ""
        found = re.search(r"Open's template \S+ on \S+ (found|made) in ([\w.µ]+)", log)
        if found:
            row["template"], row["template_seconds"] = found.group(1), seconds(found.group(2))
        cases = collections.Counter()
        for verdict, case in re.findall(r"^\x16?--- (PASS|FAIL|SKIP): ([^/\s]+) ", log, re.M):
            cases[verdict] += 1
        row["cases"] = dict(cases)
        table[(name, label)] = row

json.dump({f"{a} {b}": row for (a, b), row in table.items()}, open(f"{root}/table.json", "w"), indent=1)
labels = sorted({label for _, label in table}, key=lambda l: (l.rsplit("_", 1)[0], len(l), l))
print("ROW label | " + " | ".join(rounds))
for label in labels:
    cells = []
    for name in rounds:
        row = table.get((name, label))
        if not row:
            cells.append("no result")
            continue
        server = row.get("snapshot_restore", row.get("initdb", 0)) + row.get("start", 0)
        cells.append(f"{row['status']} {row['seconds']:.1f}s server {server:.1f} template {row.get('template', '?')} {row.get('template_seconds', 0):.1f} cases {row['cases'].get('PASS', 0)}/{row['cases'].get('FAIL', 0)}/{row['cases'].get('SKIP', 0)}")
    print("ROW " + label.split(":")[1] + " | " + " | ".join(cells))
for name in rounds:
    rows = [row for (a, _), row in table.items() if a == name]
    ready = [row.get("snapshot_restore", row.get("initdb", 0)) + row.get("start", 0) + row["template_seconds"] for row in rows if "template_seconds" in row]
    cases = collections.Counter()
    for row in rows:
        cases.update(row["cases"])
    print(f"SUM {name}: {collections.Counter(row['status'] for row in rows)}; test seconds {sum(row['seconds'] for row in rows):.0f};"
          f" server and template median {statistics.median(ready) if ready else 0:.1f} max {max(ready, default=0):.1f} s of {len(ready)}; cases {dict(cases)}")

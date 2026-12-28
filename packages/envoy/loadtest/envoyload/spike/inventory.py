# Finalize the spike's raw artifact manifest after all writers stop. This is an inventory, not a
# reader of fixture payloads: it hashes every resulting path, attaches the actual generating
# invocation(s) from the per-command manifests, and records null for an individual exit/time the
# raw block did not observe separately (commands.trace contains the expanded commands and times).
# Files generated inside a helper retain that helper's invocation, not an invented subprocess.
# The inventory excludes its own manifest.jsonl, whose hash/generation the end object supplies.
import hashlib
import json
from pathlib import Path
import sys


def main(root):
    records = {}
    errors = []
    manifests = sorted(root.glob("manifest-*.jsonl")) + sorted(root.glob("node/*/manifest.jsonl"))
    for manifest in manifests:
        for line_number, line in enumerate(manifest.read_text().splitlines(), 1):
            try:
                row = json.loads(line)
                records.setdefault(row["path"], []).append(row)
            except (KeyError, ValueError) as exc:
                errors.append(str(manifest.relative_to(root)) + ":" + str(line_number) + ": " + type(exc).__name__)
    paths = sorted(p for p in root.rglob("*") if p.is_file() and p != root / "manifest.jsonl")
    with (root / "manifest.jsonl").open("w") as out:
        for path in paths:
            rel = path.relative_to(root).as_posix()
            source = records.get(rel)
            if not source and rel.endswith(".stderr"):
                source = records.get(rel[:-7])
            if not source and rel.startswith("nats/server-") and "/varz-busy/varz-" in rel:
                n = int(rel.split("/")[1].split("-")[1])
                source = [{"command": ["curl", "-sS", "-m", "5", "http://127.0.0.1:" + str(18220 + n) + "/varz"], "container": "driver"}]
            if not source and rel.startswith("natscli/backup/"):
                source = records.get("natscli/backup.txt")
            if not source and rel.startswith("logs/server-"):
                n = path.name.split("-")[1].split(".")[0]
                source = [{"command": ["nats-server", "-c", "/work/cluster/nats-" + n + ".conf", "-l", "/work/capture/logs/server-" + n + ".log"], "container": "nats-" + n}]
            if not source and rel.startswith("node/nats-"):
                n = rel.split("/")[1].split("-")[1].split(".")[0]
                source = [{"command": ["bash", "/work/src/loadtest/envoyload/spike.sh", "node", n], "container": "nats-" + n}]
            if not source and "/spike/" in rel:
                n = rel.split("/")[1].split("-")[1]
                source = [{"command": ["cp", "-r", "/work/src/loadtest/envoyload/spike", "/work/capture/taps/server-" + n + "/spike"], "container": "driver"}]
            if not source and rel.startswith(("prometheus/", "baseline/", "systems/")):
                source = records.get("systems/runner.txt")
            if not source:
                source = [{"command": ["bash", "/work/src/loadtest/envoyload/spike.sh", "driver"], "container": "driver"}]
            data = path.read_bytes()
            row = {"path": rel, "bytes": len(data), "sha256": hashlib.sha256(data).hexdigest(),
                   "commands": [{k: v for k, v in r.items() if k not in ("path", "bytes", "sha256")} for r in source]}
            out.write(json.dumps(row) + "\n")
    if errors:
        print("invalid raw command manifest records: " + "; ".join(errors), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(Path(sys.argv[1])))

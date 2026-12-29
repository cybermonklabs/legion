import json
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).parent
GH = ["/work/infra9347/bin/ghx", "-R", "cybermonklabs/legion"]
name, run_id, attempt = sys.argv[1:]
folder = ROOT / name
folder.mkdir(exist_ok=False)
artifact = subprocess.run(GH + ["run", "download", run_id, "--pattern", f"test-target-{run_id}-{attempt}", "--dir", str(folder)])
log = subprocess.run(GH + ["run", "view", run_id, "--attempt", attempt, "--log"], stdout=subprocess.PIPE, text=True)
output = log.stdout
selected = [line for line in output.splitlines() if re.search(
    r"setup-bazel: (bazelisk|user namespaces|no remote cache|remote cache)|Cloudflare R2|cache-r2-|LEGION_CACHE_R2|starting.*bazel-remote|--remote_cache=|cache-policy", line, re.I)]
(folder / "cache-log.txt").write_text("\n".join(selected) + "\n")
print(f"{name} {run_id} attempt {attempt} packed")
print(*selected, sep="\n")
if not selected:
    print("UNKNOWN: no matching setup or cache log lines")
beps = list(folder.rglob("bep.json"))
if len(beps) == 1:
    data = [json.loads(line) for line in beps[0].read_text().splitlines()]
    canonical = [r["structuredCommandLine"] for r in data
                 if r.get("id", {}).get("structuredCommandLine", {}).get("commandLineLabel") == "canonical"]
    options = [o for section in canonical[0]["sections"] for o in section.get("optionList", {}).get("option", [])] if len(canonical) == 1 else []
    endpoints = sorted({o["optionName"] for o in options
                        if o.get("optionName") in {"remote_cache", "remote_executor"} and o.get("optionValue")})
    results = [r["testResult"] for r in data if "testResult" in r]
    hits = sum(bool(r.get("cachedLocally") or r.get("executionInfo", {}).get("cachedRemotely")) for r in results)
    status = f"effective remote endpoints: {endpoints}" if options else "effective remote endpoints: UNKNOWN"
    status += f"; {hits} cached among {len(results)} test results" if results else "; test receipts: UNKNOWN"
    (folder / "cache-receipt.txt").write_text(status + "\n")
    print(status)
if artifact.returncode:
    print("UNKNOWN: no downloaded attempt artifact")
    errors = [line for line in output.splitlines() if re.search(r"::error::|timed out|no space left|cancelled", line, re.I)]
    (folder / "run-errors.txt").write_text("\n".join(errors) + "\n")
    print(*errors[-20:], sep="\n")
sys.exit(artifact.returncode or log.returncode)

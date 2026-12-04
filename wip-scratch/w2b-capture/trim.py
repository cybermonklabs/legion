"""Scratch: trim the captures to the jobs the cases use and lay them out under testdata/step-limits/."""
import glob
import json
import re
import shutil
import subprocess
import sys
from pathlib import Path

d = Path(__file__).parent
out = Path(sys.argv[1])
ws = Path("/legion/workspaces/cybermonklabs/legion/infra-7846")

KEEP = {
    47083137095: [144172037457],
    47255381305: [144788370169],
    46971203955: [143792159756, 143795553000, 143792163343, 143792162388, 143795552985],
    47327819035: [145023424831, 145023425012, 145023424553],
    47270552711: [144831857155],
    47336879925: [145070187774],
    47269265955: [144833580061, 144874062531],
}
LAST_STEP = {143795552985: 18}  # 122 REST steps; the GraphQL query reads the first 100; the case reads step 18
RUN_FIELDS = ("id", "node_id", "path", "event", "status", "conclusion", "created_at", "run_attempt", "head_sha",
              "head_branch")
HEAD_FILES = {
    "cbfe6ae44b6ef48abf0ad95725b206ba8dde0dc2": {"ci.yaml": ["changes"]},
    "12794450944cd910ac944df1e63db5abd90e779f": {"ci.yaml": ["daemon-go"], "ci-job-daemon-go.yaml": ["daemon-go-race-legs"]},
    "f8b63c4310df60a77c2e707868c0753ba52c17a5": {
        "ci.yaml": ["claude-envoy", "tool-fallback-arm", "dispatch-two-builds", "proof-sdk-offline", "tool-fallback"],
        "ci-job-claude-envoy.yaml": ["claude-envoy"], "ci-job-tool-fallback-arm.yaml": ["tool-fallback-arm"],
        "ci-job-dispatch-two-builds.yaml": ["dispatch-two-builds"], "ci-job-proof-sdk-offline.yaml": ["proof-sdk-offline"],
        "ci-job-tool-fallback.yaml": ["tool-fallback"]},
    "1bd630798f334e6485bb7220d896cf6a07f6f4df": {"dispatch-unit-repeat.yaml": None},
    "3b929cbf22e22a9b24349300366eba2216c9398e": {"codeql.yaml": None},
    "64c769290f4b0ed37aae6d8d619306517e0510b5": {"large-pr-lanes.yaml": ["approval"], "ci.yaml": ["daemon-go"],
                                                 "ci-job-daemon-go.yaml": ["daemon-go-race-legs"]},
    "cc0bdda12255e27caa98c829c5e2e5f4e6c685cd": {"ci.yaml": ["changes"]},
}
HEAD_TREE = {  # 60502d9f, the head the alias table maps to: path -> jobs kept (None: whole file)
    ".github/workflows/ci.yaml": ["claude-envoy", "daemon-go"],
    ".github/workflows/ci-job-daemon-go.yaml": ["daemon-go-race-legs"],
    ".github/workflows/ci-job-claude-envoy.yaml": ["claude-envoy"],
    ".github/actions/install-tmux/action.yml": None,
    ".github/scripts/install-frozen-bun.sh": None,
}
LOG_LINES = {143795552985: (910, 960), 144172037457: (24305, 24323), 144833580061: (24493, 24530)}


def concat(text):
    dec = json.JSONDecoder()
    objs, i = [], 0
    while i < len(text):
        while i < len(text) and text[i].isspace():
            i += 1
        if i >= len(text):
            break
        obj, i = dec.raw_decode(text, i)
        objs.append(obj)
    return objs


def trim_jobs_yaml(text, keep):
    """Keep the lines before `jobs:` and each kept job's block, with the comment lines just above its key."""
    if keep is None:
        return text
    lines = text.splitlines(keepends=True)
    start = next(i for i, l in enumerate(lines) if l.rstrip() == "jobs:")
    head = lines[:start + 1]
    blocks, cur, pending = {}, None, []
    for line in lines[start + 1:]:
        m = re.match(r"^  ([A-Za-z0-9_-]+):\s*$", line)
        if m:
            cur = m.group(1)
            blocks[cur] = pending + [line]
            pending = []
        elif re.match(r"^  #", line) or not line.strip():
            pending.append(line)
        else:
            if cur is not None:
                blocks[cur].extend(pending)
                blocks[cur].append(line)
            pending = []
    missing = [k for k in keep if k not in blocks]
    assert not missing, missing
    body = []
    for k in keep:
        block = blocks[k]
        while block and not block[-1].strip():
            block = block[:-1]
        if body:
            body.append("\n")
        body.extend(block)
    return "".join(head + body)


def steps_ok(job_id, number):
    return number <= LAST_STEP.get(job_id, 10 ** 6)


for run, jobs in KEEP.items():
    rec = json.loads((d / f"run-{run}.json").read_text())
    (out / "runs").mkdir(parents=True, exist_ok=True)
    (out / "runs" / f"{run}.json").write_text(json.dumps({k: rec.get(k) for k in RUN_FIELDS}, indent=1) + "\n")
    pages = []
    for page in concat((d / f"jobs-{run}.raw").read_text()):
        kept = [j for j in page["jobs"] if j["id"] in jobs]
        for j in kept:
            j["steps"] = [s for s in j["steps"] if steps_ok(j["id"], s["number"])]
        if kept:
            pages.append(json.dumps({"total_count": page["total_count"], "jobs": kept}, separators=(",", ":")))
    (out / "jobs").mkdir(exist_ok=True)
    (out / "jobs" / f"{run}.json").write_text("".join(pages) + "\n")
    (out / "steps").mkdir(exist_ok=True)
    for f in sorted(glob.glob(str(d / f"steps-{run}-*.json"))):
        doc = json.loads(Path(f).read_text())
        conn = doc["data"]["node"]["checkSuite"]["checkRuns"]
        conn["nodes"] = [n for n in conn["nodes"] if n["databaseId"] in jobs]
        for n in conn["nodes"]:
            n["steps"]["nodes"] = [s for s in n["steps"]["nodes"] if steps_ok(n["databaseId"], s["number"])]
        if conn["nodes"]:
            (out / "steps" / Path(f).name.removeprefix("steps-")).write_text(json.dumps(doc, separators=(",", ":")) + "\n")

for head, files in HEAD_FILES.items():
    for name, keep in files.items():
        text = (d / "files" / head / ".github/workflows" / name).read_text()
        p = out / "heads" / head / ".github/workflows" / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(trim_jobs_yaml(text, keep))
for name in ("setup-bun", "install-crane"):
    src = d / "files" / "f8b63c4310df60a77c2e707868c0753ba52c17a5" / ".github/actions" / name / "action.yml"
    p = out / "heads" / "f8b63c4310df60a77c2e707868c0753ba52c17a5" / ".github/actions" / name / "action.yml"
    p.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(src, p)

for path, keep in HEAD_TREE.items():
    text = subprocess.run(["git", "-C", str(ws), "show", f"60502d9f:{path}"], capture_output=True, check=True, text=True).stdout
    p = out / "head-60502d9f" / path
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(trim_jobs_yaml(text, keep) if path.endswith((".yaml", ".yml")) and "/workflows/" in path else text)
    if path.endswith(".sh"):
        p.chmod(0o755)

(out / "logs").mkdir(exist_ok=True)
for job, (a, b) in LOG_LINES.items():
    lines = (d / "logs" / f"{job}.log").read_bytes().split(b"\n")
    (out / "logs" / f"{job}.log").write_bytes(b"\n".join(lines[a - 1:b]) + b"\n")

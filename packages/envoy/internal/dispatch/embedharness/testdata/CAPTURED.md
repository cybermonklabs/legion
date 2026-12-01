# The fixtures of this directory

These four files are what the tests of `internal/dispatch/embedharness` read of `scripts/search-measure/score_set.py`.
They were captured from that program's own code on 2026-12-01, at commit `6be54f64ac11` of this branch, before the harness read or wrote a file of its.
They were captured again on 2026-12-02, at the merge of `main` at `e4cb76f8041b`, whose set reader salts its held-out rule (`sha256('infra-4896-set-v1:'+id)` even): the queries took ids that keep each in its half under that rule.
Every name and text in them is the fixtures' own, and none is a deployment's.

| File | What it is | What wrote it |
| --- | --- | --- |
| `set.jsonl.gz` | A frozen set of three queries: `A008` of the held-out half, and `A003`, which names a project, and `P001` of the tuning half. | The builders of the set reader's own tests (`quality_set_test.py`: `agent`, `person`, `data`). |
| `set-dump.jsonl` | That set as the Go tests read it: one line with the set's version and its count of queries, then one line a query. | `packages/envoy/scripts/embed-harness.sh dump-set`, through the set reader (`quality_set.read_set`). |
| `keywords-only.jsonl.gz` | A keyword-only saved run of the set. | `score_set.py run --mode keywords_only`. |
| `saved-run.jsonl.gz` | A full-search saved run of the set. | `score_set.py run --mode full`. |

`score_set.py run` asks a Dispatch server for each answer.
No command of `scripts/search-measure` serves one, so the capture starts the stand-in server of the runner's own tests (`quality_run_test.SearchHandler`) and hands it the answers below.
That is why the command is a Python program on standard input and not `score_set.py` alone.

The keyword-only answers, in the set's order:

- `A008`: an issue the query names by its key, whose score carries the own-key lead, above an issue and a document.
- `A003`: a 503, and then a comment.
- `P001`: no result.

The full-search answers:

- `A008`: an issue, a document with the block its passage matched, a comment with its block, and a comment on a project's document, whose owner a saved run leaves null.
- `A003`: a degraded answer.
- `P001`: a 5xx on both tries, which the runner keeps as a failed query.

## The command

Run it from the repository root.
It takes about 20 seconds, since the runner waits 10 seconds before it tries a failed search again.
A new capture changes the times in the two saved runs and nothing else.

```bash
python3 -B - <<'EOF'
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
from http.server import HTTPServer
from pathlib import Path

sys.path.insert(0, "scripts/search-measure")
from quality_run import read_saved_run
from quality_run_test import SearchHandler
from quality_set import read_set
from quality_set_test import DOC, ISSUE, agent, data, person
from score_set import main

FIXTURES = Path("packages/envoy/internal/dispatch/embedharness/testdata")
DOCUMENT = DOC.removeprefix("doc:")
COMMENT = "00000000-0000-0000-0000-000000000003"
PROJECT_COMMENT = "00000000-0000-0000-0000-000000000004"
COMMIT = "0123456789abcdef0123456789abcdef01234567"
SETTINGS = {"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_DEPLOYMENT": "embed-v-4-0"}


def hit(kind, identifier, score, *, issue=None, project=None, block=None):
    """One result as GET /api/v1/search/results answers it, with the text a saved run leaves out."""
    owner = {"key": issue} if issue else {"project": project}
    row = {"id": identifier, "kind": kind, "owner": owner, "rank": score, "snippet": "text a saved run never holds"}
    if block:
        row["block_id"] = block
    return row


ANSWERS = {
    "keywords_only": ("keywords-only.jsonl.gz", [
        (200, {"results": [hit("issue", "ACME-1", 1.0081967, issue="ACME-1"),
                           hit("issue", "ACME-7", 0.0081967, issue="ACME-7"),
                           hit("document", DOCUMENT, 0.0027322, project="ACME")], "took_ms": 12}),
        (503, {}),
        (200, {"results": [hit("comment", COMMENT, 0.0014903, issue="ACME-1")], "took_ms": 7}),
        (200, {"results": [], "took_ms": 3}),
    ]),
    "full": ("saved-run.jsonl.gz", [
        (200, {"results": [hit("issue", "ACME-1", 1.0114754, issue="ACME-1"),
                           hit("document", DOCUMENT, 0.0059016, project="ACME", block="b-parcel"),
                           hit("comment", COMMENT, 0.0032787, issue="ACME-1", block="b1"),
                           hit("comment", PROJECT_COMMENT, 0.0021311, project="ACME")], "took_ms": 41}),
        (200, {"results": [hit("comment", COMMENT, 0.0014903, issue="ACME-1")], "took_ms": 9,
               "degraded": "embedder_unavailable"}),
        (500, {}),
        (502, {}),
    ]),
}

os.environ["no_proxy"] = "127.0.0.1"
set_bytes = data(agent("A008"), agent("A003", text="find a parcel", filters={"project": "ACME"}), person("P001"))
read_set(set_bytes, ISSUE)
server = HTTPServer(("127.0.0.1", 0), SearchHandler)
server.requests, server.answers = [], []
thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02})
thread.start()
try:
    with tempfile.TemporaryDirectory() as directory:
        scratch = Path(directory)
        set_path = scratch / "set.jsonl.gz"
        set_path.write_bytes(set_bytes)
        bearer = scratch / "bearer"
        bearer.write_text("stand-in\n", encoding="utf-8")
        for mode, (name, answers) in ANSWERS.items():
            server.answers = list(answers)
            status = main(["run", "--set", str(set_path), "--url", f"http://127.0.0.1:{server.server_port}",
                           "--bearer-file", str(bearer), "--mode", mode, "--pace", "0", "--label", "main",
                           "--out", str(scratch / name), "--commit", COMMIT, "--settings", json.dumps(SETTINGS)])
            if status or server.answers:
                raise SystemExit(f"{mode}: score_set.py run exited {status} with {len(server.answers)} answers unread")
            read_saved_run(scratch / name)
            shutil.copyfile(scratch / name, FIXTURES / name)
        subprocess.run(["bash", "packages/envoy/scripts/embed-harness.sh", "dump-set", "--set", str(set_path),
                        "--set-issue", ISSUE, "--out", str(FIXTURES / "set-dump.jsonl")], check=True)
        shutil.copyfile(set_path, FIXTURES / "set.jsonl.gz")
finally:
    server.shutdown()
    thread.join()
    server.server_close()
for name in ("set.jsonl.gz", "set-dump.jsonl", "keywords-only.jsonl.gz", "saved-run.jsonl.gz"):
    os.chmod(FIXTURES / name, 0o644)
EOF
```

`packages/envoy/scripts/embed-harness.test.sh` holds `set-dump.jsonl` to what `dump-set` writes of `set.jsonl.gz` now, byte for byte.
`TestHarnessReadsAndWritesScoreSetsFiles` reads `set-dump.jsonl` and `keywords-only.jsonl.gz`, and holds the saved run the harness writes to the shape of `saved-run.jsonl.gz`.

## The answers of each candidate's service

`packages/envoy/scripts/embed-capture.sh` captures them, in a `builds` Job as the evaluation account, into `<candidate>/<shape>.json` here: `query`, `passages`, `throttled` and `over-limit`, and `burst-<status>` for another failed status of the throttle's burst (the script's section of `packages/envoy/scripts/README.md` says what each holds).
None is captured yet: the capture waits on dispatch://INFRA-5539's evaluation account and deployments, and on each Voyage endpoint.

For each capture, write here the copy run's spec entry that ran it, with every name of a deployment written as its placeholder, the commit it ran at, the day, and the command that wrote the files:

```bash
packages/envoy/scripts/embed-capture.sh unpack --log "$RAW_LOG" --fixtures packages/envoy/internal/dispatch/embedharness/testdata
```

No measurement client of a candidate is written before its fixtures are here.

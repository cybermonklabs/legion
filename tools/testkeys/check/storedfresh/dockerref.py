#!/usr/bin/env python3
"""The rows of docker.tsv at one commit, from one completed run of test-target.yaml.

    SF_INVENTORY=<checkout of tools/inventory> dockerref.py <workdir> <commit> <run id | its evidence>

The third argument is the id of a GitHub run, whose evidence this downloads once, or a directory that
holds such evidence already. It needs the commit's plan and refused labels from reference.sh
(<workdir>/bazel/<commit>) and the arms' lists from `launch.sh collect`
(<workdir>/inventory/<commit>).

It lays the run's reports out as a testlogs tree and gives them to the same `observe` and refmap.py
as every other reference. A row is whole where each listed test that its targets take ran to a pass
or a failure. Bazel's own one case, of a target that died before any test, is none. Only a whole row
is copied to <workdir>/inventory. It exits 1 unless every row is whole."""

import json
import os
import pathlib
import re
import shutil
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent


def table(path):
    return [line.split("\t") for line in path.read_text().splitlines() if line and line[0] != "#"]


def evidence(made, run):
    """The directory of the run's own evidence, beside which the workflow uploads its trust record."""
    root = pathlib.Path(run)
    if run.isdigit():
        root = made / ("run-" + run)
        if not root.is_dir():
            subprocess.run(["gh", "run", "download", run, "--repo", "cybermonklabs/legion", "--dir", str(root)], check=True)
    found = [p.parent for p in sorted(root.rglob("request.json")) if "trust" not in p.parent.name]
    if len(found) != 1:
        sys.exit("STOP: %s holds %d run(s)" % (root, len(found)))
    return found[0]


def lay_out(run, commit, logs):
    """The run's reports as Bazel's own testlogs tree, one report a target."""
    request = json.loads((run / "request.json").read_text())
    if request["tested_sha"] != commit:
        sys.exit("STOP: that run tested %s" % request["tested_sha"])
    command = json.loads((run / "command.json").read_text())
    if "--nocache_test_results" not in command:
        sys.exit("STOP: that run may hold a cached result: %s" % command)
    with (run / "bep.json").open() as events:
        started = next(e["started"] for e in map(json.loads, events) if "started" in e)
    logs.mkdir(parents=True)
    (logs / "INVOCATION").write_text(started["uuid"] + "\n")
    for label in request["labels"]:
        place = label[2:].replace(":", "/")
        reports = sorted((run / "test-reports" / place).glob("run-*"))
        if len(reports) != 1:
            print("%s: %d reports, so it is left out" % (label, len(reports)))
            continue
        (logs / place).mkdir(parents=True)
        for name in ("test.log", "test.xml"):
            shutil.copy(reports[0] / name, logs / place / name)


def main(workdir, commit, run):
    workdir = pathlib.Path(workdir)
    inventory, bazel, made = workdir / "inventory" / commit, workdir / "bazel" / commit, workdir / "docker" / commit
    made.mkdir(parents=True, exist_ok=True)
    run = evidence(made, run)
    out = made / "answer"
    shutil.rmtree(out, ignore_errors=True)
    logs = out / "tree" / "ordinary" / "testlogs"
    lay_out(run, commit, logs)

    wanted = {(program, variant) for program, variant, _ in table(HERE / "docker.tsv")}
    rows = [row for row in table(HERE / "labels" / (commit + ".labels.tsv")) if tuple(row[:2]) in wanted]
    (out / "rows.tsv").write_text("".join("\t".join(row) + "\n" for row in rows))
    targets = {label for row in rows for label in row[2].split()}
    refused = {label: why for path in sorted(bazel.glob("refused.*")) for label, why in table(path) if label in targets}
    (out / "unreadable.txt").write_text("".join("%s: %s\n" % item for item in refused.items()))
    observations = out / "observations.json"
    seen = subprocess.run(
        ["python3", os.environ["SF_INVENTORY"] + "/tools/inventory/cli.py", "observe", "--bep", str(run / "bep.json"),
         "--testlogs", str(logs), "--plan", str(bazel / "plan.json"), "--commit", commit,
         "--configuration", "bazel test --config=ci --nocache_test_results", "--role", "reference",
         "--unreadable", str(out / "unreadable.txt"), "--run-id", "storedfresh-docker-" + commit[:12],
         "--out", str(observations)], capture_output=True, text=True)
    if not observations.is_file():
        sys.exit("STOP: observe wrote nothing: %s" % seen.stderr[-600:])
    print("observe: %s" % json.loads(observations.read_text())["unknown"])
    subprocess.run(["python3", str(HERE / "refmap.py"), "--observations", str(observations), "--labels", str(out / "rows.tsv"),
                    "--tree", str(out / "tree"), "--commit", commit, "--workdir", str(out), "--kind", "go"], check=False)

    filters = {row[0]: (row[1], row[2]) for row in table(HERE / "filters" / (commit + ".filters.tsv"))}
    whole = 0
    for program, variant, labels in sorted(row[:3] for row in rows):
        base = "%s.%s" % (program[2:].replace("/", "_"), variant)
        answer = out / "inventory" / commit
        takes = [filters[label] for label in labels.split()]
        listed = {name for name in (inventory / (base + ".list")).read_text().split() if name.startswith(("Test", "Fuzz", "Example"))
                  and any(re.search(run_, name) and not (skip and re.search(skip, name)) for run_, skip in takes)}
        events = [json.loads(line) for line in (answer / (base + ".run.jsonl")).read_text().splitlines()]
        ended = {e["Test"] for e in events if e["Action"] in ("pass", "fail")}
        good = (answer / (base + ".run.status")).read_text().strip() == "0" and bool(listed) and listed <= ended
        print("%s %s: %s, %d of %d listed tests ended, without an end: %s; failed: %s"
              % (program, variant, "WHOLE" if good else "NOT WHOLE", len(listed & ended), len(listed), sorted(listed - ended)[:4],
                 sorted(e["Test"] for e in events if e["Action"] == "fail")))
        if good:
            whole += 1
            for path in answer.glob(base + ".run*"):
                shutil.copy(path, inventory)
    print("dockerref.py: %d of %d rows are whole at %s" % (whole, len(wanted), commit[:12]))
    return whole != len(wanted)


if __name__ == "__main__":
    if len(sys.argv) != 4:
        sys.exit(__doc__)
    sys.exit(main(*sys.argv[1:]))

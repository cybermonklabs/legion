import copy
import json
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile


if len(sys.argv) != 5:
    sys.exit("usage: saved-control-replay.py <old-frozen> <new-frozen> <saved-run> <output-directory>")
old, new, saved, output = map(Path, sys.argv[1:])
output.mkdir(parents=True, exist_ok=False)
keep = saved / "keep"
REFS = "TestGoingRunsBacklinkCountDistinguishesPersonScope"


def command(label, args):
    result = subprocess.run(list(map(str, args)), text=True, capture_output=True)
    (output / (label + ".stdout")).write_text(result.stdout)
    (output / (label + ".stderr")).write_text(result.stderr)
    (output / (label + ".status")).write_text(str(result.returncode) + "\n")
    print(f"REPLAY {label} exit={result.returncode}")
    return result


def ordinary(control, job, tools, label, transform=lambda text: text):
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        (root / "ends").mkdir()
        (root / "keep" / job).mkdir(parents=True)
        records = [line for line in (saved / "run.conf").read_text().splitlines() if line.startswith("# EXPECT ") and json.loads(line[9:])["control"] == control]
        assert len(records) == 1, records
        (root / "run.conf").write_text(records[0] + "\n")
        (root / "submitted.jsonl").write_text(json.dumps({"id": control, "job": job}) + "\n")
        (root / "ends" / (job + ".json")).write_text("{}\n")
        (root / "keep" / job / "pod.log").write_text(transform((keep / job / "pod.log").read_text()))
        return command(label, ["bash", tools / "analyze/controls.sh", root])


ordinary_jobs = {
    "step1-ckept-1": "infra-7290-frozen-smoke-step1-ckept-1-not-a-reading-sr5l2",
    "step1-ckept-2": "infra-7290-frozen-smoke-step1-ckept-2-not-a-reading-qvvrz",
    "step1-ckept-3": "infra-7290-frozen-smoke-step1-ckept-3-not-a-reading-ck4z9",
}
for control, job in ordinary_jobs.items():
    ordinary(control, job, old, control + "-old")
    result = ordinary(control, job, new, control + "-new")
    assert result.returncode == (0 if control == "step1-ckept-1" else 1), result.stdout + result.stderr

worker = ordinary_jobs["step1-ckept-1"]
for name, transform in {
    "remove-fault": lambda text: "\n".join(line for line in text.splitlines() if "stores ACME-4's parts" not in line) + "\n",
    "change-count": lambda text: text.replace("stored count 0", "stored count 2"),
    "extra-assertion": lambda text: text + "\n=== NAME  TestTheWorkerKeepsQOfRefs/insert\n    backlink_worker_test.go:1: unexpected assertion\n",
    "extra-test": lambda text: text + "\n--- FAIL: TestAnotherCase (0.01s)\n",
    "swap-scope": lambda text: text.replace("/insert", "/delete"),
    "duplicate-node": lambda text: text + "\n--- FAIL: TestTheWorkerKeepsQOfRefs/insert (0.01s)\n",
    "skip-node": lambda text: text.replace("--- FAIL: TestTheWorkerKeepsQOfRefs/insert", "--- SKIP: TestTheWorkerKeepsQOfRefs/insert"),
}.items():
    result = ordinary("step1-ckept-1", worker, new, "worker-negative-" + name, transform)
    assert result.returncode == 1, result.stdout + result.stderr


scoped_jobs = {
    "omit-credential": "infra-7290-frozen-smoke-step1-ckept-4-not-a-reading-2lpl2",
    "omit-scoped": "infra-7290-frozen-smoke-step1-ckept-6a-not-a-reading-54nmh",
    "recorded-frame": "infra-7290-frozen-smoke-step1-ckept-6b-not-a-reading-kdz5n",
}
for control, job in scoped_jobs.items():
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        with tarfile.open(keep / job / "gcs/artifacts.tar.gz") as archive:
            for filename in ("api.jsonl", "api.status", "refs.jsonl", "refs.status"):
                data = archive.extractfile("scoped-controls/" + filename)
                assert data is not None, filename
                (root / filename).write_bytes(data.read())
        command(control + "-old", [sys.executable, "-B", old / "inputs/step1-m9/scoped-controls/judge-control.py", control, root])
        result = command(control + "-new", [sys.executable, "-B", new / "inputs/step1-m9/scoped-controls/judge-control.py", control, root])
        assert result.returncode == 0, result.stdout + result.stderr
        original = (root / "refs.jsonl").read_text()
        events = [json.loads(line) for line in original.splitlines() if line.startswith("{")]
        diagnostic = next((value for value in events if "stored count = {Count:0" in value.get("Output", "")), None)
        changes = {}
        if diagnostic is not None:
            changes["remove-fault"] = [value for value in events if value != diagnostic]
            values = copy.deepcopy(events)
            next(value for value in values if value == diagnostic)["Output"] = diagnostic["Output"].replace("Count:0", "Count:2")
            changes["change-count"] = values
            values = copy.deepcopy(events)
            next(value for value in values if value == diagnostic)["Test"] = diagnostic["Test"].rsplit("/", 1)[0] + "/another-author"
            changes["swap-scope"] = values
        else:
            values = copy.deepcopy(events)
            values.append({"Action": "output", "Package": "github.com/sjawhar/envoy/internal/dispatch/refs", "Test": REFS, "Output": "    backlink_parts_test.go:1: unexpected assertion\n"})
            changes["refs-must-stay-clean"] = values
        values = copy.deepcopy(events)
        values.append({"Action": "output", "Package": "github.com/sjawhar/envoy/internal/dispatch/refs", "Test": REFS, "Output": "    backlink_parts_test.go:1: unexpected assertion\n"})
        changes["extra-assertion"] = values
        changes["duplicate-node"] = events + [next(value for value in events if value["Action"] == "run")]
        terminal = next(value for value in events if value["Action"] in ("pass", "fail") and "Test" in value)
        changes["remove-node"] = [value for value in events if value != terminal]
        values = copy.deepcopy(events)
        next(value for value in values if value == terminal)["Action"] = "skip"
        changes["skip-node"] = values
        for name, values in changes.items():
            (root / "refs.jsonl").write_text("".join(json.dumps(value) + "\n" for value in values))
            result = command(control + "-negative-" + name, [sys.executable, "-B", new / "inputs/step1-m9/scoped-controls/judge-control.py", control, root])
            assert result.returncode == 1, result.stdout + result.stderr
        (root / "refs.jsonl").write_text(original)
        api_text = (root / "api.jsonl").read_text()
        api_events = [json.loads(line) for line in api_text.splitlines() if line.startswith("{")]
        fault = next(value for value in api_events if "want its Q," in value.get("Output", ""))
        api_changes = {
            "remove-intended-failure": [value for value in api_events if value != fault],
        }
        for name, replacement in (("change-intended-count", fault["Output"].replace("answers 3,", "answers 2,")), ("swap-intended-reader", fault["Output"].replace(" as c ", " as bob ").replace(" as a ", " as bob ").replace(" as person-scoped ", " as without-person-scope "))):
            values = copy.deepcopy(api_events)
            next(value for value in values if value == fault)["Output"] = replacement
            api_changes[name] = values
        values = copy.deepcopy(api_events)
        values.append({"Action": "output", "Package": "github.com/sjawhar/envoy/internal/dispatch/api", "Test": fault["Test"], "Output": "    backlink_read_parts_test.go:1: unrelated assertion\n"})
        api_changes["extra-api-assertion"] = values
        for name, values in api_changes.items():
            (root / "api.jsonl").write_text("".join(json.dumps(value) + "\n" for value in values))
            result = command(control + "-negative-" + name, [sys.executable, "-B", new / "inputs/step1-m9/scoped-controls/judge-control.py", control, root])
            assert result.returncode == 1, result.stdout + result.stderr
        (root / "api.jsonl").write_text(api_text)

print("PASS saved-control-replay: reader changes and rejection probes examined saved files without launching a product run")

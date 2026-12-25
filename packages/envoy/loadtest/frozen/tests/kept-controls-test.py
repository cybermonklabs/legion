import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
conf = (tools / "params-frozen.conf").read_text()
expect = [json.loads(line.removeprefix("# EXPECT ")) for line in conf.splitlines() if line.startswith("# EXPECT ")]
observed = [json.loads(line.removeprefix("# OBSERVED ")) for line in conf.splitlines() if line.startswith("# OBSERVED ")]
records = {record["control"]: record for record in expect}
history = {record["control"]: record for record in observed}
assert len(records) == len(expect), "a control has more than one active expectation"
assert history["step1-ckept-3"]["line"] == "backlink_read_parts_test.go: GET /api/v1/issues/BRK-1 as a answers 5, want its Q, 3 (Q(NULL) = 2): off by +2"
assert "20261225T192818Z-920def2d9bd1-2bc1" in history["step1-ckept-3"]["from"]

with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    run = root / "run"
    (run / "ends").mkdir(parents=True)
    (run / "keep").mkdir()
    (run / "run.conf").write_text(conf)
    entries = []
    logs = {
        "step1-ckept-2": "--- FAIL: TestEveryStoredReadAnswersQOfItsReader (0.01s)\n    backlink_read_parts_test.go:421: GET /api/v1/issues/BRK-1 as a answers 2, want its Q, 4 (Q(NULL) = 2): off by -2\n",
        "step1-ckept-3": "--- FAIL: TestEveryStoredReadAnswersQOfItsReader (0.01s)\n    backlink_read_parts_test.go:421: GET /api/v1/issues/BRK-1 as a answers 6, want its Q, 4 (Q(NULL) = 2): off by +2\n    backlink_read_parts_test.go:421: GET /api/v1/issues/BRK-1 as bob answers 6, want its Q, 2 (Q(NULL) = 2): off by +4\n",
    }
    for name, mutation in (("ckept-4", "omit-credential"), ("ckept-6a", "omit-scoped"), ("ckept-6b", "recorded-frame")):
        logs["step1-" + name] = f"SCOPED-CONTROL mutation={mutation} tree={'1' * 40}\nSCOPED-CONTROL-VERDICT mutation={mutation} status=MATCH\n"
    for name, text in logs.items():
        job = "fixture-" + name
        entries.append({"id": name, "job": job})
        (run / "ends" / f"{job}.json").write_text("{}\n")
        (run / "keep" / job).mkdir()
        (run / "keep" / job / "pod.log").write_text(text)
    (run / "submitted.jsonl").write_text("".join(json.dumps(entry) + "\n" for entry in entries))

    def judge():
        return subprocess.run(["bash", str(tools / "analyze/controls.sh"), str(run)], text=True, capture_output=True, env={**os.environ, "FROZEN": str(tools)})

    result = judge()
    assert result.returncode == 0, result.stdout + result.stderr
    assert result.stdout.count("\nMATCH ") + result.stdout.startswith("MATCH ") == 5, result.stdout
    framed = run / "keep/fixture-step1-ckept-3/pod.log"
    plain = framed.read_text()
    framed.write_text("\n".join("\x16" + line for line in plain.splitlines()) + "\n")
    result = judge()
    assert result.returncode == 0 and "MATCH step1-ckept-3 " in result.stdout, result.stdout + result.stderr
    framed.write_text(plain)
    for name, record in (("step1-ckept-2", history["step1-ckept-2"]), ("step1-ckept-3", history["step1-ckept-3"])):
        path = run / "keep" / ("fixture-" + name) / "pod.log"
        original = path.read_text()
        file, message = record["line"].split(": ", 1)
        path.write_text(f"--- FAIL: TestEveryStoredReadAnswersQOfItsReader (0.01s)\n    {file}:421: {message}\n")
        result = judge()
        assert result.returncode == 1 and f"DIFFERENT-FAILURE {name} " in result.stdout, result.stdout + result.stderr
        path.write_text(original)
    for name in ("step1-ckept-4", "step1-ckept-6a", "step1-ckept-6b"):
        path = run / "keep" / ("fixture-" + name) / "pod.log"
        original = path.read_text()
        path.write_text(original.replace("status=MATCH", "status=FAIL"))
        result = judge()
        assert result.returncode == 1 and f"MATCH {name} " not in result.stdout, result.stdout + result.stderr
        path.write_text(original)

print("PASS kept-controls-test: repaired counts accepted, historical counts rejected, strict control verdicts required")

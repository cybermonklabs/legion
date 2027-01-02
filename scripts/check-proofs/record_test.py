import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


RECORDER = Path(__file__).with_name("record.py")
HEAD = "c" * 40
DIGEST = "d" * 64
JOB_URL = "https://github.com/example/legion/actions/runs/57/job/80"
FAKE_DISPATCH = '''#!/usr/bin/env python3
import json
from pathlib import Path
import sys

root = Path(__file__).parent
if sys.argv[1:] == ["results", "--issue", "TEST-10", "--json"]:
    print((root / "live.json").read_text())
elif sys.argv[1] == "result":
    with (root / "writes.jsonl").open("a") as f:
        print(json.dumps(sys.argv[2:]), file=f)
    live = json.loads((root / "live.json").read_text())
    argv = sys.argv[2:]
    live["checks"][0]["results"].append({
        "commit_sha": argv[argv.index("--commit") + 1],
        "observed": argv[argv.index("--observed") + 1],
    })
    (root / "live.json").write_text(json.dumps(live))
else:
    sys.exit(2)
'''

FAKE_TQ = '''#!/usr/bin/env python3
import json
from pathlib import Path
import sys

root = Path(__file__).parent
assert "events.ci_jobs_public" in sys.argv[-1], sys.argv
print((root / "job.json").read_text())
'''


class RecorderTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.receipts = self.root / "receipts"
        self.receipts.mkdir()
        maps = self.root / "maps"
        maps.mkdir()
        (maps / "v-example.tsv").write_text(
            "check_sha256\trunner\ttarget\ttest\tsubtests\trole\tfault_id\tpatch\n"
            f"{DIGEST}\tbazel\t//example:proof_test\tTestProof\t-\ttreatment\t-\t-\n"
            f"{DIGEST}\tbazel\t//example:proof_test\tTestProof\t-\tcontrol\tpatch-1\tfault.patch\n"
        )
        executable = self.root / "dispatch"
        executable.write_text(FAKE_DISPATCH)
        executable.chmod(0o755)
        executable = self.root / "tq"
        executable.write_text(FAKE_TQ)
        executable.chmod(0o755)
        self.job = {"job_id": "80", "name": "infra-3570/v-example", "status": "completed",
                    "conclusion": "success", "head_sha": HEAD}
        self.live = {"block_id": "v-example", "repo": "example/legion", "when": "before_merge",
                     "sha256": DIGEST, "pass_stands": {"subjects": [{"basis": {"kind": "pull_request", "commit": HEAD}}]},
                     "results": []}
        row = {"target": "//example:proof_test", "case": "TestProof"}
        self.receipt = {"check_id": "v-example", "sha256": DIGEST, "head": HEAD, "repo": "example/legion",
                        "run_id": "57", "attempt": "1", "job": "infra-3570/v-example",
                        "event": "pull_request", "mode": "proof", "outcome": "passed", "reason": None,
                        "commands": [{"argv": ["bazel", "test", "//example:proof_test", "--test_arg=-test.run=^TestProof$"], "exit": 0},
                                     {"argv": ["bazel", "test", "//example:proof_test", "--test_arg=-test.run=^TestProof$"], "exit": 3}],
                        "cases": [row | {"phase": "baseline", "role": "treatment", "fault_id": "", "end": "pass"},
                                  row | {"phase": "fault", "role": "control", "fault_id": "patch-1", "end": "fail"}],
                        "faults": [{"kind": "control", "id": "patch-1", "patch": "fault.patch", "applied": True,
                                    "first_failing_line": "graph_test.go:23: expected both reviewers"}]}
        self.env = os.environ | {"PATH": f"{self.root}:{os.environ['PATH']}"}

    def save(self):
        (self.root / "live.json").write_text(json.dumps({"checks": [self.live]}))
        (self.receipts / "v-example.json").write_text(json.dumps(self.receipt))
        (self.root / "job.json").write_text(json.dumps(self.job))

    def invoke(self, *args):
        return subprocess.run([sys.executable, "-I", str(RECORDER), str(self.receipts), "--issue", "TEST-10",
                               "--checks", "v-example", "--map", str(self.root / "maps"), *args],
                              env=self.env, capture_output=True, text=True)

    def writes(self):
        log = self.root / "writes.jsonl"
        return [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []

    def test_pass_records_fault_evidence_and_is_idempotent(self):
        self.save()
        for _ in range(2):
            output = self.invoke()
            self.assertEqual(output.returncode, 0, output.stdout + output.stderr)
        records = self.writes()
        self.assertEqual(len(records), 1)
        command = records[0]
        self.assertEqual(command[command.index("--verdict") + 1], "pass")
        self.assertEqual(command[command.index("--commit") + 1], HEAD)
        self.assertIn(JOB_URL, command[command.index("--observed") + 1])
        self.assertIn("graph_test.go:23", command[command.index("--negative-control") + 1])
        self.assertEqual(command[command.index("--failed") + 1], "0")

    def test_absent_writes_nothing(self):
        self.receipt.update(outcome="absent", reason="ABSENT")
        self.save()
        run = self.invoke()
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertIn("ABSENT", run.stdout)
        self.assertEqual(self.writes(), [])

    def test_rows_only_receipt_writes_no_result(self):
        self.receipt.update(job="rows of v-example", counts=False)
        self.job["name"] = self.receipt["job"]
        self.save()
        run = self.invoke()
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn("v-example: rows-only proof", run.stdout)
        self.assertEqual(self.writes(), [])

    def test_dry_run_prints_the_complete_command_without_recording(self):
        self.save()
        run = self.invoke("--dry-run")
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertIn("dispatch result", run.stdout)
        self.assertIn("bazel test", run.stdout)
        self.assertEqual(self.writes(), [])

    def test_failed_treatment_records_the_actual_failure_count(self):
        self.receipt.update(outcome="failed", reason="TREATMENT_RED")
        self.job["conclusion"] = "failure"
        self.receipt["cases"][0]["end"] = "fail"
        self.save()
        run = self.invoke()
        self.assertEqual(run.returncode, 0, run.stderr)
        command, = self.writes()
        self.assertEqual(command[command.index("--verdict") + 1], "fail")
        self.assertEqual(command[command.index("--failed") + 1], "1")

    def test_refuses_a_retired_digest_nondeciding_head_or_missing_case(self):
        for key, value in (("sha256", "e" * 64), ("head", "b" * 40), ("cases", self.receipt["cases"][:1])):
            with self.subTest(key=key):
                original = self.receipt[key]
                self.receipt[key] = value
                self.save()
                run = self.invoke()
                self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                self.assertEqual(self.writes(), [])
                self.receipt[key] = original

    def test_manual_dispatch_proof_records_the_requested_commit(self):
        self.receipt.update(job="manual: infra-3570/v-example", event="workflow_dispatch")
        self.job.update(name=self.receipt["job"], head_sha="9" * 40)
        self.save()
        run = self.invoke()
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        command, = self.writes()
        self.assertEqual(command[command.index("--commit") + 1], HEAD)

    def test_refuses_evidence_from_a_failed_github_job(self):
        self.job["conclusion"] = "failure"
        self.save()
        run = self.invoke()
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn("job concluded failure", run.stderr)
        self.assertEqual(self.writes(), [])

    def test_trial_name_cannot_record_a_dispatch_verdict(self):
        self.receipt["job"] = self.job["name"] = "trial: infra-3570/v-example"
        self.save()
        run = self.invoke()
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertEqual(self.writes(), [])


if __name__ == "__main__":
    unittest.main()

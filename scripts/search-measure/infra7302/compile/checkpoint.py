#!/usr/bin/env python3
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import uuid


sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
SHARED_PATH = HERE / "shared/cb-totals/phase-checkpoint.py"
SPEC = importlib.util.spec_from_file_location("compile_shared_checkpoint", SHARED_PATH)
SHARED = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SHARED)
PATCHES = [f"cb-hidden-rows/e-{kind}.patch" for kind in ("issue", "ask", "message", "document", "comment")]
PATCHES += [f"cb-hidden-rows/plans/controls/e-inline-{kind}.patch"
            for kind in ("issue", "ask", "message", "other-project")]
SETS = "cb-degraded/s2 cb-degraded/request-line cb-hidden-rows/plans control-l control-m control-e control-w code-facts"


def identity(tree, expected, output):
    actual = subprocess.check_output(["git", "-C", tree, "rev-parse", "HEAD"], text=True).strip()
    measurement = subprocess.check_output(["git", "-C", str(HERE), "rev-parse", "HEAD"], text=True).strip()
    paths = [HERE / "retain.sh", HERE / "vet.sh", Path(__file__).resolve(), SHARED_PATH,
             HERE / "shared/ci-step/checkpoint.py", ROOT / "cb-keyword-upkeep/code-facts/main.go",
             ROOT / "cb-keyword-upkeep/code-facts/BUILD.bazel",
             ROOT / "cb-degraded/s2/testdata/infra7302_s2_test.go",
             ROOT / "cb-degraded/s2/testdata/infra7302_trace_test.go",
             ROOT / "cb-degraded/request-line/testdata/infra7302_request_line_test.go",
             ROOT / "cb-hidden-rows/plans/testdata/infra7302_hidden_rows_plans_test.go",
             ROOT / "cb-degraded/s2/controls/pass-drops-project.patch",
             ROOT / "cb-degraded/request-line/controls/m-line-drops-cause.patch",
             ROOT / "cb-hidden-rows/plans/controls/e-walk-reads-every-project.patch"]
    paths += [ROOT / name for name in PATCHES]
    value = {
        "schema": "compile-phase-identity-v1", "attempt": uuid.uuid4().hex,
        "created_at": SHARED.now(), "actual_head": actual, "expected_head": expected,
        "measurement_head": measurement, "vet_sets": SETS,
        "command": ["bash", str(HERE / "retain.sh")],
        "command_sha256": SHARED.CHECKPOINT.digest(HERE / "retain.sh"),
        "inputs": [{"path": str(path.relative_to(ROOT)), "sha256": SHARED.CHECKPOINT.digest(path)}
                   for path in paths],
        "run": {key: os.environ.get(env) for key, env in (
            ("job_name", "PROOF_JOB_NAME"), ("job_uid", "PROOF_JOB_UID"),
            ("pod_name", "PROOF_POD_NAME"), ("pod_uid", "PROOF_POD_UID"),
            ("namespace", "PROOF_NAMESPACE"), ("image", "PROOF_IMAGE"),
        )},
        "stream_contract": "stdout and stderr retained separately; no cross-stream interleaving claim",
        "errors": [],
    }
    if (not re.fullmatch(r"[0-9a-f]{40}", expected) or actual != expected
            or not re.fullmatch(r"[0-9a-f]{40}", measurement)
            or any(not entry for entry in value["run"].values())):
        value["errors"].append("source/measurement head or runner Job/Pod/image identity is unavailable or inconsistent")
    SHARED.write_new_json(Path(output) / "checkpoint-identity.json", value)
    return 0


def evidence_files(output, phase):
    names = ["checkpoint-identity.json", "steps.tsv", "command.txt", "initial-status.txt",
             f"{phase}.log", f"{phase}.exit", f"{phase}.stdout", f"{phase}.stderr"]
    if phase == "patch-checks":
        names.append("patch-checks.tsv")
        for patch in PATCHES:
            leaf = patch.replace("/", "_")
            names += [f"patch-checks/{leaf}.stdout", f"patch-checks/{leaf}.stderr"]
    if phase == "vet":
        names += ["patch-checks.tsv", "identity.txt", "sets.tsv"]
    if phase == "code-facts-build":
        names.append("vet.exit")
    if phase == "final-status":
        names += ["vet.exit", "code-facts-build.exit", "code-facts.sha256", "code-facts.bytes", "final-status.txt"]
    return names


class CompilePhase(SHARED.Phase):
    def __init__(self, args):
        super().__init__(args)
        self.prefix = f"compile/{self.identity['attempt']}/{self.phase}"


SHARED.evidence_files = evidence_files
SHARED.Phase = CompilePhase


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "identity":
        if len(sys.argv) != 5:
            print("usage: checkpoint.py identity TREE EXPECTED_HEAD OUTPUT", file=sys.stderr)
            sys.exit(64)
        try:
            sys.exit(identity(*sys.argv[2:]))
        except (OSError, ValueError, subprocess.SubprocessError) as error:
            print(f"compile identity unavailable: {error}", file=sys.stderr)
            sys.exit(2)
    sys.exit(SHARED.main())

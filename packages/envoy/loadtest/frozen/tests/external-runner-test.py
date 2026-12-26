import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

from external_runner_fixture import RUNNER_SHA256, check_receipt, pin_fixture


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    local = work / "tools"
    shutil.copytree(tools / "render", local / "render")
    lag = Path("inputs/step2-m9/write-lag/clag/make-clag.sh")
    (local / lag).parent.mkdir(parents=True)
    shutil.copy2(tools / lag, local / lag)
    external = work / "external bundle"
    external.mkdir()
    runner = external / "legion-remote-test.sh"
    runner.write_text('#!/usr/bin/env bash\nprintf "%s\\n" "$@" > "$CALLED"\nexit "${RUNNER_STATUS:-0}"\n')
    runner.chmod(0o755)
    pin_fixture(tools, local, runner)
    table = external / "pkgcache-env.json"
    original_runner, original_table = runner.read_bytes(), table.read_bytes()
    called = work / "called"
    receipt = work / "direct.remote-test.receipt"
    environment = {**os.environ, "FROZEN_REMOTE_TEST_DIR": str(external), "CALLED": str(called)}
    select = '. "$1/runtime/frozen-remote-test.sh"; frozen_remote_test_select; frozen_remote_test "$2" --ref fixture --dry-run --sh "payload unchanged"'
    result = subprocess.run(["bash", "-euc", select, "fixture", str(local), str(receipt)], env=environment, text=True, capture_output=True)
    assert result.returncode == 0, result.stdout + result.stderr
    assert called.read_text().splitlines() == ["--ref", "fixture", "--dry-run", "--sh", "payload unchanged"]
    check_receipt(receipt, runner)
    result = subprocess.run(["bash", "-euc", select, "fixture", str(local), str(receipt)], env={**environment, "RUNNER_STATUS": "23"}, text=True, capture_output=True)
    assert result.returncode == 23, result.stdout + result.stderr

    controls = work / "controls"
    controls.write_text("")
    head = "a" * 40
    base = "b" * 40
    environment.update(HEAD=head, BASE=base, CPAGE_HEAD=head, SEED_TREE=base, CPAGE_CONTROLS=str(controls), CPAGE_POOL_IDLE="production", CPAGE_FIRST_SAVE_POOL_IDLE="15s")
    for defect in ("unset", "empty", "directory-absent", "runner-absent", "runner-mismatch", "runner-not-executable", "table-absent", "table-mismatch"):
        runner.write_bytes(original_runner)
        runner.chmod(0o755)
        table.write_bytes(original_table)
        env = dict(environment)
        if defect == "unset":
            env.pop("FROZEN_REMOTE_TEST_DIR")
        elif defect == "empty":
            env["FROZEN_REMOTE_TEST_DIR"] = ""
        elif defect == "directory-absent":
            env["FROZEN_REMOTE_TEST_DIR"] = str(work / "absent")
        elif defect == "runner-absent":
            runner.unlink()
        elif defect == "runner-mismatch":
            runner.write_bytes(original_runner + b"\n")
        elif defect == "runner-not-executable":
            runner.chmod(0o644)
        elif defect == "table-absent":
            table.unlink()
        elif defect == "table-mismatch":
            table.write_bytes(original_table + b"\n")
        for family, command in (
            ("step1", ["bash", str(local / "render/step1.sh"), "cdb"]),
            ("cpage", ["bash", str(local / "render/cpage.sh"), "c1"]),
            ("clag", ["bash", str(local / lag), head, base, base, str(controls), str(work / (defect + "-clag"))]),
        ):
            called.unlink(missing_ok=True)
            output = work / (defect + "-" + family + ".json")
            result = subprocess.run(command, env={**env, "OUT": str(output)}, text=True, capture_output=True)
            assert result.returncode != 0 and "frozen-remote-test:" in result.stderr, (defect, family, result.stdout, result.stderr)
            assert not called.exists() and not output.exists(), (defect, family)
            assert not output.with_suffix(".remote-test.receipt").exists(), (defect, family)
            assert not (work / (defect + "-clag.remote-test.receipt")).exists(), defect

    runner.write_bytes(original_runner)
    runner.chmod(0o755)
    table.write_bytes(original_table)
    called.unlink(missing_ok=True)
    production = work / "production"
    (production / "runtime").mkdir(parents=True)
    production_helper = (tools / "runtime/frozen-remote-test.sh").read_text()
    overrides = {
        "FROZEN_REMOTE_TEST_RUNNER_SHA256": hashlib.sha256(original_runner).hexdigest(),
        "FROZEN_REMOTE_TEST_TABLE_SHA256": hashlib.sha256(original_table).hexdigest(),
    }
    for subject in ("runner", "table"):
        helper = production_helper
        if subject == "table":
            helper = helper.replace(RUNNER_SHA256, overrides["FROZEN_REMOTE_TEST_RUNNER_SHA256"])
        (production / "runtime/frozen-remote-test.sh").write_text(helper)
        for supplied in (overrides, {"runner_sha256": overrides["FROZEN_REMOTE_TEST_RUNNER_SHA256"], "table_sha256": overrides["FROZEN_REMOTE_TEST_TABLE_SHA256"]}):
            result = subprocess.run(["bash", "-euc", select, "production", str(production), str(work / "rejected.receipt")], env={**environment, **supplied}, text=True, capture_output=True)
            assert result.returncode != 0 and "SHA-256 mismatch" in result.stderr, result.stdout + result.stderr
            filename = "legion-remote-test.sh" if subject == "runner" else "pkgcache-env.json"
            assert filename + " SHA-256 mismatch" in result.stderr, result.stderr
            assert not called.exists() and not (work / "rejected.receipt").exists()

print("PASS external-runner-test: external bundle selected, arguments/status preserved, receipts recorded, all renderer families reject missing/mismatched inputs before invocation, production pins cannot be overridden")

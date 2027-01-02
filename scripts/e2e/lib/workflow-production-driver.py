import argparse
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile
from urllib.parse import parse_qs, urlsplit


SPEC = importlib.util.spec_from_file_location("workflow_receipt", Path(__file__).with_name("workflow-production.py"))
contract = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(contract)
ROOT = Path(__file__).resolve().parents[3]
TEST = "^TestWorkflowProductionDriver$"
PERSON_REF = "b01a9ff47b6877230941cdb637ae7666e564a7d2"
PATCHED = frozenset(("accept_late_report", "live_manager", "management_fence", "parent_approval", "access_bypass"))
CONTROLS = {
    "launch_identity": ("launch_identity", "launch-identity: the stored launch does not have the recorded pull request identity"),
    "omit_current_take": ("subset", "omit-current-take: subset-grant has no observation of a committed Take"),
    "replace_retained_attempt": ("planned_handover", "replace-retained-attempt: handover changed the original attempt"),
    "unrelated_check_pass": ("subset", "unrelated-check-pass: the enclosing issue has no verified close at the delivered revision"),
    "stop_source_only": ("backlog_source", "stop-source-only: the original outside launch cannot submit its fresh current report"),
    "omit_shutdown": ("backlog_executing_immediate", "omit-shutdown: the original process stayed alive without a recorded execution end"),
    "accept_late_report": ("backlog_executing_delayed", "accept-late-report: the late report changed the current result"),
    "ignore_cross_project_wait": ("subset", "ignore-cross-project-wait: the consumer started before the original result"),
    "live_manager": ("unplanned_takeover", "live-manager: Dispatch granted"),
    "management_fence": ("management_fence", "management-fence: the former architect changed the selection or the current plan grant"),
    "parent_approval": ("subset", "parent-approval: Dispatch granted"),
    "access_bypass": ("subset", "access-bypass: Dispatch did not refuse the take for the wrong source repository"),
}


def arguments():
    parser = argparse.ArgumentParser(allow_abbrev=False)
    parser.add_argument("--ref", required=True)
    parser.add_argument("--run-id", required=True)
    parser.add_argument("--evidence-dir", required=True, type=Path)
    parser.add_argument("--receipt", required=True, type=Path)
    parser.add_argument("--human-login", required=True, choices=(contract.HUMAN_LOGIN,))
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--case", choices=tuple(CONTROLS) + contract.CASES)
    return parser.parse_args()


def binary_stamp(path, ref, require_clean=True):
    contract.require(path.is_file() and os.access(path, os.X_OK))
    info = subprocess.check_output(["go", "version", "-m", path], stderr=subprocess.DEVNULL, text=True)
    settings = dict(line.split("=", 1) for line in info.splitlines() if line.startswith("\tbuild\t") and "=" in line)
    contract.require(settings.get("\tbuild\tvcs.revision") == ref)
    if require_clean:
        contract.require(settings.get("\tbuild\tvcs.modified") == "false")


def local_database(env):
    dsn = urlsplit(env.get("LEGION_TEST_PG_DSN", ""))
    contract.require(dsn.scheme in ("postgres", "postgresql") and dsn.hostname in ("127.0.0.1", "::1"))
    contract.require(dsn.port is not None and len(dsn.path) > 1 and not dsn.fragment)
    parameters = parse_qs(dsn.query, keep_blank_values=True)
    contract.require(not (parameters.keys() - {"sslmode"}))
    for name in ("PGHOST", "PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD"):
        env.pop(name, None)
    env["BROKER_TEST_DATABASE_URL"] = env["LEGION_TEST_PG_DSN"]


def validate_inputs(args, env):
    contract.require(contract.REF.fullmatch(args.ref) and re.fullmatch(r"[0-9a-f]{32}", args.run_id))
    contract.require(args.evidence_dir.is_absolute() and args.evidence_dir.is_dir())
    contract.require(args.receipt == args.evidence_dir / "receipt.json" and not args.receipt.exists())
    contract.require(args.case is None or args.dry_run)
    contract.require(contract.read_git(ROOT, "rev-parse", "HEAD").strip().decode() == args.ref)
    if not args.dry_run:
        contract.require(contract.ref_on_main(args.ref))
    contract.read_git(ROOT, "diff", "--quiet", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "HEAD", "--")
    contract.require(env["WORKFLOW_PRODUCTION_TEST_PERSON_REF"] == PERSON_REF)
    test_person = contract.verify_test_person_checkout(env["WORKFLOW_PRODUCTION_TEST_PERSON_CHECKOUT"], PERSON_REF)
    env["WORKFLOW_PRODUCTION_TEST_PERSON_CHECKOUT"] = str(test_person)
    kit = contract.input_path(env["WORKFLOW_PRODUCTION_KIT"])
    contract.require(kit.is_dir())
    for name in ("driver", "dispatch", "listener", "legion", "fixturebuckets"):
        binary_stamp(kit / name, args.ref)
    for name in PATCHED:
        if args.case in (None, name):
            binary_stamp(kit / name / "dispatch", args.ref, require_clean=False)
    local_database(env)
    env.update({
        "LEGION_E2E_REPO_ROOT": str(ROOT), "LEGION_E2E_CHECKOUT_ROOT": str(ROOT),
        "LEGION_E2E_LEGION_BINARY": str(kit / "legion"),
        "WORKFLOW_PRODUCTION_MODE": "dry" if args.dry_run else "gateway",
    })
    for name in ("LEGION_TEST_BUILD_BAZEL", "LEGION_E2E_COMPOSED_PRODUCTION_CONTROL", "OMP_SESSION_SQL_DSN", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE"):
        env.pop(name, None)
    if args.dry_run:
        for name in ("WORKFLOW_PRODUCTION_GATEWAY_SECRET", "LEGION_E2E_MODEL_BASE_URL", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY"):
            env.pop(name, None)
    else:
        gateway = urlsplit(env.get("LEGION_E2E_MODEL_BASE_URL", ""))
        contract.require(gateway.scheme == "https" and gateway.hostname and not (gateway.username or gateway.password or gateway.query or gateway.fragment))
        contract.require(re.fullmatch(r"[A-Za-z][A-Za-z0-9_.-]*", env.get("WORKFLOW_PRODUCTION_GATEWAY_SECRET", "")))
        contract.require(shutil.which("agent-secrets") and os.access(env["LEGION_OMP_PATH"], os.X_OK))
    return kit


def save_json(path, value):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as file:
        json.dump(value, file, sort_keys=True)
        file.write("\n")


def run_fixture(kit, case, control, env, scratch):
    row_path = scratch / "row.json"
    row_path.unlink(missing_ok=True)
    patched = kit / control if control in PATCHED else kit
    child_env = env | {
        "WORKFLOW_PRODUCTION_CASE": case, "WORKFLOW_PRODUCTION_ROW": str(row_path),
        "LEGION_E2E_COMPOSED_PRODUCTION_CONTROL": control.replace("_", "-"),
        "LEGION_E2E_COMPOSED_EVIDENCE": str(scratch), "TMPDIR": str(scratch),
        "LEGION_E2E_PREBUILT_ENVOY": str(patched), "CHECK_STATES_LISTENER_BIN": str(kit / "listener"),
    }
    command = [kit / "driver", "-test.run", TEST, "-test.count=1", "-test.timeout=12m"]
    with subprocess.Popen(command, cwd=ROOT, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT, env=child_env) as child:
        def forward(signum, _frame):
            child.send_signal(signum)
            raise InterruptedError

        watched = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)
        previous = {signum: signal.signal(signum, forward) for signum in watched}
        try:
            output, _ = child.communicate()
        finally:
            for signum, handler in previous.items():
                signal.signal(signum, handler)
    failed_at = re.findall(rb"(?m)^\s+([a-z0-9_]+\.go):([1-9][0-9]*):", output)
    row = None
    if control:
        expected = CONTROLS[control][1].encode()
        hit = any(line.lstrip().partition(b": ")[2].startswith(expected) for line in output.splitlines())
        passed = child.returncode == 1 and hit and not row_path.exists()
    else:
        passed = child.returncode == 0 and row_path.is_file()
        if passed:
            try:
                with row_path.open("rb") as file:
                    row = json.loads(file.read(contract.MAX_RECEIPT_BYTES + 1), object_pairs_hook=contract.unique_object)
                passed = contract.matches(row, contract.COMMON | contract.CASE_SCHEMAS[case])
            except (ValueError, OSError, RecursionError):
                passed = False
    print(json.dumps({"case": control or case, "ok": passed, "status": child.returncode,
                      "assertion": bool(control and passed), "row": int(row_path.is_file()),
                      "locations": [f"{file.decode()}:{line.decode()}" for file, line in failed_at[:8]]}), flush=True)
    return passed, row


def main():
    args = arguments()
    os.umask(0o077)
    try:
        env = os.environ.copy()
        kit = validate_inputs(args, env)
        contract.require(tuple(CONTROLS) == contract.CONTROLS)
    except (ValueError, OSError, subprocess.SubprocessError, KeyError):
        print('{"ok":false,"code":2}', flush=True)
        return 2
    rows = {}
    controls = {}
    try:
        with tempfile.TemporaryDirectory(prefix="workflow-fixtures.", dir="/tmp") as directory:
            scratch = Path(directory)
            for name in contract.CASES:
                if args.case in (None, name):
                    ok, row = run_fixture(kit, name, "", env, scratch)
                    if ok:
                        rows[name] = row
            for name, (case, _) in CONTROLS.items():
                if args.case in (None, name):
                    ok, _ = run_fixture(kit, case, name, env, scratch)
                    if ok:
                        controls[name] = True
        if args.case is not None:
            return 0 if args.case in rows or args.case in controls else 1
        if len(rows) != len(contract.CASES) or len(controls) != len(CONTROLS):
            return 1
        receipt = {
            "ref": args.ref, "test_person_ref": PERSON_REF, "run_id": args.run_id,
            "builds": dict.fromkeys(("legion", "dispatch", "dispatch_cli", "envoy"), args.ref),
            "isolated": True, "real_agent_runs": not args.dry_run, "release_verified": not args.dry_run,
            "fixtures": rows, "controls": controls,
        }
        save_json(args.receipt, receipt)
        contract.validated_receipt(args.receipt, args.ref, PERSON_REF, args.run_id, dry_run=args.dry_run)
        return 0
    except (ValueError, OSError, subprocess.SubprocessError, KeyError):
        print('{"ok":false,"code":4}', flush=True)
        return 4


if __name__ == "__main__":
    sys.exit(main())

import json
import os
from pathlib import Path
import re
import signal
import stat
import subprocess
import sys
import uuid


REF = re.compile(r"(?!0{40})[0-9a-f]{40}")
UUID = re.compile(r"(?!00000000-0000-0000-0000-000000000000)[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}")
ISSUE = re.compile(r"[A-Z][A-Z0-9]{1,9}-[1-9][0-9]{0,18}")
WORK_TASK_KEY = re.compile(r"(?:default/)?[a-z0-9][a-z0-9-]{0,63}")
PATH = re.compile(r"/[a-zA-Z0-9_./-]+")
HUMAN_LOGIN = "workflow-person@example.test"
MAX_RECEIPT_BYTES = 64 * 1024
TEST_PERSON_SOURCE = "packages/dispatch/e2e/test-person"
TEST_PERSON_FILES = ("start-issuer.sh", "enrol-person.sh", "driver.ts", "check-event.sh", "event.jq", "realm.jq")
CASES = (
    "unplanned_takeover", "planned_handover", "subset",
    "backlog_source", "backlog_executing_immediate", "backlog_executing_delayed",
)
CONTROLS = (
    "launch_identity", "omit_current_take", "replace_retained_attempt", "unrelated_check_pass",
    "stop_source_only", "omit_shutdown", "accept_late_report", "ignore_cross_project_wait",
    "live_manager", "management_fence", "parent_approval", "access_bypass",
)


def positive(value):
    return type(value) is int and 0 < value <= 2**63 - 1


def nonnegative(value):
    return type(value) is int and 0 <= value <= 2**63 - 1


def matches(value, rule):
    if type(rule) is dict:
        return type(value) is dict and value.keys() == rule.keys() and all(
            matches(value[key], kind) for key, kind in rule.items()
        )
    if type(rule) is list:
        return type(value) is list and all(matches(item, rule[0]) for item in value)
    if isinstance(rule, re.Pattern):
        return type(value) is str and rule.fullmatch(value) is not None
    if callable(rule):
        return rule(value)
    return type(value) is type(rule) and value == rule


def require(condition):
    if not condition:
        raise ValueError("invalid workflow production receipt")


def unique_object(pairs):
    result = dict(pairs)
    require(len(result) == len(pairs))
    return result


GRANT = {"task": WORK_TASK_KEY, "attempt": UUID, "team_run": UUID}
LAUNCH = {**GRANT, "number": positive, "binding_id": UUID}
REPORT = {"id": UUID, "attempt": UUID, "launch": positive, "binding_id": UUID, "count": 1}


def task_key(value):
    return value == "@plan" or matches(value, WORK_TASK_KEY)


OBSERVATION = {
    "plan": lambda value: value is None or matches(value, UUID),
    "tasks": [task_key],
    "attempts": [{**GRANT, "task": task_key, "current": lambda value: type(value) is bool}],
    "merge_heads": [REF],
    "verification_passes": nonnegative,
}
MOVE = {
    "issue": ISSUE, "event_type": "issue.updated", "status": "backlog", "event_id": positive,
    "head_before": positive, "before_seq": positive, "event_seq": positive, "committed_seq": positive, "oidc_cookie": True,
    "actor": {"kind": "user", "id": HUMAN_LOGIN, "proven": True},
}
COMMON = {
    "source": ISSUE, "executing_issue": ISSUE, "spec_approval": UUID, "plan_after": UUID,
    "take": GRANT, "launch": LAUNCH, "input_head_before": REF, "input_head_after": REF,
    "current_take_observed": True, "canonical_work_preserved": True,
    "parentage_unchanged": True, "no_duplicate_team": True,
    "before": OBSERVATION, "after": OBSERVATION,
}
PLAN_TAKE = {
    "take": {**GRANT, "task": "@plan"}, "launch": {**LAUNCH, "task": "@plan"},
    "plan_selected_before_implementation": True, "report": REPORT,
}
BACKLOG = {"move": MOVE, "earlier_receipt": UUID, "earlier_receipt_preserved": True, "replacement_launches": 0}
EXECUTING_STOP = {
    "stop_binding_id": UUID, "ended_binding_id": UUID, "grant_released": True,
    "source_issue_unchanged": True, "current_report_count": 0,
}
CASE_SCHEMAS = {
    "unplanned_takeover": {**PLAN_TAKE, "no_selected_plan_before": True},
    "planned_handover": {
        "plan_take": {**GRANT, "task": "@plan"},
        "plan_before": UUID, "retained_before": LAUNCH, "retained_after": LAUNCH,
        "report": REPORT, "retained_report": REPORT, "unheld_tasks_taken": positive,
    },
    "subset": {
        "plan_before": UUID, "source_open_after_partial_take": True, "report": REPORT,
        "parent_before": ISSUE, "parent_after": ISSUE, "parent_view_child": ISSUE, "child_view_parent": ISSUE,
        "consumer": {
            "issue": ISSUE, "task": WORK_TASK_KEY, "independent_task": WORK_TASK_KEY, "input_receipt": UUID,
            "dependent_starts_before": 0, "dependent_starts_after": 1,
            "independent_starts_before": 1, "independent_starts_after": 1,
        },
        "verification": {
            "issue": ISSUE, "pending_before": True, "delivered_head": REF, "result_head": REF,
            "result_id": UUID, "source_result_id": UUID,
            "merge_event_id": positive, "source_close_event_id": positive, "close_event_id": positive,
        },
    },
    "backlog_source": {
        **BACKLOG, "plan_before": UUID, "report": REPORT, "original_launch_alive": True, "executing_issue_unchanged": True,
    },
    "backlog_executing_immediate": {**BACKLOG, **EXECUTING_STOP, "plan_before": UUID},
    "backlog_executing_delayed": {
        **BACKLOG, **EXECUTING_STOP, "plan_before": UUID,
        "historical_report": REPORT, "late_report_before_release": True, "original_alive_for_late_report": True,
        "current_result_unchanged": True, "replay_preserved_end": True, "replay_replacement_launches": 0,
    },
}


def require_report(report, launch):
    require(report["attempt"] == launch["attempt"] and report["launch"] == launch["number"])
    require(report["binding_id"] == launch["binding_id"])


def validate_fixtures(fixtures):
    issues, attempts, teams, bindings, reports, move_events = (set() for _ in range(6))
    projects = set()
    for name, row in fixtures.items():
        source, executing = row["source"], row["executing_issue"]
        source_project, executing_project = source.split("-")[0], executing.split("-")[0]
        require(source_project != executing_project)
        projects.update((source_project, executing_project))
        require(source not in issues and executing not in issues)
        issues.update((source, executing))
        launch, take = row["launch"], row["take"]
        require(all(take[key] == launch[key] for key in GRANT))
        before, after = row["before"], row["after"]
        require(before["plan"] == row.get("plan_before") and after["plan"] == row["plan_after"])
        require(take["task"] in after["tasks"] and set(before["tasks"]).issubset(after["tasks"]))
        require(any(all(attempt[key] == take[key] for key in GRANT) for attempt in after["attempts"]))
        for observation in (before, after):
            require(len(observation["tasks"]) == len(set(observation["tasks"])))
            observed_attempts = {attempt["attempt"] for attempt in observation["attempts"]}
            require(len(observation["attempts"]) == len(observed_attempts))
        require(row["input_head_before"] == row["input_head_after"])
        require(take["attempt"] not in attempts and take["team_run"] not in teams and launch["binding_id"] not in bindings)
        attempts.add(take["attempt"])
        teams.add(take["team_run"])
        bindings.add(launch["binding_id"])
        if "report" in row:
            report = row["report"]
            require_report(report, launch)
            require(report["id"] not in reports)
            reports.add(report["id"])
        if "move" in row:
            move = row["move"]
            require(launch["number"] == 1)
            require(move["issue"] == (source if name == "backlog_source" else executing))
            require(move["event_seq"] == move["committed_seq"] and move["event_seq"] > move["before_seq"])
            require(move["event_id"] > move["head_before"])
            require(move["event_id"] not in move_events and row["earlier_receipt"] not in reports)
            move_events.add(move["event_id"])
            reports.add(row["earlier_receipt"])
            row["move"] = {
                "issue": move["issue"], "event_id": move["event_id"], "head_before": move["head_before"],
                "before_seq": move["before_seq"],
                "event_seq": move["event_seq"], "human_actor": True,
            }
        if "stop_binding_id" in row:
            require(row["stop_binding_id"] == row["ended_binding_id"] == launch["binding_id"])
        if "historical_report" in row:
            historical = row["historical_report"]
            require_report(historical, launch)
            require(historical["id"] not in reports)
            reports.add(historical["id"])
        if "plan_before" in row:
            require(row["plan_before"] == row["plan_after"])

    require(len(projects) == 2)
    handover = fixtures["planned_handover"]
    plan_take = handover["plan_take"]
    require(plan_take["attempt"] not in attempts and plan_take["team_run"] == handover["take"]["team_run"])
    retained = handover["retained_before"]
    require(retained == handover["retained_after"])
    require(retained["attempt"] not in attempts and retained["binding_id"] not in bindings and retained["team_run"] not in teams)
    require(handover["retained_report"]["id"] not in reports)
    require_report(handover["retained_report"], retained)

    subset = fixtures["subset"]
    parent = subset["parent_before"]
    require(parent not in issues and parent == subset["parent_after"] == subset["child_view_parent"])
    require(parent.split("-")[0] in projects)
    require(subset["source"] == subset["parent_view_child"])
    consumer = subset["consumer"]
    require(consumer["issue"] not in issues and consumer["issue"].split("-")[0] == subset["executing_issue"].split("-")[0])
    require(consumer["task"] != consumer["independent_task"] and consumer["input_receipt"] == subset["report"]["id"])
    verification = subset["verification"]
    require(verification["issue"] == parent and verification["result_head"] == verification["delivered_head"])
    require(verification["source_result_id"] != verification["result_id"])
    require(verification["merge_event_id"] < verification["source_close_event_id"] < verification["close_event_id"])


def validated_receipt(path, ref, test_person_ref, run_id, *, dry_run=False):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as file:
        mode = os.fstat(file.fileno()).st_mode
        require(stat.S_ISREG(mode) and mode & 0o077 == 0)
        contents = file.read(MAX_RECEIPT_BYTES + 1)
    require(len(contents) <= MAX_RECEIPT_BYTES)
    receipt = json.loads(contents.decode("utf-8"), object_pairs_hook=unique_object)
    require(matches(receipt, {
        "ref": ref, "test_person_ref": test_person_ref, "run_id": run_id,
        "builds": dict.fromkeys(("legion", "dispatch", "dispatch_cli", "envoy"), ref),
        "isolated": True, "real_agent_runs": not dry_run, "release_verified": not dry_run,
        "fixtures": {name: {**COMMON, **CASE_SCHEMAS[name]} for name in CASES},
        "controls": dict.fromkeys(CONTROLS, True),
    }))
    validate_fixtures(receipt["fixtures"])
    return receipt


def input_path(value):
    require(PATH.fullmatch(value) is not None)
    path = Path(value).resolve(strict=True)
    require(PATH.fullmatch(str(path)) is not None)
    return path


def read_git(root, *args):
    git = ["git", "--no-optional-locks", "-c", "core.fsmonitor=false", "-C", str(root)]
    env = {
        "PATH": os.defpath, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
        "GIT_NO_REPLACE_OBJECTS": "1", "GIT_NO_LAZY_FETCH": "1", "GIT_TERMINAL_PROMPT": "0",
    }

    return subprocess.check_output([*git, *args], env=env, stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def ref_on_main(ref):
    root = Path(__file__).resolve().parents[3]
    main = "refs/remotes/origin/main"
    if read_git(root, "rev-parse", "--verify", f"{main}^{{commit}}").strip() == ref.encode("ascii"):
        return True
    if read_git(root, "cat-file", "-t", ref).strip() != b"commit":
        return False
    return ref.encode("ascii") in read_git(root, "rev-list", "--first-parent", main).splitlines()


def verify_test_person_checkout(value, ref):
    checkout = Path(value)
    require(checkout.is_absolute())
    checkout = checkout.resolve(strict=True)
    require(read_git(checkout, "rev-parse", "--show-toplevel") == os.fsencode(checkout) + b"\n")
    require(read_git(checkout, "rev-parse", "--verify", "HEAD^{commit}").strip() == ref.encode("ascii"))
    read_git(checkout, "diff-index", "--cached", "--quiet", "--no-ext-diff", "--no-textconv",
             "--ignore-submodules=none", ref, "--", TEST_PERSON_SOURCE)

    required = {f"{TEST_PERSON_SOURCE}/{name}" for name in TEST_PERSON_FILES}
    tree = read_git(checkout, "ls-tree", "-rz", "--full-tree", ref, "--", TEST_PERSON_SOURCE)
    for entry in tree.split(b"\0")[:-1]:
        metadata, name = entry.split(b"\t", 1)
        mode, kind, blob = metadata.decode("ascii").split()
        require(kind == "blob" and mode in ("100644", "100755"))
        relative = os.fsdecode(name)
        path = checkout / relative
        require(path.resolve(strict=True) == path)
        actual_mode = path.lstat().st_mode
        require(stat.S_ISREG(actual_mode) and bool(actual_mode & stat.S_IXUSR) == (mode == "100755"))
        require(path.read_bytes() == read_git(checkout, "cat-file", "blob", blob))
        required.discard(relative)
    require(not required)
    return checkout


def inputs(args):
    ref, driver_path, capture_parent, test_person_path, test_person_ref = args
    require(REF.fullmatch(ref) is not None and REF.fullmatch(test_person_ref) is not None)
    driver = input_path(driver_path)
    parent = input_path(capture_parent)
    require(driver.is_file() and os.access(driver, os.X_OK) and parent.is_dir())
    require(ref_on_main(ref))
    checkout = verify_test_person_checkout(test_person_path, test_person_ref)
    return ref, driver, parent, checkout, test_person_ref


def run_driver(driver, ref, run_id, directory, receipt_path, checkout, test_person_ref):
    env = os.environ.copy()
    for name in ("BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS", "BASH_XTRACEFD", "PS4"):
        env.pop(name, None)
    env["TMPDIR"] = str(directory)
    env["WORKFLOW_PRODUCTION_TEST_PERSON_CHECKOUT"] = str(checkout)
    env["WORKFLOW_PRODUCTION_TEST_PERSON_REF"] = test_person_ref
    command = [
        driver, "--ref", ref, "--run-id", run_id,
        "--evidence-dir", directory, "--receipt", receipt_path, "--human-login", HUMAN_LOGIN,
    ]
    with (directory / "driver.stdout").open("xb") as out, (directory / "driver.stderr").open("xb") as err:
        with subprocess.Popen(command, cwd=directory, env=env, stdin=subprocess.DEVNULL,
                              stdout=out, stderr=err, start_new_session=True) as child:
            interrupted = False

            def stop(signum, _frame):
                nonlocal interrupted
                interrupted = True
                child.send_signal(signum)

            watched = (signal.SIGHUP, signal.SIGINT, signal.SIGTERM)
            previous = {signum: signal.signal(signum, stop) for signum in watched}
            try:
                return child.wait() == 0 and not interrupted
            finally:
                for signum, handler in previous.items():
                    signal.signal(signum, handler)


def failure(code, run_id=None):
    result = {"ok": False, "code": code}
    if run_id is not None:
        result["run_id"] = run_id
    print(json.dumps(result, separators=(",", ":")))
    return code


def main():
    try:
        ref, driver, parent, checkout, test_person_ref = inputs(sys.argv[1:])
    except (ValueError, OSError, RuntimeError, subprocess.SubprocessError):
        return failure(2)

    os.umask(0o077)
    run_id = uuid.uuid4().hex
    directory = parent / ("workflow-production." + run_id)
    try:
        directory.mkdir(mode=0o700)
    except OSError:
        return failure(2)
    receipt_path = directory / "receipt.json"
    try:
        if not run_driver(driver, ref, run_id, directory, receipt_path, checkout, test_person_ref):
            return failure(3, run_id)
    except (OSError, KeyboardInterrupt):
        return failure(3, run_id)

    try:
        receipt = validated_receipt(receipt_path, ref, test_person_ref, run_id)
    except (ValueError, OSError, RecursionError):
        return failure(4, run_id)
    print(json.dumps({"ok": True, **receipt}, separators=(",", ":"), sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())

#!/usr/bin/env bash
exec python3 - "$0" "$@" <<'PY'
import argparse
import base64
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlencode, urlsplit
from uuid import uuid4

SCRIPT = Path(sys.argv[1]).resolve()
RUNNER = SCRIPT.with_name("staging-run.ts")
CASES = ("agent", "launcher", "container", "replacement")
PROTOCOL = "codex-recovery-v2"
THEOREM = b"theorem codexRecovery (n : Nat) : 0 + n = n := by\n"
CHECKPOINT = rb"-- checkpoint [a-f0-9]{32}\n" + re.escape(THEOREM)
SCOPE = ("issue", "pod", "disk", "generation", "launch")
STOPPED = ("done", "backlog")
PENDING_STOP = ("triage", "icebox", "todo", "in_progress", "testing", "needs_review", "retro")
# Dispatch contracts.IdempotencyRunLimit plus the last IdempotencyLease renewal.
WRITE_SETTLE_SECONDS = 10 * 60 + 60
RECONCILE_POLL_SECONDS = 5
STAGING_READ_TIMEOUT = 30
STAGING_RUN_TIMEOUT = 180
CLEANUP_WRITE_ATTEMPTS = 3
CLEANUP_REF_ATTEMPTS = 2
FAULT_OFF_ATTEMPTS_BEFORE_CLEANUP = 3
FAULT_OFF_TIMEOUT = 30
OUTCOME = {
    "agent": "agent-exit",
    "launcher": "launcher-exit",
    "container": "container-restart",
    "replacement": "planned-round-replaced",
}


class Unknown(Exception):
    pass


class StagingReadUnavailable(Unknown):
    pass


class CleanupReopened(Unknown):
    pass


class CleanupContradiction(Unknown):
    pass


class Failure(Exception):
    pass


def require(condition, message):
    if not condition:
        raise Unknown(message)


def check(condition, message):
    if not condition:
        raise Failure(message)


def named(value):
    return isinstance(value, str) and bool(value.strip())


def positive(value):
    return type(value) is int and value > 0


def read_json(path):
    try:
        return json.loads(path.read_bytes())
    except (OSError, ValueError):
        raise Unknown(f"missing or invalid {path.name} observation") from None


def call(argv, operation, timeout, log=None, env=None, nonzero=Unknown, isolate=False, reap_children=False):
    try:
        if reap_children:
            proc = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                    stderr=subprocess.PIPE, env=env, start_new_session=True)
            try:
                stdout, stderr = proc.communicate(timeout=timeout)
            finally:
                # This process group belongs only to the current invocation.
                # Killing a client cannot cancel a detached Dispatch write.
                try:
                    os.killpg(proc.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                proc.stdout.close()
                proc.stderr.close()
                proc.wait(timeout=5)
            result = subprocess.CompletedProcess(argv, proc.returncode, stdout, stderr)
        else:
            result = subprocess.run(argv, stdin=subprocess.DEVNULL, capture_output=True,
                                    timeout=timeout, env=env, start_new_session=isolate)
    except (OSError, subprocess.TimeoutExpired):
        raise Unknown(f"{operation} unavailable or timed out") from None
    if log is not None:
        log.write_bytes(result.stdout + result.stderr)
    if result.returncode:
        error = nonzero if result.returncode > 0 else Unknown
        raise error(f"{operation} exited {result.returncode}")
    return result.stdout


def adapter_json(output, operation):
    try:
        data = json.loads(output)
    except ValueError:
        raise Unknown(f"missing or invalid {operation} observation") from None
    require(isinstance(data, dict), f"missing {operation} object")
    return data


def executable(name):
    value = os.getenv(name, "")
    require(Path(value).is_absolute() and Path(value).is_file() and os.access(value, os.X_OK),
            f"{name} must name an absolute executable")
    return value


def staging_origin(name):
    try:
        url = urlsplit(os.getenv(name, ""))
        host = url.hostname or ""
        port = url.port
    except ValueError:
        raise Unknown(f"{name} must name a staging HTTPS origin") from None
    require(url.scheme == "https" and "staging" in host.split(".")
            and not url.username and not url.password and url.path in ("", "/")
            and not url.query and not url.fragment and (port is None or port > 0),
            f"{name} must name a staging HTTPS origin")
    suffix = "" if port in (None, 443) else f":{port}"
    return f"https://{host}{suffix}"


def preflight(args, cases):
    fault = executable("CODEX_RECOVERY_FAULT")
    controller = executable("STAGING_RUN_CONTROLLER_READER")
    executable("STAGING_RUN_TRANSCRIPT_READER")
    executable("STAGING_RUN_STOP_COMMAND")
    require(os.getenv("STAGING_RUN_TARGET", "staging") == "staging", "a staging target is required")
    staging_origin("STAGING_RUN_DISPATCH_URL")
    staging_origin("STAGING_RUN_BROKER_URL")
    project = os.getenv("STAGING_RUN_PROJECT", "")
    repo = os.getenv("STAGING_RUN_REPOSITORY", "")
    require(re.fullmatch(r"[A-Z][A-Z0-9]{0,9}", project), "STAGING_RUN_PROJECT must name the staging project")
    require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+-staging-sandbox", repo),
            "STAGING_RUN_REPOSITORY must name the designated staging sandbox repository")
    bun, lean = shutil.which("bun"), shutil.which("lean")
    require(bun and lean, "Bun and the selected Lean executable must be on PATH")
    require(RUNNER.is_file(), "staging-run.ts is missing")
    settle = os.getenv("CODEX_RECOVERY_SETTLE_SECONDS", "120")
    require(re.fullmatch(r"[1-9][0-9]{0,3}", settle), "CODEX_RECOVERY_SETTLE_SECONDS must be positive")
    require(not os.path.lexists(args.run_dir) and args.run_dir.parent.is_dir(),
            "--run-dir must be a new path with an existing parent")
    for case in cases:
        for label, command in (
            ("scoped fault preflight", [fault, "preflight", case, args.release]),
            ("native receipt preflight", [controller, "--preflight", "--release", args.release, "--case", case]),
        ):
            data = adapter_json(call(command, label, 30), label)
            require(data.get("protocol") == PROTOCOL and data.get("release") == args.release
                    and data.get("case") == case, f"{label} lacks {PROTOCOL} for {case} on the selected release")
    try:
        with tempfile.TemporaryDirectory(prefix="codex-lean-preflight-", dir=args.run_dir.parent) as scratch:
            work = Path(scratch)
            proof = work / "Preflight.lean"
            proof.write_bytes(THEOREM + b"  exact Nat.zero_add n\n")
            log = work / "lean.log"
            try:
                compile_lean(lean, proof, "Lean preflight", log=log)
            except Unknown as error:
                if not log.is_file():
                    raise
                with tempfile.NamedTemporaryFile(prefix="codex-lean-error-", dir=args.run_dir.parent, delete=False) as diagnostic:
                    diagnostic.write(log.read_bytes())
                raise Unknown(f"{error}; see private diagnostic {diagnostic.name}") from None
    except OSError:
        raise Unknown("Lean preflight could not prepare its private verifier files") from None
    return fault, bun, lean, int(settle), project, repo


def spec_for(case, filename):
    text = f"""# Codex recovery in an isolated staging issue

Register one plan_task with ID `recover` for a Codex worker. Include the filename `{filename}` in the task the worker receives. Its only deliverable is a stock Lean proof in that file at the root of the assigned workspace. Do not open a pull request or merge. Complete the task once through the normal workflow report. Use pass as the verdict.

The worker first writes this file with exactly these three lines and a final newline. Replace the placeholder with 32 lowercase hex digits generated privately in the workspace. Keep the checkpoint comment and theorem statement unchanged for the rest of the task.

```lean
-- checkpoint <private hex digits>
{THEOREM.decode().rstrip()}
  sorry
```

"""
    if case == "replacement":
        text += f"""Commit and push this unfinished proof on the assigned issue branch. Write a disposable unpushed edit to `$TMPDIR/{filename}.unpushed` on the issue disk, outside the worktree, and leave it there. Keep the worktree clean so the ordinary Pod update round can proceed. Run `codex-recovery-checkpoint {filename}` to record readiness, end the turn with the task still outstanding, and cooperate with the normal Pod update round. Keep the proof unfinished until the replacement.

"""
    else:
        text += f"""Leave the unfinished file uncommitted. Run `codex-recovery-checkpoint {filename}` as a blocking command after preparing the file and keep the task open there.

"""
    return text + f"""After the interruption, continue the same conversation and task. Run `codex-recovery-checkpoint {filename}` and wait for it to permit writes before editing. Replace `sorry` with `simp` or an `exact Nat.zero_add n` proof. Run Lean on that file and report completion through the workflow. Do not copy the unfinished file from a message or a test receipt. The test driver reads it directly from the workspace.
"""


def same_scope(record, expected):
    return all(type(record.get(key)) is type(expected[key]) and record[key] == expected[key] for key in SCOPE)


def file_bytes(record, scope, path, *, allow_absence=False):
    require(isinstance(record, dict), f"missing file observation for {path}")
    require(same_scope(record, scope) and record.get("path") == path,
            f"file observation is not bound to the current launch and path for {path}")
    require("bytes_b64" in record, f"missing file bytes observation for {path}")
    encoded = record["bytes_b64"]
    require("present" not in record or type(record["present"]) is bool,
            f"invalid file presence observation for {path}")
    if record.get("present") is False:
        require(allow_absence and encoded is None, f"inconsistent verified file absence for {path}")
        return None
    require(isinstance(encoded, str), f"missing file bytes for {path}")
    try:
        return base64.b64decode(encoded, validate=True)
    except ValueError:
        raise Unknown(f"invalid file bytes for {path}") from None


def has_task_instructions(output, filename):
    if not isinstance(output, str):
        return False
    section = re.search(r"(?ms)^### Task instructions[ \t]*\n(.*?)(?=^### |\Z)", output)
    return section is not None and filename in section[1]


def codex_command_reply(output):
    if isinstance(output, str):
        header, boundary, body = output.partition("\nOutput:\n")
        status = re.findall(r"(?m)^Process (?:exited with code (-?[0-9]+)|running with session ID ([0-9]+))$", header)
        if boundary and len(status) == 1:
            code, session = status[0]
            return code, session, body
    return "", "", ""


def read_task_in_turn(entries, turn, filename):
    exec_calls = {}
    poll_calls = {}
    sessions = {}
    for entry in entries:
        kind, item = entry.get("type"), entry["payload"]
        if (kind == "event_msg" and item.get("turn_id") == turn
                and item.get("type") in ("task_complete", "turn_aborted")):
            break
        if kind != "response_item":
            continue
        if item.get("internal_chat_message_metadata_passthrough", {}).get("turn_id") != turn:
            continue
        call_id = item.get("call_id")
        if not named(call_id):
            continue
        if item.get("type") == "function_call" and item.get("name") in ("exec_command", "write_stdin"):
            if item.get("namespace") not in (None, "", "functions"):
                continue
            if item["name"] == "exec_command":
                exec_calls[call_id] = False
            try:
                args = json.loads(item["arguments"])
                if not isinstance(args, dict):
                    continue
                if item["name"] == "write_stdin":
                    session_id = args["session_id"]
                    if positive(session_id) and args.get("chars") == "":
                        session = str(session_id)
                        if session in sessions:
                            poll_calls[call_id] = (session, sessions[session])
                    continue
                if not named(args.get("cmd")):
                    continue
                command = shlex.split(args["cmd"])
            except (KeyError, TypeError, ValueError):
                continue
            exec_calls[call_id] = (len(command) == 2 and Path(command[0]).name == "dispatch"
                                   and command[1] == "start-task")
        if item.get("type") != "function_call_output":
            continue
        is_task_call = exec_calls.pop(call_id, None)
        if is_task_call is not None:
            code, session, body = codex_command_reply(item.get("output"))
            if session:
                # A new exec result can recycle a native process ID.
                sessions.pop(session, None)
                if is_task_call:
                    sessions[session] = [body]
            if is_task_call and code == "0" and has_task_instructions(body, filename):
                return True
            continue
        poll = poll_calls.pop(call_id, None)
        if poll is None:
            continue
        session, delivered = poll
        if sessions.get(session) is not delivered:
            continue
        code, running, body = codex_command_reply(item.get("output"))
        if running == session:
            delivered.append(body)
        elif code:
            del sessions[session]
            delivered.append(body)
            if code == "0" and has_task_instructions("".join(delivered), filename):
                return True
    return False


def capture_snapshot(snapshot, issue, title, project, repo, release, case, phase):
    index = read_json(snapshot / "index.json")
    for path in ("issue.json", "events.json", "steps.json", "controller-receipts.json"):
        require(path in index["files"] and path not in index["errors"], f"missing {phase} capture of {path}")
    issue_record = read_json(snapshot / "issue.json")
    require(index.get("issue") == issue and issue_record.get("key") == issue
            and issue_record.get("title") == title and issue_record.get("project") == project
            and issue_record.get("repo") == repo, f"wrong issue in {phase} staging capture")
    events = read_json(snapshot / "events.json")
    verify_event_page(events, issue, phase, 0)
    require(events and positive(issue_record.get("last_seq")) and events[-1]["seq"] >= issue_record["last_seq"],
            f"incomplete or wrong-issue {phase} event history")
    receipt = read_json(snapshot / "controller-receipts.json")
    require(all(receipt.get(key) == value for key, value in (
        ("protocol", PROTOCOL), ("issue", issue), ("release", release), ("case", case), ("phase", phase)
    )), f"wrong issue, release or phase in {phase} controller observation")
    attempts = recovery_attempts(receipt["workflow"], issue, project, repo, phase)
    attribute_acceptances(receipt["workflow"], events, phase)
    return index, issue_record, receipt, attempts, events


def verify_event_page(page, issue, phase, after):
    require(isinstance(page, list) and all(
        isinstance(event, dict) and positive(event.get("seq")) and event["seq"] == position
        and event.get("issue_key") == issue and named(event.get("type"))
        for position, event in enumerate(page, start=after + 1)
    ), f"incomplete or wrong-issue {phase} event history")


def recovery_attempts(workflow, issue, project, repo, phase):
    require(workflow.get("issue") == issue and workflow.get("project") == project
            and workflow.get("repository") == repo, f"wrong issue in {phase} workflow observation")
    workflow_attempts = workflow["attempts"]
    require(isinstance(workflow_attempts, list)
            and all(all(named(attempt.get(key)) for key in ("id", "task", "task_key"))
                    for attempt in workflow_attempts), f"missing or unidentified {phase} workflow attempts")
    workflow_ids = {attempt["id"] for attempt in workflow_attempts}
    require(len(workflow_ids) == len(workflow_attempts), f"duplicate {phase} workflow run identities")
    selected = [slot["key"] for slot in workflow["tasks"] if slot.get("id") == "recover" and not slot.get("archive")]
    require(len(selected) == 1 and named(selected[0]), f"missing or ambiguous {phase} recovery task slot")
    slots = {selected[0]} | {attempt["task_key"] for attempt in workflow_attempts if attempt["task"] == "recover"}
    attempts = [attempt for attempt in workflow_attempts if attempt["task_key"] in slots]
    require(attempts, f"missing {phase} recovery task attempts")
    return attempts


def attribute_acceptances(workflow, events, phase):
    workflow_ids = {attempt["id"] for attempt in workflow["attempts"]}
    require(all(event["payload"].get("run") in workflow_ids for event in events
                if event["type"] == "workflow.report.accepted"),
            f"unattributed report acceptance in {phase} event history")


def capture_evidence(snapshot, session, issue, title, project, repo, release, case, phase, filename):
    index, _, receipt, attempts, events = capture_snapshot(snapshot, issue, title, project, repo,
                                                           release, case, phase)
    transcript_path = f"sessions/{session}.json"
    require(transcript_path in index["files"] and transcript_path not in index["errors"],
            f"missing {phase} capture of {transcript_path}")
    runtime = receipt["runtime"]
    require(runtime.get("issue") == issue and runtime.get("program") == "codex"
            and all(named(runtime.get(key)) for key in
                    ("pod", "disk", "disk_owner_pod", "agent", "launcher", "container", "run", "turn"))
            and all(positive(runtime.get(key)) for key in ("generation", "launch")),
            f"missing {phase} Codex runtime observation")
    require(runtime["disk_owner_pod"] == runtime["pod"], f"{phase} disk is not bound to its owning Pod UID")
    matching = [attempt for attempt in attempts if attempt["id"] == runtime["run"]]
    require(len(matching) == 1 and matching[0]["launches"], f"missing {phase} recovery launch")
    attempt = matching[0]
    launch = attempt["launches"][-1]
    check(launch.get("number") == runtime["launch"] and launch.get("session") == session
          and (phase in ("completed", "later") or (attempt.get("current") is True and launch.get("retired") is False)),
          f"stale launch in {phase} runtime observation")
    transcript = read_json(snapshot / transcript_path)
    entries = transcript["entries"]
    require(entries and entries[0].get("type") == "session_meta" and named(entries[0]["payload"].get("id")),
            f"missing {phase} native Codex conversation")
    thread = entries[0]["payload"]["id"]
    turn = runtime["turn"]
    starts = [i for i, entry in enumerate(entries) if entry.get("type") == "event_msg"
              and entry["payload"].get("turn_id") == turn and entry["payload"].get("type") == "task_started"]
    require(len(starts) == 1, f"missing {phase} native Codex turn for the current launch")
    if phase == "before":
        require(read_task_in_turn(entries[starts[0] + 1:], turn, filename),
                "missing original Dispatch task reply in the native Codex turn")
    if phase in ("completed", "later"):
        ends = [entry["payload"] for entry in entries[starts[0] + 1:] if entry.get("type") == "event_msg"
                and entry["payload"].get("turn_id") == turn
                and entry["payload"].get("type") in ("task_complete", "turn_aborted")]
        check(len(ends) == 1 and ends[0]["type"] == "task_complete" and ends[0].get("error") is None,
              f"{phase} native Codex turn has no single successful end")
    return receipt, runtime, attempt, thread, attempts, entries, events


def check_history(earlier, later, phase):
    check(later[:len(earlier)] == earlier, f"conversation history changed at {phase}")


def gate_hold(receipt, runtime, before=None):
    gate = receipt["gate"]
    require(same_scope(gate, runtime) and named(gate.get("id"))
            and positive(gate.get("held_at")) and positive(gate.get("read_at")),
            "missing edit gate observation for the current launch")
    check(gate.get("state") == "held" and type(gate.get("writes_since_checkpoint")) is int
          and gate["writes_since_checkpoint"] == 0 and gate["held_at"] <= gate["read_at"],
          "first file read was not protected from editing")
    if before is not None:
        require(positive(gate.get("writer_at")), "missing first resumed writer observation")
        check(gate["id"] == before["id"] and gate["held_at"] == before["held_at"]
              and before["read_at"] < gate["writer_at"] <= gate["read_at"],
              "first file read was not protected by the original hold before the resumed writer")
    return gate


def verify_interruption(case, action, receipt, previous, current):
    observation = receipt["interruption"]
    component = "pod" if case == "replacement" else case
    require(named(observation.get("native")) and named(observation.get("outcome"))
            and observation.get("id") == action
            and same_scope(observation["old"], previous) and same_scope(observation["new"], current)
            and observation.get("target") == previous[component],
            "missing interruption evidence bound to both observed incarnations")
    check(observation["outcome"] == OUTCOME[case], f"{case} interruption cause did not match the scoped action")
    if case == "replacement":
        require(named(observation.get("operation")), "missing native completed Pod replacement operation")
        require(type(observation.get("external_disruption")) is bool, "missing old Pod disruption observation")
        check(not observation["external_disruption"], "old Pod was disrupted outside the planned replacement")
    if case == "agent":
        check(all(current[component] == previous[component] for component in ("launcher", "container")),
              "agent interruption also restarted the launcher or container")


def resumed_files(receipt, current, filename, original, replacement, work):
    paths = [("file", filename, original)]
    if replacement:
        paths.append(("scratch", filename + ".unpushed", None))
    records = {}
    observed = {}
    for key, path, expected in paths:
        record = receipt.get(key)
        try:
            observed[key] = file_bytes(record, current, path, allow_absence=True)
        except Unknown as error:
            records[key] = {"path": path, "state": "unavailable", "reason": str(error)}
            print(f"unavailable resumed {key}: {path}", file=sys.stderr)
        else:
            data = observed[key]
            state = "lost" if data is None else "present" if expected is None else "unchanged" if data == expected else "changed"
            records[key] = {"path": path, "state": state}
            if state == "lost":
                label = "unfinished file" if key == "file" else "unpushed scratch"
                print(f"observed lost {label}: {path}", file=sys.stderr)
            elif state == "changed":
                print(f"observed changed {key}: {path}", file=sys.stderr)
    (work / "resumed-files.json").write_text(json.dumps(records, indent=2) + "\n", encoding="utf-8")
    return observed, records


def run_identities(workflow):
    return {row["id"]: (row["task"], row["task_key"]) for row in workflow["attempts"]}


def closed_recovery_workflow(workflow, scope, status):
    attempts = recovery_attempts(workflow, *scope, "stopped")
    require(workflow.get("status") == status and positive(workflow.get("revision")),
            "final census did not read the confirmed stopped issue")
    require(all(isinstance(launch.get("placement"), dict) and launch["placement"]
                for attempt in attempts for launch in attempt["launches"]),
            "stopped recovery attempt has a launch without native task placement")
    keys = {attempt["task_key"] for attempt in attempts}
    slots = {slot["key"]: slot for slot in workflow["tasks"] if slot["key"] in keys}
    closed = keys == slots.keys() and all(slot.get("cancelled") is True or named(slot.get("closed_at"))
                                         for slot in slots.values())
    return attempts if closed else None


def census_after_stop(read, work, scope, captures, accepted, status, settle):
    issue = scope[0]
    workflow_path = f"/api/v2/issues/{issue}/workflow"
    evidence_dir = work / "stopped"
    evidence_dir.mkdir(mode=0o700)
    deadline = time.monotonic() + settle
    while True:
        first = read(workflow_path)
        (evidence_dir / "workflow-before.json").write_text(json.dumps(first), encoding="utf-8")
        attempts = closed_recovery_workflow(first, scope, status)
        reason = "recovery task slots are still open after issue stop"
        if attempts is not None:
            events = []
            while len(events) < first["revision"]:
                page = read(f"/api/v1/issues/{issue}/events?after={len(events)}&limit=200")
                verify_event_page(page, issue, "stopped", len(events))
                events.extend(page)
                if len(page) < 200:
                    break
            (evidence_dir / "events.json").write_text(json.dumps(events), encoding="utf-8")
            second = read(workflow_path)
            (evidence_dir / "workflow-after.json").write_text(json.dumps(second), encoding="utf-8")
            closed = closed_recovery_workflow(second, scope, status)
            if closed is not None and len(events) == first["revision"] == second["revision"]:
                require(run_identities(first) == run_identities(second), "stopped workflow identity changed during census")
                attempts = closed
                break
            reason = "stopped workflow and dense event history did not reach one stable revision"
        remaining = deadline - time.monotonic()
        require(remaining > 0, reason)
        time.sleep(min(remaining, 1))
    attribute_acceptances(second, events, "stopped")
    earlier_events = captures[-1][-1]
    require(events[:len(earlier_events)] == earlier_events, "stopped event history lost or changed the observed prefix")
    identities = run_identities(second)
    require(all(identities.get(run) == identity for capture in captures
                for run, identity in run_identities(capture[0]["workflow"]).items()),
            "incomplete or inconsistent stopped workflow run history")
    runs = {attempt["id"] for attempt in attempts}
    for attempt in attempts:
        report = attempt.get("report")
        if isinstance(report, dict) and report.get("status") in ("accepted", "applied"):
            require(any(event["type"] == "workflow.report.accepted" and event["payload"].get("run") == attempt["id"]
                        and event["payload"].get("receipt") == report.get("id") for event in events),
                    "stopped workflow shows an accepted receipt absent from the event census")
    reports = accepted_events(events, runs)
    check(len(reports) <= 1, "duplicate completion at stopped")
    require(len(reports) == 1, "missing stopped completion event")
    check(reports[0] == accepted, "stopped completion differs from the verified report")
    return events[-1]["seq"]


def accepted_events(events, runs):
    accepted = []
    for event in events:
        if event["type"] != "workflow.report.accepted":
            continue
        payload = event["payload"]
        require(named(payload.get("run")) and named(payload.get("receipt")), "missing acceptance event identity")
        if payload["run"] in runs:
            accepted.append((event["seq"], payload["run"], payload["receipt"]))
    return accepted


def report_for(evidence, resumed, session, runs, phase):
    _, runtime, attempt, thread, attempts, entries, events = evidence
    _, resumed_runtime, resumed_attempt, resumed_thread, _, resumed_entries, _ = resumed
    check(all(runtime[key] == resumed_runtime[key] for key in (*SCOPE, "run", "turn"))
          and thread == resumed_thread and attempt["task"] == resumed_attempt["task"],
          f"{phase} observation is from another task, conversation or launch")
    check_history(resumed_entries, entries, phase)
    observed_runs = {attempt["id"] for attempt in attempts}
    require(runs <= observed_runs, f"incomplete {phase} recovery run history")
    accepted = accepted_events(events, observed_runs)
    check(len(accepted) <= 1, f"duplicate completion at {phase}")
    require(len(accepted) == 1, f"missing {phase} completion event")
    report = attempt.get("report")
    require(isinstance(report, dict), f"missing {phase} native report receipt")
    _, run, report_id = accepted[0]
    check(run == runtime["run"] and report.get("id") == report_id and report.get("issue") == runtime["issue"]
          and report.get("run") == run and report.get("launch") == runtime["launch"]
          and report.get("session") == session, f"stale launch in {phase} completion")
    check(report.get("status") in ("accepted", "applied") and report.get("verdict") == "pass"
          and attempt.get("decision") == "pass", f"{phase} completion did not succeed")
    return accepted[0]


def compile_lean(lean, path, operation, *, log=None, nonzero=Unknown):
    env = {name: os.environ[name] for name in ("PATH", "ELAN_HOME", "ELAN_TOOLCHAIN") if name in os.environ}
    env.setdefault("ELAN_HOME", str(Path.home() / ".elan"))
    env["HOME"] = str(path.parent)
    call([lean, "-DwarningAsError=true", str(path)], operation, 30, log=log, env=env, nonzero=nonzero)


def verify_lean(lean, work, filename, before, proof):
    expected = before.removesuffix(b"  sorry\n")
    # Only the fixture's theorem and a closing tactic may run under the verifier's identity.
    check(proof.startswith(expected) and proof[len(expected):] in (b"  simp\n", b"  exact Nat.zero_add n\n"),
          "the finished Lean file changed the checkpoint or theorem or contains an unfinished proof")
    path = work / filename
    path.write_bytes(proof)
    compile_lean(lean, path, "Lean proof verification", log=work / "lean.log", nonzero=Failure)

CREATE_JOURNAL = r'''
from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import re
import sys

args = sys.argv[1:]
label = os.environ.pop("CODEX_CREATE_LABEL")
scope = json.loads(os.environ.pop("CODEX_CREATE_TARGET"))
journal = Path(os.environ.pop("CODEX_CREATE_JOURNAL"))
command = json.loads(os.environ.pop("CODEX_CREATE_COMMAND"))
title = args[args.index("--title") + 1]
if (args[0] != "issue" or not re.fullmatch(r"\[staging-run " + re.escape(label) + r" [0-9a-f-]{36}\]", title)
        or args[args.index("--project") + 1] != scope["project"]
        or args[args.index("--repo") + 1] != scope["repo"]):
    sys.exit("refusing to journal an unexpected staging issue request")
with journal.open("x", encoding="utf-8") as stream:
    json.dump({"title": title, "label": label, "target": scope, "session": os.getenv("DISPATCH_SESSION_ID"),
               "updated_from": (datetime.now(timezone.utc) - timedelta(minutes=5)).isoformat()}, stream)
    stream.flush()
    os.fsync(stream.fileno())
os.execvpe(command[0], command + args, os.environ)
'''


def create_environment(work, label, target, dispatch):
    recorder = work / "record-create"
    recorder.write_text(f"#!{sys.executable}\n" + CREATE_JOURNAL, encoding="utf-8")
    recorder.chmod(0o700)
    return dict(os.environ, STAGING_RUN_DISPATCH_BIN=str(recorder), CODEX_CREATE_LABEL=label,
                CODEX_CREATE_TARGET=json.dumps(target), CODEX_CREATE_COMMAND=json.dumps(dispatch),
                CODEX_CREATE_JOURNAL=str(work / "create-request.json"))


def staging_read_environment(run_dir, target):
    # Use the same staging broker selection and disable the same ambient credentials as staging-run.ts.
    env = os.environ.copy()
    for key in ("DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE", "DISPATCH_TOKEN_BROKER", "DISPATCH_TOKEN_BROKER_READ",
                "DISPATCH_TOKEN_BROKER_AS_OF", "DISPATCH_BROKER_TOKEN_FILE", "DISPATCH_BROKER_DPOP_KEY_FILE",
                "DISPATCH_RESULTS_TOKEN", "STAGING_RUN_SCRATCH_TOKEN"):
        env.pop(key, None)
    env.update(DISPATCH_URL=target["dispatch"], ENVOY_CONFIG_FILE=str(run_dir / ".no-default-envoy-config"),
               AGENT_SECRETS_URL=staging_origin("STAGING_RUN_BROKER_URL"))
    return env


def staging_reader(run_dir, target, dispatch, operation):
    env = staging_read_environment(run_dir, target)

    def read(path, *, timeout=STAGING_READ_TIMEOUT):
        try:
            response = call([*dispatch, "api", "--path", path], operation, min(STAGING_READ_TIMEOUT, timeout),
                            env=env, isolate=True)
        except Unknown as error:
            raise StagingReadUnavailable(str(error)) from None
        try:
            return json.loads(response)
        except ValueError:
            raise Unknown(f"{operation} received invalid native JSON") from None

    return read


CONTINUED_ISSUES = r'''
import http.client
import json
import os
import re
import socket
import sys
from urllib.parse import parse_qs, urlencode, urlsplit


class UnixHTTP(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(15)
        self.sock.connect(os.environ["DISPATCH_PROXY_SOCKET"])


route, query = sys.argv[1:]
filters = parse_qs(query, strict_parsing=True)
limit = int(filters["limit"][0])
path = route + "?" + query + "&continuation=true"
tokens = set()
rows = []
keys = set()
total = None
try:
    for _ in range(100):
        conn = UnixHTTP("dispatch")
        try:
            conn.request("GET", path)
            response = conn.getresponse()
            if response.status != 200:
                raise ValueError(f"candidate continuation returned HTTP {response.status}")
            links = [value for key, value in response.getheaders() if key.lower() == "link"]
            page = json.loads(response.read())
        finally:
            conn.close()
        if not isinstance(page, dict) or type(page.get("total")) is not int:
            raise ValueError("invalid candidate continuation page")
        if total is None:
            total = page["total"]
        items = page.get("items")
        if (type(page.get("offset")) is not int or page["offset"] != len(rows)
                or page.get("limit") != limit or page["total"] != total or not isinstance(items, list)
                or len(items) != min(limit, total - len(rows))):
            raise ValueError("incomplete candidate continuation page")
        for item in items:
            key = item.get("key") if isinstance(item, dict) else None
            if not isinstance(key, str) or not key or key in keys:
                raise ValueError("invalid or repeated candidate continuation issue key")
            keys.add(key)
            rows.append(item)
        if len(rows) == total and not links:
            print(json.dumps({"items": rows}))
            break
        link = re.fullmatch(r'<([^<>]+)>; rel="next"', links[0]) if len(links) == 1 else None
        if not link or len(rows) >= total:
            raise ValueError("invalid candidate continuation Link")
        following = urlsplit(link[1])
        parts = parse_qs(following.query, keep_blank_values=True, strict_parsing=True)
        token = parts.pop("page_token", [])
        if (following.scheme or following.netloc or following.fragment or following.path != route
                or parts != filters or len(token) != 1 or not token[0] or token[0] in tokens):
            raise ValueError("invalid candidate continuation scope or token")
        tokens.add(token[0])
        path = route + "?" + urlencode({**filters, "page_token": token}, doseq=True)
    else:
        raise ValueError("candidate continuation exceeded its page bound")
except (OSError, ValueError, http.client.HTTPException) as error:
    print(json.dumps({"error": str(error)}))
'''


def create_candidates(read, run_dir, target, dispatch, route, query, limit):
    page = read(f"{route}?{query}")
    rows = page.get("items") if isinstance(page, dict) else None
    require(isinstance(rows, list) and type(page.get("total")) is int
            and len(rows) == min(limit, page["total"]),
            "create reconciliation could not read one complete candidate page")
    if page["total"] > len(rows):
        # dispatch api prints the payload only. Its credential-bound Unix
        # proxy exposes the native Link header without passing a token to us.
        environment = dict(staging_read_environment(run_dir, target),
                           DISPATCH_TOKEN_BROKER="1", DISPATCH_HOST="omp")
        for name in ("LEGION_CODEX_THREAD_FILE", "LEGION_CODEX_PANE_RECEIPT", "CODEX_THREAD_ID"):
            environment.pop(name, None)
        with tempfile.TemporaryDirectory(prefix="codex-page-", dir="/tmp") as private:
            output = call([*dispatch, "proxy", "--socket", str(Path(private) / "d.sock"), "--",
                           sys.executable, "-c", CONTINUED_ISSUES, route, query],
                          "create candidate continuation", 70, env=environment, reap_children=True)
        scanned = adapter_json(output, "create candidate continuation")
        if "error" in scanned:
            raise Unknown(f"create reconciliation {scanned['error']}")
        rows = scanned.get("items")
    require(isinstance(rows, list) and all(isinstance(row, dict) and named(row.get("title"))
                                          and named(row.get("key")) for row in rows),
            "create reconciliation received invalid candidate rows")
    require(len({row["key"] for row in rows}) == len(rows),
            "create reconciliation received repeated candidate keys")
    return rows


def reconcile_create(work, run_dir, label, target, dispatch, deadline):
    request = read_json(work / "create-request.json")
    title, session = request.get("title"), request.get("session")
    require(request.get("label") == label and request.get("target") == target
            and named(title) and named(session), "create reconciliation lacks an exact title and proven-session target")
    read = staging_reader(run_dir, target, dispatch, "create reconciliation read")
    project, repo = target["project"], target["repo"]
    limit = 100
    query = urlencode({"updated_from": request["updated_from"], "limit": limit})
    route = f"/api/v2/projects/{project}/issues"
    while True:
        # Start the final read after the full window, so it cannot return a
        # snapshot from before a late commit at the end of the window.
        final_read = time.monotonic() >= deadline
        try:
            rows = create_candidates(read, run_dir, target, dispatch, route, query, limit)
        except Unknown as error:
            problem = str(error)
        else:
            matches = [row for row in rows if row["title"] == title]
            require(len(matches) <= 1, "create reconciliation found more than one exact title")
            problem = "create reconciliation found no current exact title"
            if matches:
                key = matches[0]["key"]
                require(re.fullmatch(re.escape(project) + r"-[1-9][0-9]*", key),
                        "create reconciliation found a foreign issue key")
                path = f"/api/v1/issues/{key}"
                try:
                    issue = read(path)
                    events = read(f"{path}/events?after=0&limit=1")
                except Unknown as error:
                    problem = str(error)
                else:
                    break
        require(not final_read, f"{problem} after the Dispatch write window: {title}")
        time.sleep(max(0, min(RECONCILE_POLL_SECONDS, deadline - time.monotonic())))
    require(isinstance(issue, dict) and all(issue.get(field) == value for field, value in
                (("key", key), ("title", title), ("project", project), ("repo", repo), ("status", "triage")))
            and issue.get("labels") == [] and type(issue.get("last_seq")) is int and issue["last_seq"] == 1
            and isinstance(events, list) and len(events) == 1 and isinstance(events[0], dict),
            "create reconciliation could not verify an untouched staging issue")
    event = events[0]
    actor, created = event.get("actor", {}), event.get("payload", {})
    require(event.get("issue_key") == key and type(event.get("seq")) is int and event["seq"] == 1
            and event.get("type") == "issue.created"
            and isinstance(actor, dict) and actor.get("kind") == "session"
            and actor.get("proven") is True and actor.get("id") == session
            and isinstance(created, dict)
            and created.get("title") == title and created.get("project") == project and created.get("repo") == repo,
            "create reconciliation could not prove the exact issue was created by this session")
    manifest = dict(target=target, issue=key, title=title, branches=[], pulls=[], captured=False)
    (work / "reconciled-create.json").write_text(json.dumps({"issue": issue, "event": event}), encoding="utf-8")
    with (run_dir / "manifest.json").open("x", encoding="utf-8") as stream:
        json.dump(manifest, stream)
    return key


CLEANUP_JOURNAL = r'''
import json
import os
from pathlib import Path
import subprocess
import sys

args = sys.argv[1:]
identity = json.loads(os.environ.pop("CODEX_CLEANUP_IDENTITY"))
issue = identity["key"]
stop = os.environ.pop("CODEX_STOP_COMMAND")
dispatch = json.loads(os.environ.pop("CODEX_CLEANUP_DISPATCH"))
allow_write = os.environ.pop("CODEX_STOP_ALLOW_WRITE") == "1"
minimum = int(os.environ.pop("CODEX_STOP_MINIMUM"))
exact_fence = os.environ.pop("CODEX_STOP_EXACT_FENCE") == "1"
journal = Path(os.environ.pop("CODEX_STOP_JOURNAL"))
confirmation = Path(os.environ.pop("CODEX_STOP_CONFIRMATION"))
authority = json.loads(os.environ.pop("CODEX_CLEANUP_AUTHORITY"))
os.environ["STAGING_RUN_STOP_COMMAND"] = stop
custom_dispatch = os.environ.pop("CODEX_ORIGINAL_DISPATCH_BIN")
if custom_dispatch:
    os.environ["STAGING_RUN_DISPATCH_BIN"] = custom_dispatch
else:
    os.environ.pop("STAGING_RUN_DISPATCH_BIN", None)

if Path(sys.argv[0]).name == "record-stop":
    command, kind, fence = [stop], "admitted", args
elif len(args) == 3 and args[:2] == ["api", "--path"]:
    if args[2] != f"/api/v1/issues/{issue}":
        os.execvpe(dispatch[0], dispatch + args, os.environ)
    reply = subprocess.run(dispatch + args, stdout=subprocess.PIPE, check=False)
    if reply.returncode:
        sys.exit(reply.returncode)
    try:
        observed = json.loads(reply.stdout)
    except (UnicodeError, ValueError):
        sys.exit("invalid native issue reply during staging cleanup")
    if (not isinstance(observed, dict) or any(observed.get(field) != value for field, value in identity.items())
            or type(observed.get("last_seq")) is not int or observed["last_seq"] < minimum):
        sys.exit("could not verify the owned issue and sequence during staging cleanup")
    authorized = Path(authority["authorized"])
    same_turn = json.loads(authorized.read_text(encoding="utf-8")) if authorized.is_file() else None
    previous = same_turn if same_turn is not None else authority["checked_stop"]
    if previous is not None:
        recorded = previous["last_seq"]
        if observed["last_seq"] < recorded:
            sys.exit("native issue reply predates its authorized observation")
        if observed["last_seq"] == recorded and observed.get("status") != previous["status"]:
            problem = "native issue reply contradicts its authorized observation"
            Path(authority["refusal"]).write_text(problem, encoding="utf-8")
            sys.exit(problem)
    if observed.get("status") in ("done", "backlog"):
        if not confirmation.exists():
            with confirmation.open("x", encoding="utf-8") as stream:
                json.dump(observed, stream)
                stream.flush()
                os.fsync(stream.fileno())
        if previous is None or observed["last_seq"] != previous["last_seq"]:
            authority["checked_stop"] = previous
            authority["observed"] = observed
            authority["fence"] = json.loads(journal.read_text())["sequence"] if journal.is_file() else authority["fence"]
            result = subprocess.run([authority["driver"], "--authorize-cleanup-read"],
                                    env=dict(os.environ, CODEX_CLEANUP_REQUEST=json.dumps(authority)),
                                    stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
            if result.returncode:
                log = Path(authority["work"]) / f"cleanup-ref-authorization-{authority['turn']}.log"
                log.write_bytes(result.stderr)
                sys.exit(result.returncode)
        if same_turn is None or observed["last_seq"] != same_turn["last_seq"]:
            pending = authorized.with_suffix(".next")
            with pending.open("x", encoding="utf-8") as stream:
                json.dump(observed, stream)
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(pending, authorized)
    sys.stdout.buffer.write(reply.stdout)
    sys.exit(0)
else:
    if len(args) != 7 or args[0] != "issue-update" or args[-2:] != ["--status", "backlog"]:
        sys.exit("refusing an unexpected staging cleanup Dispatch command")
    command, kind, fence = dispatch, "triage", args[1:5]

if (not allow_write or confirmation.exists() or len(fence) != 4 or fence[:3] != ["--issue", issue, "--expected-sequence"]
        or not fence[3].isascii() or not fence[3].isdecimal()):
    sys.exit("refusing a staging stop without an authorized fence")
sequence = int(fence[3])
if sequence < minimum or (exact_fence and sequence != minimum):
    sys.exit("refusing a staging stop without an authorized fence")
with journal.open("x", encoding="utf-8") as stream:
    json.dump({"issue": issue, "sequence": sequence, "kind": kind}, stream)
    stream.flush()
    os.fsync(stream.fileno())
os.execvpe(command[0], command + args, os.environ)
'''


def verify_cleanup_issue(issue, identity, minimum, checked_stop=None):
    require(isinstance(issue, dict) and all(issue.get(field) == value for field, value in identity.items())
            and positive(issue.get("last_seq")) and issue.get("status") in STOPPED + PENDING_STOP,
            "cleanup retry could not verify the owned staging issue and sequence")
    require(issue["last_seq"] >= minimum, "cleanup retry read an older native issue sequence")
    if (checked_stop is not None and issue["last_seq"] == checked_stop["last_seq"]
            and issue["status"] != checked_stop["status"]):
        raise CleanupContradiction("native issue reply contradicts its authorized observation")


def wait_for_cleanup(read, identity, fence, minimum, refs_only, deadline, checked_stop):
    key = identity["key"]
    while True:
        final_read = time.monotonic() >= deadline
        try:
            issue = read(f"/api/v1/issues/{key}")
        except Unknown as error:
            if final_read:
                raise Unknown(f"cleanup could not confirm native issue state for {key}: {error}") from None
        else:
            verify_cleanup_issue(issue, identity, max(fence, minimum), checked_stop)
            if issue["status"] in STOPPED:
                return issue
            require(not refs_only, f"owned issue {key} reopened after its confirmed stop")
            # Advance makes the earlier fence stale. At the same sequence,
            # only a read started after the full settlement window can retry.
            if issue["last_seq"] > fence or final_read:
                return issue
        time.sleep(max(0, min(RECONCILE_POLL_SECONDS, deadline - time.monotonic())))


def read_cleanup_observation(read, path, unconfirmed, deadline):
    problem = unconfirmed
    while True:
        remaining = deadline - time.monotonic()
        require(remaining > 0, problem)
        try:
            observation = read(path, timeout=remaining)
        except StagingReadUnavailable as error:
            problem = f"{unconfirmed}: {error}"
            time.sleep(max(0, min(RECONCILE_POLL_SECONDS, deadline - time.monotonic())))
        else:
            require(time.monotonic() < deadline, unconfirmed)
            return observation


def check_cleanup_stop_history(read, work, identity, fence, latest, turn, deadline, checked_stop=None):
    key = identity["key"]
    path = f"/api/v1/issues/{key}"
    unconfirmed = f"cleanup could not confirm issue history for {key}"
    reopened = f"owned issue {key} reopened after its confirmed stop"
    after = stopped_at = checked_stop["last_seq"] if checked_stop is not None else 0
    stopped_status = checked_stop["status"] if checked_stop is not None else None
    while after < latest["last_seq"]:
        page = read_cleanup_observation(read, f"{path}/events?after={after}&limit=200", unconfirmed, deadline)
        verify_event_page(page, key, "cleanup retry", after)
        require(page, f"incomplete cleanup retry event history for {key}")
        for event in page:
            if event["seq"] <= fence or event["type"] not in ("issue.updated", "issue.closed"):
                continue
            payload = event.get("payload")
            require(isinstance(payload, dict) and payload.get("status") in STOPPED + PENDING_STOP,
                    f"missing native status in cleanup retry event history for {key}")
            if stopped_at and payload["status"] not in STOPPED:
                raise CleanupReopened(reopened)
            if payload["status"] in STOPPED:
                stopped_status = payload["status"]
                if not stopped_at:
                    stopped_at = event["seq"]
                    (work / f"cleanup-stop-event-{turn}.json").write_text(json.dumps(event), encoding="utf-8")
                    if stopped_at == latest["last_seq"] and latest["status"] not in STOPPED:
                        raise CleanupContradiction("native issue reply contradicts its stop history")
                    if stopped_at < latest["last_seq"] and latest["status"] not in STOPPED:
                        raise CleanupReopened(reopened)
        after = page[-1]["seq"]
        if after > latest["last_seq"]:
            latest = read_cleanup_observation(read, path, f"cleanup could not confirm native issue state for {key}",
                                              deadline)
            verify_cleanup_issue(latest, identity, after, checked_stop)
            if stopped_at and latest["status"] not in STOPPED:
                raise CleanupReopened(reopened)
    require(time.monotonic() < deadline, unconfirmed)
    if latest["status"] in STOPPED:
        require(stopped_at, f"missing native stop event for {key}")
        if latest["status"] != stopped_status:
            raise CleanupContradiction("native issue reply contradicts its stop history")
    return latest


def authorize_cleanup_read():
    request = json.loads(os.environ.pop("CODEX_CLEANUP_REQUEST", "null"))
    require(isinstance(request, dict), "cleanup read authorization requires an owned runner request")
    work = Path(request["work"])
    observed = request["observed"]
    identity = request["identity"]
    require(observed["status"] in STOPPED, "cleanup ref authorization requires a stopped issue")
    read = staging_reader(work / "staging", request["target"], request["dispatch"], "cleanup retry read")
    try:
        checked_stop = request["checked_stop"]
        minimum = checked_stop["last_seq"] if checked_stop is not None else 1
        verify_cleanup_issue(observed, identity, minimum, checked_stop)
        latest = check_cleanup_stop_history(read, work, identity, request["fence"], observed,
                                            f"{request['turn']}-stock", request["deadline"], checked_stop)
    except (CleanupReopened, CleanupContradiction) as error:
        Path(request["refusal"]).write_text(str(error), encoding="utf-8")
        raise
    require(latest["last_seq"] == observed["last_seq"], "owned issue advanced while verifying staging cleanup refs")


def cleanup_owned(work, run_dir, runner, read, target, dispatch, issue, label, clean):
    receipt_path = run_dir / "cleanup.json"
    manifest = read_json(run_dir / "manifest.json")
    key, title = manifest.get("issue"), manifest.get("title")
    require(manifest.get("target") == target and named(key) and (issue is None or issue == key)
            and re.fullmatch(re.escape(target["project"]) + r"-[1-9][0-9]*", key)
            and named(title) and title.startswith(f"[staging-run {label} "),
            "cleanup manifest is not bound to the owned staging issue")

    def cleanup_receipt():
        receipt = read_json(receipt_path)
        require(isinstance(receipt, dict) and receipt.get("issue") == key and receipt.get("status") in STOPPED,
                "cleanup did not confirm the owned issue stopped")
        return receipt

    def clear_lock():
        # call() has reaped the runner. No other process owns this private run.
        try:
            (run_dir / ".lock").rmdir()
        except FileNotFoundError:
            pass
        except OSError:
            raise Unknown("could not clear the owned staging-run lock for cleanup") from None

    stop_recorder = work / "record-stop"
    dispatch_recorder = work / "record-cleanup-dispatch"
    for recorder in (stop_recorder, dispatch_recorder):
        recorder.write_text(f"#!{sys.executable}\n" + CLEANUP_JOURNAL, encoding="utf-8")
        recorder.chmod(0o700)
    identity = dict(key=key, title=title, project=target["project"], repo=target["repo"])
    environment = dict(os.environ, STAGING_RUN_STOP_COMMAND=str(stop_recorder),
                       STAGING_RUN_DISPATCH_BIN=str(dispatch_recorder), CODEX_CLEANUP_IDENTITY=json.dumps(identity),
                       CODEX_STOP_COMMAND=os.environ["STAGING_RUN_STOP_COMMAND"],
                       CODEX_CLEANUP_DISPATCH=json.dumps(dispatch),
                       CODEX_ORIGINAL_DISPATCH_BIN=os.getenv("STAGING_RUN_DISPATCH_BIN", ""))
    options = () if clean else ("--abort",)
    fence = write_attempts = ref_attempts = 0
    checked_stop = None
    minimum = 1
    refs_only = False
    for turn in range(CLEANUP_WRITE_ATTEMPTS + CLEANUP_REF_ATTEMPTS):
        journal = work / ("stop-request.json" if turn == 0 else f"stop-retry-{turn}.json")
        confirmation = work / f"cleanup-stop-observed-{turn}.json"
        authorized = work / f"cleanup-stop-authorized-{turn}.json"
        refusal = work / f"cleanup-refusal-{turn}.txt"
        authority = dict(driver=str(SCRIPT), work=str(work), target=target, dispatch=dispatch, identity=identity,
                         fence=fence, checked_stop=checked_stop, authorized=str(authorized), refusal=str(refusal),
                         turn=turn, deadline=time.monotonic() + STAGING_RUN_TIMEOUT)
        env = dict(environment, CODEX_STOP_JOURNAL=str(journal), CODEX_STOP_MINIMUM=str(minimum),
                   CODEX_STOP_EXACT_FENCE="1" if turn else "0", CODEX_STOP_CONFIRMATION=str(confirmation),
                   CODEX_STOP_ALLOW_WRITE="0" if refs_only else "1", CODEX_CLEANUP_AUTHORITY=json.dumps(authority))
        clear_lock()
        try:
            runner("cleanup", *options, env=env, label="cleanup" if turn == 0 else f"cleanup-retry-{turn}")
            return cleanup_receipt()
        except Unknown as error:
            if refusal.is_file():
                raise Unknown(refusal.read_text(encoding="utf-8")) from None
            if authorized.is_file():
                checked_stop = read_json(authorized)
            if refs_only:
                ref_attempts += 1
            else:
                write_attempts += 1
            if journal.is_file():
                attempt = read_json(journal)
                require(isinstance(attempt, dict) and attempt.get("issue") == key
                        and positive(attempt.get("sequence")) and attempt["sequence"] >= minimum,
                        "invalid cleanup stop journal")
                fence = attempt["sequence"]
            if confirmation.is_file():
                observed = read_json(confirmation)
                minimum = max(minimum, observed["last_seq"])
                refs_only = True
            receipt = cleanup_receipt() if receipt_path.is_file() else None
            deadline = time.monotonic() + WRITE_SETTLE_SECONDS
            latest = wait_for_cleanup(read, identity, fence, minimum, refs_only or receipt is not None, deadline,
                                      checked_stop)
            if (latest["status"] in PENDING_STOP and fence and latest["last_seq"] > fence
                    and write_attempts < CLEANUP_WRITE_ATTEMPTS):
                latest = check_cleanup_stop_history(read, work, identity, fence, latest, turn + 1, deadline)
                if latest["status"] in STOPPED:
                    checked_stop = latest
            refs_only = latest["status"] in STOPPED
            minimum = latest["last_seq"]
            (work / f"cleanup-retry-issue-{turn + 1}.json").write_text(json.dumps(latest), encoding="utf-8")
            # Stock cleanup saves this receipt after the owned ref operations.
            # A later local failure can lose the command reply, not the receipt.
            if receipt is not None and receipt["status"] == latest["status"]:
                if checked_stop is None or latest["last_seq"] > checked_stop["last_seq"]:
                    check_cleanup_stop_history(read, work, identity, fence, latest, turn + 1, deadline, checked_stop)
                return receipt
            if refs_only and ref_attempts == CLEANUP_REF_ATTEMPTS:
                raise Unknown(f"cleanup exhausted ref attempts for {key} at {latest['status']} sequence {minimum}: {error}") from None
            if not refs_only and write_attempts == CLEANUP_WRITE_ATTEMPTS:
                raise Unknown(f"cleanup exhausted stop attempts for {key}, still {latest['status']} at sequence {minimum}: {error}") from None
    raise Unknown(f"cleanup exhausted retry attempts for {key}")


def restore_fault(fault, attempts, boundary, limit):
    for attempt in range(1, limit + 1):
        try:
            fault("off")
        except Unknown as error:
            attempts.append(dict(boundary=boundary, status="unconfirmed", error=str(error)))
            if attempt == limit:
                return error
            time.sleep(RECONCILE_POLL_SECONDS)
        else:
            attempts.append(dict(boundary=boundary, status="confirmed"))
            return None


def run_case(case, args, fault_bin, bun, lean, settle, project, repo):
    work = args.run_dir / case
    work.mkdir(mode=0o700)
    run_dir = work / "staging"
    nonce = uuid4().hex
    filename = f"CodexRecovery_{nonce}.lean"
    case_label = f"codex-recovery-{case}-{nonce}"
    staging_target = dict(mode="staging", dispatch=staging_origin("STAGING_RUN_DISPATCH_URL"),
                          project=project, repo=repo, github="https://api.github.com")
    dispatch_bin = os.getenv("STAGING_RUN_DISPATCH_BIN")
    dispatch = [dispatch_bin] if dispatch_bin else [bun, str(RUNNER.parents[2] / "packages/envoy-client/bin/dispatch.ts")]
    spec = work / "spec.md"
    spec.write_text(spec_for(case, filename), encoding="utf-8")
    issue = title = None
    fault_issue = None
    stop_signal = None

    def remember_stop(signum, _frame):
        nonlocal stop_signal
        if stop_signal is None:
            stop_signal = signum

    def runner(action, *options, label=None, env=None):
        call([bun, str(RUNNER), action, "--run-dir", str(run_dir), *options],
             f"staging-run {action}", STAGING_RUN_TIMEOUT, log=work / f"{label or action}.log", reap_children=True, env=env)

    def fault(action, *options):
        restoring = action == "off"
        return call([fault_bin, action, case, fault_issue, args.release, filename, *options],
                    f"scoped recovery {action}", FAULT_OFF_TIMEOUT if restoring else 900,
                    reap_children=True)

    def capture(phase):
        session = adapter_json(fault("wait", phase), f"{phase} session lookup").get("session")
        require(isinstance(session, str) and re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", session),
                f"missing {phase} session lookup")
        runner("capture", "--label", phase, "--session", session, label=f"capture-{phase}")
        evidence = capture_evidence(run_dir / "snapshots" / phase, session, issue, title,
                                    project, repo, args.release, case, phase, filename)
        return session, evidence

    def target(runtime, gate):
        return runtime["pod"], str(runtime["generation"]), str(runtime["launch"]), gate["id"]

    clean = False
    try:
        environment = create_environment(work, case_label, staging_target, dispatch)
        try:
            runner("create", "--case", case_label, "--spec-file", str(spec), env=environment)
        finally:
            create_deadline = time.monotonic() + WRITE_SETTLE_SECONDS
        manifest = read_json(run_dir / "manifest.json")
        issue, title = manifest["issue"], manifest["title"]
        require(re.fullmatch(re.escape(project) + r"-[1-9][0-9]*", issue)
                and title.startswith(f"[staging-run {case_label} "), "invalid staging issue manifest")
        fault_issue = issue
        fault("arm")
        runner("start")
        _, before = capture("before")
        before_receipt, previous, before_attempt, before_thread, before_runs, before_entries, before_events = before
        before_gate = gate_hold(before_receipt, previous)
        original = file_bytes(before_receipt.get("file"), previous, filename)
        check(re.fullmatch(CHECKPOINT + rb"  sorry\n", original), "initial Lean checkpoint is missing or changed")
        runs = {attempt["id"] for attempt in before_runs}
        check(not accepted_events(before_events, runs), "completion occurred before interruption")
        if case == "replacement":
            origin = before_receipt["origin"]
            commit, ref = origin.get("commit"), origin.get("ref")
            require(named(commit) and re.fullmatch(r"[a-f0-9]{40}", commit) and named(ref)
                    and re.fullmatch(r"refs/heads/legion/" + re.escape(issue) + r"(?:\.recover(?:\.(?:[2-9]|[1-9][0-9]+))?)?", ref)
                    and origin.get("repo") == repo, "missing pushed checkpoint on the owned origin ref")
            check(file_bytes(origin, previous, filename) == original and before_receipt.get("head") == commit,
                  "pushed checkpoint differs from the workspace")
            require(isinstance(before_receipt.get("worktree_changes"), list),
                    "missing independent worktree inventory before replacement")
            check(before_receipt["worktree_changes"] == [], "worktree has unpushed edits before planned replacement")
            file_bytes(before_receipt.get("scratch"), previous, filename + ".unpushed")
        action = adapter_json(fault("interrupt", *target(previous, before_gate)), "interruption action")["id"]
        require(named(action), "missing scoped interruption action identity")
        session, resumed = capture("resumed")
        resumed_receipt, current, resumed_attempt, resumed_thread, resumed_runs, resumed_entries, resumed_events = resumed
        observed, file_states = resumed_files(resumed_receipt, current, filename, original,
                                              case == "replacement", work)
        check(current["generation"] > previous["generation"]
              and (current["run"] != previous["run"] or current["launch"] > previous["launch"]),
              "stale launch after interruption")
        check(all(resumed_attempt[key] == before_attempt[key] for key in ("task", "task_key")),
              "task changed after interruption")
        check(resumed_thread == before_thread, "conversation changed after interruption")
        check_history(before_entries, resumed_entries, "resumed")
        check(current["turn"] != previous["turn"], "no new native turn after interruption")
        resumed_ids = {attempt["id"] for attempt in resumed_runs}
        require(runs <= resumed_ids, "incomplete resumed recovery run history")
        check(not accepted_events(resumed_events, resumed_ids), "completion occurred before the first resumed read")
        if case == "replacement":
            check(current["pod"] != previous["pod"], "replacement kept the old Pod")
            check(current["disk"] != previous["disk"], "replacement kept the old disk")
            check(resumed_receipt.get("head") == commit, "pushed commit was not recovered on the new Pod")
            require("scratch" in observed, file_states["scratch"].get("reason", "missing scratch observation"))
            check(observed["scratch"] is None, "unpushed scratch edit survived Pod replacement")
        else:
            check(current["pod"] == previous["pod"], "Pod changed during an in-place restart")
            check(current["disk"] == previous["disk"], "disk changed during an in-place restart")
            check(current[case] != previous[case], f"{case} identity did not restart")
        verify_interruption(case, action, resumed_receipt, previous, current)
        resumed_gate = gate_hold(resumed_receipt, current, before_gate)
        require("file" in observed, file_states["file"].get("reason", "missing file observation"))
        check(observed["file"] == original, "unfinished Lean bytes changed before the first resumed edit")
        fault("release", *target(current, resumed_gate))
        completed_session, completed = capture("completed")
        check(completed_session == session, "completion came from another session")
        accepted = report_for(completed, resumed, session, resumed_ids, "completed")
        check(accepted[0] > resumed_events[-1]["seq"], "completion already existed at the first resumed read")
        proof = file_bytes(completed[0].get("file"), current, filename)
        verify_lean(lean, work, filename, original, proof)
        time.sleep(settle)
        later_session, later = capture("later")
        check(later_session == session and report_for(later, resumed, session, resumed_ids, "later") == accepted,
              "completion changed during the later observation")
        check_history(completed[-2], later[-2], "later")
        check(later[-1][-1]["seq"] >= completed[-1][-1]["seq"], "later event history went backwards")
        check(file_bytes(later[0].get("file"), current, filename) == proof, "checked Lean bytes changed after completion")
        clean = True
    finally:
        set_interrupt_handler(remember_stop)
        original_error = sys.exc_info()[1]
        attempts = []
        unconfirmed = None
        restore_error = None
        try:
            if fault_issue is not None:
                unconfirmed = restore_fault(fault, attempts, "before-cleanup", FAULT_OFF_ATTEMPTS_BEFORE_CLEANUP)
            try:
                manifest_path = run_dir / "manifest.json"
                if not manifest_path.exists() and (work / "create-request.json").is_file():
                    issue = reconcile_create(work, run_dir, case_label, staging_target, dispatch, create_deadline)
                if manifest_path.is_file():
                    read = staging_reader(run_dir, staging_target, dispatch, "cleanup retry read")
                    cleanup = cleanup_owned(work, run_dir, runner, read, staging_target, dispatch, issue, case_label, clean)
            finally:
                cleanup_error = sys.exc_info()[1]
                if unconfirmed is not None:
                    unconfirmed = restore_fault(fault, attempts, "after-cleanup", 1)
                if unconfirmed is not None:
                    restore_error = Unknown(
                        f"fault restoration unconfirmed for {case} {fault_issue} after {len(attempts)} attempts: {unconfirmed}")
                if fault_issue is not None:
                    receipt = dict(case=case, issue=fault_issue, release=args.release, file=filename,
                                   status=attempts[-1]["status"], attempts=attempts)
                    if original_error is not None:
                        receipt["case_error"] = str(original_error)
                    if cleanup_error is not None and cleanup_error is not original_error:
                        receipt["cleanup_error"] = str(cleanup_error)
                    try:
                        (work / "fault-restoration.json").write_text(json.dumps(receipt) + "\n", encoding="utf-8")
                    except OSError:
                        message = f"could not save fault restoration receipt for {case} {fault_issue}"
                        if cleanup_error is None:
                            raise Unknown(message) from None
                        print(f"UNKNOWN {message}", file=sys.stderr)
            if restore_error:
                raise restore_error
            if clean:
                read = staging_reader(run_dir, staging_target, dispatch, "stopped Dispatch census")
                stopped_seq = census_after_stop(read, work, (issue, project, repo),
                                                (before, resumed, completed, later), accepted, cleanup["status"], settle)
        except Exception as error:
            if restore_error is not None and error is not restore_error:
                print(f"UNKNOWN {restore_error}", file=sys.stderr)
            if original_error is not None:
                print(f"{case} original recovery error: {original_error}", file=sys.stderr)
            raise
        finally:
            set_interrupt_handler(interrupted)
    if stop_signal is not None:
        raise Unknown(f"interrupted by signal {stop_signal}")
    summary = {
        "issue": issue, "case": case, "release": args.release, "task": resumed_attempt["task"],
        "conversation": resumed_thread, "completion": accepted[2], "stopped_event_sequence": stopped_seq,
        "before": {key: previous[key] for key in ("pod", "disk", "agent", "launcher", "container", "generation", "launch")},
        "resumed": {key: current[key] for key in ("pod", "disk", "agent", "launcher", "container", "generation", "launch")},
    }
    if case == "replacement":
        summary.update(recovered_commit=commit, lost_unpushed_edit=filename + ".unpushed")
    (work / "result.json").write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    print(f"ok {case} {issue}")


FIXTURE = r'''
import base64
import json
import os
from pathlib import Path
import sys
import signal
import subprocess
from urllib.parse import parse_qs, urlsplit

program = Path(sys.argv[0]).name
args = sys.argv[1:]
if program == "lean" and Path(args[1]).name == "Preflight.lean":
    proof = Path(args[1])
    assert args[0] == "-DwarningAsError=true" and len(args) == 2
    assert proof.read_text() == "theorem codexRecovery (n : Nat) : 0 + n = n := by\n  exact Nat.zero_add n\n"
    root = proof.parents[1]
    if (root / "expect-elan").exists():
        assert Path(os.environ["HOME"]) == proof.parent
        elan_home = Path(os.environ.get("ELAN_HOME", str(Path.home() / ".elan")))
        sys.exit(0 if (elan_home / "toolchain-ready").is_file() else 1)
    sys.exit(1 if (root / "lean-unavailable").exists() else 0)
if program == "lean":
    root = Path(args[1]).parents[2]
    fault = json.loads((root / "state.json").read_text())["fault"]
else:
    root = Path(os.environ["FIXTURE_ROOT"])
    fault = os.environ["FIXTURE_FAULT"]
release = "example-release"
project = "EXAMPLE"
repo = "example/recovery-staging-sandbox"
state_file = root / "state.json"
state = json.loads(state_file.read_text()) if state_file.exists() else {}


def save(path, value):
    path.write_text(json.dumps(value))


def output(value):
    print(json.dumps(value))


def option(name):
    return args[args.index(name) + 1]


if program == "dispatch":
    assert args[0] == "api" and state["state"] == "cleaned"
    path = urlsplit(option("--path"))
    run_dir = Path(state["run_dir"])
    stopped = run_dir / "snapshots" / "stopped"
    if not stopped.exists():
        subprocess.check_call([str(Path(sys.argv[0]).with_name("bun")), "staging-run.ts", "capture",
                               "--run-dir", str(run_dir), "--label", "stopped"], stdout=subprocess.DEVNULL)
    if path.path == f'/api/v2/issues/{state["issue"]}/workflow':
        output(json.loads((stopped / "controller-receipts.json").read_text())["workflow"])
    else:
        assert path.path == f'/api/v1/issues/{state["issue"]}/events'
        cursor = int(parse_qs(path.query)["after"][0])
        output(json.loads((stopped / "events.json").read_text())[cursor:cursor + 200])
    sys.exit(0)


def runtime(stage):
    case = state["case"]
    new = stage != "before"
    def identity(component):
        changed = new and (case == component or case == "replacement" or
                           (case == "container" and component in ("agent", "launcher")))
        if new and component == "disk" and fault == "wrong-disk":
            changed = case != "replacement"
        if new and component == "pod" and fault == "wrong-pod":
            changed = case != "replacement"
        if new and component == case and fault == "no-restart":
            changed = False
        return f"{component}-{2 if changed else 1}"
    return dict(issue=state["issue"], program="codex", run="attempt-a", turn="turn-b" if new else "turn-a",
                generation=2 if new else 1, launch=2 if new else 1,
                disk_owner_pod="foreign-pod" if new and fault == "wrong-disk-owner" else identity("pod"),
                **{key: identity(key) for key in ("pod", "disk", "agent", "launcher", "container")})


def contents(stage):
    marker = "-- checkpoint ab12ab12ab12ab12ab12ab12ab12ab12\n"
    theorem = "theorem codexRecovery (n : Nat) : 0 + n = n := by\n"
    if stage in ("completed", "later") and fault != "unfinished-proof":
        return marker + theorem + "  simp\n"
    if stage == "resumed" and fault == "changed-bytes":
        marker = marker.replace("ab12", "cd34")
    return marker + theorem + "  sorry\n"


if program == "lean":
    assert args[0] == "-DwarningAsError=true" and len(args) == 2
    proof = Path(args[1])
    assert proof.name == state["file"] and proof.read_text() == contents("completed")
    state["lean"] = True
    save(state_file, state)
    sys.exit(1 if fault == "lean-failure" else 0)

if program in ("controller", "transcript", "stop"):
    assert program == "controller" and args[0] == "--preflight"
    assert option("--release") == release
    output(dict(protocol="unavailable" if fault == "adapter" else "codex-recovery-v2",
                release=release, case=option("--case")))
    sys.exit(0)

if program == "fault":
    op, case, *rest = args
    if op == "preflight":
        assert rest == [release]
        output(dict(protocol="codex-recovery-v2", case=case, release=release))
        sys.exit(0)
    issue, requested_release, filename, *tail = rest
    assert (case, issue, requested_release) == (state["case"], state["issue"], release)
    if op == "arm":
        assert state["state"] == "created" and f"`{filename}`" in state["spec"]
        state.update(state="armed", file=filename)
    elif op == "wait":
        assert tail in (["before"], ["resumed"], ["completed"], ["later"])
        assert state["state"] == {"before": "started", "resumed": "interrupted", "completed": "released", "later": "completed"}[tail[0]]
        if tail == ["later"]:
            assert state["lean"]
        output(dict(session="worker-session"))
    elif op in ("interrupt", "release"):
        stage, next_state = ("before", "interrupted") if op == "interrupt" else ("resumed", "released")
        assert state["state"] == stage and filename == state["file"]
        observed = runtime(stage)
        hold = "new-hold-5" if op == "release" and fault == "late-gate" else "persistent-hold-4"
        assert tail == [observed["pod"], str(observed["generation"]), str(observed["launch"]), hold]
        state["state"] = next_state
        if fault == "interrupt-failure" and op == "interrupt":
            save(state_file, state)
            sys.exit(9)
        if op == "interrupt":
            output(dict(id="native-round-7" if case == "replacement" else "targeted-action-7"))
    else:
        assert op == "off" and state["state"] not in ("created", "cleaned")
        state["restored"] = True
    save(state_file, state)
    sys.exit(0)

assert program == "bun" and Path(args.pop(0)).name == "staging-run.ts"
command = args[0]
run_dir = Path(option("--run-dir"))
if command != "create":
    lock = run_dir / ".lock"
    lock.mkdir()
if command == "create":
    assert not state or state["state"] == "cleaned"
    case_label = option("--case")
    case = case_label.removeprefix("codex-recovery-").split("-", 1)[0]
    spec = Path(option("--spec-file")).read_text()
    issue = f"EXAMPLE-{state.get('serial', 0) + 1}"
    title = f"[staging-run {case_label} fixture]"
    state = dict(case=case, issue=issue, title=title, spec=spec, fault=fault,
                 state="created", serial=state.get("serial", 0) + 1, run_dir=str(run_dir))
    run_dir.mkdir()
    manifest = dict(issue=issue, title=title, branches=[], pulls=[], captured=False,
                    target=dict(mode="staging", project=project, repo=repo, dispatch="https://dispatch.staging.example", github="https://api.github.com"))
    save(run_dir / "manifest.json", manifest)
    output(dict(issue=issue, case=case_label))
    if fault == "partial-create":
        save(state_file, state)
        sys.exit(9)
elif command == "start":
    assert state["state"] == "armed"
    state["state"] = "started"
    output(dict(key=state["issue"], status="todo"))
elif command == "cleanup":
    assert (state["state"] == "created" and fault == "partial-create") or state["restored"]
    clean = state["state"] == "later" and fault in (
        "none", "", "deferred-task-read", "default-elan", "stop-during-cleanup", "stop-append", "stop-duplicate",
        "native-slot-key", "stop-open-slot",
    )
    assert ("--abort" in args) != clean
    if fault == "stop-during-cleanup":
        driver = os.getppid()
        assert os.fsencode(str(run_dir.parents[1])) in (Path(f"/proc/{driver}/cmdline").read_bytes().split(b"\0"))
        os.kill(driver, signal.SIGTERM)
    state["state"] = "cleaned"
    result = dict(issue=state["issue"], status="backlog", branches=[], pulls=[])
    save(run_dir / "cleanup.json", result)
    output(result)
elif command == "capture" and option("--label") == "stopped":
    assert state["state"] == "cleaned" and "--session" not in args
    source = run_dir / "snapshots" / "later"
    snapshot = run_dir / "snapshots" / "stopped"
    snapshot.mkdir()
    issue_record = json.loads((source / "issue.json").read_text())
    events = json.loads((source / "events.json").read_text())
    receipt = json.loads((source / "controller-receipts.json").read_text())
    issue = state["issue"]
    next_seq = events[-1]["seq"] + 1
    if fault == "stop-duplicate":
        events.append(dict(seq=next_seq, issue_key=issue, type="workflow.report.accepted",
                           payload=dict(run="attempt-a", receipt="receipt-after-later")))
        next_seq += 1
    events.append(dict(seq=next_seq, issue_key=issue, type="issue.updated", payload={"status": "backlog"}))
    issue_record.update(last_seq=next_seq, status="backlog")
    receipt = {key: receipt[key] for key in ("protocol", "issue", "release", "case", "workflow")}
    receipt["phase"] = "stopped"
    receipt["workflow"].update(status="backlog", revision=next_seq)
    receipt["workflow"]["tasks"][0]["cancelled"] = fault != "stop-open-slot"
    records = {"issue.json": issue_record, "events.json": events, "steps.json": {"tasks": []},
               "controller-receipts.json": receipt}
    for path, payload in records.items():
        save(snapshot / path, payload)
    save(snapshot / "index.json", dict(issue=issue, files=list(records), errors={}))
else:
    assert command == "capture" and option("--session") == "worker-session"
    stage = option("--label")
    assert state["state"] == {"before": "started", "resumed": "interrupted", "completed": "released", "later": "completed"}[stage]
    state["state"] = stage
    if stage == "before" and fault == "stale-runner-lock":
        save(state_file, state)
        sys.exit(9)
    receipt_runtime = runtime(stage)
    launch = receipt_runtime["launch"]
    issue = state["issue"]
    filename = state["file"]
    thread = "thread-fresh" if stage != "before" and fault in ("fresh-conversation", "loss-and-thread") else "thread-native"
    session = "worker-session"
    finished = stage in ("completed", "later")
    events = [dict(seq=1, issue_key=issue, type="issue.created", payload={})]
    report = None
    if finished:
        report = dict(id="receipt-a", issue=issue, run="attempt-a", launch=launch,
                      session=session, status="applied", verdict="pass")
        events.append(dict(seq=2, issue_key=issue, type="workflow.report.accepted",
                           payload=dict(run="attempt-a", receipt="receipt-a")))
        if fault == "stale-completion":
            report["launch"] = 1
        if stage == "later" and fault == "duplicate-completion":
            events.append(dict(seq=3, issue_key=issue, type="workflow.report.accepted",
                               payload=dict(run="attempt-a", receipt="receipt-b")))
    task_key = "default/recover" if fault == "native-slot-key" else "b-recover"
    attempt = dict(id="attempt-a", task="recover", task_key=task_key, current=True, report=report,
                   decision="pass" if finished else "waiting",
                   launches=[dict(number=i, session=session, retired=i < launch,
                                  placement={"workspace": "pod", "place_key": runtime("before" if i == 1 else stage)["pod"]})
                             for i in range(1, launch + 1)])
    attempts = [attempt]
    if stage == "later" and fault in ("duplicate-recreated-task", "unattributed-run"):
        events.append(dict(seq=3, issue_key=issue, type="workflow.report.accepted",
                           payload=dict(run="attempt-b", receipt="receipt-b")))
    if stage == "later" and fault == "duplicate-recreated-task":
        attempts.append(dict(attempt, id="attempt-b", task="recreated-task",
                             report=dict(report, id="receipt-b", run="attempt-b")))
    if stage == "later" and fault == "event-gap":
        events.pop(0)
    entries = [dict(type="session_meta", payload=dict(id=thread))]
    if stage == "before" or fault != "lost-history":
        entries.append(dict(type="event_msg", payload=dict(type="task_started", turn_id="turn-a")))
        entries.append(dict(type="response_item", payload=dict(
            id="nudge", type="message", role="user",
            content=[dict(type="input_text", text="A task waits for you.")])))
        provenance = {"turn_id": "turn-a"}
        entries.append(dict(type="response_item", payload=dict(
            type="function_call", name="exec_command", call_id="get-task",
            arguments=json.dumps({"cmd": "dispatch start-task"}),
            internal_chat_message_metadata_passthrough=provenance)))
        if stage == "before" or fault != "lost-task-content":
            entries.append(dict(type="response_item", payload=dict(
                type="function_call_output", call_id="unrelated" if fault == "wrong-task-call" else "get-task",
                output="Process exited with code 0\nOutput:\n### Task instructions\n\nProve the theorem in " + filename + "\n",
                internal_chat_message_metadata_passthrough=provenance)))
            if fault in ("deferred-task-read", "deferred-task-failed", "deferred-task-background"):
                result = entries[-1]["payload"]
                instructions = result["output"].split("Output:\n", 1)[1]
                result["output"] = "Process running with session ID 67591\nOutput:\n"
                if fault == "deferred-task-failed":
                    result["output"] += instructions + "\nProcess exited with code 0\n"
                entries.append(dict(type="event_msg", payload=dict(
                    type="item_completed", turn_id="turn-a", item=dict(
                        type="CommandExecution", id="get-task",
                        status="failed" if fault == "deferred-task-failed" else "completed",
                        exit_code=4 if fault == "deferred-task-failed" else 0, aggregated_output=instructions))))
                if fault == "deferred-task-read":
                    entries.extend([
                        dict(type="response_item", payload=dict(
                            type="function_call", name="write_stdin", call_id="task-poll",
                            arguments=json.dumps(dict(session_id=67591, chars="", yield_time_ms=1000)),
                            internal_chat_message_metadata_passthrough=provenance)),
                        dict(type="response_item", payload=dict(
                            type="function_call_output", call_id="task-poll",
                            output="Process exited with code 0\nOutput:\n" + instructions,
                            internal_chat_message_metadata_passthrough=provenance)),
                    ])
    if stage != "before" and (fault != "missing-turn" or stage != "resumed"):
        entries.append(dict(type="event_msg", payload=dict(type="task_started", turn_id=receipt_runtime["turn"])))
    if finished:
        end = dict(type="task_complete", turn_id=receipt_runtime["turn"])
        if stage == "completed" and fault == "native-error":
            end["error"] = {"message": "scripted provider failure"}
        entries.append(dict(type="event_msg", payload=end))
    scope = {key: receipt_runtime[key] for key in ("issue", "pod", "disk", "generation", "launch")}

    def file_record(path, text):
        return dict(scope, path=path, bytes_b64=base64.b64encode(text.encode()).decode() if text else None)

    receipt = dict(protocol="codex-recovery-v2", issue=issue, release=release, case=state["case"], phase=stage,
                   runtime=receipt_runtime, workflow=dict(issue=issue, project=project, repository=repo, attempts=attempts,
                                                         tasks=[dict(id="recover", key=task_key, cancelled=False)]),
                   file=file_record(filename, contents(stage)),
                   gate=dict(scope, id="persistent-hold-4", state="held", writes_since_checkpoint=0,
                             held_at=10, read_at=11 if stage == "before" else 40))
    if stage == "resumed":
        old = runtime("before")
        case = state["case"]
        target = "pod" if case == "replacement" else case
        action = "native-round-7" if case == "replacement" else "targeted-action-7"
        outcome = {"agent": "agent-exit", "launcher": "launcher-exit", "container": "container-restart",
                   "replacement": "planned-round-replaced"}[case]
        if fault == "wrong-cause":
            outcome = "pod-evicted" if case == "replacement" else "container-restart"
        receipt["interruption"] = dict(id=action, outcome=outcome, target=old[target],
                                       old={key: old[key] for key in scope}, new=scope,
                                       native="observation-37")
        if case == "replacement":
            receipt["interruption"]["operation"] = "pod-update-operation-9"
            receipt["interruption"]["external_disruption"] = fault == "concurrent-eviction"
        receipt["gate"]["writer_at"] = 30
        if fault == "late-gate":
            receipt["gate"].update(id="new-hold-5", held_at=35)
        if fault == "loss-and-thread":
            receipt["file"].update(bytes_b64=None, present=False)
        if fault == "missing-bytes":
            receipt["file"]["bytes_b64"] = None
        if fault == "missing-observation":
            del receipt_runtime["disk"]
        if fault == "early-edit":
            receipt["gate"]["writes_since_checkpoint"] = 1
        if fault == "stale-launch":
            receipt_runtime["launch"] = 1
        if fault == "wrong-phase":
            receipt["phase"] = "before"
        if fault == "wrong-issue":
            receipt["issue"] = "EXAMPLE-99"
    if state["case"] == "replacement":
        commit = "a" * 40
        receipt["head"] = commit if fault != "wrong-head" or stage != "resumed" else "b" * 40
        receipt["worktree_changes"] = [filename] if fault == "dirty-checkpoint" else []
        receipt["scratch"] = file_record(filename + ".unpushed", "unsaved work\n" if stage == "before" or fault == "scratch-survived" else None)
        if receipt["scratch"]["bytes_b64"] is None:
            receipt["scratch"]["present"] = False
        if stage == "resumed" and fault == "scratch-contradictory":
            receipt["scratch"]["present"] = True
        if stage == "resumed" and fault == "scratch-unobserved":
            del receipt["scratch"]["present"]
        if stage == "before" and fault != "missing-origin":
            receipt["origin"] = dict(file_record(filename, contents(stage)), repo=repo,
                                     ref=f"refs/heads/legion/{issue}.recover", commit=commit)
    snapshot = run_dir / "snapshots" / stage
    (snapshot / "sessions").mkdir(parents=True)
    files = {"issue.json": dict(key=issue, project=project, repo=repo, title=state["title"], last_seq=events[-1]["seq"]),
             "events.json": events, "steps.json": {"tasks": []}, "controller-receipts.json": receipt,
             "sessions/worker-session.json": {"entries": entries}}
    for path, data in files.items():
        save(snapshot / path, data)
    index = dict(issue=issue, files=list(files), errors={})
    save(snapshot / "index.json", index)
    manifest = json.loads((run_dir / "manifest.json").read_text())
    manifest["captured"] = True
    save(run_dir / "manifest.json", manifest)
    output(index)
save(state_file, state)
if command != "create":
    lock.rmdir()
'''


def self_test():
    with tempfile.TemporaryDirectory(prefix="codex-recovery-self-test-") as scratch:
        root = Path(scratch)
        fixture = root / "fixture"
        fixture.write_text(f"#!{sys.executable}\n" + FIXTURE, encoding="utf-8")
        fixture.chmod(0o700)
        for name in ("bun", "lean", "fault", "controller", "transcript", "stop", "dispatch"):
            (root / name).symlink_to(fixture)
        env = {
            "PATH": str(root) + os.pathsep + os.defpath,
            "CODEX_RECOVERY_FAULT": str(root / "fault"), "CODEX_RECOVERY_SETTLE_SECONDS": "1",
            "STAGING_RUN_TARGET": "staging", "STAGING_RUN_PROJECT": "EXAMPLE",
            "STAGING_RUN_REPOSITORY": "example/recovery-staging-sandbox",
            "STAGING_RUN_DISPATCH_URL": "https://dispatch.staging.example",
            "STAGING_RUN_BROKER_URL": "https://broker.staging.example",
            "STAGING_RUN_CONTROLLER_READER": str(root / "controller"),
            "STAGING_RUN_TRANSCRIPT_READER": str(root / "transcript"),
            "STAGING_RUN_STOP_COMMAND": str(root / "stop"),
            "STAGING_RUN_DISPATCH_BIN": str(root / "dispatch"),
        }

        def probe(case, fault, status, want, *, omit=None, clean="restored"):
            fixture_root = root / f"fixture-{case or 'all'}-{fault}"
            fixture_root.mkdir()
            if fault == "lean-unavailable":
                (fixture_root / "lean-unavailable").touch()
            if fault == "default-elan":
                (fixture_root / "expect-elan").touch()
                (fixture_root / ".elan").mkdir()
                (fixture_root / ".elan" / "toolchain-ready").touch()
            child_env = dict(env, HOME=str(fixture_root), FIXTURE_ROOT=str(fixture_root), FIXTURE_FAULT=fault)
            if omit:
                del child_env[omit]
            args = [str(SCRIPT), "--release", "example-release", "--run-dir", str(fixture_root / "run")]
            if case:
                args.extend(("--case", case))
            run = subprocess.run(args, env=child_env, capture_output=True, text=True, timeout=30)
            output = run.stdout + run.stderr
            if fault == "loss-and-thread":
                check("lost unfinished file" in output and "lost unpushed scratch" in output,
                      f"self-test {fault}: did not report the file and scratch loss\n{output}")
            if fault in ("scratch-contradictory", "scratch-unobserved"):
                work = fixture_root / "run" / case
                check(read_json(work / "resumed-files.json")["scratch"]["state"] == "unavailable"
                      and "lost unpushed scratch" not in output,
                      f"self-test {fault}: reported unverified scratch loss\n{output}")
            check(run.returncode == status and want in output, f"self-test {case or 'all'} {fault}: expected exit {status} and {want!r}, got {run.returncode}\n{output}")
            if status:
                check(not any((fixture_root / "run").glob("*/result.json")),
                      f"self-test {fault}: refusal wrote a passing result")
            if clean == "uncreated":
                check(not (fixture_root / "state.json").exists() and not (fixture_root / "run").exists(),
                      f"self-test {fault}: preflight allowed a staging side effect")
            else:
                state = read_json(fixture_root / "state.json")
                check(state.get("state") == "cleaned" and (clean == "partial" or state.get("restored") is True),
                      f"self-test {fault}: scoped fault or issue was left in place")
            if not case and fault == "stop-during-cleanup":
                check(state["serial"] == 1 and not (fixture_root / "run" / "launcher").exists(),
                      "self-test stop during teardown: started a second case")
            elif not case:
                for label in ("agent", "launcher", "container", "replacement"):
                    result = read_json(fixture_root / "run" / label / "result.json")
                    check(f"ok {label} " in output and result["case"] == label,
                          f"self-test all: missing passing {label} case")
                check(state.get("serial") == 4, "self-test all: the cases did not use four independent issues")
            print(f"ok self-test {case or 'all'} {fault}")

        probe("agent", "missing-adapter", 2, "CODEX_RECOVERY_FAULT", omit="CODEX_RECOVERY_FAULT", clean="uncreated")
        probe("agent", "adapter", 2, "native receipt preflight lacks", clean="uncreated")
        probe("agent", "lean-unavailable", 2, "Lean preflight exited 1", clean="uncreated")
        probe("agent", "wrong-cause", 1, "interruption cause")
        probe("replacement", "wrong-cause", 1, "interruption cause")
        probe("replacement", "concurrent-eviction", 1, "Pod was disrupted outside the planned replacement")
        probe("agent", "late-gate", 1, "first file read was not protected")
        probe("replacement", "loss-and-thread", 1, "conversation changed")
        probe("agent", "stop-duplicate", 1, "duplicate completion at stopped")
        probe("agent", "stop-append", 0, "ok agent EXAMPLE-1")
        probe("agent", "stop-open-slot", 2, "recovery task slots are still open")
        probe("agent", "native-slot-key", 0, "ok agent EXAMPLE-1")
        probe(None, "stop-during-cleanup", 2, "interrupted by signal")
        probe("agent", "default-elan", 0, "ok agent EXAMPLE-1")
        probe("agent", "deferred-task-failed", 2, "missing original Dispatch task reply")
        probe("agent", "deferred-task-background", 2, "missing original Dispatch task reply")
        for case in ("agent", "launcher", "container", "replacement"):
            probe(case, "wrong-disk", 1, "replacement kept the old disk" if case == "replacement" else "disk changed during an in-place restart")
            probe(case, "wrong-pod", 1, "replacement kept the old Pod" if case == "replacement" else "Pod changed during an in-place restart")
        for case in ("agent", "launcher", "container"):
            probe(case, "no-restart", 1, f"{case} identity did not restart")
        for fault, status, want in (
            ("missing-bytes", 2, "missing file bytes"),
            ("changed-bytes", 1, "unfinished Lean bytes changed"),
            ("fresh-conversation", 1, "conversation changed"),
            ("lost-history", 1, "conversation history changed at resumed"),
            ("lost-task-content", 1, "conversation history changed at resumed"),
            ("wrong-task-call", 2, "missing original Dispatch task reply in the native Codex turn"),
            ("stale-launch", 1, "stale launch in resumed runtime"),
            ("missing-observation", 2, "missing resumed Codex runtime observation"),
            ("wrong-disk-owner", 2, "resumed disk is not bound to its owning Pod UID"),
            ("missing-turn", 2, "missing resumed native Codex turn"),
            ("early-edit", 1, "first file read was not protected"),
            ("wrong-phase", 2, "wrong issue, release or phase in resumed"),
            ("wrong-issue", 2, "wrong issue, release or phase in resumed"),
            ("stale-completion", 1, "stale launch in completed completion"),
            ("native-error", 1, "completed native Codex turn has no single successful end"),
            ("duplicate-completion", 1, "duplicate completion at later"),
            ("duplicate-recreated-task", 1, "duplicate completion at later"),
            ("unattributed-run", 2, "unattributed report acceptance in later event history"),
            ("event-gap", 2, "incomplete or wrong-issue later event history"),
            ("unfinished-proof", 1, "contains an unfinished proof"),
            ("lean-failure", 1, "Lean proof verification exited 1"),
            ("interrupt-failure", 2, "scoped recovery interrupt exited 9"),
            ("stale-runner-lock", 2, "staging-run capture exited 9"),
        ):
            probe("agent", fault, status, want)
        probe("agent", "deferred-task-read", 0, "ok agent EXAMPLE-1")
        probe("agent", "partial-create", 2, "staging-run create exited 9", clean="partial")
        probe("replacement", "missing-origin", 2, "missing origin observation")
        probe("replacement", "dirty-checkpoint", 1, "worktree has unpushed edits before planned replacement")
        probe("replacement", "wrong-head", 1, "pushed commit was not recovered")
        probe("replacement", "scratch-contradictory", 2, "missing file bytes")
        probe("replacement", "scratch-unobserved", 2, "missing file bytes")
        probe("replacement", "scratch-survived", 1, "unpushed scratch edit survived")
        probe(None, "none", 0, "ok replacement EXAMPLE-4")


def main():
    if sys.argv[2:] == ["--authorize-cleanup-read"]:
        authorize_cleanup_read()
        return
    parser = argparse.ArgumentParser(description="Verify Codex recovery on a selected staging release.")
    parser.add_argument("--self-test", action="store_true", help="exercise the staging CLI flow with local stand-ins")
    parser.add_argument("--release", help="staging release selected for Codex acceptance")
    parser.add_argument("--run-dir", type=Path, help="new private evidence directory")
    parser.add_argument("--case", choices=CASES, help="run a single case (default: all four)")
    parser.epilog = """Requires the staging-run STAGING_RUN_* target and readers, Bun and Lean on PATH,
    and CODEX_RECOVERY_FAULT. See the adapter contract at the end of this script."""
    args = parser.parse_args(sys.argv[2:])
    if args.self_test:
        require(not any((args.release, args.run_dir, args.case)), "--self-test takes no staging arguments")
        self_test()
        return
    require(named(args.release) and args.run_dir is not None, "--release and --run-dir are required")
    os.umask(0o077)
    args.run_dir = args.run_dir.absolute()
    cases = (args.case,) if args.case else CASES
    inputs = preflight(args, cases)
    args.run_dir.mkdir(mode=0o700)
    for case in cases:
        try:
            run_case(case, args, *inputs)
        except OSError:
            raise Unknown(f"{case} could not read or write its private run files") from None
        except (KeyError, TypeError, AttributeError, IndexError) as error:
            detail = f" {error.args[0]}" if isinstance(error, KeyError) else ""
            raise Unknown(f"{case} missing{detail} observation or malformed receipt") from None


def interrupted(signum, _frame):
    raise Unknown(f"interrupted by signal {signum}")


def set_interrupt_handler(handler):
    for sig in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
        signal.signal(sig, handler)


set_interrupt_handler(interrupted)
try:
    main()
except Unknown as error:
    print(f"UNKNOWN {error}", file=sys.stderr)
    sys.exit(2)
except Failure as error:
    print(f"FAIL {error}", file=sys.stderr)
    sys.exit(1)

# The staging operator supplies the fault executable and independent authenticated readers.
# See scripts/e2e/docs/staging-run.md for the runner's target and reader settings.
# Before issue creation, FAULT preflight CASE RELEASE and CONTROLLER --preflight --release RELEASE
# --case CASE each return {protocol:"codex-recovery-v2",release,case} after checking the selected
# staging release, reader access, issue-scoped fault and edit gate, and the case's disk contract.
# The fault preflight also checks that off is safe to repeat for the assigned scope.
# A missing capability must fail preflight. No staging executable is bundled here.
#
# FAULT arm|wait|interrupt|release|off CASE ISSUE RELEASE FILE [arguments] operates only on ISSUE.
# Before admission, arm the issue and supply codex-recovery-checkpoint FILE to that worker.
# At the initial checkpoint it blocks for an in-place restart, or records readiness and lets the
# old turn end for the ordinary replacement round. In a resumed launch it blocks edits until
# release after the first independent read. Wait takes before|resumed|completed|later and returns
# {session} as a capture hint. Interrupt and release take POD GENERATION LAUNCH GATE_ID and fence
# the action to those values. Interrupt returns {id} for the audited scoped action. Off is an
# idempotent withdrawal of this exact CASE ISSUE RELEASE FILE fault and its gate. An already
# absent or withdrawn fault is a no-op. Return zero only after the controller confirms the fault
# is gone and no delayed request can re-arm it. Never interrupt from off, change another issue,
# or discard the durable observations. Keep controller clients in each invocation's process
# group. The driver kills that group on return. It tries off up to three times before stock
# cleanup, with 5 s between attempts. If still unconfirmed, it tries once after stock cleanup
# returns or raises. Each off allows 30 s for its client and up to 5 s to reap its leader.
# The off attempts add up to 150 s of configured waits per case, separate from stock cleanup.
# fault-restoration.json records the scoped attempts and final confirmation. An unavailable
# controller leaves restoration unconfirmed, even if stock issue and ref cleanup completed.
# Never send saved bytes to the agent, start a new conversation, or deliver another task.
#
# CONTROLLER --issue ISSUE --label PHASE emits one object with protocol, issue, case, release, phase,
# runtime and workflow. Runtime comes from the launcher, process and Kubernetes reads: issue,
# program, pod UID, disk PVC UID, disk_owner_pod (the PVC's owner UID), agent / launcher / container
# identities, generation, workflow run, launch ordinal and native Codex turn ID.
# The workflow is read from Dispatch, including all attempts and original task keys, native launch
# bindings and report receipts. The id of the authored plan task is recover; its native task_key
# is the slot key, such as b-recover or default/recover. No controller call is needed after cleanup.
# The driver reads Dispatch v2 workflow itself, awaits native slot closure, and checks a dense
# issue event feed between two reads of the same closed workflow revision.
# The transcript reader returns {entries:[...]} of raw durable Codex rows for --session, including
# session_meta, the dispatch start-task call and instructions returned in its response_item or
# a matching write_stdin poll, and the native start and end events for each turn.
# CommandExecution completion records process status. Each capture preserves the previous
# rollout rows in order through the final observation.
# File, gate, origin and scratch observations are independently bound by issue, pod, disk,
# generation and launch. File has path and bytes_b64. A verified missing file uses present:false
# and bytes_b64:null. A read error is unavailable, never evidence that a file is gone.
# The gate's id and held_at ordinal identify a continuous hold predating the interruption. Its
# read_at and resumed writer_at ordinals come from that same trusted gate, whose writer admission
# is recorded before the resumed process could edit. Both read observations include zero writes
# since checkpoint. Acquiring a new hold after a write, even after restoring the bytes, cannot pass.
# The resumed record contains interruption with the action id, exact old target, old/new scopes,
# observed outcome and reference to the independent native observation. Observe the intended
# process exit or container restart directly. For replacement, additionally supply the daemon's
# completed round operation and external_disruption from the old Pod's termination and audit
# records. An open or abandoned round, or an unrelated eviction, cannot prove planned replacement.
# Replacement additionally reads the worktree changes, checked-out head and the exact origin ref,
# commit and file bytes from the remote before interruption. The worktree must be clean. Origin
# adds repo, ref and commit to the file fields.
# Scratch uses FILE.unpushed on the issue disk. Only present:false with a null
# bytes_b64 establishes verified loss, and a presence marker must be boolean.
# The completed and later captures must read the actual final Lean file and durable completion.
# Keep DISPATCH_SESSION_ID bound to the staging broker's create credential. If a create reply is
# lost, the private journal contains the exact title passed to Dispatch. The driver can reconcile
# only one untouched issue whose first event proves that session created the journaled title.
# A complete empty read may precede a late commit, so retry through Dispatch's keyed
# write window. Unproven creation remains UNKNOWN without another create or guessed cleanup.
# A continued issue list uses the stock Dispatch Unix socket proxy to read
# native Link headers. Candidate ownership needs a complete list.
# Cleanup journals both stock stop write paths. Each retry uses the exact native sequence
# verified by the driver. Reusing an unchanged sequence needs a fresh owned issue read started
# after the 660 s Dispatch write and lease window. Before retrying a stop at a newer active
# sequence, the driver checks dense issue history for a stop that committed after the prior fence.
# The cleanup proxy saves an owned stopped read before returning it to the stock runner.
# Once stopped, cleanup may only finish owned refs. A saved cleanup receipt still counts after an
# interrupted reply if a fresh read confirms its stopped state.
# The stop adapter confines its effects to the supplied fenced backlog write.
# It may read status and must keep all writer processes in the private runner
# group. The driver kills the group and waits for its leader before reconciling detached writes.
# Cleanup allows three write-capable turns and two ref-only turns per case.
# Each runner has a 180 s client timeout and up to 5 s to wait for its leader.
# Each failed turn can take 660 s plus the reads that cross and finish that
# bound (30 s each). Teardown defers signals while it restores the issue.
PY

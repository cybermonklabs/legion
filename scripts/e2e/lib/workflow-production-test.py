import copy
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile


ROOT = Path(__file__).resolve().parents[3]
WRAPPER = ROOT / "scripts/e2e/workflow-production.sh"
HOSTILE = "synthetic-private-output-not-a-receipt"
PERSON = "workflow-person@example.test"


def uid(number):
    return f"00000000-0000-4000-8000-{number:012x}"


def fixture_receipt(ref):
    names = (
        "unplanned_takeover", "planned_handover", "subset",
        "backlog_source", "backlog_executing_immediate", "backlog_executing_delayed",
    )
    task_keys = ("@plan", "@plan", "b-contribution", "contribution", "default/contribution", "b-contribution")
    fixtures = {}
    for index, (name, task_key) in enumerate(zip(names, task_keys), 1):
        n = 20 * index
        take = {
            "task": task_key,
            "attempt": uid(n + 1),
            "team_run": uid(n + 2),
        }
        launch = {**take, "number": 1, "binding_id": uid(n + 3)}
        report = {"id": uid(n + 4), "attempt": take["attempt"], "launch": 1, "binding_id": launch["binding_id"], "count": 1}
        source, executing = f"SRC-{index}", f"EXEC-{index}"
        plan = uid(n + 5)
        row = {
            "source": source, "executing_issue": executing, "spec_approval": uid(n + 6),
            "take": take, "launch": launch, "plan_after": plan,
            "input_head_before": "1" * 40, "input_head_after": "1" * 40,
            "current_take_observed": True, "canonical_work_preserved": True,
            "parentage_unchanged": True, "no_duplicate_team": True,
        }
        if index < 3:
            row.update(plan_selected_before_implementation=True, report=report)
        if index == 1:
            row.update(no_selected_plan_before=True)
        if index == 2:
            retained = {"task": "working", "attempt": uid(901), "team_run": uid(902), "number": 1, "binding_id": uid(903)}
            retained_report = {"id": uid(904), "attempt": uid(901), "launch": 1, "binding_id": uid(903), "count": 1}
            row.update(plan_before=plan, retained_before=retained,
                       retained_after=dict(retained), retained_report=retained_report, unheld_tasks_taken=1)
        if index >= 3:
            row.update(plan_before=plan)
        if index == 3:
            row.update(
                report=report, source_open_after_partial_take=True,
                parent_before="SRC-9", parent_after="SRC-9", parent_view_child=source, child_view_parent="SRC-9",
                consumer={"issue": "EXEC-9", "task": "dependent", "independent_task": "default/independent",
                          "input_receipt": report["id"], "dependent_starts_before": 0,
                          "dependent_starts_after": 1, "independent_starts_before": 1, "independent_starts_after": 1},
                verification={"issue": "SRC-9", "pending_before": True, "delivered_head": "2" * 40,
                              "result_head": "2" * 40, "result_id": uid(907), "merge_event_id": 401, "close_event_id": 402},
            )
        if index >= 4:
            row.update(
                move={"issue": source if index == 4 else executing, "event_type": "issue.updated", "status": "backlog",
                      "event_id": 400 + index, "before_seq": 10, "event_seq": 12, "committed_seq": 12,
                      "oidc_cookie": True, "actor": {"kind": "user", "id": PERSON, "proven": True}},
                earlier_receipt=uid(n + 8), earlier_receipt_preserved=True, replacement_launches=0,
            )
        if index == 4:
            row.update(report=report, original_launch_alive=True, executing_issue_unchanged=True)
        if index >= 5:
            row.update(stop_binding_id=launch["binding_id"], ended_binding_id=launch["binding_id"], grant_released=True,
                       source_issue_unchanged=True, current_report_count=0)
        if index == 6:
            row.update(historical_report=report, late_report_before_release=True, original_alive_for_late_report=True,
                       current_result_unchanged=True, replay_preserved_end=True, replay_replacement_launches=0)
        fixtures[name] = row
    controls = (
        "launch_identity", "omit_current_take", "replace_retained_attempt", "unrelated_check_pass",
        "stop_source_only", "omit_shutdown", "accept_late_report", "ignore_cross_project_wait",
        "live_manager", "management_fence", "parent_approval", "access_bypass",
    )
    return {
        "ref": ref, "run_id": "DRIVER_RUN_ID",
        "builds": dict.fromkeys(("legion", "dispatch", "dispatch_cli", "envoy"), ref),
        "isolated": True, "real_agent_runs": True, "release_verified": True,
        "fixtures": fixtures, "controls": dict.fromkeys(controls, True),
    }


def main():
    workspace = Path(tempfile.mkdtemp(prefix="workflow-production-test."))
    print(f"Synthetic evidence: {workspace}", flush=True)
    driver = workspace / "mock-driver"
    driver.write_text('''#!/bin/sh
set -eu
[ "$#" = 10 ] && [ "$1" = --ref ] && [ "$2" = "$EXAMPLE_REF" ]
[ "$3" = --run-id ] && [ "$4" != '' ]
[ "$5" = --evidence-dir ] && [ "$6" = "$PWD" ]
[ "$7" = --receipt ] && [ "$8" = "$PWD/receipt.json" ]
[ "$9" = --human-login ] && [ "${10}" = workflow-person@example.test ]
printf '%s stdout\\n' synthetic-private-output-not-a-receipt
printf '%s stderr\\n' synthetic-private-output-not-a-receipt >&2
[ "$MOCK_MODE" != missing ] || exit 0
[ "$MOCK_MODE" != symlink ] || { ln -s "$MOCK_RECEIPT" "$8"; exit 0; }
sed "s/DRIVER_RUN_ID/$4/g" "$MOCK_RECEIPT" >"$8"
[ "$MOCK_MODE" != nonzero ]
''', encoding="utf-8")
    driver.chmod(0o700)
    fixture = workspace / "fixture.json"
    ref = subprocess.check_output(
        ["git", "rev-parse", "--verify", "refs/remotes/origin/main"], cwd=ROOT, env={"PATH": os.defpath}, text=True,
    ).strip()
    receipt = fixture_receipt(ref)
    raw = json.dumps(receipt)
    capture = workspace / "capture"
    capture.mkdir(mode=0o700)
    arguments = ["--ref", ref, "--driver", str(driver), "--capture-parent", str(capture)]

    def run(document, mode="valid", args=None, bash_args=()):
        fixture.write_text(document, encoding="utf-8")
        return subprocess.run(
            ["bash", *bash_args, str(WRAPPER), *(arguments if args is None else args)],
            cwd=ROOT, stdin=subprocess.DEVNULL, capture_output=True, check=False,
            env={"PATH": os.defpath, "MOCK_MODE": mode, "MOCK_RECEIPT": str(fixture), "EXAMPLE_REF": ref},
        )

    def read(result):
        assert not result.stderr, "wrapper emitted stderr"
        assert HOSTILE.encode() not in result.stdout, "wrapper released private text"
        try:
            value = json.loads(result.stdout)
        except ValueError:
            raise AssertionError("wrapper did not emit exactly one JSON object") from None
        assert type(value) is dict and result.stdout.count(b"\n") == 1
        return value

    def reject(result, code):
        value = read(result)
        assert result.returncode == code and value["ok"] is False and value["code"] == code
        assert value.keys() in ({"ok", "code"}, {"ok", "code", "run_id"})
        if "run_id" in value:
            assert (capture / ("workflow-production." + value["run_id"])).is_dir()

    result = run(raw)
    value = read(result)
    assert result.returncode == 0 and value["ok"] is True and value["ref"] == ref
    assert value["fixtures"].keys() == receipt["fixtures"].keys()
    assert value["fixtures"]["subset"]["take"]["task"] == "b-contribution"
    assert value["fixtures"]["backlog_source"]["launch"]["task"] == "contribution"
    assert value["fixtures"]["backlog_executing_immediate"]["launch"]["task"] == "default/contribution"
    assert value["fixtures"]["planned_handover"]["retained_after"]["task"] == "working"
    assert value["controls"] == receipt["controls"]
    assert value["fixtures"]["backlog_source"]["move"] == {
        "issue": "SRC-4", "event_id": 404, "before_seq": 10, "event_seq": 12, "human_actor": True,
    }
    assert PERSON.encode() not in result.stdout
    run_dir = capture / ("workflow-production." + value["run_id"])
    assert stat.S_IMODE(run_dir.stat().st_mode) == 0o700
    for stream in ("stdout", "stderr"):
        path = run_dir / ("driver." + stream)
        assert stat.S_IMODE(path.stat().st_mode) == 0o600
        assert path.read_text(encoding="utf-8") == f"{HOSTILE} {stream}\n"
    print("PASS: complete receipt, pinned driver argv and private capture")

    def rejected(mutator):
        altered = copy.deepcopy(receipt)
        mutator(altered)
        reject(run(json.dumps(altered)), 4)

    reject(run(raw + "\n{}"), 4)
    reject(run(raw.replace('"proven": true', '"proven": false, "proven": true', 1)), 4)
    reject(run(raw, mode="missing"), 4)
    reject(run(raw, mode="symlink"), 4)
    reject(run(raw, mode="nonzero"), 3)
    rejected(lambda doc: doc.update(transcript=HOSTILE))
    rejected(lambda doc: doc.update(run_id="0" * 32))
    rejected(lambda doc: doc["builds"].update(envoy="e" * 40))
    rejected(lambda doc: doc["controls"].update(omit_shutdown=False))
    for control in ("live_manager", "management_fence", "parent_approval", "access_bypass"):
        rejected(lambda doc: doc["controls"].pop(control))
    rejected(lambda doc: doc["fixtures"].pop("subset"))
    rejected(lambda doc: doc["fixtures"]["backlog_executing_delayed"].update(source="SRC-5"))

    def third_project(doc):
        row = doc["fixtures"]["backlog_executing_delayed"]
        row["executing_issue"] = row["move"]["issue"] = "THIRD-6"

    rejected(third_project)
    rejected(lambda doc: doc["fixtures"]["backlog_executing_delayed"].update(spec_approval="00000000-0000-0000-0000-000000000000"))
    rejected(lambda doc: doc["fixtures"]["planned_handover"]["retained_after"].update(attempt=uid(940)))
    rejected(lambda doc: doc["fixtures"]["planned_handover"].update(plan_after=uid(941)))
    rejected(lambda doc: doc["fixtures"]["subset"]["consumer"].update(dependent_starts_before=1))
    rejected(lambda doc: doc["fixtures"]["subset"]["verification"].update(result_head="c" * 40))
    print("PASS: malformed, duplicate, incomplete and nonmatching receipts refused")

    def set_task_key(doc, case, task_key):
        row = doc["fixtures"][case]
        row["take"]["task"] = row["launch"]["task"] = task_key

    for key in ("@plan", "default/@plan", "default/../private", "default/internal/path",
                "b-contribution\n" + HOSTILE, "b-" + "x" * 63, "b-contribution%2fother", "contributión"):
        rejected(lambda doc: set_task_key(doc, "subset", key))
    for case in ("unplanned_takeover", "planned_handover"):
        rejected(lambda doc: set_task_key(doc, case, "b-contribution"))
    rejected(lambda doc: doc["fixtures"]["subset"]["consumer"].update(independent_task="default/../private"))
    print("PASS: authored and default task keys accepted, unsafe keys and wrong plan task keys refused")

    for name, actor_change in zip(
        ("backlog_source", "backlog_executing_immediate", "backlog_executing_delayed"),
        ({"owner": None}, {"id": "another@example.test"}, {"act": None}),
    ):
        rejected(lambda doc: doc["fixtures"][name]["move"]["actor"].update(actor_change))
    rejected(lambda doc: doc["fixtures"]["backlog_source"]["move"]["actor"].update(id="smoke"))
    rejected(lambda doc: doc["fixtures"]["backlog_source"]["move"].update(event_seq=10))
    rejected(lambda doc: doc["fixtures"]["backlog_executing_immediate"]["move"].update(issue="SRC-5"))
    rejected(lambda doc: doc["fixtures"]["backlog_executing_delayed"]["move"]["actor"].update(proven=1))
    rejected(lambda doc: doc["fixtures"]["backlog_executing_delayed"].update(ended_binding_id=uid(921)))
    print("PASS: exact human actors, fresh status events and original launch bindings required")

    before = sorted(capture.iterdir())
    reject(run(raw, args=[*arguments, "--token", HOSTILE]), 2)
    reject(run(raw, args=[*arguments, "--ref", ref]), 2)
    reject(run(raw, args=["--ref", "d" * 40, *arguments[2:]]), 2)
    reject(run(raw, bash_args=("-x",)), 2)
    assert sorted(capture.iterdir()) == before, "invalid input started a driver"
    print("PASS: credential argv, duplicate options, an unknown ref and xtrace refused before launch")


if __name__ == "__main__":
    if len(sys.argv) == 2:
        WRAPPER = Path(sys.argv[1]).resolve(strict=True)
    main()

#!/usr/bin/env python3
import json
import os
import pathlib
import shlex
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent
ROOT = pathlib.Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
OUT = pathlib.Path("/work/out/servers-repair")
OUT.mkdir(parents=True, exist_ok=True)
ENV = os.environ.copy()
if ENV.get("LEGION_TEST_PG_DSN"):
    ENV["DISPATCH_TEST_DATABASE_URL"] = ENV["LEGION_TEST_PG_DSN"]
if not ENV.get("DISPATCH_TEST_DATABASE_URL"):
    sys.exit("A run-owned PostgreSQL server is required through LEGION_TEST_PG_DSN or DISPATCH_TEST_DATABASE_URL.")

ASKS = "TestAnEditAsksTheOtherServersBeforeItsLock"
HELD = "TestAnEditStoresTheTextTheOtherServerHeld"
TURN = "TestACanceledRoomQuestionReleasesTheEditsTurn"
DOCS = {
    "TestAMemberThatNeverAnswersCostsTheWaitAndAWarn",
    "TestAFlushIsNeverSentUnderTheDocumentsAdvisoryLock",
    "TestALiveWriteForksOnlyOnceTheOtherProcessHasStoredItsRoom",
    "TestTheConditionalEditQueueIsCappedAcrossProcesses",
    "TestANonMembersConditionalEditsCountForNothingAndAreDeleted",
    "TestConditionalEditAdmissionsOfADocumentWaitOnItsQueueLockThroughOneConnection",
    "TestCountStoredWorkReportsEachDecode",
}
FIXTURE_LEAVES = {
    ASKS + "/without_a_precondition",
    ASKS + "/with_a_precondition",
    HELD + "/held_when_the_edit_asks",
    HELD + "/taken_after_the_answer_and_before_the_lock",
    TURN + "/conditional=false",
    TURN + "/conditional=true",
}
active_patch = None
failures = []


def command(name, args, *, go=False):
    print("COMMAND", shlex.join(args), flush=True)
    with (OUT / (name + ".log")).open("w") as log:
        process = subprocess.Popen(
            args,
            cwd=ROOT / "packages/envoy" if go else ROOT,
            env=ENV,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        for line in process.stdout:
            log.write(line)
            print(line, end="", flush=True)
        status = process.wait()
    print(f"STEP {name}: exit={status}", flush=True)
    return status


def test(name, package, pattern, tops, *, leaves=None, failure=None, signature=None):
    status = command(name, [
        "go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout", "60s",
        "-parallel", "1", "-run", pattern, package,
    ], go=True)
    records, noise = [], []
    for line in (OUT / (name + ".log")).read_text().splitlines():
        try:
            row = json.loads(line)
            if not isinstance(row, dict):
                noise.append(line)
            else:
                records.append(row)
        except json.JSONDecodeError:
            noise.append(line)
    ran = {row["Test"] for row in records if row.get("Action") == "run" and row.get("Test")}
    ended = {row["Test"] for row in records if row.get("Action") in {"pass", "fail", "skip"} and row.get("Test")}
    failed = {row["Test"] for row in records if row.get("Action") == "fail" and row.get("Test")}
    skipped = {row["Test"] for row in records if row.get("Action") == "skip" and row.get("Test")}
    actual_tops = {case for case in ran if "/" not in case}
    actual_leaves = {case for case in ran if not any(other.startswith(case + "/") for other in ran)}
    outputs = "".join(row.get("Output", "") for row in records) + "\n".join(noise)
    unwanted = [text for text in (
        "[build failed]", "[setup failed]", "panic:", "test timed out", "gave up waiting",
        "shutdown document service:", "not within", "pool did not close",
    ) if text in outputs]
    terminal = [row.get("Action") for row in records if not row.get("Test") and row.get("Action") in {"pass", "fail", "skip"}]
    ok = actual_tops == tops and ran == ended and not skipped and not unwanted
    ok = ok and (actual_leaves == leaves if leaves is not None else len(actual_leaves) >= len(tops))
    if failure is None:
        ok = ok and status == 0 and not failed and terminal == ["pass"]
    else:
        assertion = "".join(row.get("Output", "") for row in records if row.get("Test") == failure)
        ok = ok and status == 1 and failed == {failure, failure.split("/")[0]} and terminal == ["fail"]
        ok = ok and signature in assertion
    summary = {
        "name": name, "exit": status, "top_level": sorted(actual_tops), "leaves": sorted(actual_leaves),
        "complete": ran == ended, "skipped": sorted(skipped), "failed": sorted(failed),
        "unwanted": unwanted, "package_terminal": terminal, "accepted": ok,
    }
    (OUT / (name + ".summary.json")).write_text(json.dumps(summary, indent=2) + "\n")
    print("CHECK", json.dumps(summary, sort_keys=True), flush=True)
    if not ok:
        failures.append(name)


def control(patch_name, cases):
    global active_patch
    patch = HERE / "controls" / patch_name
    if command(patch_name + "-apply", ["git", "apply", str(patch)]) != 0:
        failures.append(patch_name + "-apply")
        return
    active_patch = patch
    try:
        for name, case, signature in cases:
            top, leaf = case.split("/", 1)
            test(name, "./internal/dispatch/api/", "^" + top + "$/^" + leaf + "$", {top}, leaves={case}, failure=case, signature=signature)
    finally:
        if command(patch_name + "-restore", ["git", "apply", "-R", str(patch)]) != 0:
            sys.exit("Could not restore the control mutation; source remains changed.")
        active_patch = None


try:
    if command("vet", ["go", "vet", "-tags", "testhooks", "./internal/dispatch/docs", "./internal/dispatch/api"], go=True) != 0:
        failures.append("vet")
    test("head-docs", "./internal/dispatch/docs/", "^(" + "|".join(sorted(DOCS)) + ")$", DOCS)
    test("head-repaired-fixtures", "./internal/dispatch/api/", "^(" + "|".join([ASKS, HELD, TURN]) + ")$", {ASKS, HELD, TURN}, leaves=FIXTURE_LEAVES)
    control("1-question-under-the-lock.patch", [
        ("control-1-unconditional", ASKS + "/without_a_precondition", 'the edit asked the silent server ["flush under the lock"'),
        ("control-1-conditional", ASKS + "/with_a_precondition", 'the edit asked the silent server ["flush under the lock"'),
    ])
    control("3-mark-without-asking.patch", [
        ("control-3-held", HELD + "/held_when_the_edit_asks", "the edit was answered 404 TARGET_NOT_FOUND"),
    ])
    control("5-leak-the-turn-on-a-question-error.patch", [
        ("control-5-unconditional", TURN + "/conditional=false", "the next edit did not take the released turn: context deadline exceeded"),
        ("control-5-conditional", TURN + "/conditional=true", "the next edit did not take the released turn: context deadline exceeded"),
    ])
finally:
    if active_patch is not None:
        command("emergency-restore", ["git", "apply", "-R", str(active_patch)])

print(f"Server repair checks ended: failures={failures}; full logs={OUT}", flush=True)
sys.exit(bool(failures))

#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
python3 -B - "${1:-$(dirname "$here")}" "$here" <<'PY'
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

tools = Path(sys.argv[1]).resolve()
sys.path.insert(0, sys.argv[2])
from external_runner_fixture import check_receipt, pin_fixture

added = set("""
TestACountStoredBetweenTheFirstFramesReadAndItsPlaceIsNoticed
TestAFailedRightsCheckKeepsTheNoticeOwed
TestAMethodPromotedThroughAnEmbeddedFieldFailsTheCredentialRuleWalk
TestAPassRetriesOneDueCutIssueAndReadsTheListAgain
TestAPassWaitsOnlyForTheFirstIssueItLeaves
TestAnEditToAReachedConstChangesTheCredentialRule
TestAnEditToAReachedFunctionChangesTheCredentialRule
TestAnEditToAnUnreachedFunctionLeavesTheCredentialRule
TestAnInitThatSetsAReachedVarIsInTheCredentialRule
TestAnUnresolvableCallFailsTheCredentialRuleWalk
TestAnyOtherErrorOfACountStillEndsThePass
TestEveryRestoreScriptMarksEveryIssue
TestEveryRestoreScriptRunsOnASchemaWithoutTheMark
TestFillOrderStretchAfterARestart
TestFillOrderStretchEndsAtItsCap
TestOnlyAStatementTimeoutIsACut
TestQueueAgeLateCommitBetweenReports
TestQueueAgeWhileCounterPaused
TestTheFillMovesPastACountTheBoundCuts
TestTheFillMovesPastACountTheBoundCutsInItsLoop
TestTheIdentityLoopRefreshesOnItsWakes
TestTheLoopsArmACutRetryAtItsDueTimeAndStopItOnReturn
TestTheMarkLoopCountsAFreshMarkOnceItHasWaited
TestTheSweepsOrderAndTheIssueItLeaves
TestTheWorkerFollowsANodeReservedForItsAuthor
TestTheWorkerKeepsQOfArtifacts
TestTheWorkerKeepsQOfAskBlockRefs
TestTheWorkerKeepsQOfAskBlocks
TestTheWorkerKeepsQOfBlockRefs
TestTheWorkerKeepsQOfCommentBlockRefs
TestTheWorkerKeepsQOfCommentBlocks
TestTheWorkerKeepsQOfDocumentBlocks
TestTheWorkerKeepsQOfGraphNodes
TestTheWorkerKeepsQOfGraphTuples
TestTheWorkerKeepsQOfIssueLinks
TestTheWorkerKeepsQOfIssues
TestTheWorkerKeepsQOfMessageBlockRefs
TestTheWorkerKeepsQOfMessageBlocks
TestTheWorkerKeepsQOfOtherWrites
TestTheWorkerKeepsQOfRefs
TestTwoMarksInsideTheMarkDelayMakeOneCount
""".split())
repairs = set("""
TestAnAccessChangeStopsAQueuedFirstBacklinkFrame
TestEachDefinitionSweepsItsOwnDailyCounts
TestGoingRunsBacklinkCountDistinguishesPersonScope
TestScopedBacklinkPartsUpgradePreservesThePreviousReaderAndWriter
TestTheFillProbeUsesBoundedIndexedKeys
TestTheFillRecoversItsLastMissingCountAfterAnotherDefinitionsClaimEnds
TestTheFirstBacklinkFrameChecksAccessAfterItsCountRead
TestTheRunningMarkLoopRetriesARefusedRawTakeWithoutAnotherWake
TestTheStoredReadAnswersEachCase
TestTheStoredReadsFunctionsAreTheOnesGoRenders
TestTheSweepGoesOnPastAComparisonTheBoundCuts
TestTheSweepRetriesOnlyUnfinishedHeldKeysAndStartsANewPeriod
""".split())


def payload(script, name):
    found = re.findall(r"^printf '%s' '([^']*)' \| base64 -d > \"\$src/" + re.escape(name) + r'" \|\| exit 3$', script, re.M)
    assert len(found) == 1, f"expected one executed {name} payload"
    return base64.b64decode(found[0], validate=True)


def replace_selector(script, selector, update_digest=True):
    previous = payload(script, "ckept.re")
    script = script.replace(base64.b64encode(previous).decode(), base64.b64encode(selector).decode())
    if update_digest:
        script = script.replace(hashlib.sha256(previous).hexdigest(), hashlib.sha256(selector).hexdigest())
    return script


def run(*args, **kwargs):
    return subprocess.run(args, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, **kwargs)


work = Path(tempfile.mkdtemp())
try:
    local = work / "tools"
    step = local / "inputs/step1-m9"
    kept = step / "kept-nv"
    kept.mkdir(parents=True)
    (local / "render").mkdir()
    shutil.copy2(tools / "render/step1.sh", local / "render/step1.sh")
    shutil.copy2(tools / "render/kept-preflight.py", local / "render/kept-preflight.py")
    shutil.copytree(tools / "step1", local / "step1")
    for source in (tools / "inputs/step1-m9/kept-nv").iterdir():
        if source.is_file():
            shutil.copy2(source, kept / source.name)
    script = (kept / "combined-job.sh").read_text()
    selector = payload(script, "ckept.re")
    names = selector.decode()[2:-2].split("|")
    assert len(names) == len(set(names)) == 135, "the executed inventory must hold 135 distinct names"
    assert repairs <= set(names), f"repair cases are not selected: {sorted(repairs - set(names))}"
    previous_names = set(names) - repairs
    previous_selector = ("^(" + "|".join(sorted(previous_names)) + ")$").encode()
    assert len(previous_names) == 123, "the pre-repair inventory must retain 123 names"
    assert hashlib.sha256(previous_selector).hexdigest() == "d5e7615373a6d5b34e843fd3e257946ec6e02fbdad76136c65442eb88692c218", "the executed pre-repair inventory changed"
    assert added <= set(names), f"required behavior cases are not selected: {sorted(added - set(names))}"
    assert "TestTheWorkerKeepsQ" not in names, "the removed worker case is still selected"
    old_selector = ("^(" + "|".join(sorted((previous_names - added) | {"TestTheWorkerKeepsQ"})) + ")$").encode()
    assert hashlib.sha256(old_selector).hexdigest() == "2ef49ebbd37e24b69c761a529036436ec6a48586cba92123242aa23bb9d6e57b", "the stale fixture is not the original executed inventory"

    external = work / "external"
    external.mkdir()
    remote = external / "legion-remote-test.sh"
    remote.write_text('''#!/usr/bin/env python3
import json
from pathlib import Path
import sys
args = sys.argv[1:]
out = Path(args[args.index("--out") + 1])
out.with_suffix(".job.json").write_text(json.dumps({"sh": args[args.index("--sh") + 1]}))
''')
    remote.chmod(0o755)
    bundle = pin_fixture(tools, local, remote)
    repo = work / "repo"
    repo.mkdir()
    test_file = repo / "packages/envoy/internal/dispatch/refs/inventory_test.go"
    test_file.parent.mkdir(parents=True)
    test_file.write_text('package refs\nimport "testing"\n' + "".join(f"func {name}(t *testing.T) {{}}\n" for name in names))
    for args in (("init", "-q"), ("add", "."), ("-c", "user.name=t", "-c", "user.email=t", "commit", "-qm", "inventory fixture")):
        result = run("/usr/bin/git", "-C", str(repo), *args)
        assert result.returncode == 0, result.stdout
    head = run("/usr/bin/git", "-C", str(repo), "rev-parse", "HEAD").stdout.strip()
    env = {**os.environ, "FROZEN_REMOTE_TEST_DIR": str(bundle), "HEAD": head, "BASE": head, "REPO_GIT": str(repo / ".git"), "STEP1_DIR": str(step)}

    def render(label, body, want):
        (kept / "combined-job.sh").write_text(body)
        out = work / f"{label}.json"
        result = run("bash", str(local / "render/step1.sh"), "kept-nv", env={**env, "OUT": str(out)})
        assert result.returncode == want, f"{label}: exit {result.returncode}, want {want}\n{result.stdout}"
        if want:
            assert not out.exists() and not out.with_suffix(".rt.job.json").exists(), f"{label}: the rejected payload reached Job rendering"
        return result, out

    stale, _ = render("stale", replace_selector(script, old_selector), 1)
    assert "TestTheWorkerKeepsQ" in stale.stdout, stale.stdout
    missing_repair = "TestTheFirstBacklinkFrameChecksAccessAfterItsCountRead"
    source = test_file.read_text()
    test_file.write_text(source.replace(f"func {missing_repair}(t *testing.T) {{}}\n", ""))
    for args in (("add", "."), ("-c", "user.name=t", "-c", "user.email=t", "commit", "-qm", "missing repair fixture")):
        result = run("/usr/bin/git", "-C", str(repo), *args)
        assert result.returncode == 0, result.stdout
    missing_head = run("/usr/bin/git", "-C", str(repo), "rev-parse", "HEAD").stdout.strip()
    env["HEAD"] = missing_head
    missing, _ = render("missing-repair", script, 1)
    assert missing_repair in missing.stdout, missing.stdout
    env["HEAD"] = head
    render("wrong-digest", replace_selector(script, ("^(" + "|".join(names[1:]) + ")$").encode(), False), 1)
    render("duplicate", replace_selector(script, ("^(" + "|".join(names + [names[0]]) + ")$").encode()), 1)
    render("pattern", replace_selector(script, b"^TestTheWorkerKeepsQOf.*$"), 1)
    render("invalid-base64", script.replace(base64.b64encode(selector).decode(), "!invalid!"), 1)
    _, out = render("corrected", script, 0)
    check_receipt(out.with_suffix(".remote-test.receipt"), remote)
    rendered = json.loads(out.read_text())["sh"]
    assert payload(rendered, "ckept.re") == selector, "the rendered Job executes a different selector"
    judge = work / "judge.py"
    judge.write_bytes(payload(rendered, "judge.py"))
    selected = work / "ckept.re"
    selected.write_bytes(payload(rendered, "ckept.re"))
    art = work / "evidence"
    art.mkdir()
    passes = [f"--- PASS: {name} (0.01s)" for name in names]
    outcomes = ["STEP1 go test status 0", "STEP1 job status 0"]
    nv = [f"NV-TREE {head}", "NV-VERDICT all=0", "NV-CASE pass status=0 seconds=1", "NV-CASE hold-twin status=1 seconds=61", "NV-CASE worker-off status=1 seconds=61", "NV-pass PASS: node-visibility.sh complete"]
    for status in (204, 204, 400, 400, 400, 204, 204, 204, 400, 200, 204, 200):
        nv.append(f"NV-pass NV-PROBE fixture -> {status} body (want {status})")
    for name in ("hold-twin", "worker-off"):
        nv.extend([f"NV-{name} PASS: setup:twin created NV-1 fixture", f"NV-{name} FAIL: C4 the server's backlink count owes none of NV-2 NV-1 a count within 60 s: after 61 s it still owes NV-1 a count"])
    nv.extend(['NV-hold-twin-LOG fixture msg="dispatch: the backlink count holds issues from being counted in this process" setting=DISPATCH_TEST_BACKLINK_HOLD_ISSUES issues=NV-1', 'NV-worker-off-LOG fixture msg="dispatch: the backlink count\'s mark loop, fill and sweep are off in this process" setting=DISPATCH_TEST_BACKLINK_WORKER value=0'])

    def judge_case(label, lines, visibility, want, error=None):
        (art / "ckept.log").write_text("\n".join(lines) + "\n")
        (art / "node-visibility.log").write_text("\n".join(visibility) + "\n")
        result = run("python3", "-B", str(judge), str(art), str(selected), head)
        assert result.returncode == want, f"{label}: exit {result.returncode}, want {want}\n{result.stdout}"
        verdict = json.loads((art / "evidence-verdict.json").read_text())
        assert verdict["verdict"] == ("fail" if want else "pass"), f"{label}: {verdict}"
        if error:
            assert any(error in item for item in verdict["errors"]), f"{label}: {verdict['errors']}"

    judge_case("all-pass", passes + outcomes, nv, 0)
    for index, name in enumerate(names):
        judge_case(f"missing-{name}", passes[:index] + passes[index + 1:] + outcomes, nv, 1, f"c-kept missing pass: {name}")
    for label, extra in (("skip", f"--- SKIP: {names[0]} (0.01s)"), ("subtest-skip", f"    --- SKIP: {names[0]}/fixture (0.01s)"), ("failed", f"--- FAIL: {names[0]} (0.01s)"), ("unselected", "--- PASS: TestNotSelected (0.01s)"), ("timeout", "panic: test timed out after 60m"), ("package-fail", "FAIL fixture/package")):
        judge_case(label, passes + outcomes + [extra], nv, 1)
    judge_case("missing-outcome", passes + outcomes[:1], nv, 1)
    for label, prefix in (("normal-run", "NV-pass PASS: node-visibility.sh complete"), ("hook-probe", "NV-pass NV-PROBE"), ("held-confirmation", "NV-hold-twin-LOG"), ("worker-confirmation", "NV-worker-off-LOG"), ("control-outcome", "NV-CASE worker-off")):
        changed = list(nv)
        changed.remove(next(line for line in changed if line.startswith(prefix)))
        judge_case(label, passes + outcomes, changed, 1)
    print(f"PASS kept-inventory-test: stale inventory rejected before rendering, corrected inventory accepted, all {len(names)} missing passes refused, skips and visibility controls required")
except Exception:
    print(f"work dir {work}", file=sys.stderr)
    raise
else:
    shutil.rmtree(work)
PY

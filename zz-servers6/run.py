#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
here = Path(__file__).resolve().parent
package = root / "packages/envoy"
out = Path("/work/out/servers3")
out.mkdir(parents=True, exist_ok=True)
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
DOCUMENTS, PLAIN = "./internal/dispatch/api/tests/documents", "./internal/dispatch/api/tests/plain"
DOCS, PMDOC = "./internal/dispatch/docs", "./internal/dispatch/pmdoc"
GOING, CONVERSATIONS = "./internal/dispatch/api/tests/going", "./internal/dispatch/api/tests/conversations"
CHANGED = """
internal/dispatch/api/core/artifacts.go
internal/dispatch/api/route_api_v1_artifacts_{id}_edits+post.go
internal/dispatch/api/route_api_v1_issues_{key}_artifacts_{slug}_edits+post.go
internal/dispatch/api/route_api_v1_projects_{key}_artifacts_{slug}_edits+post.go
internal/dispatch/api/apitest/issue_close_rooms.go
internal/dispatch/api/apitest/testserver_docs.go
internal/dispatch/api/tests/documents/edit_time_rig_hooks_test.go
internal/dispatch/api/tests/documents/edit_time_servers_hooks_test.go
internal/dispatch/docs/edit_rebuild_plain_test.go
internal/dispatch/docs/idle_load_test.go
internal/dispatch/docs/livewrite.go
internal/dispatch/docs/lostedit.go
internal/dispatch/docs/precondition_race_test.go
internal/dispatch/docs/preloaded_edit.go
internal/dispatch/docs/preloaded_edit_test.go
internal/dispatch/api/tests/plain/edit_load_before_lock_cap_plain_test.go
internal/dispatch/docs/rebuild.go
internal/dispatch/docs/stored_head.go
internal/dispatch/docs/stored_work_hooks_test.go
internal/dispatch/docs/upload_rebuild.go
""".split()
failures = []


def report(name, ok, detail=""):
    print("STEP", name, "ok" if ok else "FAILED", detail, flush=True)
    if not ok:
        failures.append(name)


def command(name, args, cwd=package):
    began = time.time()
    result = subprocess.run(args, cwd=cwd, text=True, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (out / (name + ".log")).write_text(result.stdout)
    return result, f"exit {result.returncode}, {time.time() - began:.0f} s"


def tested(name, where, tests, timeout="600s"):
    result, took = command(name, ["go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout=" + timeout,
                                  "-run", "^(" + "|".join(tests) + ")$", where])
    done, text = {}, []
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            text.append(line + "\n")
            continue
        text.append(event.get("Output", ""))
        if event.get("Test") and event["Action"] in {"run", "pass", "fail", "skip"}:
            done[event["Test"]] = event["Action"]
    return result.returncode, took, done, "".join(text)


def reached(name, where, pattern):
    result, took = command(name, ["go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout=1500s", "-run", pattern, where])
    done, text = {}, {}
    for line in result.stdout.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            text.setdefault("", []).append(line + "\n")
            continue
        text.setdefault(event.get("Test", ""), []).append(event.get("Output", ""))
        if event.get("Test") and event["Action"] in {"run", "pass", "fail", "skip"}:
            done[event["Test"]] = event["Action"]
    bad = [test for test, action in done.items() if action not in {"pass", "skip"}]
    ok = result.returncode == 0 and bool(done) and not bad
    report(name, ok, f"{took}; {len(done)} tests and subtests, skipped={[t for t, a in done.items() if a == 'skip']}, not passed={bad}")
    if not ok:
        for test in ["", *bad][:12]:
            print("----", test, "\n", "".join(text.get(test, []))[-4000:])


def control(name, path, old, new, tests, want_failed, want_passed):
    file = package / path
    source = file.read_text()
    assert source.count(old) == 1, (name, source.count(old))
    file.write_text(source.replace(old, new))
    try:
        code, took, done, text = tested(name, DOCUMENTS, tests)
    finally:
        file.write_text(source)
    failed = sorted(test for test, action in done.items() if action == "fail" and "/" in test)
    passed = sorted(test for test, action in done.items() if action == "pass" and "/" in test)
    ok = code != 0 and failed == sorted(want_failed) and passed == sorted(want_passed)
    report(name, ok, f"{took}; failed={failed}; passed={passed}")
    print("\n".join(line for line in text.splitlines() if "_test.go:" in line)[-5000:])


def must_pass(name, where, tests):
    code, took, done, text = tested(name, where, tests)
    missing = [test for test in tests if done.get(test) != "pass"]
    bad = [test for test, action in done.items() if action != "pass"]
    ok = code == 0 and not missing and not bad
    report(name, ok, f"{took}; {len(tests)} tests with {len(done) - len(tests)} subtests, missing={missing}, not passed={bad}; passed={sorted(done)}")
    if not ok:
        print(text[-8000:])


assert all((package / path).is_file() for path in CHANGED)
result, took = command("gofmt", ["gofmt", "-l", *CHANGED])
report("gofmt", result.returncode == 0 and not result.stdout.strip(), f"{took}, {len(CHANGED)} files {result.stdout}")
left = sorted(path.name for path in (package / "internal/dispatch/api").glob("*_test.go"))
report("no test in the old package", not left, str(left))
result, took = command("vet", ["go", "vet", "-tags", "testhooks", DOCUMENTS, PLAIN, GOING, CONVERSATIONS, "./internal/dispatch/api", "./internal/dispatch/api/core", "./internal/dispatch/api/apitest",
                               "./internal/dispatch/api/apitest/testserver", DOCS, PMDOC])
report("vet", result.returncode == 0, took + "\n" + result.stdout[-6000:])
result, took = command("vet-production", ["go", "vet", "./internal/dispatch/api", DOCS, PMDOC])
report("vet-production", result.returncode == 0, took + "\n" + result.stdout[-6000:])
if failures:
    raise SystemExit("format or vet failed; nothing else ran")

members = sorted(path.name for path in (package / DOCUMENTS / "test_membership/edit_time_servers").iterdir())
report("the group names seven tests", len(members) == 7, str(members))
must_pass("documents: two servers", DOCUMENTS, members)
must_pass("documents: the load before the lock", DOCUMENTS, ['TestAnAgentsEditKeepsAPagesWriteBetweenItsLoadAndItsLock', 'TestAnEmptyUnconditionalEditSkipsThePreloadAndKeepsItsToken', 'TestAnEditPreloadFailureKeepsTheRouteRefusalAndReleasesItsTurn', 'TestTheLiveWritePauseRouteAcceptsBeforeLockAndRefusesOtherPoints'])
must_pass("plain: the item limit", PLAIN, ['TestAnAgentsOverCapCatchUpReturnsDocumentUnloadableWithoutAnAppend'])
must_pass("docs: the prepared edit", DOCS, ['TestAColdEditLoadsItsDocumentOnceAndNotUnderTheLock', 'TestACompactionBetweenTheLoadAndTheLock', 'TestAHistoryReplacedBetweenTheLoadAndTheLockAtTheLoadsHeadIsLoadedAgain', 'TestAnEditKeepsAPagesWriteBetweenItsLoadAndItsLock', 'TestEditsWithoutAPreconditionLoadOneAtATime', 'TestAColdEditJudgesItsTextAfterItsCommit', 'TestALoadBeforeLockFailureKeepsItsRefusalAndReleasesTheTurn', 'TestALoadBeforeLockPanicKeepsThePanicAndReleasesTheTurn', 'TestACancelledPreloadWaitLeavesTheHeldTurnForItsOwner', 'TestACatchUpPastTheEditItemLimitUsesTheColdFallback', 'TestAHistoryNoEditCanOwnIsNotTriedAgainUnderTheLock', 'TestARefusedPageFlushCannotChangeAColdEditsPublishedLossVerdict', 'TestAnEditCatchUpStreamsEachRowBeforeItReadsTheNext', 'TestAnEditsRebuildIsRefusedByAMemberSilentPastTheWait', 'TestAnEditThatGetsNoConnectionBeforeItsLockIsServiceUnavailable'])
loss = "Lost|Loses|Rebuil|Silent|Silence|RoomQuer|AFlush|Upload|Accept|Reject|Suggestion|DecodeCap"
reached("docs: what reads the loss and the silence", DOCS, loss)
reached("documents: edits and losses", DOCUMENTS, "Lost|Edit")
reached("conversations: accepts and deletes", CONVERSATIONS, "Accept|Delete|Suggestion")
reached("going: approved edits", GOING, "CommandDocument|SignedInCommand")
question = "docs: a failed question or load says why"
causes = ["TestAFailedColdEditLoadLogsItsCause", "TestAnEditWhoseCatchUpQueryFailsAnswersUnavailable"]
must_pass(question, DOCS, causes)
file = package / "internal/dispatch/docs/preloaded_edit.go"
source = file.read_text()
fixed = """s.failedBeforeLock("dispatch: the question to the other servers before a document edit's lock failed", artifactID, err)"""
assert source.count(fixed) == 1
file.write_text(source.replace(fixed, "err"))
try:
    code, took, done, text = tested("control: the question's raw error", DOCS, causes[:1])
finally:
    file.write_text(source)
failed = sorted(test for test, action in done.items() if action == "fail" and "/" in test)
report("control: the question's raw error", code != 0 and failed == [causes[0] + "/the_question_before_the_lock"], f"{took}; failed={failed}")
print("\n".join(line for line in text.splitlines() if "_test.go:" in line)[-3000:])
result, took = command("openapi", ["go", "run", "./cmd/dispatch", "openapi"])
report("openapi", result.returncode == 0, took + "\n" + result.stdout[-1500:])
result, took = command("openapi-clean", ["git", "status", "--porcelain", "--untracked-files=no"], cwd=root)
report("the OpenAPI files are what the routes generate, and the source is restored", result.returncode == 0 and not result.stdout.strip(), result.stdout[-3000:])
result, took = command("gazelle", ["bash", str(here / "gazelle.sh")], cwd=root)
report("gazelle", result.returncode == 0, took + "\n" + result.stdout[-1500:])
print("DONE failures:", failures or "none")
raise SystemExit(bool(failures))

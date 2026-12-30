#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
here = Path(__file__).resolve().parent
package = root / "packages/envoy"
out = Path("/work/out/servers2")
out.mkdir(parents=True, exist_ok=True)
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
DOCUMENTS, PLAIN = "./internal/dispatch/api/tests/documents", "./internal/dispatch/api/tests/plain"
DOCS, PMDOC = "./internal/dispatch/docs", "./internal/dispatch/pmdoc"
CHANGED = """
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
result, took = command("vet", ["go", "vet", "-tags", "testhooks", DOCUMENTS, PLAIN, "./internal/dispatch/api", "./internal/dispatch/api/apitest",
                               "./internal/dispatch/api/apitest/testserver", DOCS, PMDOC])
report("vet", result.returncode == 0, took + "\n" + result.stdout[-6000:])
result, took = command("vet-production", ["go", "vet", "./internal/dispatch/api", DOCS, PMDOC])
report("vet-production", result.returncode == 0, took + "\n" + result.stdout[-6000:])
if failures:
    raise SystemExit("format or vet failed; nothing else ran")

members = sorted(path.name for path in (package / DOCUMENTS / "test_membership/edit_time_servers").iterdir())
report("the group names six tests", len(members) == 6, str(members))
must_pass("documents: two servers", DOCUMENTS, members)
must_pass("documents: the load before the lock", DOCUMENTS, ['TestAnAgentsEditKeepsAPagesWriteBetweenItsLoadAndItsLock', 'TestAnEmptyUnconditionalEditSkipsThePreloadAndKeepsItsToken', 'TestAnEditPreloadFailureKeepsTheRouteRefusalAndReleasesItsTurn', 'TestTheLiveWritePauseRouteAcceptsBeforeLockAndRefusesOtherPoints'])
must_pass("plain: the item limit", PLAIN, ['TestAnAgentsOverCapCatchUpReturnsDocumentUnloadableWithoutAnAppend'])
must_pass("docs: the prepared edit", DOCS, ['TestAColdEditLoadsItsDocumentOnceAndNotUnderTheLock', 'TestACompactionBetweenTheLoadAndTheLock', 'TestAHistoryReplacedBetweenTheLoadAndTheLockAtTheLoadsHeadIsLoadedAgain', 'TestAnEditKeepsAPagesWriteBetweenItsLoadAndItsLock', 'TestEditsWithoutAPreconditionLoadOneAtATime', 'TestAColdEditJudgesItsTextAfterItsCommit', 'TestALoadBeforeLockFailureKeepsItsRefusalAndReleasesTheTurn', 'TestALoadBeforeLockPanicKeepsThePanicAndReleasesTheTurn', 'TestACancelledPreloadWaitLeavesTheHeldTurnForItsOwner', 'TestACatchUpPastTheEditItemLimitUsesTheColdFallback', 'TestAHistoryNoEditCanOwnIsNotTriedAgainUnderTheLock', 'TestARefusedPageFlushCannotChangeAColdEditsPublishedLossVerdict', 'TestAnEditCatchUpStreamsEachRowBeforeItReadsTheNext', 'TestAnEditsRebuildIsRefusedByAMemberSilentPastTheWait', 'TestAnEditThatGetsNoConnectionBeforeItsLockIsServiceUnavailable'])
print("DONE failures:", failures or "none")
raise SystemExit(bool(failures))

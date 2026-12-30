#!/usr/bin/env python3
"""Run from the checkout root, on a Job with its own PostgreSQL. Every step runs; the exit code says whether one failed."""
import json, os, subprocess, time
from pathlib import Path

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
here = Path(__file__).resolve().parent
package = root / "packages/envoy"
out = Path("/work/out/servers10")
out.mkdir(parents=True, exist_ok=True)
if os.environ.get("LEGION_TEST_PG_DSN"):
    os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]
assert os.environ.get("DISPATCH_TEST_DATABASE_URL"), "a PostgreSQL server is required"
DOCUMENTS, PLAIN = "./internal/dispatch/api/tests/documents", "./internal/dispatch/api/tests/plain"
DOCS, PMDOC = "./internal/dispatch/docs", "./internal/dispatch/pmdoc"
GOING, CONVERSATIONS = "./internal/dispatch/api/tests/going", "./internal/dispatch/api/tests/conversations"
CHANGED = """
internal/dispatch/docs/room_query.go
internal/dispatch/docs/rebuild.go
internal/dispatch/docs/stored_head.go
internal/dispatch/docs/room_query_test.go
internal/dispatch/docs/lostedit.go
internal/dispatch/docs/livewrite.go
internal/dispatch/docs/room_metrics_test.go
internal/dispatch/api/route_api_v1_comments_{id}_accept+post.go
internal/dispatch/api/route_api_v1_artifacts_{id}_edits+post.go
internal/dispatch/api/route_api_v1_issues_{key}_artifacts_{slug}_edits+post.go
internal/dispatch/api/route_api_v1_projects_{key}_artifacts_{slug}_edits+post.go
internal/dispatch/api/route_api_v2_artifacts_{id}_edits+post.go
internal/dispatch/api/tests/documents/edit_time_servers_hooks_test.go
internal/dispatch/api/tests/documents/edit_time_rig_hooks_test.go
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
result, took = command("vet", ["go", "vet", "-tags", "testhooks", DOCUMENTS, PLAIN, "./internal/dispatch/api", DOCS])
report("vet", result.returncode == 0, took + "\n" + result.stdout[-6000:])
result, took = command("vet-production", ["go", "vet", "./internal/dispatch/api", DOCS])
report("vet-production", result.returncode == 0, took + "\n" + result.stdout[-6000:])
if failures:
    raise SystemExit("format or vet failed; nothing else ran")

unknown = "TestALossStaysUnknownWhenAProcessCannotBeAskedAfterTheCommit"
cases = [unknown + "/the_question_does_not_get_out", unknown + "/the_process_that_answered_the_edit_is_listed_no_more,_beside_a_silent_one"]
must_pass("docs: the loss stays unknown", DOCS, [unknown])
file = package / "internal/dispatch/docs/stored_head.go"
source = file.read_text()
rule = "if others && (left || !asked.sent) && len(lost) == 0 {"
assert source.count(rule) == 1
file.write_text(source.replace(rule, "if others && !asked.sent && len(lost) == 0 {"))
try:
    code, took, done, text = tested("control: a server that left is forgotten", DOCS, [unknown])
finally:
    file.write_text(source)
report("control: a server that left is forgotten", code != 0 and [done.get(case) for case in cases] == ["pass", "fail"], f"{took}; {done}")
print("\n".join(line for line in text.splitlines() if "_test.go:" in line)[-3000:])
members = sorted(path.name for path in (package / DOCUMENTS / "test_membership/edit_time_servers").iterdir())
must_pass("documents: two servers", DOCUMENTS, members)
must_pass("documents: the rig", DOCUMENTS, ["TestTheRigFindsTheSpanOfAnEdit"])
loss = "Lost|Loses|Loss|Rebuil|Silent|Silence|RoomQuer|AFlush|AShare|Upload|Accept|Reject|Suggestion|DecodeCap|Published|ColdEdit"
reached("docs: what reads the loss and the silence", DOCS, loss)
reached("documents: edits and losses", DOCUMENTS, "Lost|TestAnEdit|TestAWrite")
reached("docs: the metrics of a question", DOCS, "Metric|RoomSync")
reached("conversations: accepts and deletes", CONVERSATIONS, "Accept|Delete|Suggestion")
result, took = command("openapi", ["go", "run", "./cmd/dispatch", "openapi"])
report("openapi", result.returncode == 0, took + "\n" + result.stdout[-1500:])
result, took = command("openapi-clean", ["git", "status", "--porcelain", "--untracked-files=no"], cwd=root)
report("the OpenAPI files are what the routes generate, and the source is restored", result.returncode == 0 and not result.stdout.strip(), result.stdout[-3000:])
if result.stdout.strip():
    print(subprocess.run(["git", "diff"], cwd=root, text=True, stdout=subprocess.PIPE).stdout[:6000])
print("DONE failures:", failures or "none")
raise SystemExit(bool(failures))

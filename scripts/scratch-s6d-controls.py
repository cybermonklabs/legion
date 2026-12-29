#!/usr/bin/env python3
"""The launcher package, the last snapshot's code against the new cases, then one control per rule of a list that another writer moved."""
import json, os, re, subprocess, sys, tempfile

DAEMON = os.getcwd() + "/packages/daemon"
KEEPER = DAEMON + "/internal/launcher/claude.go"
BEFORE = os.getcwd() + "/scripts/scratch-s6d-before.go.txt"
HERE = tempfile.mkdtemp(prefix="controls.")
MOVED = "TestAClaudeSaveSaysThatAListOfAnotherWriterIsIncomplete"
CASES = ["at_once", "after_a_save_that_failed", "after_a_save_whose_answer_was_lost", "after_the_list_moved_once_more", "while_the_other_writer's_row_is_empty"]
ALONE = "not_where_the_other_writer_saves_the_transcript_too"
CALL = "if err = k.markIncomplete(ctx, f); err == nil {"
CONTROLS = [
    ("the list is stopped without a line", CASES, CALL, "if err = nil; err == nil {"),
    ("the transcript goes on before the line is confirmed", CASES[1:4], CALL, "if _ = k.markIncomplete(ctx, f); true {"),
    ("a line that was saved without an answer is added again", CASES[2:3], "|| !ok || bytes.Contains(row, mark) {", "|| !ok {"),
    ("an empty row gets no line", CASES[4:], "|| !ok || bytes.Contains(row, mark) {", "|| !ok || len(row) == 0 || bytes.Contains(row, mark) {"),
    ("a launcher that saves no more rows adds a line", [ALONE], "if !f.list || k.transcript.stopped {", "if !f.list {"),
    ("the line calls the list whole", CASES, "\\\"complete\\\":false", "\\\"complete\\\":true"),
]
wrong, source = [], open(KEEPER).read()


def test(*arguments):
    done = subprocess.run(["go", "test", *arguments, "./internal/launcher", "-count=1"], cwd=DAEMON, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    return done.returncode, re.findall(r"--- FAIL: \S+?/(\S+)", done.stdout), done.stdout


def overlay(at, text):
    copy, table = f"{HERE}/{at}.go", f"{HERE}/{at}.json"
    open(copy, "w").write(text)
    json.dump({"Replace": {KEEPER: copy}}, open(table, "w"))
    return "-overlay=" + table


def told(out):
    print("\n".join("   " + l.strip()[:420] for l in out.splitlines() if re.search(r"FAIL|_test\.go:|^ok|\.go:\d+:\d+|panic", l))[:6000], flush=True)


for name, _, old, _ in CONTROLS:
    assert source.count(old) == 1, (name, source.count(old))
if "--anchors" in sys.argv:
    sys.exit(print("anchors match once"))
assert os.environ.get("LEGION_TEST_PG_DSN"), "no PostgreSQL for the tests"

code, failed, out = test("-run", MOVED, "-v")
print(f"== the moved list's cases: exit {code}, passed {re.findall(r'--- PASS: [^/ ]+/(\S+)', out)}, failed {failed}")
told(out)
if code or any(f"/{case} " not in out for case in CASES + [ALONE]):
    wrong.append("the moved list's cases")
code, failed, out = test()
print(f"== the whole package: exit {code}, failed {failed}")
told(out)
if code:
    wrong.append("the whole package")
code, failed, out = test(overlay("before", open(BEFORE).read()), "-run", MOVED)
print(f"== the last snapshot's code: exit {code}, failed {failed}")
told(out)
if sorted(failed) != sorted(CASES):
    wrong.append("the last snapshot's code")
for at, (name, wanted, old, new) in enumerate(CONTROLS):
    code, failed, out = test(overlay(at, source.replace(old, new)), "-run", MOVED)
    red = all(case in failed for case in wanted)
    print(f"== control, {name}: {'red' if red else 'NOT RED'}, failed {failed}", flush=True)
    if not red:
        wrong.append(name)
        told(out)
print("WRONG: " + "; ".join(wrong) if wrong else f"ALL AS WANTED, {len(CONTROLS)} controls")
sys.exit(bool(wrong))

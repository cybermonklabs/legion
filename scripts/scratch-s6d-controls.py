#!/usr/bin/env python3
"""The launcher package, the last snapshot's code against the new cases, then one control per rule of the list's restore."""
import json, os, re, subprocess, sys, tempfile

DAEMON = os.getcwd() + "/packages/daemon"
KEEPER = DAEMON + "/internal/launcher/claude.go"
BEFORE = os.getcwd() + "/scripts/scratch-s6d-before.go.txt"
HERE = tempfile.mkdtemp(prefix="controls.")
RESTORE = "TestAClaudeResumeRestoresNoList"
WHOLE = "k.transcript.extends && info.Size() == k.transcript.saved && "
LAST = "\tif errors.Is(err, os.ErrNotExist) {\n\t\treturn nil\n\t}\n\tf.lost = true\n\treturn err\n"
NEW = ["gone_beside_a_longer_transcript", "cut_to_nothing_beside_a_longer_transcript", "cut_inside_a_line_beside_a_longer_transcript", "cut_at_the_end_of_a_line_beside_a_longer_transcript", "gone_beside_another_transcript"]
KEPT = ["whole_beside_a_longer_transcript", "longer_beside_a_longer_transcript", "cut_at_the_end_of_a_line_beside_the_saved_transcript"]
CONTROLS = [
    ("a longer transcript counts as saved", NEW[:4], WHOLE, "k.transcript.extends && info.Size() >= k.transcript.saved && "),
    ("another transcript of the same length counts as saved", NEW[4:], WHOLE, "info.Size() == k.transcript.saved && "),
    ("no transcript counts as saved", KEPT[2:], WHOLE, "info.Size() < k.transcript.saved && "),
    ("every list beside a longer transcript is dropped", KEPT[:2], "|| bytes.HasPrefix(local, row) {", "|| bytes.Equal(local, row) && k.transcript.extends && len(row) == 0 {"),
    ("the loss is forgotten after the restore", NEW, "\t\tf.lost = true\n\t}\n\terr := os.Remove(f.path)\n", "\t}\n\terr := os.Remove(f.path)\n"),
    ("the restore keeps another list", ["beside_another_list_on_a_kept_volume"], "\terr := os.Remove(f.path)\n", "\tvar err error\n"),
    ("a leftover list beside a saved transcript without a list is trusted", ["without_a_saved_one,_on_a_kept_volume"], "if !ok && k.transcript.saved == ompsessions.Absent {", "if !ok {"),
    ("a removed list is forgotten", ["without_a_saved_one,_on_a_kept_volume"], LAST, LAST.replace("\tf.lost = true\n", "")),
    ("a session without a list counts as one that lost it", ["of_a_session_that_never_had_one"], LAST, "\tf.lost = true\n" + LAST.replace("\tf.lost = true\n", "")),
    ("an emptied row is forgotten in the next pod", ["beside_an_emptied_one,_on_a_new_disk"], "row, row, len(row) == 0", "row, row, false"),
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


for name, _, old, _ in CONTROLS:
    assert source.count(old) == 1, (name, source.count(old))
if "--anchors" in sys.argv:
    sys.exit(print("anchors match once"))
assert os.environ.get("LEGION_TEST_PG_DSN"), "no PostgreSQL for the tests"

code, failed, out = test("-run", RESTORE, "-v")
print(f"== the restore's cases: exit {code}, {len(re.findall('--- PASS', out))} passed, failed {failed}")
print("\n".join("   " + l[:300] for l in out.splitlines() if re.search(r"FAIL|_test\.go:|^ok|\.go:\d+:\d+", l)), flush=True)
if code or any(f"/{case} " not in out for case in NEW + KEPT):
    wrong.append("the restore's cases")
code, failed, out = test()
print(f"== the whole package: exit {code}, failed {failed}")
print("\n".join("   " + l[:300] for l in out.splitlines() if re.search(r"FAIL|_test\.go:|^ok|\.go:\d+:\d+", l)), flush=True)
if code:
    wrong.append("the whole package")

code, failed, out = test(overlay("before", open(BEFORE).read()), "-run", RESTORE)
print(f"== the last snapshot's code: exit {code}, failed {sorted(failed)}")
print("\n".join("   " + l.strip()[:260] for l in out.splitlines() if "_test.go:" in l)[:3000], flush=True)
if sorted(failed) != sorted(NEW):
    wrong.append("the last snapshot's code")

for at, (name, wanted, old, new) in enumerate(CONTROLS):
    code, failed, out = test(overlay(at, source.replace(old, new)), "-run", RESTORE)
    red = all(case in failed for case in wanted)
    print(f"== control, {name}: {'red' if red else 'NOT RED'}, failed {sorted(failed)}", flush=True)
    if not red:
        wrong.append(name)
        print("\n".join("   " + l[:260] for l in out.splitlines()[-15:]), flush=True)

print("WRONG: " + "; ".join(wrong) if wrong else f"ALL AS WANTED, {len(CONTROLS)} controls")
sys.exit(bool(wrong))

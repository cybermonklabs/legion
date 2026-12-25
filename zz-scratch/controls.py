#!/usr/bin/env python3
"""controls.py <loadtest dir> <test binary> <module dir> [name prefixes]: each control breaks one rule in a scratch copy of the
harness and runs the one test that must go red there. The test binary is the one built from the same
harness, which reads the script from its working directory; a control of Go code builds its own.
Prints one CONTROL line each, and exits 1 where a control stays green."""
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile

source, binary, module = pathlib.Path(sys.argv[1]), sys.argv[2], pathlib.Path(sys.argv[3])
SCRIPT = "cshaped/cshaped-v26.sh"
NEWLINE_CALL = "\n}\nset_unfilled_first\nsay \"STORED unfilled"
CONTROLS = [
    ("q1 the base's read of today's page sends no query, as before", SCRIPT,
     '[ "$1" != stored_or_live ] || ISSUE_QUERY=', '[ "$1" != stored_or_live ] || [ "$2" = base ] || ISSUE_QUERY=',
     "TestCshapedScriptReadsSendThePagesQueries"),
    ("q2 the head's read names the count's form alone, as before", SCRIPT,
     "ISSUE_QUERY='artifacts=documents&versions=latest'", '{ [ "$2" = head ] || ISSUE_QUERY=\'artifacts=documents&versions=latest\'; }',
     "TestCshapedScriptReadsSendThePagesQueries"),
    ("q3 the base in the head's place in the calibration is asked the head's query", SCRIPT,
     '[[ $1 == h-* ]] && [ "$ROLE" != calibration ] &&', "[[ $1 == h-* ]] &&",
     "TestCshapedScriptReadsSendThePagesQueries"),
    ("q4 the reads over the counts stored name the count's form alone, as before", SCRIPT,
     '  issue_query "$2" head\n', '  ISSUE_QUERY=""; [ "$2" = noform ] || ISSUE_QUERY="?referenced_by_count=$2"\n',
     "TestCshapedScriptReadsSendThePagesQueries"),
    ("s1 the set does not run", SCRIPT, NEWLINE_CALL, NEWLINE_CALL.replace("set_unfilled_first\n", ""), "TestCshapedScriptRecordSets"),
    ("s2 each start reads its issue twice", SCRIPT,
     '    r=$(read_issue 8852 stored "cs-unfilled-first-stored-$k#1" "$k")\n',
     '    r=$(read_issue 8852 stored "cs-unfilled-first-stored-$k#1" "$k")\n    r=$(read_issue 8852 stored "cs-unfilled-first-stored-$k#2" "$k")\n',
     "TestCshapedScriptRecordSets"),
    ("s3 the starts' count worker is on", SCRIPT, "cs_unfilled 8852 DISPATCH_TEST_BACKLINK_WORKER=0", "cs_unfilled 8852", "TestCshapedScriptRecordSets"),
    ("s4 another set loses a read: the 10 without the roster wait become 9", SCRIPT,
     '  for n in $(seq 1 10); do\n    r=$(read_issue 8851', '  for n in $(seq 1 9); do\n    r=$(read_issue 8851', "TestCshapedScriptRecordSets"),
    ("p1 m counts the set's three instances", "cshaped.go", "plan.M = len(cshapedSetKinds) * len(issues) * len(forms)",
     "plan.M = len(cshapedSetKinds)*len(issues)*len(forms) + len(issues)", "TestCshapedPlanLeavesOutTheRecordsSets"),
    ("p2 a draw of the set comes from the warm reads' stream before them", "cshaped.go", "\t\torder := cshapedStream(seed, 3)\n",
     "\t\torder := cshapedStream(seed, 3)\n\t\torder.Perm(len(issues))\n", "TestCshapedPlanLeavesOutTheRecordsSets"),
    ("v0 the starts take the issues in another order", SCRIPT, "  for k in $THREE; do\n    name=unfilled-first-$k\n",
     "  for k in $(printf '%s\\n' $THREE | sort -r); do\n    name=unfilled-first-$k\n", "TestCshapedScriptRecordSets"),
    ("v1 no verdict of the set's time and source is asked", SCRIPT,
     '  within200 "unfilled-first-stored-$k"\n  source_verdict "unfilled-first-stored-$k" none\n', "", "TestCshapedScriptUnfilledFirstVerdict"),
    ("v2 a set with no reads gives no verdict", SCRIPT, "within200() {\n  local p90\n", 'within200() {\n  local p90\n  [ -s "/work/set-$1.all" ] || return 0\n',
     "TestCshapedScriptUnfilledFirstVerdict"),
    ("v3 the bound is 250 ms", SCRIPT, '[ "$p90" -le 200 ]', '[ "$p90" -le 250 ]', "TestCshapedScriptUnfilledFirstVerdict"),
]
env = dict(os.environ, GOWORK="off")
green = 0
for name, file, old, new, test in CONTROLS:
    if not name.startswith(tuple(sys.argv[4].split(',')) if len(sys.argv) > 4 else ''):
        continue
    with tempfile.TemporaryDirectory() as scratch:
        copy = pathlib.Path(scratch) / "loadtest"
        shutil.copytree(source, copy)
        text = (copy / file).read_text()
        if text.count(old) != 1:
            print(f"CONTROL {name}: its text is in {file} {text.count(old)} times, not once")
            green += 1
            continue
        (copy / file).write_text(text.replace(old, new))
        run, cwd = [binary], copy
        if file.endswith(".go"):
            kept = module / "loadtest" / file
            before = kept.read_text()
            kept.write_text(text.replace(old, new))
            run = [str(pathlib.Path(scratch) / "control.test")]
            built = subprocess.run(["go", "test", "-c", "-o", run[0], "./loadtest"], cwd=module, env=env, capture_output=True, text=True)
            kept.write_text(before)
            if built.returncode != 0:
                print(f"CONTROL {name}: does not build: {built.stderr[-400:]}")
                green += 1
                continue
        out = subprocess.run([*run, "-test.run", f"^{test}$", "-test.count=1"], cwd=cwd, env=env, capture_output=True, text=True)
        red = out.returncode != 0 and f"--- FAIL: {test}" in out.stdout
        green += not red
        why = re.findall(r"_test\.go:\d+: .*", out.stdout)
        print(f"CONTROL {name}: {test} {'RED as it must' if red else 'STAYS GREEN'} ({len(why)} errors): {why[0][:420] if why else out.stdout[-300:]}", flush=True)
sys.exit(1 if green else 0)

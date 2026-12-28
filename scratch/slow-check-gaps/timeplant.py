"""Time-check plant: one sh_test attempt with only Bazel's own test.xml, judged by `slow_tests.py cases`.

Usage: python3 -I -B timeplant.py SLOW_TESTS_PY WORKDIR SECONDS [LABEL]
"""
import json
import pathlib
import subprocess
import sys

script, work, secs = sys.argv[1], pathlib.Path(sys.argv[2]), float(sys.argv[3])
label = sys.argv[4] if len(sys.argv) > 4 else "//packages/envoy/scripts:e2e_refill_native"
reports = work / "test-reports"
path = label.lstrip("@").removeprefix("//").replace(":", "/")
target = reports / path
target.mkdir(parents=True, exist_ok=True)
(target / "test.xml").write_text(
    f'<?xml version="1.0" encoding="UTF-8"?>\n<testsuites><testsuite name="{path}" tests="1" failures="0" errors="1">'
    f'<testcase name="{path}" status="run" duration="{int(secs)}" time="{int(secs)}"></testcase></testsuite></testsuites>\n')
(target / "test.log").write_text("native refill log\n")
config = {"id": "cfg1"}
events = [
    {"id": {"testResult": {"label": label, "run": 1, "shard": 1, "attempt": 1, "configuration": config}},
     "testResult": {"status": "PASSED", "testAttemptDurationMillis": str(int(secs * 1000)),
                    "testActionOutput": [{"name": "test.log"}, {"name": "test.xml"}]}},
    {"id": {"testSummary": {"label": label, "configuration": config}}, "testSummary": {"overallStatus": "PASSED"}},
    {"id": {"buildFinished": {}}, "finished": {"exitCode": {"name": "SUCCESS"}}, "lastMessage": True},
]
bep = work / "bep.json"
bep.write_text("".join(json.dumps(event) + "\n" for event in events))
exceptions = work / "slow-tests.tsv"
exceptions.write_text("")
result = subprocess.run([sys.executable, "-I", "-B", script, "cases", "--bep", str(bep), "--exceptions", str(exceptions),
                         str(reports)], capture_output=True, text=True)
print(result.stdout + result.stderr, end="")
print("exit", result.returncode)

#!/usr/bin/env python3
import json
import os
from pathlib import Path
import subprocess
import sys

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
path = root / "packages/envoy/internal/dispatch/docs/growth.go"
original = path.read_text()
out = Path("/work/out/servers-join")
out.mkdir(parents=True, exist_ok=True)
case = "TestCountStoredWorkReportsEachDecode/the_decode_cap"
pattern = "^TestCountStoredWorkReportsEachDecode$/^the_decode_cap$"


def run(name, want_failure=False):
    args = ["go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout=120s", "-run", pattern, "./internal/dispatch/docs"]
    print("COMMAND", name, " ".join(args), flush=True)
    result = subprocess.run(args, cwd=root / "packages/envoy", text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (out / (name + ".log")).write_text(result.stdout)
    print(result.stdout, flush=True)
    events = []
    for line in result.stdout.splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    ran = {e["Test"] for e in events if e.get("Action") == "run" and e.get("Test")}
    failed = {e["Test"] for e in events if e.get("Action") == "fail" and e.get("Test")}
    ended = {e["Test"] for e in events if e.get("Action") in {"pass", "fail", "skip"} and e.get("Test")}
    skipped = [e for e in events if e.get("Action") == "skip"]
    expected = {case.split("/")[0], case}
    assert ran == expected and ended == expected and not skipped, (name, ran, ended, skipped)
    if want_failure:
        assertion = "".join(e.get("Output", "") for e in events if e.get("Test") == case)
        assert result.returncode == 1 and failed == expected, (name, result.returncode, failed)
        assert "decodes reported [], want [{decode " in assertion, assertion
    else:
        assert result.returncode == 0 and not failed, (name, result.returncode, failed)
    print("STEP", name, "accepted", flush=True)


try:
    counted = "if err := decodeStoredState(newDocumentCopy(), state); err != nil {"
    assert original.count(counted) == 1
    path.write_text(original.replace(counted, "if err := crdt.ApplyUpdateV1(newDocumentCopy(), state, nil); err != nil {"))
    run("control-cap-not-counted", want_failure=True)
    old_guard = "if !needsDecodeCapCheck(fork) {"
    assert original.count(old_guard) == 1
    clocks = "var clocks uint64\n\tfor _, clock := range fork.StateVector() {\n\t\tclocks += clock\n\t}\n\tif clocks <= maxUpdateItems {"
    path.write_text(original.replace(old_guard, clocks))
    run("fixture-under-clock-rule")
finally:
    path.write_text(original)

assert path.read_text() == original
print("COUNTER FIXTURE both rules and missing-count control accepted", flush=True)

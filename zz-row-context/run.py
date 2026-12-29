#!/usr/bin/env python3
import json
from pathlib import Path
import subprocess

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
payload = root / "zz-row-context"
out = Path("/work/out/row-context")
out.mkdir(parents=True, exist_ok=True)
case = "TestRunsSpliceToTheWholeRender"
package = root / "packages/envoy"


def test(name, signature=None):
    args = ["go", "test", "-json", "-tags", "testhooks", "-count=1", "-timeout=120s", "./internal/dispatch/pmdoc", "-run", "^" + case + "$"]
    result = subprocess.run(args, cwd=package, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (out / (name + ".log")).write_text(result.stdout)
    print(result.stdout, flush=True)
    events = []
    for line in result.stdout.splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    ran = {e["Test"] for e in events if e.get("Action") == "run" and e.get("Test")}
    skipped = [e for e in events if e.get("Action") == "skip"]
    ended = [e for e in events if e.get("Test") == case and e.get("Action") in {"pass", "fail"}]
    assert ran == {case} and len(ended) == 1 and not skipped, (name, ran, ended, skipped)
    text = "".join(e.get("Output", "") for e in events)
    if signature is None:
        assert result.returncode == 0 and ended[0]["Action"] == "pass", (name, result.returncode)
        assert "3620" in text and "ran " not in text, "the frozen attempt count did not finish"
    else:
        assert result.returncode == 1 and ended[0]["Action"] == "fail" and signature in text, (name, result.returncode, signature)
    print("STEP", name, "accepted", flush=True)


source = package / "internal/dispatch/pmdoc/block_runs_test.go"
format_check = subprocess.run(["gofmt", "-d", str(source)], text=True, stdout=subprocess.PIPE, check=True)
if format_check.stdout:
    print(format_check.stdout)
    raise SystemExit("formatting differs")
test("frozen-population")
for number, signature in [(7, " blocks for "), (8, "which the edit changed")]:
    patch = next((payload / "controls").glob(str(number) + "-*.patch"))
    subprocess.run(["git", "apply", "--check", str(patch)], cwd=root, check=True)
    subprocess.run(["git", "apply", str(patch)], cwd=root, check=True)
    try:
        test("control-" + str(number), signature)
    finally:
        subprocess.run(["git", "apply", "-R", str(patch)], cwd=root, check=True)
layout = package / "internal/dispatch/pmdoc/layout.go"
original = layout.read_text()
needle = "func (l *Layout) Splice("
a = original.index("{", original.index(needle)) + 1
try:
    layout.write_text(original[:a] + "\n\tif l != nil {\n\t\treturn \"\", nil, nil, false\n\t}\n" + original[a:])
    test("control-always-render-whole", "0 of 3620 edits were spliced, want at least half")
finally:
    layout.write_text(original)
print("ROW CONTEXT recipe and controls accepted", flush=True)

"""Prove the R4 replays reject an absent real check-start producer."""
import json
import os
from pathlib import Path
import subprocess
import sys


def run(root, package, pattern, overlay):
    command = ["go", "test", "-json", "-p", "1", "-count=1", "-parallel=4", "-timeout=5m"]
    if overlay is not None:
        command += ["-overlay", str(overlay)]
    command += ["-run", pattern, package]
    result = subprocess.run(command, cwd=root / "packages/daemon", text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False)
    events = []
    for line in result.stdout.splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    output = "".join(e.get("Output", "") for e in events)
    return result, events, output


def main():
    root, scratch = map(Path, sys.argv[1:])
    source = root / "packages/daemon/internal/workflow/check_start.go"
    original = source.read_text()
    producer = 'return e.enqueueAt(ctx, tx, pr.Issue, record.StallRead{What: record.StallReadCheckStart, Number: pr.Number, Head: pr.HeadSHA, Since: now},\n\t\tnow.Add(CheckStartDeadline))'
    if original.count(producer) != 1:
        raise AssertionError("UNKNOWN: cannot identify the actual armCheckStart enqueue")
    mutant = scratch / "check_start.go"
    mutant.write_text(original.replace(producer, "return nil", 1))
    overlay = scratch / "omit-check-start.json"
    overlay.write_text(json.dumps({"Replace": {str(source): str(mutant)}}))
    probes = [
        ("./internal/workflow", "^TestStallR4AgreesWithTheModel$/(ChecksMissingtesting|MissingCheckHeadSource|MissingCheckReopenSource)$",
         "TestStallR4AgreesWithTheModel", ["ChecksMissingtesting", "MissingCheckHeadSource", "MissingCheckReopenSource"]),
        ("./internal/daemon", "^TestStallR4ReadsAgreeWithTheModel$/checks-missing$",
         "TestStallR4ReadsAgreeWithTheModel", ["checks-missing", "checks-missing/head", "checks-missing/reopen"]),
    ]
    for package, pattern, top, sources in probes:
        wanted = {top + "/" + source for source in sources}
        broken, rejected, output = run(root, package, pattern, overlay)
        if broken.returncode == 0:
            raise AssertionError(f"producer omission was invisible to {package}: replay passed\n{broken.stdout}")
        caught = {e.get("Test") for e in rejected if e.get("Action") == "fail"}
        if not wanted.issubset(caught) or output.count("R4 check-start source") < len(wanted):
            raise AssertionError(f"producer control failed for the wrong reason in {package}\n{broken.stdout}")
        intact, events, _ = run(root, package, pattern, None)
        reached = {e.get("Test") for e in events if e.get("Action") == "pass"}
        if intact.returncode != 0 or not wanted.issubset(reached):
            raise AssertionError(f"UNKNOWN: intact {package} replay did not pass a source probe\n{intact.stdout}")
        print(f"{package}: real head/boot/reopen enqueue omission rejected; all intact source replays passed", flush=True)


if __name__ == "__main__":
    os.environ["GOMAXPROCS"] = "4"
    main()

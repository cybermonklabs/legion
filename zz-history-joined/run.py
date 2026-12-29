#!/usr/bin/env python3
import json
from pathlib import Path
import subprocess

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
package = root / "packages/envoy"
out = Path("/work/out/history-joined")
out.mkdir(parents=True, exist_ok=True)
fold_names = {"TestAFoldedHistoryReadsAsTheMergedHistory", "TestAFoldedHistoryReadsAsTheMergedHistoryPart2"}
fixtures = json.loads((package / "internal/dispatch/pmdoc/testdata/fixtures.json").read_text())
expected = set(fold_names)
for index, fixture in enumerate(fixtures):
    top = "TestAFoldedHistoryReadsAsTheMergedHistory" + ("Part2" if index % 2 else "")
    expected.add(top + "/" + fixture.get("name", fixture.get("Name", "")).replace(" ", "_"))
assert len(fixtures) == 430 and len(expected) == 432


def test(name, tops, expected_events=None):
    pattern = "^(" + "|".join(sorted(tops)) + ")$"
    args = ["go", "test", "-json", "-race", "-tags", "testhooks", "-count=1", "-timeout=180s", "./internal/dispatch/docs", "-run", pattern]
    print("COMMAND", name, " ".join(args), flush=True)
    result = subprocess.run(args, cwd=package, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (out / (name + ".log")).write_text(result.stdout)
    print(result.stdout, flush=True)
    events = []
    for line in result.stdout.splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    runs = [e["Test"] for e in events if e.get("Action") == "run" and e.get("Test")]
    passes = [e for e in events if e.get("Action") == "pass" and e.get("Test")]
    bad = [e for e in events if e.get("Action") in {"fail", "skip"}]
    assert result.returncode == 0 and not bad, (name, result.returncode, bad[:3])
    assert {n.split("/")[0] for n in runs} == tops, (name, runs)
    assert len(runs) == len(set(runs)) and {e["Test"] for e in passes} == set(runs)
    if expected_events is not None:
        assert set(runs) == expected_events, (name, set(runs) ^ expected_events)
    slow = [(e["Test"], e.get("Elapsed")) for e in passes if e.get("Elapsed", 0) > 60]
    assert not slow, ("the sixty-second limit stays", slow)
    print("STEP", name, "pass", len(runs), "cases, no skipped or failed case", flush=True)


paths = [package / "internal/dispatch/docs/history_fold_test.go", package / "internal/dispatch/docs/compaction.go"]
formatted = subprocess.check_output(["gofmt", "-d", *map(str, paths)], text=True)
if formatted:
    print(formatted)
    raise SystemExit("formatting differs")
test("fold-corpus-race", fold_names, expected)
test("merged-compaction-race", {
    "TestACompactionOutwaitsItsFoldSlot",
    "TestACompactionKeepsTheOldStateWhenTheMergeReadsOtherwise",
    "TestACompactionKeepsUpdatesThatWait",
    "TestCompactionLeavesTheStateNotTheContentItDeleted",
})
print("HISTORY JOIN the full corpus and merged compaction passed", flush=True)

#!/usr/bin/env python3
import json
from pathlib import Path
import re
import subprocess

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
package = root / "packages/envoy"
out = Path("/work/out/row-p0")
out.mkdir(parents=True, exist_ok=True)

def run(name, args):
    print("COMMAND", name, " ".join(args), flush=True)
    with (out / (name + ".log")).open("w") as log:
        process = subprocess.Popen(args, cwd=package, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        for line in process.stdout:
            log.write(line)
            print(line, end="", flush=True)
        code = process.wait()
    print("STEP", name, "exit", code, flush=True)
    assert code == 0, (name, code)

def tests(name, directory, regex, required, race=True):
    pattern = re.compile(regex.split("/", 1)[0])
    expected = set()
    for file in (package / directory).glob("*_test.go"):
        for test in re.findall(r"^func (Test\w+)\(t \*testing\.T\)", file.read_text(), re.MULTILINE):
            if pattern.fullmatch(test):
                expected.add(test)
    assert required <= expected, (name, required - expected)
    run(name, ["go", "test", "-json", *(["-race"] if race else []), "-tags", "testhooks", "-count=1", "-timeout=300s", "./" + directory, "-run", regex])
    events = []
    for line in (out / (name + ".log")).read_text().splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    ran = {e["Test"] for e in events if e.get("Action") == "run" and e.get("Test")}
    passed = {e["Test"] for e in events if e.get("Action") == "pass" and e.get("Test")}
    bad = [e for e in events if e.get("Action") in {"skip", "fail"}]
    tops = {n for n in ran if "/" not in n}
    assert tops == expected and ran == passed and not bad, (name, tops ^ expected, bad[:3])
    print("PROVEN", name, len(tops), "parents", len(ran), "total cases", flush=True)


run("format-merged-livewrite", ["gofmt", "-l", "internal/dispatch/docs/livewrite.go"])
run("vet-row-p0", ["go", "vet", "-tags", "testhooks", "./internal/dispatch/docs", "./internal/dispatch/api"])
tests("cold-row-rendering", "internal/dispatch/docs", '^(TestAColdWriteLoadsNoRoom|TestAColdEditLoadsItsDocumentOnceAndNotUnderTheLock|TestAColdEditDecodesTheStoredHistoryOnce|TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits|TestACompactionBetweenTheLoadAndTheLock|TestAHistoryReplacedBetweenTheLoadAndTheLockAtTheLoadsHeadIsLoadedAgain|TestAnEditKeepsAPagesWriteBetweenItsLoadAndItsLock|TestAColdEditJudgesItsTextAfterItsCommit|TestARefusedPageFlushCannotChangeAColdEditsPublishedLossVerdict|TestEveryForkLeavesTheWriteAuthoringUnderItsForksClientID|TestAnEditKeepsTheOffsetsOfAWholeRender|TestReplacesInOneBlockReadItBackOnceEachAndRenderTheDocumentOnce)$', {'TestAColdWriteLoadsNoRoom', 'TestAHistoryReplacedBetweenTheLoadAndTheLockAtTheLoadsHeadIsLoadedAgain', 'TestAColdEditDecodesTheStoredHistoryOnce', 'TestAnEditKeepsAPagesWriteBetweenItsLoadAndItsLock', 'TestReplacesInOneBlockReadItBackOnceEachAndRenderTheDocumentOnce', 'TestEveryForkLeavesTheWriteAuthoringUnderItsForksClientID', 'TestAColdEditJudgesItsTextAfterItsCommit', 'TestAColdEditLoadsItsDocumentOnceAndNotUnderTheLock', 'TestARefusedPageFlushCannotChangeAColdEditsPublishedLossVerdict', 'TestAnEditKeepsTheOffsetsOfAWholeRender', 'TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits', 'TestACompactionBetweenTheLoadAndTheLock'})
tests("cap-call-compatibility", "internal/dispatch/docs", "^(TestAColdEditOfKeystrokeRowsUsesTheFoldedCapDecision|TestTheColdCapFallbackKeepsARefusalWithParkedItems)$", {"TestAColdEditOfKeystrokeRowsUsesTheFoldedCapDecision", "TestTheColdCapFallbackKeepsARefusalWithParkedItems"}, race=False)
print("ROW P0 combined preload and row rendering passed", flush=True)

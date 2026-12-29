#!/usr/bin/env python3
import json
from pathlib import Path
import re
import subprocess

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
package = root / "packages/envoy"
out = Path("/work/out/adds-joined")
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

def tests(name, directory, regex, required):
    pattern = re.compile(regex)
    expected = set()
    for file in (package / directory).glob("*_test.go"):
        for test in re.findall(r"^func (Test\w+)\(t \*testing\.T\)", file.read_text(), re.MULTILINE):
            if pattern.fullmatch(test):
                expected.add(test)
    assert required <= expected, (name, required - expected)
    run(name, ["go", "test", "-json", "-race", "-tags", "testhooks", "-count=1", "-timeout=300s", "./" + directory, "-run", regex])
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

paths = [
    "internal/dispatch/docs/edits.go", "internal/dispatch/docs/mutation.go",
    "internal/dispatch/docs/guard_coverage_hooks_test.go", "internal/dispatch/pmdoc/block_work_hooks_test.go",
]
formatting = subprocess.check_output(["gofmt", "-d", *paths], cwd=package, text=True)
assert not formatting, formatting
run("vet-docs-pmdoc-api", ["go", "vet", "-tags", "testhooks", "./internal/dispatch/docs", "./internal/dispatch/pmdoc", "./internal/dispatch/api"])
tests("pmdoc-shared-read", "internal/dispatch/pmdoc",
      r"^(TestListSpreadsSettleAsByTheWholeReadBack|TestAKeptReadBackAnswersAsANewOne|TestTheThreeChecksParseTheSameMarkdownOnce|TestRefuseMisread.*|TestBlockWorkHooksCountWholeRenders|TestAWriteSpellsAReferenceLinkInline|TestTextThatDefinesNoLinkIsWrittenAsItWas|TestDefinitionsAWriteCannotStoreAreRefused|TestAFragmentsParseSaysWhetherItReadADefinition)$",
      {"TestListSpreadsSettleAsByTheWholeReadBack", "TestAKeptReadBackAnswersAsANewOne", "TestTheThreeChecksParseTheSameMarkdownOnce", "TestAWriteSpellsAReferenceLinkInline"})
tests("docs-guards-and-readbacks", "internal/dispatch/docs",
      r"^(TestAnEditParsesTheSameMarkdownOnce|TestAcceptSuggestionLeavesASiblingItemsSpread|TestAnEditThatRemovesAnOldUnreadableBlockBesideAStaleSpreadIsStored|TestAMoveOutOfASpreadListItemStoresWhatItsMarkdownReadsBack|TestARowInsertThatReadsBackOtherwiseIsRefused|TestOneRunCoversAGuardAsTwoRunsDo|TestAPreviewRefusesAGuardThatLeavesABlockOut|TestPreconditionBlocks.*|TestPlacementAdvice.*)$",
      {"TestAnEditParsesTheSameMarkdownOnce", "TestOneRunCoversAGuardAsTwoRunsDo", "TestAPreviewRefusesAGuardThatLeavesABlockOut"})
tests("docs-merged-main", "internal/dispatch/docs",
      r"^(TestAWriteThatComputesPastTheIdleLimitKeepsItsSession|TestAFootnoteReferenceAnEditWritesIsAFootnote|TestAWriteReferringToALaterDefinitionIsRefusedWhereTheBatchLeavesNone|TestRefersAheadAgreesWithAComparisonOfEveryLabelPair|TestAnEditSpellsAReferenceLinkInline|TestAnEditRefusesDefinitionsItCannotStore|TestABatchPaysForEachReferenceLinkItSpells|TestAnAcceptedSuggestionSpellsAReferenceLinkInline|TestAMarkdownQuestionSpellsAReferenceLinkInline)$",
      {"TestAWriteThatComputesPastTheIdleLimitKeepsItsSession", "TestAnEditSpellsAReferenceLinkInline", "TestAFootnoteReferenceAnEditWritesIsAFootnote"})
tests("api-edit-guards", "internal/dispatch/api",
      r"^(TestDocumentEditBlockPrecondition.*|TestDocumentEditContainerDeleteUsesItsOwnBlockToken|TestAMarkerDelete.*|TestADeleteThatRemovesATypedBlockIsRefusedUnlessItsGuardNamesItAsItStands|TestBothVersionsOfTheEditRouteAnswerTheEditRefusalsAlike|TestCommandDocument.*|TestAnUploadKeepsAReferenceStyleLink)$",
      {"TestDocumentEditContainerDeleteUsesItsOwnBlockToken", "TestBothVersionsOfTheEditRouteAnswerTheEditRefusalsAlike", "TestAnUploadKeepsAReferenceStyleLink"})
print("ADDS JOIN package compilation, keepalive, references and guards passed", flush=True)
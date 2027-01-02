import os, re, shutil, subprocess, sys

KEPT = "internal/dispatch/pmdoc/kept_places.go"
BATCH = "internal/dispatch/docs/batch_tree.go"
MARKS = "internal/dispatch/docs/marks.go"
RUN = "^(TestACommentKeepsItsPlaceInAnEditThatLeavesItsWords|TestEachRowOnTheWordsOfAnEditKeepsItsOwnPlace|TestAMarkOverTwoBlocks.*|TestAGeneratedEdit.*|TestASuggestionGoes.*|TestACommentInEachChanged.*|TestALaterChangeOfACommented.*|TestABatchCounts.*|TestABatchReadsNoNewBlock.*|TestAnItemThatAnEdit.*|TestABatchAnswersAs.*|TestTheRowsAndChildrenThatDifferAnswerAsTheirWholeBlocks)$"
FAULTS = {
    "none": [],
    "no rule after an operation": [(BATCH, "places.KeepPlaces(tree.node, next)", "next")],
    "no rule after the whole edit": [(BATCH, "places.KeepLostPlaces(beforeTree, tree.node)", "tree.node")],
    "no rule after an accept": [(MARKS, "pmdoc.KeepMarksWithin(places.KeepPlaces(tree, next), ", "pmdoc.KeepMarksWithin(map[bool]*pmdoc.Node{places.DistinctIDs: next, !places.DistinctIDs: next}[true], ")],
    "words that stood twice before count": [(KEPT, " || len(was.placesOf(piece, was, was.blocks[id])) != 1 {", " {")],
    "words that stand twice after count": [(KEPT, "if len(places) != 1 || ", "if len(places) == 0 || ")],
    "a part of a longer word counts": [(KEPT, "if in.text.EndsBetweenWordsAs(place, was.text, piece.Range) {", "if true {")],
    "a mark goes back on a part of its words": [(KEPT, "if len(words) == 0 || len(ranges) > 0 && words[0].From < ranges[len(ranges)-1].To {\n\t\t\treturn nil, false\n\t\t}", "if len(words) == 0 {\n\t\t\tcontinue\n\t\t}\n\t\tif len(ranges) > 0 && words[0].From < ranges[len(ranges)-1].To {\n\t\t\treturn nil, false\n\t\t}")],
    "the blocks of a mark may change places": [(KEPT, "if len(words) == 0 || len(ranges) > 0 && words[0].From < ranges[len(ranges)-1].To {", "if len(words) == 0 {")],
    "blocks that the edit made do not count": [(KEPT, "now.written = append(now.written, block)", "_ = block")],
    "the whole edit gives a mark to another block": [(KEPT, "sameBlock && places[0].block.Node.ID() != id", "false && sameBlock")],
    "the whole edit moves a mark that still stands": [(KEPT, "if sameBlock && slices.ContainsFunc(marked", "if false && slices.ContainsFunc(marked")],
    "the second pass puts the mark on other words": [(KEPT, "\treturn own, false\n}", "\tif sameBlock {\n\t\tat := now.blocks[id][0].Content.From\n\t\town = []Range{{From: at, To: at + 1}}\n\t}\n\treturn own, false\n}")],
    "a suggestion goes to another sentence": [(KEPT, "return err == nil && before == after", "return err == nil || before == after")],
    "a suggestion goes to another block": [(KEPT, " || place.block.Node.ID() != block.Node.ID() {", " {")],
    "a sentence ends only at the edge of its block": [(KEPT, " && strings.ContainsRune(\".!?\", rune(t.units[at-1]))", " && false")],
    "the words are cut by UTF-16 units": [(KEPT, "width, _ := text.DisplayByte16(rest, to-from)", "width := min(to-from, len(rest))\n\t\t_ = text.DisplayByte16")],
    "the same text does not keep the offset": [(KEPT, "; same {", "; same && false {")],
    "no row beside that holds a part of the mark": [(KEPT, "beside[unit] = true", "_ = unit")],
    "a row beside without an id does not count": [(KEPT, "narrow = !unnamed", "narrow = true || unnamed")],
    "a mark that goes back loses what was read": [("internal/dispatch/docs/accept.go", "if backs == nil {\n\t\treturn next", "if backs == nil || next != tree {\n\t\treturn next")],
    "a new block is read before it has its id": [
        ("internal/dispatch/docs/edits.go", "\tcarryReplacedBlockIDs(valid, next, blocks, at, r, fragment)\n\tvalid.NodeReads().Forget(blocks)\n", "\tvalid.NodeReads().Forget(blocks)\n\tcarryReplacedBlockIDs(valid, next, blocks, at, r, fragment)\n"),
        ("internal/dispatch/pmdoc/node_reads.go", "\t\tif kept, held := r.nodes[node]; held {\n\t\t\tr.weight -= kept.weight\n\t\t\tdelete(r.nodes, node)\n\t\t}\n", "\t\tr.idsIn(node)\n"),
    ],
    "an ask goes into a code block": [(KEPT, "!MarkAllowedInTextblock(markType, places[0].block.Node.Type)", "markType == \"\"")],
}


def run(name):
    saved = {}
    for path, old, new in FAULTS[name]:
        with open(path) as held:
            text = held.read()
        saved.setdefault(path, text)
        if text.count(old) != 1:
            print(f"FAULT {name}: the text to change stands {text.count(old)} times", flush=True)
            return
        with open(path, "w") as out:
            out.write(text.replace(old, new))
    done = subprocess.run(["go", "test", "-tags", "testhooks", "-count=1", "-timeout", "20m", "-run", RUN, "./internal/dispatch/docs/"], capture_output=True, text=True)
    failed = re.findall(r"^\s*--- FAIL: (\S+)", done.stdout, re.M)
    print(f"FAULT {name}: exit {done.returncode}, {len(failed)} red", flush=True)
    for line in failed:
        print(f"    {line}", flush=True)
    if done.returncode != 0 and not failed:
        print(done.stdout[-1500:] + done.stderr[-1500:], flush=True)
    for line in re.findall(r"^\s+\w+_test\.go:\d+: round .*", done.stdout, re.M):
        print("    " + line.strip()[:300], flush=True)
    for path, text in saved.items():
        with open(path, "w") as out:
            out.write(text)


for fault in sys.argv[1:] or FAULTS:
    run(fault)

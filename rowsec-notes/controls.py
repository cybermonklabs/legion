import os
import re
import subprocess
import sys

D = "/legion/scratch/tmp/i7284-rowsec-mR1r2I"
W = open(D + "/nw.dir").read().strip()
R = W + "/packages/envoy/internal/dispatch/refs/"
ENV = dict(os.environ, GOFLAGS="-p=2", GOMEMLIMIT="3GiB",
           DISPATCH_TEST_DATABASE_URL=os.environ["LEGION_TEST_PG_DSN"],
           BROKER_TEST_DATABASE_URL=os.environ["LEGION_TEST_PG_DSN"])
HELPERS = '''package refs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func asCallerIn(_ context.Context, q store.Queryer, _ store.OwnerRule, fn func(store.Queryer) error) error {
	return fn(q)
}

func asCallerQueue(b *store.WriteBatch, _ store.OwnerRule, queue func(*store.WriteBatch)) { queue(b) }

func asCallerQueueRead(_ context.Context, _ pgx.Tx, b *pgx.Batch, _ store.OwnerRule, queue func(*pgx.Batch)) error {
	queue(b)
	return nil
}
'''


def owner(file, function):
    def change():
        path, text = R + file, open(R + file).read()
        start = re.search(r"^func (?:\([^)]*\) )?" + function + r"\(", text, re.M)
        assert start, (file, function)
        end = text.find("\n}\n", start.start())
        body = text[start.start():end]
        new, n = body, 0
        for old, to in (("store.AsOwnerIn(", "asCallerIn("), ("store.QueueReadAsOwner(", "asCallerQueueRead("),
                        ("store.QueueAsOwner(", "asCallerQueue(")):
            n += new.count(old)
            new = new.replace(old, to)
        assert n, (file, function)
        open(path, "w").write(text[:start.start()] + new + text[end:])
        open(R + "zz_control.go", "w").write(HELPERS)
    return change


def swap(file, old, new):
    def change():
        text = open(R + file).read()
        assert text.count(old) == 1, (file, text.count(old), old)
        open(R + file, "w").write(text.replace(old, new))
    return change


CONTROLS = [
    ("decision-writer", "TestADecisionsTieIsSignedByWhoDecidedIt", swap("block_nodes.go", "if link.writer != nil {", "if false && link.writer != nil {")),
    ("edge-end-key", "TestARequestReadsWhatIsAtAnEdgesEndByItsKey", swap("source_access.go", "rule(`source_end.id`, byRefKey, viewer)", "rule(idExpr, byRefKey, viewer)")),
    ("gone-pointers", "TestAGoneCheckTakesTheRisksThatItsWriterMayNotSee", owner("blocks.go", "retractGonePointers")),
    ("gone-preventions", "TestAGoneCheckTakesTheRisksThatItsWriterMayNotSee", owner("blocks.go", "PreventionRetractions")),
    ("append-retractions", "TestAGoneCheckTakesTheRisksThatItsWriterMayNotSee", swap("../graphstore/write.go", "tuple.Withdraws || ", "")),
    ("excerpts-moved", "TestASaveWritesTheExcerptsOfLinksThatItsWriterMayNotSee", owner("excerpts.go", "ExcerptsMoved")),
    ("excerpt-record", "TestASaveWritesTheExcerptsOfLinksThatItsWriterMayNotSee", owner("excerpts.go", "Queue")),
    ("clear-excerpts", "TestASaveWritesTheExcerptsOfLinksThatItsWriterMayNotSee", owner("excerpts.go", "ClearExcerpts")),
    ("may-hide", "TestASaveNamesEachBlockItChangesOnceSomethingMayBeHidden", swap("blocks.go", "where (select `+store.MayHideSQL+`)\n", "where false\n")),
    ("held-targets", "TestAWriteCountsTheTargetsThatItsWriterMayNotSee", owner("refs.go", "HeldTargets")),
    ("queue-held-targets", "TestAWriteCountsTheTargetsThatItsWriterMayNotSee", owner("refs.go", "QueueHeldTargets")),
    ("counted-changes", "TestAWriteCountsTheTargetsThatItsWriterMayNotSee", owner("refs.go", "CountedChanges")),
    ("within-limit", "TestTheLimitCountsWhatTheRequestsWriterSees", swap("refs.go", "		if writersSee(reference) {\n			counted[", "		if true {\n			counted[")),
    ("merge-limit", "TestTheLimitCountsWhatTheRequestsWriterSees", swap("refs.go", "if !pastLimit(reference.Kind) || writersSee(reference) {", "if true || writersSee(reference) {")),
    ("document-cited", "TestADocumentThatOnlyAHiddenCommentLinksToIsCited", owner("documents.go", "DocumentIsCited")),
    ("read-block-index", "TestAWriteTakesBackTheHiddenLinksOfItsBlocks", owner("blocks.go", "ReadBlockIndex")),
    ("held-item-links", "TestAWriteTakesBackTheHiddenLinksOfItsBlocks", owner("item_blocks.go", "heldItemBlockLinks")),
    ("delete-document-links", "TestAWriteTakesBackTheHiddenLinksOfItsBlocks", owner("block_nodes.go", "queueBlockRefs")),
    ("delete-item-links", "TestAWriteTakesBackTheHiddenLinksOfItsBlocks", owner("item_blocks.go", "queueBlockRefs")),
    ("kept-count-reader", "TestARequestReadsTheKeptCountOnlyWhereItSeesEveryProject", swap("kept_counts.go", "keyed, keptCountReader}", "keyed}")),
    ("card-evidence", "TestShortCard(ReplayChecksEveryRetainedArmUnderTheCallerRole|ReplayUsesTheActingCredentialAndRetainedDeniedRow)", owner("short_card_sources.go", "shortCardEvidence")),
]


def run(name, tests):
    built = subprocess.run(["go", "test", "-c", "-tags", "testhooks", "-o", D + "/bin/refs.test", "./internal/dispatch/refs"],
                           cwd=W + "/packages/envoy", env=ENV, capture_output=True, text=True)
    if built.returncode:
        return "NOT BUILT " + (built.stdout + built.stderr)[:400], []
    log = D + "/runs/control-" + name + ".log"
    with open(log, "w") as out:
        code = subprocess.run([D + "/bin/refs.test", "-test.v", "-test.parallel", "2", "-test.timeout", "240s", "-test.run", "^(" + tests + ")$"],
                              cwd=R, env=ENV, stdout=out, stderr=subprocess.STDOUT).returncode
    lines = [line.lstrip("\x16").rstrip() for line in open(log, errors="replace")]
    said = [line.strip()[:260] for line in lines if re.search(r"_test\.go:\d+: |^panic", line) and "cloned from" not in line]
    marks = {m[1] for m in (re.match(r"--- (PASS|FAIL|SKIP): ", line) for line in lines) if m}
    return "exit %d %s" % (code, sorted(marks)), said


def restore():
    subprocess.run(["git", "checkout", "-q", "--", "packages/envoy/internal/dispatch/refs", "packages/envoy/internal/dispatch/graphstore"], cwd=W, check=True)
    if os.path.exists(R + "zz_control.go"):
        os.remove(R + "zz_control.go")


restore()
only = set(sys.argv[1:])
try:
    if not only:
        print("baseline:", *run("baseline", "|".join(sorted({tests for _, tests, _ in CONTROLS}))), flush=True)
    for name, tests, change in CONTROLS:
        if only and name not in only:
            continue
        change()
        result, said = run(name, tests)
        print("==", name, "|", tests[:70], "|", result, flush=True)
        for line in said[:3]:
            print("    ", line, flush=True)
        restore()
finally:
    restore()

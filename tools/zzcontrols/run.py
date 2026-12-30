"""Break one rule at a time in a checkout and require the named test to fail.

usage: run.py <checkout> [control...]; each control is restored before the next.
"""
import re
import subprocess
import sys

root = sys.argv[1]
P = "packages/envoy/internal/dispatch/"
CONTROLS = {
    "arm": ("refs", "TestNodeEdgesReadsTheLinksThatTheViewHolds", [("refs/node_edges.go", '			naming("comment", "comments", "replies_to", "ask_id"),\n			blocksOf(ItemAsk),\n', '			naming("comment", "comments", "replies_to", "ask_id"),\n')]),
    "limit": ("refs", "TestTheLimitCountsWhatTheRequestsWriterSees", [("refs/refs.go", "		if writersSee(reference) {\n			counted[reference.Kind]++", "		if writersSee(reference) || true {\n			counted[reference.Kind]++")]),
    "merge": ("refs", "TestTheLimitCountsWhatTheRequestsWriterSees", [("refs/refs.go", "if !pastLimit(reference.Kind) || writersSee(reference) {", "if !pastLimit(reference.Kind) || writersSee(reference) || true {")]),
    "decision": ("refs", "TestADecisionsTieIsSignedByWhoDecidedIt", [("refs/block_nodes.go", "		writer = *link.writer\n", "		_ = *link.writer\n")]),
    "sources": ("refs", "TestShortCard.*", [("refs/short_card_sources.go", "	err := store.AsOwnerIn(ctx, q, store.OwnerReadsGoingReplayEvidence, func(owner store.Queryer) error {", "	err := func(_ context.Context, q store.Queryer, _ store.OwnerRule, read func(store.Queryer) error) error { return read(q) }(ctx, q, store.OwnerReadsGoingReplayEvidence, func(owner store.Queryer) error {")]),
    "constraint-route": ("api/tests/graph", "TestAPointerToAConstraintOfAnotherIssueIsRefusedAsAMissingOne", [("api/pointer_routes.go", "			applies, err := refs.ConstraintAppliesTo(ctx, q, id, key)\n", "			applies, err := node.IssueKey == nil || *node.IssueKey == key, error(nil)\n			_ = refs.ConstraintAppliesTo\n")]),
    "constraint-node": ("refs", "TestAConstraintOnAHiddenIssueAppliesToNoOther", [("refs/catalogue_nodes.go", "case when `+VisibleKind(\"issue\", \"placed.to_id\", \"$4\")+` then placed.to_id end", "placed.to_id")]),
    "lens-kind": ("graphstore", "TestAHiddenLensKindStillRefusesASecondKind", [("graphstore/pointer_check.go", "			if e.held[tuple.FromID] > 0 {\n				return ErrLensKindAsserted", "			if e.held[tuple.FromID] > 1 {\n				return ErrLensKindAsserted")]),
    "excerpt-read": ("refs", "TestASaveWritesTheExcerptsOfLinksThatItsWriterMayNotSee", [("refs/excerpts.go", "err := store.AsOwnerIn(ctx, q, store.OwnerWritesTextReferences, func(q store.Queryer) error {", "err := func(read func(store.Queryer) error) error { return read(q) }(func(q store.Queryer) error {")]),
    "excerpt-write": ("refs", "TestASaveWritesTheExcerptsOfLinksThatItsWriterMayNotSee", [("refs/excerpts.go", "store.QueueAsOwner(b, store.OwnerWritesTextReferences, r.queue)", "r.queue(b)")]),
    "excerpt-clear": ("refs", "TestASaveWritesTheExcerptsOfLinksThatItsWriterMayNotSee", [("refs/excerpts.go", "store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {\n\t\tb.QueueLockWait(\"lock the reference excerpts of", "func(queue func(*store.WriteBatch)) { queue(b) }(func(b *store.WriteBatch) {\n\t\tb.QueueLockWait(\"lock the reference excerpts of")]),
    "cited": ("refs", "TestASaveNamesEachBlockItChangesOnceSomethingMayBeHidden", [("refs/blocks.go", "where (select `+store.MayHideSQL+`)", "where false")]),
}


def test(package, name):
    ran = subprocess.run(["go", "test", "-tags", "testhooks", "-count=1", "-timeout", "20m", "-run", f"^{name}$", f"./internal/dispatch/{package}/"], cwd=f"{root}/packages/envoy", capture_output=True, text=True)
    lines = (ran.stdout + ran.stderr).splitlines()
    told = [line.strip()[:260] for line in lines if re.match(r"\s*\w+\.go:\d+: ", line) and "cloned from" not in line and "storetest:" not in line]
    failed = [line.strip()[:120] for line in lines if "--- FAIL" in line]
    return ran.returncode, failed, told, lines


bad = 0
names = sys.argv[2:] or list(CONTROLS)
for package, name in sorted({CONTROLS[control][:2] for control in names}):
    code, failed, told, lines = test(package, name)
    print(f"unbroken {package} {name}: exit {code}", *failed[:4], *(told[:4] if code else []), sep="\n   ", flush=True)
    if code and not failed:
        print(*lines[-12:], sep="\n   ")
    bad += code != 0
for control in names:
    package, name, edits = CONTROLS[control]
    kept = {}
    for path, old, new in edits:
        text = open(f"{root}/{P}{path}").read()
        assert text.count(old) == 1, (control, path, text.count(old))
        kept.setdefault(path, text)
        open(f"{root}/{P}{path}", "w").write(text.replace(old, new))
    code, failed, told, lines = test(package, name)
    for path, text in kept.items():
        open(f"{root}/{P}{path}", "w").write(text)
    caught = code != 0 and bool(failed)
    bad += not caught
    print(f"control {control}: {'fails as it must' if caught else 'NOT CAUGHT'}", *failed[:3], *told[:3], sep="\n   ", flush=True)
    if not caught:
        print(*lines[-12:], sep="\n   ")
sys.exit(1 if bad else 0)

package refs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// The arms of the backlink count (backlinkArms) that the store alone answers for the node kinds
// cybermonklabs/legion#4193 adds: a lens, a finding of one, a risk, a constraint and a run's
// interaction.

// authoredByReasoning is the arm that counts, on a person's or a session's node, the authored_by
// tuples from a node of the kinds cybermonklabs/legion#4193 adds, which the view answers from the
// tuples alone (TupleKinds), a finding's as the lens_block its own arm writes. The same tuple out
// of a comment is no edge of the view, so it is none of these, and a source kind reaches the count
// in the commit that registers it.
var authoredByReasoning = backlinkArm{kind: graphstore.TupleAuthoredBy, storedFrom: []string{
	graphstore.KindConstraint, graphstore.KindInteraction, graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk,
}}

// lensStandsOn is the arm that counts, on a node a lens may be invoked on, the part_of tuple of
// each lens invoked on it: what stands on the node raises its count, as R1 names the backlink
// counts among the reads that leave a hidden node out. P9 lets a lens stand on any node under an
// issue - the issue, a document and its blocks, an ask, a comment or a message and its blocks,
// another lens, a finding, a risk or a constraint - so each of those kinds holds this arm, keyed on
// the lens as the near end of the tuple. The arms that count a lens's own children, its findings
// and its risks, are the lens kind's, and a constraint's place under its issue is the issue's, so
// no tuple is counted by two arms.
var lensStandsOn = backlinkArm{kind: graphstore.TuplePartOf, storedFrom: []string{graphstore.KindLens}}

// changedByRun is the arm that counts, on a run's interaction node, the changed_by_run tuple of
// each node a write made for that run created or changed (spec requirement r-interaction),
// which the view answers from the tuples alone, out of any node. A node of each kind the store
// holds and a write made for a run can mark is a source here: an issue, a document, an ask, a
// comment or a message, a document's block, and a lens, a finding of one, a risk or a constraint.
// The author's own person or session node is never marked, so neither is a source. The tuple
// points away from the node that changed, so it raises the count of the run alone.
var changedByRun = backlinkArm{kind: graphstore.TupleChangedByRun, storedFrom: []string{
	graphstore.KindArtifact, graphstore.KindAsk, BlockNodeKind, graphstore.KindComment, graphstore.KindConstraint, graphstore.KindIssue,
	graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindMessage, graphstore.KindRisk,
}}

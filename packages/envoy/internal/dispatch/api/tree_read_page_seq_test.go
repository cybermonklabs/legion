package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pageSeqSpec gives the issue of the move six requirements, each a node of the read with no view.
const pageSeqSpec = ":::requirement{#r1}\nA tree read reads each of its pages at one cut of the store.\n:::\n\n" +
	":::requirement{#r2}\nThe first page records the cut it read at.\n:::\n\n" +
	":::requirement{#r3}\nIts cursor carries that cut.\n:::\n\n" +
	":::requirement{#r4}\nEach later page reads the store at that cut.\n:::\n\n" +
	":::requirement{#r5}\nRemaining counts the nodes after a page at that cut.\n:::\n\n" +
	":::requirement{#r6}\nA cursor that names no cut reads the head.\n:::\n"

// TestALaterPageOfATreeCursorReadsTheSeqTheFirstPageRead holds the paged tree read to one walk
// (R8): the first page of a read of the head records the cut of the store it read at, its seq and
// its time, its cursor carries that cut, and each later page reads the store at it, so a node a
// write moves between the first page and the second is answered once, at its place as of the first
// page; a comment written between the two is answered on no page; and the pages answer the first
// page's nodes and its remaining, each node once. A later page of the read with no view whose
// documents changed since its first page is refused 409 TREE_CURSOR_STALE; a cursor whose digest is
// not lowercase hex, whose time does not parse or is earlier than Postgres holds, or whose seq is
// past the store's newest, 400 INVALID_QUERY; and a cursor that names no cut, as a server of the
// release before wrote it, reads the head. Every later page reads the plan view's order
// (refs.PlanOrder), the issues under the issue (refs.IssueDescendants), and each document's
// positions and block counts at the head, as a read at a version does. Each case reads an issue of
// its own on a test server whose pages end at the node the case names.
func TestALaterPageOfATreeCursorReadsTheSeqTheFirstPageRead(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	whole, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour})
	createReferenceAPIProject(t, handler, "PSEQ")
	pageSeqMovedNode(t, handler, whole, database)
	pageSeqLaterComment(t, handler, whole, database)
	pageSeqRefusedCursors(t, handler, whole, database)
	pageSeqReadsAtHead(t, handler, whole, database)
}

// pageSeqMovedNode is the move: alice creates an issue of the requirements r1 to r6. A server whose
// pages end right before r2 reads the first page, the issue's node and r1 with every node under it,
// with a cursor at r2 that names the cut the page read: its seq, and a time between the database's
// clock read before the page and after it. alice then moves r6, which stands on the last page,
// under r1, before that cursor. Followed to the end, the cursor answers r6 once, on a later page,
// under the parent and at the placement_seq it held when the first page was read; the pages answer
// the nodes the read answered as one page at the first page's cut, in that order, each once; and
// each page's remaining is the nodes the pages after it answer (pageSeqHold). A cursor that names
// no cut reads the head: the read from r2 on answers the nodes the read of the head answers from
// r2 on, without r6.
func pageSeqMovedNode(t *testing.T, handler, whole http.Handler, database *store.Store) {
	key := createDigestIssue(t, handler, database, "PSEQ", "One walk across the pages of a tree read", pageSeqSpec, false).Key
	spec := readDecisionDocument(t, database, key, "spec")
	r1, r2, r6 := spec.address("r1"), spec.address("r2"), spec.address("r6")
	moved := refs.Target{Kind: refs.BlockNodeKind, ID: r6}

	var shape treeAnswer
	pageSeqStable(t, database, "the tree of "+key+" as one page", func() { shape = treeRead(t, whole, key, "", "alice", false) })
	firstAt, cursorAt, movedAt := shape.index(refs.BlockNodeKind, r1), shape.index(refs.BlockNodeKind, r2), shape.index(moved.Kind, moved.ID)
	if shape.Cursor != nil || firstAt < 1 || cursorAt <= firstAt || movedAt <= cursorAt {
		t.Fatalf("the tree of %s reads as %v (cursor %v), want r1, r2 and r6 in that order after the issue's node on one page: this case proves nothing",
			key, shape.addresses(), orNull(shape.Cursor))
	}
	pageSeqRequireMarked(t, database, key)

	small, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour, issueTreePageSize: cursorAt})
	var first, asOne treeAnswer
	var from, to time.Time
	seq := pageSeqStable(t, database, "the first page of the tree of "+key, func() {
		from = pageSeqClock(t, database)
		first = treeRead(t, small, key, "", "alice", false)
		to = pageSeqClock(t, database)
		asOne = treeRead(t, whole, key, "", "alice", false)
	})
	named := pageSeqFirstCursor(t, key, first, refs.Target{Kind: refs.BlockNodeKind, ID: r2}, seq, from, to)
	before, _ := asOne.node(t, moved.Kind, moved.ID)

	_, tag := placementOf(t, database, refs.BlockNodeKind, r6)
	if response := patchNode(t, handler, key, r6, tag, map[string]any{"parent": r1}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("alice moves r6 %s under r1 %s: status=%d body=%s", r6, r1, response.Code, response.Body.String())
	}
	var atHead, fromLegacy treeAnswer
	var legacyStatus int
	legacy := treeCursor(refs.BlockNodeKind, r2)
	head := pageSeqStable(t, database, "the tree of "+key+" after the move", func() {
		atHead = treeRead(t, whole, key, "", "alice", false)
		response := treeResponse(t, whole, key, treeCursorTarget("", legacy), "alice", false)
		if legacyStatus = response.Code; legacyStatus == http.StatusOK {
			fromLegacy = treeAnswer{IssueTreeRead: decodeBody[model.IssueTreeRead](t, response), body: response.Body.String()}
		}
	})
	if movedTo := atHead.index(moved.Kind, moved.ID); head <= seq || movedTo < 0 || movedTo >= atHead.index(refs.BlockNodeKind, r2) {
		t.Fatalf("after the move, at seq %d (the first page read seq %d), the tree of %s reads as %v, want r6 before r2, the node the first page's cursor names: this case proves nothing",
			head, seq, key, atHead.addresses())
	}

	pages := pageSeqFollow(t, small, key, first, named)
	answered, on := pageSeqHold(t, key, pages, asOne, named)
	switch held := on[moved]; {
	case len(held) == 0:
		t.Errorf("c-tree-read-bound: the read of %s lost %s: it stood after the first page's cursor when the first page read seq %d, alice then moved it under r1, "+
			"before that cursor, and no page answers it, so a later page read the store at the head, seq %d, not at seq %d", key, r6, seq, head, seq)
	case len(held) > 1:
		t.Errorf("c-tree-read-bound: the read of %s answers %s on pages %v, want it once", key, r6, held)
	case held[0] == 1:
		t.Errorf("c-tree-read-bound: the read of %s answers %s on its first page, want it on a later page, where it stood when the first page read seq %d", key, r6, seq)
	default:
		node := pages[held[0]-1].nodesNamed(moved.Kind, moved.ID)[0]
		if node.Parent == nil || before.Parent == nil || node.Parent.Kind != before.Parent.Kind || node.Parent.ID != before.Parent.ID ||
			node.PlacementSeq == nil || before.PlacementSeq == nil || *node.PlacementSeq != *before.PlacementSeq {
			t.Errorf("c-tree-read-bound: page %d of %s answers %s under %+v at placement_seq %v, want under %+v at placement_seq %v, its place when the first page read seq %d",
				held[0], key, r6, node.Parent, orNull(node.PlacementSeq), before.Parent, orNull(before.PlacementSeq), seq)
		}
	}
	t.Logf("c-tree-read-bound: %d pages of %s read at seq %d after a move to seq %d answer %d nodes, the first page's %d and its remaining %d; r6 on page(s) %v",
		len(pages), key, seq, head, len(answered), len(first.Nodes), *first.Remaining, on[moved])

	// The cursor of the release before names no cut, and its page reads the head.
	if legacyStatus != http.StatusOK {
		t.Errorf("c-tree-read-bound: the cursor %q of %s, which names r2 and no seq, as a server of the release before wrote it, answers status %d, want 200 at the head",
			legacy, key, legacyStatus)
	} else if want := atHead.addresses()[atHead.index(refs.BlockNodeKind, r2):]; !slices.Equal(fromLegacy.addresses(), want) || fromLegacy.Cursor != nil {
		t.Errorf("c-tree-read-bound: the cursor %q of %s, which names r2 and no seq, answers %v (cursor %v), want %v, the read of the head at seq %d from r2 on",
			legacy, key, fromLegacy.addresses(), orNull(fromLegacy.Cursor), want, head)
	}
}

// pageSeqLaterComment is the comment: alice creates an issue and writes the comments c1, c2 and c3
// on it. A server whose pages end right before c2 reads the first page, with a cursor at c2 that
// names the cut the page read. alice then writes c4, which the read of the head answers after c2.
// Followed to the end, the cursor answers c4 on no page, since each later page reads the
// conversation's rows as of the first page's time; the pages answer the nodes the read answered as
// one page at the first page's cut, in that order, each once; and the first page's nodes and its
// remaining are every node the pages answer (pageSeqHold).
func pageSeqLaterComment(t *testing.T, handler, whole http.Handler, database *store.Store) {
	key := createDigestIssue(t, handler, database, "PSEQ", "A comment written between two pages of a tree read",
		":::requirement{#r1}\nThe first page fixes the conversation every later page reads.\n:::\n", false).Key
	write := func(body string) refs.Target {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body}, "alice")
		return refs.Target{Kind: graphstore.KindComment, ID: decodeBody[writtenRecord](t, created(t, "write the comment "+body, response)).ID}
	}
	var comments []refs.Target
	for index := range 3 {
		comments = append(comments, write(fmt.Sprintf("Comment %d, written before the first page.", index+1)))
	}
	var shape treeAnswer
	pageSeqStable(t, database, "the tree of "+key+" as one page", func() { shape = treeRead(t, whole, key, "", "alice", false) })
	cursorAt, lastAt := shape.index(comments[1].Kind, comments[1].ID), shape.index(comments[2].Kind, comments[2].ID)
	if shape.Cursor != nil || cursorAt < 1 || lastAt <= cursorAt {
		t.Fatalf("the tree of %s reads as %v (cursor %v), want c2 and c3 in that order after the issue's node on one page: this case proves nothing",
			key, shape.addresses(), orNull(shape.Cursor))
	}
	pageSeqRequireMarked(t, database, key)

	small, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour, issueTreePageSize: cursorAt})
	var first, asOne treeAnswer
	var from, to time.Time
	seq := pageSeqStable(t, database, "the first page of the tree of "+key, func() {
		from = pageSeqClock(t, database)
		first = treeRead(t, small, key, "", "alice", false)
		to = pageSeqClock(t, database)
		asOne = treeRead(t, whole, key, "", "alice", false)
	})
	named := pageSeqFirstCursor(t, key, first, comments[1], seq, from, to)

	later := write("Comment 4, written after the first page.")
	var atHead treeAnswer
	head := pageSeqStable(t, database, "the tree of "+key+" after c4", func() { atHead = treeRead(t, whole, key, "", "alice", false) })
	if laterAt := atHead.index(later.Kind, later.ID); head <= seq || laterAt <= atHead.index(comments[1].Kind, comments[1].ID) {
		t.Fatalf("after c4, at seq %d (the first page read seq %d), the tree of %s reads as %v, want c4 after c2, the node the first page's cursor names: this case proves nothing",
			head, seq, key, atHead.addresses())
	}

	pages := pageSeqFollow(t, small, key, first, named)
	answered, on := pageSeqHold(t, key, pages, asOne, named)
	if held := on[later]; len(held) > 0 {
		t.Errorf("c-tree-read-bound: the read of %s answers c4 %s on page(s) %v: alice wrote it after the first page read the store at seq %d and time %s, "+
			"so a later page read the conversation at the head", key, later.ID, held, seq, named.cut.At.Format(time.RFC3339Nano))
	}
	t.Logf("c-tree-read-bound: %d pages of %s read at seq %d after c4 moved the store to seq %d answer %d nodes, the first page's %d and its remaining %d; c4 on page(s) %v",
		len(pages), key, seq, head, len(answered), len(first.Nodes), *first.Remaining, on[later])
}

// pageSeqChangedDocuments is the documents: alice creates an issue of the requirements r1 to r3. A
// server whose pages end right before r2 reads the first page of the read with no view, whose
// cursor names the documents whose blocks it opened. alice then uploads a plan, a document whose
// blocks the read with no view opens. The page the first page's cursor names is refused 409
// TREE_CURSOR_STALE, the code a client restarts the read on, naming that the issue's documents
// changed since the first page and that the reader reads the first page again; that cursor with
// its digest replaced by 16 characters that are not lowercase hex is malformed, not stale, and
// refused 400 INVALID_QUERY; the first page read again answers a cursor whose page reads.
func pageSeqChangedDocuments(t *testing.T, handler, whole http.Handler, database *store.Store) {
	key := createDigestIssue(t, handler, database, "PSEQ", "A document written between two pages of a tree read",
		":::requirement{#r1}\nThe documents a page opens stay those of the first page.\n:::\n\n"+
			":::requirement{#r2}\nA later page whose documents changed is refused.\n:::\n\n"+
			":::requirement{#r3}\nThe reader reads the first page again.\n:::\n", false).Key
	r2 := readDecisionDocument(t, database, key, "spec").address("r2")
	var shape treeAnswer
	pageSeqStable(t, database, "the tree of "+key+" as one page", func() { shape = treeRead(t, whole, key, "", "alice", false) })
	cursorAt := shape.index(refs.BlockNodeKind, r2)
	if shape.Cursor != nil || cursorAt < 1 {
		t.Fatalf("the tree of %s reads as %v (cursor %v), want r2 after the issue's node on one page: this case proves nothing", key, shape.addresses(), orNull(shape.Cursor))
	}
	pageSeqRequireMarked(t, database, key)

	small, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour, issueTreePageSize: cursorAt})
	var first treeAnswer
	var from, to time.Time
	seq := pageSeqStable(t, database, "the first page of the tree of "+key, func() {
		from = pageSeqClock(t, database)
		first = treeRead(t, small, key, "", "alice", false)
		to = pageSeqClock(t, database)
	})
	named := pageSeqFirstCursor(t, key, first, refs.Target{Kind: refs.BlockNodeKind, ID: r2}, seq, from, to)
	if named.documents == "" {
		t.Errorf("c-tree-read-bound: the first page of %s answers the cursor %q, which names no digest of the documents", key, *first.Cursor)
	}

	uploadDocument(t, handler, "/api/v1/issues/"+key, "plan.md", ":::"+headPlanBlockType+"{#t1}\nA task written after the first page.\n:::\n")
	response := treeResponse(t, small, key, treeCursorTarget("", *first.Cursor), "alice", false)
	refusal := decodeBody[refusalAnswer](t, response)
	if response.Code != http.StatusConflict || refusal.Code != "TREE_CURSOR_STALE" ||
		!strings.Contains(refusal.Error, "documents changed since its first page") || !strings.Contains(refusal.Error, "read the first page again") {
		t.Errorf("c-tree-read-bound: after alice uploaded a plan to %s, the page the first page's cursor %q names answers status %d %.300s, "+
			"want 409 TREE_CURSOR_STALE naming that the documents changed since the first page and to read the first page again", key, *first.Cursor, response.Code, response.Body.String())
	}
	malformed := (*first.Cursor)[:strings.LastIndexByte(*first.Cursor, '.')+1] + "ZZZZZZZZZZZZZZZZ"
	response = treeResponse(t, small, key, treeCursorTarget("", malformed), "alice", false)
	if refusal = decodeBody[refusalAnswer](t, response); response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" {
		t.Errorf("c-tree-read-bound: the cursor %q of %s, the first page's with a digest of the documents that is not lowercase hex, answers status %d code %q, "+
			"want 400 INVALID_QUERY: a malformed cursor is no stale one", malformed, key, response.Code, refusal.Code)
	}
	again := treeRead(t, small, key, "", "alice", false)
	if next := treeResponse(t, small, key, treeCursorTarget("", *orFatal(t, "the first page of "+key+" read again", again.Cursor)), "alice", false); next.Code != http.StatusOK {
		t.Errorf("c-tree-read-bound: the first page of %s read again answers the cursor %q, whose page answers status %d %.300s, want 200", key, *again.Cursor, next.Code, next.Body.String())
	}
}

// pageSeqReadsAtHead holds the four parts every later page reads at the head, as a read at a
// version does: the plan view's order (refs.PlanOrder), the issues under the issue
// (refs.IssueDescendants), and each document's positions and block counts. Alice creates an issue
// with a spec (r1-r3), a plan (t1-t4, no needs) and notes.md (one paragraph). A server ending the
// first page right before r2 reads the first page of the read with no view, and a server ending
// the first page right before t2 reads the first page of ?view=plan. Between the first page and
// the later pages, alice edits plan.md so t3 needs t4 (moving t4 before t3 in refs.PlanOrder),
// creates a child issue under the issue (adding a descendant in refs.IssueDescendants), prepends
// two prose paragraphs to spec (shifting r2 and r3's document positions and spec's block count),
// and expands notes.md to three paragraphs (changing notes.md's block count). Each later page
// answers those four parts at the head while keeping the first page's cut on its cursor.
func pageSeqReadsAtHead(t *testing.T, handler, whole http.Handler, database *store.Store) {
	const headSpec = ":::requirement{#r1}\nA later page reads the plan order, descendants, positions and counts at the head.\n:::\n\n" +
		":::requirement{#r2}\nIts position moves when prose is added above it.\n:::\n\n" +
		":::requirement{#r3}\nEach document's block count moves with the live room.\n:::\n"
	const headPlan = ":::" + headPlanBlockType + "{#t1}\nFirst task.\n:::\n\n" +
		":::" + headPlanBlockType + "{#t2}\nSecond task.\n:::\n\n" +
		":::" + headPlanBlockType + "{#t3}\nThird task.\n:::\n\n" +
		":::" + headPlanBlockType + "{#t4}\nFourth task.\n:::\n"

	key := createDigestIssue(t, handler, database, "PSEQ", "Head reads on a later page of a tree cursor", headSpec, false).Key
	owner := "/api/v1/issues/" + key
	uploadDocument(t, handler, owner, "plan.md", headPlan)
	notes := uploadDocument(t, handler, owner, "notes.md", "One paragraph before the first page.\n")
	spec := readDecisionDocument(t, database, key, "spec")
	plan := readDecisionDocument(t, database, key, "plan-md")
	r2, r3 := spec.address("r2"), spec.address("r3")
	t2, t3, t4 := plan.address("t2"), plan.address("t3"), plan.address("t4")

	specBlocksBefore := pageSeqDocumentBlocks(t, handler, spec.id)
	planBlocksBefore := pageSeqDocumentBlocks(t, handler, plan.id)
	notesBlocksBefore := pageSeqDocumentBlocks(t, handler, notes.Artifact.ID)
	r2PosBefore := pageSeqBlockIndex(t, "spec", specBlocksBefore, "r2")
	r3PosBefore := pageSeqBlockIndex(t, "spec", specBlocksBefore, "r3")
	t2PosBefore := pageSeqBlockIndex(t, "plan.md", planBlocksBefore, "t2")

	var shape, planShape treeAnswer
	pageSeqStable(t, database, "the tree of "+key+" as one page", func() {
		shape = treeRead(t, whole, key, "", "alice", false)
		planShape = treeRead(t, whole, key, "?view=plan", "alice", false)
	})
	cursorAt := shape.index(refs.BlockNodeKind, r2)
	planCursorAt := planShape.index(refs.BlockNodeKind, t2)
	if shape.Cursor != nil || cursorAt < 1 || shape.index(refs.BlockNodeKind, r3) <= cursorAt {
		t.Fatalf("the tree of %s reads as %v (cursor %v), want r2 and r3 in order after the issue's node on one page: this case proves nothing",
			key, shape.addresses(), orNull(shape.Cursor))
	}
	if planShape.Cursor != nil || planCursorAt < 1 || planShape.index(refs.BlockNodeKind, t3) <= planCursorAt ||
		planShape.index(refs.BlockNodeKind, t4) <= planShape.index(refs.BlockNodeKind, t3) {
		t.Fatalf("the plan view of %s reads as %v (cursor %v), want t2, t3 and t4 in that order after the issue's node on one page: this case proves nothing",
			key, planShape.addresses(), orNull(planShape.Cursor))
	}
	pageSeqRequireMarked(t, database, key)

	small, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour, issueTreePageSize: cursorAt})
	smallPlan, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour, issueTreePageSize: planCursorAt})
	var first, planFirst treeAnswer
	var from, to, planFrom, planTo time.Time
	seq := pageSeqStable(t, database, "the first pages of the tree of "+key, func() {
		from = pageSeqClock(t, database)
		first = treeRead(t, small, key, "", "alice", false)
		to = pageSeqClock(t, database)
		planFrom = pageSeqClock(t, database)
		planFirst = treeRead(t, smallPlan, key, "?view=plan", "alice", false)
		planTo = pageSeqClock(t, database)
	})
	named := pageSeqFirstCursor(t, key, first, refs.Target{Kind: refs.BlockNodeKind, ID: r2}, seq, from, to)
	if named.documents == "" {
		t.Errorf("c-tree-read-bound: the first page of %s answers the cursor %q, which names no digest of the documents", key, *first.Cursor)
	}
	planNamed := pageSeqFirstCursor(t, key, planFirst, refs.Target{Kind: refs.BlockNodeKind, ID: t2}, seq, planFrom, planTo)

	// Change all four between the first page and the later pages: plan order, descendants,
	// document block positions and document block counts.
	uploadDocument(t, handler, owner, "plan.md",
		"An added paragraph before the plan tasks.\n\n"+
			":::"+headPlanBlockType+"{#t1}\nFirst task.\n:::\n\n"+
			":::"+headPlanBlockType+"{#t2}\nSecond task.\n:::\n\n"+
			":::"+headPlanBlockType+"{#t3 needs=\"dispatch://"+key+"/artifact/plan-md#b-t4\"}\nThird task, now after the fourth.\n:::\n\n"+
			":::"+headPlanBlockType+"{#t4}\nFourth task.\n:::\n")
	child := createDigestChild(t, handler, database, "PSEQ", "A child created between two pages of a tree read",
		"A child added after the first page.\n", key, false).Key
	uploadDocument(t, handler, owner, "spec",
		"First added paragraph before the requirements.\n\nSecond added paragraph before the requirements.\n\n"+headSpec)
	uploadDocument(t, handler, owner, "notes.md", "One paragraph.\n\nTwo paragraphs.\n\nThree paragraphs.\n")

	head := newestTupleSeq(t, database)
	specBlocksAfter := pageSeqDocumentBlocks(t, handler, spec.id)
	notesBlocksAfter := pageSeqDocumentBlocks(t, handler, notes.Artifact.ID)
	planBlocksAfter := pageSeqDocumentBlocks(t, handler, plan.id)
	r2PosAfter := pageSeqBlockIndex(t, "spec", specBlocksAfter, "r2")
	r3PosAfter := pageSeqBlockIndex(t, "spec", specBlocksAfter, "r3")
	t2PosAfter := pageSeqBlockIndex(t, "plan.md", planBlocksAfter, "t2")
	if head <= seq || r2PosAfter == r2PosBefore || r3PosAfter == r3PosBefore || t2PosAfter == t2PosBefore ||
		len(specBlocksAfter) == len(specBlocksBefore) || len(planBlocksAfter) == len(planBlocksBefore) || len(notesBlocksAfter) == len(notesBlocksBefore) {
		t.Fatalf("after the writes between pages (seq %d -> %d), spec r2/r3 positions %d/%d -> %d/%d, plan t2 position %d -> %d, blocks spec %d -> %d, plan %d -> %d, notes %d -> %d: this case proves nothing",
			seq, head, r2PosBefore, r3PosBefore, r2PosAfter, r3PosAfter, t2PosBefore, t2PosAfter,
			len(specBlocksBefore), len(specBlocksAfter), len(planBlocksBefore), len(planBlocksAfter), len(notesBlocksBefore), len(notesBlocksAfter))
	}

	// 1. Plan view order (refs.PlanOrder) at the head: t4 now precedes t3, with positions 3 and 4
	//    and t3 needing t4, followed by the new child issue.
	planPages := pageSeqFollowQuery(t, smallPlan, key, "?view=plan", planFirst, planNamed)
	var planLater []string
	planNodes := map[string]model.IssueTreeNode{}
	for _, page := range planPages[1:] {
		for _, node := range page.Nodes {
			address := node.Kind + ":" + node.ID
			planLater = append(planLater, address)
			planNodes[address] = node
		}
	}
	wantPlanOrder := []string{refs.BlockNodeKind + ":" + t2, refs.BlockNodeKind + ":" + t4, refs.BlockNodeKind + ":" + t3, graphstore.KindIssue + ":" + child}
	if !slices.Equal(planLater, wantPlanOrder) {
		t.Errorf("c-tree-read-bound: the later pages of ?view=plan of %s (cut seq %d, head seq %d) answer %v, want %v from refs.PlanOrder at the head (t4 before t3)",
			key, seq, head, planLater, wantPlanOrder)
	}
	t2Node, t4Node, t3Node := planNodes[refs.BlockNodeKind+":"+t2], planNodes[refs.BlockNodeKind+":"+t4], planNodes[refs.BlockNodeKind+":"+t3]
	wantNeed := model.IssueTreeHalfEnd{Kind: refs.BlockNodeKind, ID: t4}
	if t4Node.Plan == nil || t4Node.Plan.Position == nil || *t4Node.Plan.Position != 3 ||
		t3Node.Plan == nil || t3Node.Plan.Position == nil || *t3Node.Plan.Position != 4 || !slices.Contains(t3Node.Plan.Needs, wantNeed) {
		t.Errorf("c-tree-read-bound: the later pages of ?view=plan of %s answer t4 plan %s and t3 plan %s, want t4 at position 3 and t3 at position 4 needing %s from refs.PlanOrder at the head",
			key, valueWords(t4Node.Plan), valueWords(t3Node.Plan), valueWords(wantNeed))
	}
	if t2Node.Document == nil || t2Node.Document.Position != t2PosAfter {
		var got any = "missing"
		if t2Node.Document != nil {
			got = t2Node.Document.Position
		}
		t.Errorf("c-tree-read-bound: the later page of ?view=plan of %s answers %s at document position %v, want %d at the head (was %d at seq %d)",
			key, t2, got, t2PosAfter, t2PosBefore, seq)
	}

	// 2-4. Read with no view: descendants (refs.IssueDescendants), document block positions and
	//      document block counts at the head.
	pages := pageSeqFollowQuery(t, small, key, "", first, named)
	var childNodes []model.IssueTreeNode
	positions := map[string]struct {
		page int
		node model.IssueTreeNode
	}{}
	for index, page := range pages[1:] {
		pageNumber := index + 2
		for _, node := range page.Nodes {
			if node.Kind == graphstore.KindIssue && node.ID == child {
				childNodes = append(childNodes, node)
			}
			if node.Kind == refs.BlockNodeKind && (node.ID == r2 || node.ID == r3) {
				positions[node.ID] = struct {
					page int
					node model.IssueTreeNode
				}{page: pageNumber, node: node}
			}
		}
		for _, expected := range []struct {
			slug   string
			before int
			after  int
		}{
			{slug: "spec", before: len(specBlocksBefore), after: len(specBlocksAfter)},
			{slug: "notes-md", before: len(notesBlocksBefore), after: len(notesBlocksAfter)},
			{slug: "plan-md", before: len(planBlocksBefore), after: len(planBlocksAfter)},
		} {
			count, held := pageSeqDocumentCount(page, expected.slug)
			if !held || count != expected.after {
				t.Errorf("c-tree-read-bound: page %d of %s lists document %s in document_nodes with block_count %d (present %t), want %d at the head (was %d at seq %d)",
					pageNumber, key, expected.slug, count, held, expected.after, expected.before, seq)
			}
		}
	}
	if len(childNodes) != 1 || childNodes[0].Parent == nil || childNodes[0].Parent.Kind != graphstore.KindIssue || childNodes[0].Parent.ID != key {
		t.Errorf("c-tree-read-bound: the later pages of %s answer %d node(s) for child issue %s (%s), want 1 under issue %s from refs.IssueDescendants at the head (created after seq %d, head seq %d)",
			key, len(childNodes), child, valueWords(childNodes), key, seq, head)
	}
	for _, check := range []struct {
		address string
		before  int
		after   int
	}{
		{address: r2, before: r2PosBefore, after: r2PosAfter},
		{address: r3, before: r3PosBefore, after: r3PosAfter},
	} {
		held, ok := positions[check.address]
		if !ok || held.node.Document == nil || held.node.Document.Position != check.after {
			var got any = "missing"
			if ok && held.node.Document != nil {
				got = held.node.Document.Position
			}
			t.Errorf("c-tree-read-bound: page %d of %s answers %s at document position %v, want %d at the head (was %d at seq %d)",
				held.page, key, check.address, got, check.after, check.before, seq)
		}
	}
	t.Logf("c-tree-read-bound: later pages of %s (cut seq %d, head seq %d) answered plan order %v, child %s, spec r2/r3 positions %d/%d (was %d/%d) and document block counts spec=%d notes-md=%d (was %d/%d)",
		key, seq, head, planLater, child, r2PosAfter, r3PosAfter, r2PosBefore, r3PosBefore, len(specBlocksAfter), len(notesBlocksAfter), len(specBlocksBefore), len(notesBlocksBefore))
}

// pageSeqRequireMarked fails unless the head projection holds the issue key whole, so its first
// page reads the issue's head rows.
func pageSeqRequireMarked(t *testing.T, database *store.Store, key string) {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from issue_head_marks where issue_key = $1)`, key).Scan(&marked); err != nil || !marked {
		t.Fatalf("the head projection holds %s whole: %t (%v), want it held, so the first page reads the head rows: this case proves nothing", key, marked, err)
	}
}

// pageSeqStable runs read while the store's newest seq stands, and answers that seq: a read the
// store moved under is run again, ten times at most.
func pageSeqStable(t *testing.T, database *store.Store, what string, read func()) int64 {
	t.Helper()
	for range 10 {
		before := newestTupleSeq(t, database)
		read()
		if newestTupleSeq(t, database) == before {
			return before
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the store moved under each of 10 reads of %s", what)
	return 0
}

// pageSeqClock is the database's clock, which a read of the head's cut takes its time from
// (refs.HeadCut).
func pageSeqClock(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// pageSeqFirstCursor holds the first page of key's tree, first, read at seq between the database's
// clock from and to, to a cursor at node that names the cut the page read: that seq, and a time
// between from and to. It answers what the cursor names.
func pageSeqFirstCursor(t *testing.T, key string, first treeAnswer, node refs.Target, seq int64, from, to time.Time) treePosition {
	if first.Cursor == nil || first.Remaining == nil {
		t.Fatalf("the first page of %s answers %v with the cursor %v and remaining %v, want a cursor and remaining", key, first.addresses(), orNull(first.Cursor), orNull(first.Remaining))
	}
	named, parsed := parseTreeCursor(*first.Cursor)
	if !parsed || named.node != node || named.cut.ReadSeq != seq || named.cut.At.Before(from) || named.cut.At.After(to) {
		t.Errorf("c-tree-read-bound: the first page of %s answers the cursor %q, naming %s:%s at seq %d and time %s (parsed %t), "+
			"want %s:%s at seq %d, the seq of the store the page read, and a time between %s and %s, the clock before and after the page",
			key, *first.Cursor, named.node.Kind, named.node.ID, named.cut.ReadSeq, named.cut.At.Format(time.RFC3339Nano), parsed,
			node.Kind, node.ID, seq, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano))
	}
	return named
}

// pageSeqFollow is first and every page of key's tree on handler after it, each read from the
// cursor of the page before; each later page's cursor names the cut and the documents first's
// cursor names (named). It fails past 50 pages.
func pageSeqFollow(t *testing.T, handler http.Handler, key string, first treeAnswer, named treePosition) []treeAnswer {
	return pageSeqFollowQuery(t, handler, key, "", first, named)
}

// pageSeqFollowQuery is pageSeqFollow for a read with query (such as "" or "?view=plan").
func pageSeqFollowQuery(t *testing.T, handler http.Handler, key, query string, first treeAnswer, named treePosition) []treeAnswer {
	t.Helper()
	pages := []treeAnswer{first}
	for cursor := *first.Cursor; ; {
		if len(pages) == 50 {
			t.Fatalf("the tree of %s still answers a cursor after %d pages", key, len(pages))
		}
		page := treeRead(t, handler, key, treeCursorTarget(query, cursor), "alice", false)
		pages = append(pages, page)
		if page.Cursor == nil {
			return pages
		}
		if at, _ := parseTreeCursor(*page.Cursor); at.cut.ReadSeq != named.cut.ReadSeq || !at.cut.At.Equal(named.cut.At) || at.documents != named.documents {
			t.Errorf("c-tree-read-bound: page %d of %s answers the cursor %q, at seq %d and time %s with documents %q, want the first page's seq %d, time %s and documents %q",
				len(pages), key, *page.Cursor, at.cut.ReadSeq, at.cut.At.Format(time.RFC3339Nano), at.documents,
				named.cut.ReadSeq, named.cut.At.Format(time.RFC3339Nano), named.documents)
		}
		cursor = *page.Cursor
	}
}

// pageSeqHold holds the pages of key's tree to the read as one page at the first page's cut, asOne:
// each page with a cursor answers in remaining the nodes the pages after it answer; the pages answer
// asOne's nodes, in its order, each once; and the first page's nodes and its remaining are every node
// they answer. It answers the nodes the pages answer, by address in order, and the pages that answer
// each node.
func pageSeqHold(t *testing.T, key string, pages []treeAnswer, asOne treeAnswer, named treePosition) ([]string, map[refs.Target][]int) {
	var answered []string
	on := map[refs.Target][]int{}
	for index, page := range pages {
		for _, node := range page.Nodes {
			target := refs.Target{Kind: node.Kind, ID: node.ID}
			answered, on[target] = append(answered, node.Kind+":"+node.ID), append(on[target], index+1)
		}
		after := 0
		for _, later := range pages[index+1:] {
			after += len(later.Nodes)
		}
		if page.Cursor != nil && (page.Remaining == nil || *page.Remaining != after) {
			t.Errorf("c-tree-read-bound: page %d of %s answers remaining %v, want %d, the nodes the pages after it answer at seq %d",
				index+1, key, orNull(page.Remaining), after, named.cut.ReadSeq)
		}
	}
	for target, held := range on {
		if len(held) > 1 {
			t.Errorf("c-tree-read-bound: the read of %s answers %s:%s on pages %v, want it once", key, target.Kind, target.ID, held)
		}
	}
	if want := asOne.addresses(); !slices.Equal(answered, want) {
		t.Errorf("c-tree-read-bound: the %d pages of %s answer %v, want %v, the read as one page at seq %d, in its order", len(pages), key, answered, want, named.cut.ReadSeq)
	}
	if first := pages[0]; first.Remaining != nil && len(answered) != len(first.Nodes)+*first.Remaining {
		t.Errorf("c-tree-read-bound: the %d pages of %s answer %d nodes, want %d, the first page's %d and its remaining %d",
			len(pages), key, len(answered), len(first.Nodes)+*first.Remaining, len(first.Nodes), *first.Remaining)
	}
	return answered, on
}

// orNull is an optional member as a failure prints it: its value, or null.
func orNull[T any](value *T) any {
	if value == nil {
		return "null"
	}
	return *value
}

// orFatal is value, failing t, naming what, where it is nil.
func orFatal[T any](t *testing.T, what string, value *T) *T {
	t.Helper()
	if value == nil {
		t.Fatalf("%s answers no cursor", what)
	}
	return value
}

// pageSeqDocumentBlocks is the blocks GET /api/v1/artifacts/{id}/blocks lists for artifactID.
func pageSeqDocumentBlocks(t *testing.T, handler http.Handler, artifactID string) []model.ArtifactBlock {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read blocks of %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	return decodeBody[[]model.ArtifactBlock](t, response)
}

// pageSeqBlockIndex is the 0-based position of blockID in blocks, failing if absent.
func pageSeqBlockIndex(t *testing.T, document string, blocks []model.ArtifactBlock, blockID string) int {
	t.Helper()
	index := slices.IndexFunc(blocks, func(block model.ArtifactBlock) bool { return block.ID == blockID })
	if index < 0 {
		t.Fatalf("the blocks read of %s lists no block %q", document, blockID)
	}
	return index
}

// pageSeqDocumentCount is the block_count page's document_nodes lists for slug, and whether it lists it.
func pageSeqDocumentCount(page treeAnswer, slug string) (int, bool) {
	for _, document := range page.DocumentNodes {
		if document.Slug == slug {
			return document.BlockCount, true
		}
	}
	return 0, false
}

// pageSeqRefusedCursors is each case of a later page's cursor the read refuses: one whose documents
// changed since its first page (pageSeqChangedDocuments), and one that names no cut of the store
// (pageSeqCursorOutsideTheStore).
func pageSeqRefusedCursors(t *testing.T, handler, whole http.Handler, database *store.Store) {
	pageSeqChangedDocuments(t, handler, whole, database)
	pageSeqCursorOutsideTheStore(t, handler, whole, database)
}

// pageSeqCursorOutsideTheStore is the cut a cursor names: alice creates an issue of the requirements
// r1 and r2, and a server whose pages end right before r2 reads the first page of the read with no
// view, whose cursor names r2, the cut the page read and the documents its skeleton opened; that
// cursor answers 200. The same cursor with its time replaced by -9000000000000000000 microseconds,
// earlier than any time Postgres's timestamptz holds, with its time replaced by `noon`, which does
// not parse, and with its seq replaced by one 2^30 past the store's newest each answers 400
// INVALID_QUERY, refused before the read walks the tree.
func pageSeqCursorOutsideTheStore(t *testing.T, handler, whole http.Handler, database *store.Store) {
	key := createDigestIssue(t, handler, database, "PSEQ", "A cursor that names no cut of the store",
		":::requirement{#r1}\nA cursor names a cut the store holds.\n:::\n\n"+
			":::requirement{#r2}\nAny other cursor is refused before the walk.\n:::\n", false).Key
	r2 := readDecisionDocument(t, database, key, "spec").address("r2")
	var shape treeAnswer
	pageSeqStable(t, database, "the tree of "+key+" as one page", func() { shape = treeRead(t, whole, key, "", "alice", false) })
	cursorAt := shape.index(refs.BlockNodeKind, r2)
	if shape.Cursor != nil || cursorAt < 1 {
		t.Fatalf("the tree of %s reads as %v (cursor %v), want r2 after the issue's node on one page: this case proves nothing", key, shape.addresses(), orNull(shape.Cursor))
	}

	small, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour, issueTreePageSize: cursorAt})
	var first treeAnswer
	var from, to time.Time
	seq := pageSeqStable(t, database, "the first page of the tree of "+key, func() {
		from = pageSeqClock(t, database)
		first = treeRead(t, small, key, "", "alice", false)
		to = pageSeqClock(t, database)
	})
	named := pageSeqFirstCursor(t, key, first, refs.Target{Kind: refs.BlockNodeKind, ID: r2}, seq, from, to)
	if named.documents == "" {
		t.Fatalf("the first page of %s answers the cursor %q, which names no digest of the documents: this case proves nothing", key, *first.Cursor)
	}
	if response := treeResponse(t, small, key, treeCursorTarget("", *first.Cursor), "alice", false); response.Code != http.StatusOK {
		t.Fatalf("the first page's cursor %q of %s answers status %d %.300s, want 200: this case proves nothing", *first.Cursor, key, response.Code, response.Body.String())
	}
	address, past := treeCursor(named.node.Kind, named.node.ID), seq+1<<30
	for _, refused := range []struct{ what, cursor string }{
		{"its time -9000000000000000000 microseconds, earlier than Postgres's timestamptz holds",
			fmt.Sprintf("%s.%d.%d.%s", address, named.cut.ReadSeq, int64(-9000000000000000000), named.documents)},
		{"its time noon, which does not parse", fmt.Sprintf("%s.%d.noon.%s", address, named.cut.ReadSeq, named.documents)},
		{fmt.Sprintf("its seq %d, past the store's newest, %d", past, seq),
			fmt.Sprintf("%s.%d.%d.%s", address, past, named.cut.At.UnixMicro(), named.documents)},
	} {
		response := treeResponse(t, small, key, treeCursorTarget("", refused.cursor), "alice", false)
		if response.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, response).Code != "INVALID_QUERY" {
			t.Errorf("c-tree-read-bound: the cursor %q of %s, the first page's with %s, answers status %d %.300s, want 400 INVALID_QUERY: it names no cut of the store",
				refused.cursor, key, refused.what, response.Code, response.Body.String())
		}
	}
}

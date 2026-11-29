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
// documents changed since its first page is refused 409 TREE_CURSOR_STALE, a cursor whose digest
// of the documents is not lowercase hex 400 INVALID_QUERY, and a cursor that names no cut, as a
// server of the release before wrote it, reads the head. Each case reads an issue of its own,
// which the head projection holds whole (issue_head_marks), on a test server whose pages end at
// the node the case names.
func TestALaterPageOfATreeCursorReadsTheSeqTheFirstPageRead(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	whole, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour})
	createReferenceAPIProject(t, handler, "PSEQ")
	pageSeqMovedNode(t, handler, whole, database)
	pageSeqLaterComment(t, handler, whole, database)
	pageSeqChangedDocuments(t, handler, whole, database)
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
	shape := treeRead(t, whole, key, "", "alice", false)
	cursorAt := shape.index(refs.BlockNodeKind, r2)
	if shape.Cursor != nil || cursorAt < 1 {
		t.Fatalf("the tree of %s reads as %v (cursor %v), want r2 after the issue's node on one page: this case proves nothing", key, shape.addresses(), orNull(shape.Cursor))
	}
	small, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour, issueTreePageSize: cursorAt})
	first := treeRead(t, small, key, "", "alice", false)
	named, parsed := parseTreeCursor(*orFatal(t, "the first page of "+key, first.Cursor))
	if !parsed || named.documents == "" {
		t.Errorf("c-tree-read-bound: the first page of %s answers the cursor %q, which names no digest of the documents (parsed %t)", key, *first.Cursor, parsed)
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
	pages := []treeAnswer{first}
	for cursor := *first.Cursor; ; {
		if len(pages) == 50 {
			t.Fatalf("the tree of %s still answers a cursor after %d pages", key, len(pages))
		}
		page := treeRead(t, handler, key, treeCursorTarget("", cursor), "alice", false)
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

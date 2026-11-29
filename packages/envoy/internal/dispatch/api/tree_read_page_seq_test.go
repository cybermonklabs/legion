package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pageSeqSpec gives the issue six requirements, each a node of the read with no view.
const pageSeqSpec = ":::requirement{#r1}\nA tree read reads each of its pages at one seq of the store.\n:::\n\n" +
	":::requirement{#r2}\nThe first page records the seq it read at.\n:::\n\n" +
	":::requirement{#r3}\nIts cursor carries that seq.\n:::\n\n" +
	":::requirement{#r4}\nEach later page reads the store at that seq.\n:::\n\n" +
	":::requirement{#r5}\nRemaining counts the nodes after a page at that seq.\n:::\n\n" +
	":::requirement{#r6}\nA cursor that names no seq reads the head.\n:::\n"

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

// TestALaterPageOfATreeCursorReadsTheSeqTheFirstPageRead holds the paged tree read to one walk
// (R8): the first page of a read of the head records the seq of the store it read at, its cursor
// carries that seq, and each later page reads the store at that seq, so a node a write moves
// between the first page and the second is answered once, at its place as of the first page, and
// the pages answer the first page's nodes and its remaining, each node once.
//
// alice creates an issue of the requirements r1 to r6, which the head projection holds whole
// (issue_head_marks), so its first page reads the issue's head rows. A server whose pages end
// right before r2 reads the first page: the issue's node and r1 with every node under it, and a
// cursor at r2 that names the seq the page read. alice then moves r6, which stands on the last
// page, under r1, before that cursor. Followed to the end, the cursor answers r6 once, on a later
// page, under the parent and at the placement_seq it held when the first page was read; the pages
// answer the nodes the read answered as one page at the first page's seq, in that order, each once;
// each page's remaining is the nodes the pages after it answer, so the first page's nodes and its
// remaining are every node the pages answer; and each later page's cursor names the first page's
// seq. A cursor that names no seq, as a server of the release before wrote it, reads the head: the
// read from r2 on answers the nodes the read of the head answers from r2 on, without r6.
func TestALaterPageOfATreeCursorReadsTheSeqTheFirstPageRead(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	whole, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour})
	createReferenceAPIProject(t, handler, "PSEQ")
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
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from issue_head_marks where issue_key = $1)`, key).Scan(&marked); err != nil || !marked {
		t.Fatalf("the head projection holds %s whole: %t (%v), want it held, so the first page reads the head rows: this case proves nothing", key, marked, err)
	}

	// The small server's pages end right before r2: the first holds the issue's node and r1 with
	// every node under it.
	small, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour, issueTreePageSize: cursorAt})
	var first, asOne treeAnswer
	seq := pageSeqStable(t, database, "the first page of the tree of "+key, func() {
		first = treeRead(t, small, key, "", "alice", false)
		asOne = treeRead(t, whole, key, "", "alice", false)
	})
	if first.Cursor == nil || first.Remaining == nil {
		t.Fatalf("the first page of %s answers %v with the cursor %v and remaining %v, want a cursor and remaining", key, first.addresses(), orNull(first.Cursor), orNull(first.Remaining))
	}
	named, carried, parsed := parseTreeCursor(*first.Cursor)
	if !parsed || named != (refs.Target{Kind: refs.BlockNodeKind, ID: r2}) || carried != seq {
		t.Errorf("c-tree-read-bound: the first page of %s answers the cursor %q, naming %s:%s at seq %d (parsed %t), want r2 %s at seq %d, the seq of the store the page read",
			key, *first.Cursor, named.Kind, named.ID, carried, parsed, r2, seq)
	}
	if got := len(first.Nodes) + *first.Remaining; got != len(asOne.Nodes) {
		t.Errorf("the first page of %s answers %d nodes and remaining %d, %d in all, want the %d nodes of the read as one page at seq %d",
			key, len(first.Nodes), *first.Remaining, got, len(asOne.Nodes), seq)
	}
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

	pages := []treeAnswer{first}
	for cursor := *first.Cursor; ; {
		if len(pages) == 50 {
			t.Fatalf("the tree of %s still answers a cursor after %d pages of %d nodes", key, len(pages), cursorAt)
		}
		page := treeRead(t, small, key, treeCursorTarget("", cursor), "alice", false)
		pages = append(pages, page)
		if page.Cursor == nil {
			break
		}
		if _, carried, _ := parseTreeCursor(*page.Cursor); carried != seq {
			t.Errorf("c-tree-read-bound: page %d of %s answers the cursor %q, at seq %d, want the seq %d the first page read", len(pages), key, *page.Cursor, carried, seq)
		}
		cursor = *page.Cursor
	}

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
			t.Errorf("c-tree-read-bound: page %d of %s answers remaining %v, want %d, the nodes the pages after it answer at seq %d", index+1, key, orNull(page.Remaining), after, seq)
		}
	}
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
	for target, held := range on {
		if len(held) > 1 && target != moved {
			t.Errorf("c-tree-read-bound: the read of %s answers %s:%s on pages %v, want it once", key, target.Kind, target.ID, held)
		}
	}
	if want := asOne.addresses(); !slices.Equal(answered, want) {
		t.Errorf("c-tree-read-bound: the %d pages of %s answer %v, want %v, the read as one page at seq %d, in its order", len(pages), key, answered, want, seq)
	}
	if want := len(first.Nodes) + *first.Remaining; len(answered) != want {
		t.Errorf("c-tree-read-bound: the %d pages of %s answer %d nodes, want %d, the first page's %d and its remaining %d",
			len(pages), key, len(answered), want, len(first.Nodes), *first.Remaining)
	}
	t.Logf("c-tree-read-bound: %d pages of %s read at seq %d after a move to seq %d answer %d nodes, the first page's %d and its remaining %d; r6 on page(s) %v",
		len(pages), key, seq, head, len(answered), len(first.Nodes), *first.Remaining, on[moved])

	// The cursor of the release before names no seq, and its page reads the head.
	if legacyStatus != http.StatusOK {
		t.Errorf("c-tree-read-bound: the cursor %q of %s, which names r2 and no seq, as a server of the release before wrote it, answers status %d, want 200 at the head",
			legacy, key, legacyStatus)
	} else if want := atHead.addresses()[atHead.index(refs.BlockNodeKind, r2):]; !slices.Equal(fromLegacy.addresses(), want) || fromLegacy.Cursor != nil {
		t.Errorf("c-tree-read-bound: the cursor %q of %s, which names r2 and no seq, answers %v (cursor %v), want %v, the read of the head at seq %d from r2 on",
			legacy, key, fromLegacy.addresses(), orNull(fromLegacy.Cursor), want, head)
	}
}

// orNull is an optional member as a failure prints it: its value, or null.
func orNull[T any](value *T) any {
	if value == nil {
		return "null"
	}
	return *value
}

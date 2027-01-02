package main

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func editsSetup(t *testing.T, replicas int, times float64, sizes map[string]int64, closed []string, items ...mixItem) *mixSetup {
	t.Helper()
	pool := newMixTargetPool(true, nil)
	for _, id := range sortedKeys(sizes) {
		if slices.Contains(closed, id) {
			continue
		}
		for k := range replicas {
			pool.hold(mixTarget{id: copyReplicaID(id, k), source: id, replica: k})
		}
	}
	route, path := itemsRoute(mixDocumentEditRoute, items...), mountPath(mixDocumentEditRoute)
	s := &mixSetup{opt: mixReplayOptions{rngSeed: 7, items: itemsOf(t, route)}, copy: copyRecord{Multiple: replicas},
		pools: mixPools{targets: map[string]*mixTargetPool{mixDocumentEditRoute: pool}, editSizes: sizes, read: true},
		entries: []*mixEntry{{Name: mixDocumentEditRoute, Method: http.MethodPost, Route: path, Kind: kindWrite, total: times * float64(route.Requests) / 3600,
			source: &mixRoute{Method: http.MethodPost, Route: path}}}}
	s.planItems()
	if s.editSpread == nil {
		t.Fatalf("the edits keep the mix's own draw: %+v", s.itemDraws)
	}
	s.edits = s.newEditWalks("")
	return s
}

func drawEdits(s *mixSetup, n int) map[string]int64 {
	d, r := &mixDrawer{s: s}, rand.New(rand.NewPCG(3, 17))
	for range n {
		d.drawEdit(r)
	}
	return d.editUse.uses
}

func TestADocumentTakesNoMoreEditsThanInItsHour(t *testing.T) {
	t.Parallel()
	sizes := map[string]int64{"large": 300_000, "large-a": 290_000, "large-b": 310_000, "large-c": 320_000,
		"middle-a": 150_000, "middle-b": 140_000, "middle-c": 130_000, "middle-d": 120_000,
		"small": 1000, "small-a": 900, "small-b": 1100, "small-c": 1200, "little-a": 5000, "little-b": 6000, "little-c": 7000, "little-d": 8000}
	items := []mixItem{itemOf(30, 0, "large"), itemOf(10, 0, "small")}
	limits := map[bool]int64{true: 30, false: 10}

	s := editsSetup(t, 1, 4, sizes, nil, items...)
	if early := drawEdits(s, 40); early["large"] > 10 {
		t.Errorf("at 4 times the edits, the first quarter of an hour gives the large document %d edits, want its 30 over the whole hour", early["large"])
	}
	uses := drawEdits(s, 240)
	for _, id := range []string{"large", "large-a", "large-b", "large-c", "small", "small-a", "small-b", "small-c"} {
		if want := limits[sizes[id] > 10_000]; uses[id] != want {
			t.Errorf("of more edits than the hour's, %s of %d bytes takes %d, want its item's %d", id, sizes[id], uses[id], want)
		}
	}
	for _, id := range sortedKeys(uses) {
		if limit := limits[sizes[id] > 10_000]; uses[id] > limit {
			t.Errorf("%s of %d bytes takes %d edits, more than its item's %d", id, sizes[id], uses[id], limit)
		}
	}
	if over := s.edits.counts().Items.OverLimit; over != 0 {
		t.Errorf("the record names %d edits over the limit, want none while another document is free", over)
	}

	uses = drawEdits(editsSetup(t, 10, 10, sizes, nil, items...), 200)
	if own := uses["large"] + uses["small"]; own != 200 {
		t.Errorf("at 10 times the edits on 10 replicas, %d of 200 edits go to the item's own document, want each: %v", own, uses)
	}

	alone := editsSetup(t, 1, 4, map[string]int64{"large": 300_000}, nil, items[0])
	drawEdits(alone, 35)
	if over := alone.edits.counts().Items.OverLimit; over != 5 {
		t.Errorf("with no other document, the record names %d of 35 edits over the limit of 30, want 5", over)
	}
}

func TestAnEditOfAnItemThatTakesNoneGoesToADocumentOfItsSize(t *testing.T) {
	t.Parallel()
	sizes := map[string]int64{"closed": 80_000, "near": 82_000, "far": 10_000, "own": 500}
	s := editsSetup(t, 1, 1, sizes, []string{"closed"}, itemOf(6, 0, "closed"), itemOf(3, 0, "own"))
	if uses := drawEdits(s, 5); uses["near"] == 0 || uses["near"]+uses["own"] != 5 {
		t.Errorf("the edits of a document that takes none and of another go to %v, want the one nearest in size and the other itself", uses)
	}
	if got, want := itemDrawOf(t, s, mixDocumentEditRoute), (routeItemDraw{Method: http.MethodPost, Route: mountPath(mixDocumentEditRoute), Items: 2, StandInItems: 1, Requests: 9, StandInRequests: 6}); got != want {
		t.Errorf("the run records the draw as %+v, want %+v", got, want)
	}

	items := []mixItem{itemOf(90, 0, "near"), itemOf(10, 0, "own")}
	for i := range 1000 {
		items = append(items, itemOf(1, 0, fmt.Sprintf("gone-%d", i)))
	}
	large := 0
	for _, bytes := range editsSetup(t, 1, 1, sizes, nil, items...).editSpread.bytes[2:] {
		if bytes == sizes["near"] {
			large++
		}
	}
	if large < 850 || large > 950 {
		t.Errorf("%d of 1,000 documents that the copy lacks stand for the size of the one with 90%% of the held edits", large)
	}
}

func TestAnEditThatItsDocumentCannotTakeKeepsItsSize(t *testing.T) {
	t.Parallel()
	s := editsSetup(t, 2, 2, map[string]int64{"large": 300_000, "large-a": 280_000, "small": 900, "small-a": 800}, nil, itemOf(10, 0, "large"))
	failed := copyReplicaID("large", 1)
	s.edits.takesNoEdit(failed, mixEditUnchanged)
	var moved []string
	for range 3 {
		other, ok := s.edits.another(failed)
		if !ok {
			t.Fatalf("after %q no document takes the edit", moved)
		}
		moved = append(moved, s.edits.places[other].source)
	}
	if want := []string{"large-a", "large-a", "small"}; !slices.Equal(moved, want) {
		t.Errorf("the edits that a document of 300,000 bytes cannot take move to %q, want the replicas of the nearest in size first: %q", moved, want)
	}
	if uses := drawEdits(s, 4); uses["large-a"] != 4 {
		t.Errorf("once a replica of a document took no edit, its next edits are drawn for %v, want the nearest in size", uses)
	}
}

func TestTheRecordCountsTheSentEditsByTheirOperations(t *testing.T) {
	t.Parallel()
	var c mixEditOperationCounts
	for _, operations := range []int{1, 2, 5, 6, 19, 20, 40} {
		c.add(operations)
	}
	if got, want := c.counts(), (mixEditOperations{One: 1, TwoToFive: 2, SixToNineteen: 2, TwentyOrMore: 2}); got != want {
		t.Errorf("edits of 1, 2, 5, 6, 19, 20 and 40 operations count as %+v, want %+v", got, want)
	}
}

func TestTheFilesEditsLandOnDocumentsOfTheirSize(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	paragraph := strings.TrimSpace(strings.Repeat("The queue holds each message until a worker takes it. ", 20))
	written := func(issue string, lanes, paragraphs int) string {
		var lines strings.Builder
		var ops []map[string]any
		for i := range lanes {
			fmt.Fprintf(&lines, "Lane %02d reads the queue.\n\n", i+1)
			ops = append(ops, map[string]any{"op": "replace", "find": fmt.Sprintf("Lane %02d reads", i+1), "with": fmt.Sprintf("Lane %02d drains", i+1)})
		}
		for i := range paragraphs {
			fmt.Fprintf(&lines, "Part %03d. %s\n\n", i+1, paragraph)
		}
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", "", map[string]any{"name": "lanes.md",
			"content": "# Lanes\n\n" + lines.String(), "actor": map[string]any{"kind": "session", "id": "ses-writer"}})
		id := c.document(t, issue, "lanes.md")
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", "alice", map[string]any{"ops": ops})
		return id
	}
	large, medium := written("ED-2", 25, 200), written("ED-3", 1, 5)
	if _, text := newestVersion(t, c.database.Pool, large); len(text) <= mixLargeDocument {
		t.Fatalf("UNKNOWN: the large document holds %d bytes, want more than %d", len(text), mixLargeDocument)
	}
	c.exec(t, `update artifact_versions set created_at = $2 where artifact_id = $1::uuid`, c.specOf(t, "ED-1"), itemsTestHour.Add(time.Hour))

	drawer := func(statuses map[string]float64, items ...mixItem) (*mixRun, *mixDrawer) {
		doc := itemsMix(mixDocumentEditRoute)
		doc.Routes[0].Statuses = statuses
		doc.Routes[0].Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: 1}}
		return c.drawerWith(t, itemsOptions(itemsOf(t, itemsRoute(mixDocumentEditRoute, items...))), doc,
			copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}})
	}
	land := func(edits int, items ...mixItem) (map[string]int, mixEditCounts) {
		mr, d := drawer(landing, items...)
		r, sent := rand.New(rand.NewPCG(5, 7)), map[string]int{}
		for i := range edits {
			req, drawn := d.draw(r)
			if !drawn {
				t.Fatalf("edit %d drew no document", i+1)
			}
			if status := c.send(t, mr, req); status/100 != 2 {
				t.Fatalf("edit %d was answered %d", i+1, status)
			}
			sent[pathID(mountPath(mixDocumentEditRoute), req.path)]++
		}
		return sent, d.s.edits.counts()
	}

	sent, counts := land(8, itemOf(1800, 0, large), itemOf(1800, 0, medium))
	if sent[large]+sent[medium] != 8 || sent[large] == 0 || sent[medium] == 0 {
		t.Errorf("at the hour's own edits they went to %v, want the two documents %s and %s", sent, large, medium)
	}
	if want := (mixEditOperations{One: int64(sent[medium]), TwentyOrMore: int64(sent[large])}); counts.Operations != want {
		t.Errorf("edits of 25 changes in the large document and of one in the other count as %+v, want %+v", counts.Operations, want)
	}
	if want := (mixEditItems{Edits: 8, OwnDocumentShare: 1, LargeBytes: mixLargeDocument, LargeDocumentShare: float64(sent[large]) / 8}); counts.Items == nil || *counts.Items != want {
		t.Errorf("the record of the edits is %+v, want %+v", counts.Items, want)
	}

	sent, counts = land(4, itemOf(1800, 0, large))
	if sent[large] != 2 || sent[medium] != 2 {
		t.Errorf("at twice the hour's edits of %s they went to %v, want half to the document nearest in size, %s", large, sent, medium)
	}
	if want := (mixEditItems{Edits: 4, OwnDocumentShare: 0.5, OtherDocumentShare: 0.5, LargeBytes: mixLargeDocument, LargeDocumentShare: 0.5}); counts.Items == nil || *counts.Items != want {
		t.Errorf("the record of the edits is %+v, want %+v", counts.Items, want)
	}

	_, d := drawer(map[string]float64{"2xx": 1, "4xx": 1}, itemOf(3600, 0, large))
	r, refused := rand.New(rand.NewPCG(5, 7)), 0
	for i := range 40 {
		req, drawn := d.draw(r)
		if !drawn || pathID(mountPath(mixDocumentEditRoute), req.path) != large {
			t.Fatalf("edit %d goes to %s (drawn %t), want the item's document %s", i+1, req.path, drawn, large)
		}
		if req.body.(*mixEdit).refused {
			refused++
		}
	}
	if refused == 0 {
		t.Fatal("UNKNOWN: none of 40 edits is one that the server refuses")
	}
}

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"
)

// TestMixRecordReadsTheDocSocketOpenCountCapturedBeforeCancel: the mix record's doc_sockets.open is
// the count execute captured before cancel (mr.docs.Open), not the live atomic, which every socket
// has decremented to 0 by the time the record is built. Seen failing first: record read
// mr.docOpen.Load(), so doc_sockets.open was the post-cancel value.
func TestMixRecordReadsTheDocSocketOpenCountCapturedBeforeCancel(t *testing.T) {
	mr := &mixRun{setup: &mixSetup{}, counts: map[string]*mixEntryCounts{}, writes: newCollector[mixWrite](1)}
	mr.docOpen.Store(5) // the live atomic; a real run's would be 0 here, after cancel
	mr.docs.Open = 3    // the count execute captured before cancel, while the sockets were open
	rec := mr.record(nil, nil, nil, mixSocketCounts{})
	if rec.DocSockets.Open != 3 {
		t.Errorf("doc_sockets.open = %d, want the count captured before cancel (3), not the live atomic", rec.DocSockets.Open)
	}
}

// TestMixRecordCountsTheSearchAnswersThatFoundAnItem: each entry of the search family counts its 2xx
// answers in the window that list their items, as an array or an object's results or items, those
// that list at least one, and those that list none at all; an answer outside 2xx or outside the
// window, and any answer of another family, counts for none.
func TestMixRecordCountsTheSearchAnswersThatFoundAnItem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path.Base(r.URL.Path) {
		case "hit":
			_, _ = io.WriteString(w, `{"results":[{"key":"A-1"}],"total":1}`)
		case "none":
			_, _ = io.WriteString(w, `{"results":[],"total":0}`)
		case "v2":
			_, _ = io.WriteString(w, `{"items":[{"key":"A-2"}]}`)
		case "related":
			_, _ = io.WriteString(w, `[{"key":"A-3"},{"key":"A-4"}]`)
		case "empty-related":
			_, _ = io.WriteString(w, `[]`)
		case "unlisted":
			_, _ = io.WriteString(w, `{"busy":true}`)
		case "fault":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"results":[{"key":"A-5"}]}`)
		default:
			_, _ = io.WriteString(w, `{"results":[{"key":"A-6"}]}`)
		}
	}))
	defer srv.Close()
	search := &mixEntry{Name: "GET /api/v1/search", Method: "GET", Route: "/api/v1/search", Family: familySearch, source: &mixRoute{}}
	issue := &mixEntry{Name: "GET /api/v1/issues/{key}", Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, source: &mixRoute{}}
	mr := newMixRun(&mixSetup{entries: []*mixEntry{search, issue}}, newLogger("test", io.Discard))
	a := newAPI(srv.URL, "", 4)
	recs := newCollector[reqRec](64)
	for _, c := range []struct {
		entry  *mixEntry
		answer string
		in     bool
	}{
		{search, "hit", true}, {search, "hit", true}, {search, "none", true}, {search, "v2", true}, {search, "related", true},
		{search, "empty-related", true}, {search, "unlisted", true}, {search, "fault", true}, {search, "hit", false},
		{issue, "issue", true},
	} {
		mr.send(context.Background(), a, mixRequest{entry: c.entry, method: "GET", path: "/answers/" + c.answer}, c.in, recs)
	}
	rec := mr.record(recs.snapshot(), nil, nil, mixSocketCounts{})
	got := map[string][3]int64{}
	for _, e := range rec.Entries {
		got[e.Name] = [3]int64{e.SearchAnswers, e.SearchFound, e.SearchUnlisted}
	}
	if want := [3]int64{6, 4, 1}; got[search.Name] != want {
		t.Errorf("the search entry counts %v answers, found and unlisted, want %v", got[search.Name], want)
	}
	if want := [3]int64{}; got[issue.Name] != want {
		t.Errorf("the issue read counts %v search answers, want none", got[issue.Name])
	}
}

// TestDocRoomsDrawOnlyIdsTheCopyHolds: at multiple 3 every room docRooms draws is an id the copy
// holds. A room drawn from the copy's uuid pool is already a replica id and must be sent as drawn;
// only a source (production) id of the hole's top is mapped to one of its replicas. Seen failing
// first: docRooms ran copyReplicaID on every draw, so a pool id was mapped again to an id no row
// holds.
func TestDocRoomsDrawOnlyIdsTheCopyHolds(t *testing.T) {
	s := mixTestSetup(t, mixReplayOptions{})
	s.copy.Multiple = 3
	valid := map[string]bool{}
	for _, id := range s.pools.ids["artifacts"] {
		valid[id] = true
	}
	for _, route := range s.doc.Routes {
		if route.Route != "/ws/doc/{room}" {
			continue
		}
		for _, k := range route.Keys {
			if k.Hole != "room" {
				continue
			}
			for _, tk := range k.Top {
				for r := range s.copy.Multiple {
					valid[copyReplicaID(tk.Key, r)] = true
				}
			}
		}
	}
	for _, room := range s.docRooms(5000) {
		if !valid[room] {
			t.Fatalf("docRooms drew %s, which the copy does not hold", room)
		}
	}
}

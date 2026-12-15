package api

// sight_counts_test.go holds the counts and the priorities a row carries to a caller that does not
// see every row: a child's counts of its subtree count the issues the caller reaches through issues
// of the projects it sees, and a priority an issue takes from an issue the caller does not see is
// none to it, in every row that carries one and in the listing's priority filter.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sightCountsSeed is what seedSightCounts files beside the fixture. top is a SEEN issue above
// SEEN's issue. underP0 is a SEEN issue with no priority of its own whose parent, hiddenP0, is a
// HIDDEN issue at priority 0; card is underP0's SEEN child, the one card of underP0's map; ask is a
// session's ask on underP0, which is assigned to sightOutsider; and thread is sightOutsider's
// comment on underP0, which alice replied to.
type sightCountsSeed struct {
	top                                  string
	hiddenP0, underP0, card, ask, thread string
}

// seedSightCounts files, before HIDDEN turns private, top above SEEN's issue, whose children are
// then HIDDEN's child (the fixture's hiddenChild) and a SEEN child; under HIDDEN's child a SEEN
// issue, which the walk reaches only through HIDDEN's, and a HIDDEN grandchild, done, filed and
// closed last of the tree so the newest write of SEEN's issue's subtree is HIDDEN's; and the rows
// sightCountsSeed names.
func seedSightCounts(t *testing.T, rig *brokerTokenRig, f *sightFixture) sightCountsSeed {
	t.Helper()
	file := func(project, title string, fields map[string]any) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
	}
	patch := func(key string, body map[string]any) {
		t.Helper()
		if patched := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, body); patched.Code != http.StatusOK {
			t.Fatalf("PATCH %s %v: %d %s", key, body, patched.Code, patched.Body.String())
		}
	}
	seedMember(t, rig.database, rig.deps, sightOutsider, "full", "")
	var seed sightCountsSeed
	seed.top = file(sightSeen, "A SEEN root above SEEN's issue", nil)
	patch(f.seen.issue, map[string]any{"parent": seed.top})
	file(sightSeen, "SEEN's own child of SEEN's issue", map[string]any{"parent": f.seen.issue})
	file(sightSeen, "A SEEN issue under HIDDEN's child", map[string]any{"parent": f.hiddenChild})
	grandchild := file(sightHidden, "HIDDEN's grandchild of SEEN's issue", map[string]any{"parent": f.hiddenChild})
	patch(grandchild, map[string]any{"status": "done"})

	seed.hiddenP0 = file(sightHidden, "HIDDEN's issue at priority 0", map[string]any{"priority": 0})
	seed.underP0 = file(sightSeen, "SEEN's issue under HIDDEN's priority 0", map[string]any{"parent": seed.hiddenP0})
	seed.card = file(sightSeen, "SEEN's card under HIDDEN's priority 0", map[string]any{"parent": seed.underP0})
	patch(seed.underP0, map[string]any{"assignee": sightOutsider})
	seed.ask = createSessionAsk(t, rig.handler, seed.underP0, "Which way for the work under HIDDEN's priority?")
	seed.thread = seededRowID(t, sightOutsider+"'s comment on SEEN's issue under HIDDEN's priority", http.StatusCreated,
		dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+seed.underP0+"/comments",
			map[string]any{"body": "A remark under HIDDEN's priority."}, sightOutsider))
	seededRowID(t, "alice's reply to "+sightOutsider+"'s comment", http.StatusCreated,
		dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+seed.thread+"/reply",
			map[string]any{"body": "Alice answers the remark."}, "alice"))
	return seed
}

// sightChildrenRead is the children an issue's read answers, at either version.
type sightChildrenRead struct {
	Children []model.IssueChild `json:"children"`
}

// sightPriorityRow is a row of any read that carries the priority its issue resolves to and the
// issue it comes from: an issue's read or a listing row (key), a map's card (key), an Inbox row
// (id) and a thread (thread_id).
type sightPriorityRow struct {
	Key              string  `json:"key"`
	ID               string  `json:"id"`
	ThreadID         string  `json:"thread_id"`
	ResolvedPriority *int    `json:"resolved_priority"`
	PriorityFrom     *string `json:"priority_from"`
}

// rowNamed is the row of rows that name names, by its key, its id or its thread.
func rowNamed(rows []sightPriorityRow, name string) (sightPriorityRow, bool) {
	for _, row := range rows {
		if row.Key == name || row.ID == name || row.ThreadID == name {
			return row, true
		}
	}
	return sightPriorityRow{}, false
}

// priorityText is a resolved priority and the issue it comes from as a message names them.
func priorityText(resolved *int, from *string) string {
	text := "resolved_priority null"
	if resolved != nil {
		text = fmt.Sprintf("resolved_priority %d", *resolved)
	}
	if from == nil {
		return text + ", priority_from null"
	}
	return text + ", priority_from " + *from
}

// TestACountOrAPriorityOfAHiddenIssueIsNoneToAViewerWhoDoesNotSeeIt: on the fixture with
// seedSightCounts' issues, sightOutsider reads top's children at both versions while HIDDEN is
// private: SEEN's issue counts itself and its SEEN child alone, 2 issues and none done, and its
// newest write is older than once HIDDEN is public, when it counts HIDDEN's child, HIDDEN's done
// grandchild and the SEEN issue under HIDDEN's child too, 5 issues and 1 done. underP0 resolves no
// priority and names no issue it comes from in its read at both versions, its rows of the listing
// at both versions and of SEEN's issues, its card on underP0's map, its ask in the Inbox and
// sightOutsider's thread on it, and the listing at both versions lists it under priority none and
// not under 0; once HIDDEN is public each resolves 0 from hiddenP0, and the listing lists it under 0
// and not under none.
func TestACountOrAPriorityOfAHiddenIssueIsNoneToAViewerWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	var seed sightCountsSeed
	f := sightFixtureOn(t, rig, func(f *sightFixture) { seed = seedSightCounts(t, rig, f) })
	read := func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, sightOutsider)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, sightOutsider, answer.Code, answer.Body.String())
		}
		return answer
	}
	listed := func(t *testing.T, path string) []sightPriorityRow {
		t.Helper()
		answer := read(t, path)
		if strings.HasPrefix(path, "/api/v2/") {
			return decodeBody[page[sightPriorityRow]](t, answer).Items
		}
		return decodeBody[[]sightPriorityRow](t, answer)
	}

	childrenReads := []string{"/api/v1/issues/" + seed.top, "/api/v2/issues/" + seed.top + "?include=children"}
	privateActiveAt := map[string]time.Time{}
	counts := func(t *testing.T, public bool) {
		t.Helper()
		total, done := 2, 0
		if public {
			total, done = 5, 1
		}
		for _, path := range childrenReads {
			var child *model.IssueChild
			for _, each := range decodeBody[sightChildrenRead](t, read(t, path)).Children {
				if each.Key == f.seen.issue {
					child = &each
				}
			}
			if child == nil {
				t.Errorf("GET %s as %s names no child %s", path, sightOutsider, f.seen.issue)
				continue
			}
			if child.SubtreeTotal != total || child.SubtreeDone != done {
				t.Errorf("GET %s as %s (HIDDEN public: %t): %s counts %d issues, %d done; want %d, %d done",
					path, sightOutsider, public, f.seen.issue, child.SubtreeTotal, child.SubtreeDone, total, done)
			}
			if !public {
				privateActiveAt[path] = child.ActiveAt
			} else if at := privateActiveAt[path]; !at.Before(child.ActiveAt) {
				t.Errorf("GET %s as %s: %s's newest write is %s while HIDDEN is private and %s once public; want it older while private",
					path, sightOutsider, f.seen.issue, at, child.ActiveAt)
			}
		}
	}

	priorities := func(t *testing.T, public bool) {
		t.Helper()
		var resolved *int
		var from *string
		if public {
			zero := 0
			resolved, from = &zero, &seed.hiddenP0
		}
		seen := "/api/v1/issues?project=" + sightSeen
		mapRead := decodeBody[struct {
			Lanes []struct {
				Cards []sightPriorityRow `json:"cards"`
			} `json:"lanes"`
		}](t, read(t, "/api/v1/issues/"+seed.underP0+"/map"))
		var cards []sightPriorityRow
		for _, lane := range mapRead.Lanes {
			cards = append(cards, lane.Cards...)
		}
		answers := []struct {
			what string
			rows []sightPriorityRow
			name string
		}{
			{"GET /api/v1/issues/" + seed.underP0, []sightPriorityRow{decodeBody[sightPriorityRow](t, read(t, "/api/v1/issues/"+seed.underP0))}, seed.underP0},
			{"GET /api/v2/issues/" + seed.underP0, []sightPriorityRow{decodeBody[sightPriorityRow](t, read(t, "/api/v2/issues/"+seed.underP0))}, seed.underP0},
			{"GET " + seen, listed(t, seen), seed.underP0},
			{"GET /api/v2/issues?project=" + sightSeen, listed(t, "/api/v2/issues?project="+sightSeen), seed.underP0},
			{"GET /api/v2/projects/" + sightSeen + "/issues", listed(t, "/api/v2/projects/"+sightSeen+"/issues"), seed.underP0},
			{"GET /api/v1/issues/" + seed.underP0 + "/map", cards, seed.card},
			{"GET /api/v1/inbox", decodeBody[[]sightPriorityRow](t, read(t, "/api/v1/inbox")), seed.ask},
			{"GET /api/v1/me/replies", decodeBody[struct {
				Rows []sightPriorityRow `json:"rows"`
			}](t, read(t, "/api/v1/me/replies")).Rows, seed.thread},
		}
		for _, answer := range answers {
			row, found := rowNamed(answer.rows, answer.name)
			if !found {
				t.Errorf("%s as %s answers no row of %s", answer.what, sightOutsider, answer.name)
				continue
			}
			if !intPointersEqual(row.ResolvedPriority, resolved) || !stringPointersEqual(row.PriorityFrom, from) {
				t.Errorf("%s as %s (HIDDEN public: %t): %s carries %s; want %s", answer.what, sightOutsider, public, answer.name,
					priorityText(row.ResolvedPriority, row.PriorityFrom), priorityText(resolved, from))
			}
		}
		for _, list := range []string{seen, "/api/v2/issues?project=" + sightSeen} {
			for level, want := range map[string]bool{"0": public, "none": !public} {
				path := list + "&priority=" + level
				if _, found := rowNamed(listed(t, path), seed.underP0); found != want {
					t.Errorf("GET %s as %s (HIDDEN public: %t) lists %s: %t, want %t", path, sightOutsider, public, seed.underP0, found, want)
				}
			}
		}
	}

	counts(t, false)
	priorities(t, false)
	f.hiddenNoLonger(t)
	counts(t, true)
	priorities(t, true)
}

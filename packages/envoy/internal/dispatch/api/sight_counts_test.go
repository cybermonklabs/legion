package api

// sight_counts_test.go holds the counts and the priorities a row carries to a caller that does not
// see every row: a child's counts of its subtree count the issues the caller reaches through issues
// of the projects it sees, and a priority an issue takes from an issue the caller does not see is
// none to it, in every row that carries one, in the listing's priority filter, in the narrowing of
// Mark all read, in each issue write's answer and in each issue event, and each route that answers
// such a priority says so.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sightCountsSeed is what seedSightCounts files beside the fixture. top is a SEEN issue above
// SEEN's issue. underP0 is a SEEN issue with no priority of its own whose parent, hiddenP0, is a
// HIDDEN issue at priority 0; card is underP0's SEEN child, the one card of underP0's map; ask is a
// session's ask on underP0, which is assigned to sightOutsider; thread is sightOutsider's comment
// on underP0, which alice replied to; and imported is the GitHub issue underP0 links, so an import
// of it is answered underP0.
type sightCountsSeed struct {
	top                                  string
	hiddenP0, underP0, card, ask, thread string
	imported                             string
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
	seed.imported = "example/sight-counts#7"
	patch(seed.underP0, map[string]any{"external_links": []map[string]string{{"url": "https://github.com/example/sight-counts/issues/7"}}})
	seed.ask = createSessionAsk(t, rig.handler, seed.underP0, "Which way for the work under HIDDEN's priority?")
	seed.thread = seededRowID(t, sightOutsider+"'s comment on SEEN's issue under HIDDEN's priority", http.StatusCreated,
		dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+seed.underP0+"/comments",
			map[string]any{"body": "A remark under HIDDEN's priority."}, sightOutsider))
	seededRowID(t, "alice's reply to "+sightOutsider+"'s comment", http.StatusCreated,
		dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+seed.underP0+"/comments",
			map[string]any{"body": "Alice answers the remark.", "reply_to": seed.thread}, "alice"))
	return seed
}

// sightChildrenRead is the children an issue's read answers, at either version.
type sightChildrenRead struct {
	Children []model.IssueChild `json:"children"`
}

// sightPriorityRow is a row of any answer that carries the priority its issue resolves to and the
// issue it comes from: an issue's read, a listing row, a write's answer of an issue and an issue
// event's payload (key), a map's card (key), an Inbox row (id) and a thread (thread_id).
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
// at both versions and of SEEN's issues, its card on underP0's map, its ask in the Inbox,
// sightOutsider's thread on it and the issue events of both its feeds, and the listing at both
// versions lists it under priority none and not under 0. sightOutsider's Mark all read under P0
// leaves its thread on underP0 unread and one under none marks it; a dismissal under P0 leaves the
// thread in the Inbox and one under none takes it out, and a restore under P0 leaves it out and one
// under none puts it back. An import of the GitHub issue underP0 links, at either version, answers
// underP0 resolving none, and a child sightOutsider files under underP0 at either version resolves
// none in the create's answer and in the answer of each write of it that answers the issue: both
// versions' PATCH, claim and release, the status change and its form at /api/v2, and the marked
// status write. Once HIDDEN is public each of these resolves 0 from hiddenP0, the listing lists
// underP0 under 0 and not under none, and the thread, unread again after alice replies, is marked,
// dismissed and restored under P0 and not under none.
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

	// wantPriority is what underP0 and each issue under it resolve to for sightOutsider: none
	// while HIDDEN is private, and 0 from hiddenP0 once it is public.
	wantPriority := func(public bool) (*int, *string) {
		if !public {
			return nil, nil
		}
		zero := 0
		return &zero, &seed.hiddenP0
	}
	carries := func(t *testing.T, what, name string, public bool, row sightPriorityRow) {
		t.Helper()
		resolved, from := wantPriority(public)
		if !intPointersEqual(row.ResolvedPriority, resolved) || !stringPointersEqual(row.PriorityFrom, from) {
			t.Errorf("%s as %s (HIDDEN public: %t): %s carries %s; want %s", what, sightOutsider, public, name,
				priorityText(row.ResolvedPriority, row.PriorityFrom), priorityText(resolved, from))
		}
	}

	priorities := func(t *testing.T, public bool) {
		t.Helper()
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
			carries(t, answer.what, answer.name, public, row)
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

	unread := func(t *testing.T) bool {
		t.Helper()
		_, still := threadMark(t, rig.database, sightOutsider, seed.thread)
		return still
	}
	markAllUnder := func(t *testing.T, priority string) {
		t.Helper()
		markedThrough(t, rig.handler, sightOutsider, databaseNow(t, rig.database.Pool),
			map[string]any{"kind": []string{"reply"}, "priority": []string{priority}})
	}
	marksAll := func(t *testing.T, public bool) {
		t.Helper()
		shown, other := "none", "P0"
		if public {
			shown, other = "P0", "none"
		}
		if !unread(t) {
			t.Fatalf("%s's thread on %s is read before the mark-all (HIDDEN public: %t), so no mark-all can show whether it narrows to it",
				sightOutsider, seed.underP0, public)
		}
		markAllUnder(t, other)
		if !unread(t) {
			t.Errorf("Mark all read under %s as %s (HIDDEN public: %t) marked the thread on %s, which the Inbox shows under %s; want it unread",
				other, sightOutsider, public, seed.underP0, shown)
		}
		markAllUnder(t, shown)
		if unread(t) {
			t.Errorf("Mark all read under %s as %s (HIDDEN public: %t) left the thread on %s unread; want it marked",
				shown, sightOutsider, public, seed.underP0)
		}
	}

	dismissed := func(t *testing.T) bool {
		t.Helper()
		return threadDismissal(t, rig.database, sightOutsider, seed.thread) != nil
	}
	dismissUnder := func(t *testing.T, priority string, restore bool) {
		t.Helper()
		narrowing := map[string]any{"kind": []string{"reply"}, "priority": []string{priority}}
		if restore {
			narrowing["restore"] = true
		}
		dismissThrough(t, rig.handler, sightOutsider, databaseNow(t, rig.database.Pool), narrowing)
	}
	dismissals := func(t *testing.T, public bool) {
		t.Helper()
		shown, other := "none", "P0"
		if public {
			shown, other = "P0", "none"
		}
		if dismissed(t) {
			t.Fatalf("%s's thread on %s is dismissed before the dismissal (HIDDEN public: %t), so no dismissal can show whether it narrows to it",
				sightOutsider, seed.underP0, public)
		}
		dismissUnder(t, other, false)
		if dismissed(t) {
			t.Errorf("a dismissal under %s as %s (HIDDEN public: %t) took the thread on %s, which the Inbox shows under %s, out of the Inbox; want it left in",
				other, sightOutsider, public, seed.underP0, shown)
		}
		dismissUnder(t, shown, false)
		if !dismissed(t) {
			t.Errorf("a dismissal under %s as %s (HIDDEN public: %t) left the thread on %s in the Inbox; want it out, so a restore has it to put back",
				shown, sightOutsider, public, seed.underP0)
			return
		}
		dismissUnder(t, other, true)
		if !dismissed(t) {
			t.Errorf("a restore under %s as %s (HIDDEN public: %t) put back the thread on %s, which the Inbox shows under %s; want it left out",
				other, sightOutsider, public, seed.underP0, shown)
		}
		dismissUnder(t, shown, true)
		if dismissed(t) {
			t.Errorf("a restore under %s as %s (HIDDEN public: %t) left the thread on %s out of the Inbox; want it put back",
				shown, sightOutsider, public, seed.underP0)
		}
	}

	writes := func(t *testing.T, public bool) {
		t.Helper()
		send := func(t *testing.T, method, path string, body any, status int) *httptest.ResponseRecorder {
			t.Helper()
			answer := dispatchRequest(t, rig.handler, method, path, body, sightOutsider)
			if answer.Code != status {
				t.Fatalf("%s %s as %s: %d %s, want %d", method, path, sightOutsider, answer.Code, answer.Body.String(), status)
			}
			return answer
		}
		phase := fmt.Sprintf("while HIDDEN is public: %t", public)
		child := ""
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues"
			answer := send(t, http.MethodPost, path, map[string]any{"project": sightSeen, "external": seed.imported}, http.StatusOK)
			carries(t, "POST "+path+" of "+seed.imported+", which "+seed.underP0+" links,", seed.underP0, public,
				decodeBody[sightPriorityRow](t, answer))
		}
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues"
			created := decodeBody[sightPriorityRow](t, send(t, http.MethodPost, path, map[string]any{
				"project": sightSeen, "title": "SEEN's child of underP0 filed at " + version + " " + phase,
				"parent": seed.underP0, "force": true,
			}, http.StatusCreated))
			carries(t, "POST "+path, created.Key, public, created)
			if child == "" {
				child = created.Key
			}
		}
		issue := "/issues/" + child
		for _, write := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPatch, "/api/v1" + issue, map[string]any{"title": "SEEN's child of underP0 renamed at v1 " + phase}},
			{http.MethodPatch, "/api/v2" + issue, map[string]any{"title": "SEEN's child of underP0 renamed at v2 " + phase}},
			{http.MethodPost, "/api/v1" + issue + "/claim", map[string]any{}},
			{http.MethodDelete, "/api/v1" + issue + "/claim", nil},
			{http.MethodPut, "/api/v2" + issue + "/claim", map[string]any{}},
			{http.MethodDelete, "/api/v2" + issue + "/claim", nil},
		} {
			answer := send(t, write.method, write.path, write.body, http.StatusOK)
			carries(t, write.method+" "+write.path, child, public, decodeBody[sightPriorityRow](t, answer))
		}
		for _, write := range []struct {
			method, path string
			body         map[string]any
		}{
			{http.MethodPost, "/api/v1" + issue + "/status-change", map[string]any{"status": "todo"}},
			{http.MethodPatch, "/api/v2" + issue, map[string]any{"status": "in_progress", "include_children": true}},
		} {
			what := write.method + " " + write.path
			answer := decodeBody[struct {
				Issue   sightPriorityRow `json:"issue"`
				Changed []struct {
					Issue *sightPriorityRow `json:"issue"`
				} `json:"changed"`
			}](t, send(t, write.method, write.path, write.body, http.StatusOK))
			carries(t, what, child, public, answer.Issue)
			if len(answer.Changed) == 0 {
				t.Errorf("%s as %s (HIDDEN public: %t) answers no changed issue; want the one it names", what, sightOutsider, public)
			}
			for _, entry := range answer.Changed {
				if entry.Issue == nil {
					t.Errorf("%s as %s (HIDDEN public: %t) answers a changed entry with no issue", what, sightOutsider, public)
					continue
				}
				carries(t, what+", its changed entry,", entry.Issue.Key, public, *entry.Issue)
			}
		}
		sequence := decodeBody[struct {
			LastSeq int `json:"last_seq"`
		}](t, read(t, "/api/v1"+issue)).LastSeq
		path := "/api/v2" + issue + "/status-writes"
		answer := send(t, http.MethodPost, path, map[string]any{
			"status": "testing", "expected_sequence": sequence, "write_id": uuid.NewString(),
		}, http.StatusOK)
		carries(t, "POST "+path, child, public, decodeBody[sightPriorityRow](t, answer))
	}

	type sightEvent struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	eventPriorities := func(t *testing.T, public bool) {
		t.Helper()
		v1, v2 := "/api/v1/issues/"+seed.underP0+"/events", "/api/v2/issues/"+seed.underP0+"/events"
		feeds := map[string][]sightEvent{
			v1: decodeBody[[]sightEvent](t, read(t, v1)),
			v2: decodeBody[page[sightEvent]](t, read(t, v2)).Items,
		}
		for path, feed := range feeds {
			carried := 0
			for _, event := range feed {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(event.Payload, &fields); err != nil {
					continue
				}
				if _, held := fields["resolved_priority"]; !held {
					continue
				}
				carried++
				var row sightPriorityRow
				if err := json.Unmarshal(event.Payload, &row); err != nil {
					t.Fatalf("decode the %s payload GET %s answers: %v", event.Type, path, err)
				}
				carries(t, "the "+event.Type+" event GET "+path+" answers", seed.underP0, public, row)
			}
			if carried == 0 {
				t.Errorf("GET %s as %s (HIDDEN public: %t) answers no event that carries resolved_priority, so this check reads nothing",
					path, sightOutsider, public)
			}
		}
	}

	counts(t, false)
	priorities(t, false)
	marksAll(t, false)
	dismissals(t, false)
	writes(t, false)
	eventPriorities(t, false)
	f.hiddenNoLonger(t)
	seededRowID(t, "alice's second reply to "+sightOutsider+"'s comment", http.StatusCreated,
		dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+seed.underP0+"/comments",
			map[string]any{"body": "Alice answers the remark again.", "reply_to": seed.thread}, "alice"))
	counts(t, true)
	priorities(t, true)
	marksAll(t, true)
	dismissals(t, true)
	writes(t, true)
	eventPriorities(t, true)
}

// TestEachRouteThatHoldsAPriorityToItsCallerSaysSo: each route whose answer or narrowing holds
// resolved_priority and priority_from to its caller, each of them a row the test above reads or
// writes, says in its description that a priority from an issue the caller does not see reads as
// null (hiddenPriorityText), which the OpenAPI document then says too.
func TestEachRouteThatHoldsAPriorityToItsCallerSaysSo(t *testing.T) {
	t.Parallel()
	described := map[string]string{}
	for _, route := range (&server{}).routes() {
		described[route.Method+" "+route.Pattern] = route.Description
	}
	for _, name := range []string{
		"GET /api/v1/issues", "POST /api/v1/issues", "GET /api/v1/issues/{key}", "PATCH /api/v1/issues/{key}",
		"GET /api/v1/issues/{key}/map", "POST /api/v1/me/inbox/read", "GET /api/v1/me/replies",
		"GET /api/v2/issues", "POST /api/v2/issues", "GET /api/v2/issues/{key}", "PATCH /api/v2/issues/{key}",
		"GET /api/v2/issues/{key}/map", "GET /api/v2/projects/{key}/issues", "PATCH /api/v2/me/marks",
		"GET /api/v2/me/threads",
	} {
		description, mounted := described[name]
		if !mounted {
			t.Errorf("no route %s is mounted, so this check reads nothing of it", name)
			continue
		}
		if !strings.Contains(description, hiddenPriorityText) {
			t.Errorf("%s answers a priority held to its caller, and its description does not say %q", name, hiddenPriorityText)
		}
	}
}

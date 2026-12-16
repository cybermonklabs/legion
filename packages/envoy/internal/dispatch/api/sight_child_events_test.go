package api

// sight_child_events_test.go holds the events a parent issue hears of its children (child.added,
// child.removed and child.status) to the rule that a child its caller does not see is no event of
// the parent's: not in the parent's feeds, the event log or the event pages, and not in their
// limits, offsets and totals (hiddenChildEvent). A child no issue holds whose prefix names a
// project the caller does not see is such a child too.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sightChildEvent is what the test reads of one event: its id, its seq in its owner's log, its
// type, the issue it is of and its payload. An entry of the event pages carries only its seq and
// its type.
type sightChildEvent struct {
	ID       int64           `json:"id"`
	Seq      int             `json:"seq"`
	Type     string          `json:"type"`
	IssueKey *string         `json:"issue_key"`
	Payload  json.RawMessage `json:"payload"`
}

// child is the child a child.* event names, and "" for any other event.
func (event sightChildEvent) child(t *testing.T) string {
	t.Helper()
	if !strings.HasPrefix(event.Type, "child.") {
		return ""
	}
	var payload struct {
		ChildKey string `json:"child_key"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatalf("read the payload of the %s event %d: %v", event.Type, event.ID, err)
	}
	return payload.ChildKey
}

// TestAHiddenChildIsNoEventOfItsSeenParent: while every project is public, SEEN's issue gains a
// SEEN child, which then moves to backlog; HIDDEN's child of it moves to backlog; and another
// HIDDEN issue is added under it and removed again. So SEEN's issue hears child.added,
// child.status and child.removed of HIDDEN's children between those of its SEEN child, and a
// comment after them. Then a child.added of HIDDEN-99, a key no issue holds whose prefix names
// HIDDEN, is written into SEEN's issue's log. Once HIDDEN is private, sightOutsider's reads of
// SEEN's issue's feed (/api/v1 and /api/v2), of the event log (/api/v1/events/log and
// /api/v2/events) and of the event pages (/api/v2/events/pages) list no event of a HIDDEN child,
// HIDDEN-99 among them, and every event of the SEEN child; /api/v2's feed totals only the events it
// lists; and each read paged one event at a time - after the last event (the /api/v1 reads), at
// each offset (the /api/v2 reads) and before the last event (the event pages) - lists what the
// read in one page lists. A read that left such an event out only after its page was cut would end
// a page early and count it in an offset and a total. sightControl, who sees HIDDEN, reads every
// event of every child in each read.
//
// Controls, each a one-line change that fails it: leave out listIssueEvents's set of
// options.heldTo, and /api/v1's feed lists HIDDEN's children's events; leave out
// listIssueEventsV2's set of read.heldTo, and /api/v2's feed lists them and totals them; leave out
// the `and not` hiddenChildEvent of eventLogPage.pass, and both event logs list them; give
// issueEventPagesSeenQuery an empty kept condition, and the event pages list them. The control
// subtest runs hiddenChildEvent's own text with the prefix arm of issueKeyHiddenSQLIn answering
// false: it then passes HIDDEN-99's event to sightOutsider and still holds HIDDEN's child, and the
// real text passes the event of NOPE-99, whose prefix names no project.
func TestAHiddenChildIsNoEventOfItsSeenParent(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	var seenChild, leaving string
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		file := func(project, title string) string {
			t.Helper()
			return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": title, "force": true})).Key
		}
		patch := func(key string, body map[string]any) {
			t.Helper()
			if patched := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, body); patched.Code != http.StatusOK {
				t.Fatalf("PATCH %s %v: %d %s", key, body, patched.Code, patched.Body.String())
			}
		}
		seenChild = file(sightSeen, "A SEEN child of SEEN's issue")
		leaving = file(sightHidden, "A HIDDEN issue that leaves SEEN's issue")
		patch(seenChild, map[string]any{"parent": f.seen.issue})
		patch(leaving, map[string]any{"parent": f.seen.issue})
		patch(seenChild, map[string]any{"status": "backlog"})
		patch(f.hiddenChild, map[string]any{"status": "backlog"})
		patch(leaving, map[string]any{"parent": nil})
		if commented := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/comments",
			map[string]any{"body": "A remark after the children moved."}); commented.Code != http.StatusCreated {
			t.Fatalf("comment on SEEN's issue: %d %s", commented.Code, commented.Body.String())
		}
		awaitBackgroundWrites(t, rig.served)
	})
	// missing is a child no issue holds whose prefix names HIDDEN.
	missing := sightHidden + "-99"
	if held := f.lookup(`select key from issues where key = $1`, missing); held != "x" {
		t.Fatalf("an issue holds %s, which the test needs no issue to hold", missing)
	}
	seedExec(t, rig.database, "write SEEN's issue's child.added of "+missing, `
		with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, next.last_seq, 'child.added', '{"kind":"user","id":"alice"}', jsonb_build_object('child_key', $2::text), false
		from next`, f.seen.issue, missing)
	hiddenChildren := []string{f.hiddenChild, leaving, missing}
	get := func(path, login string) []byte {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %.600s", path, login, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	// events is the events of a read that answers a list of them, or a page of them with its total.
	events := func(path, login string) ([]sightChildEvent, *int) {
		t.Helper()
		body := get(path, login)
		var listed []sightChildEvent
		if json.Unmarshal(body, &listed) == nil {
			return listed, nil
		}
		var paged struct {
			Items []sightChildEvent `json:"items"`
			Total *int              `json:"total"`
		}
		if err := json.Unmarshal(body, &paged); err != nil {
			t.Fatalf("read the events of %s as %s: %v: %.600s", path, login, err, body)
		}
		return paged.Items, paged.Total
	}
	// pageEvents is the events of the one issue an event pages read names.
	pageEvents := func(path, login string) []sightChildEvent {
		t.Helper()
		body := get(path, login)
		var answer struct {
			Pages []struct {
				Events []sightChildEvent `json:"events"`
				Error  *struct {
					Code string `json:"code"`
				} `json:"error"`
			} `json:"pages"`
		}
		if err := json.Unmarshal(body, &answer); err != nil || len(answer.Pages) != 1 || answer.Pages[0].Error != nil {
			t.Fatalf("read the event page of %s as %s: %v: %.600s; want one page with no error", path, login, err, body)
		}
		return answer.Pages[0].Events
	}
	feedV1, feedV2 := "/api/v1/issues/"+f.seen.issue+"/events", "/api/v2/issues/"+f.seen.issue+"/events"
	pages := "/api/v2/events/pages?issue=" + f.seen.issue

	// Which events are HIDDEN's children's and which the SEEN child's, by seq in SEEN's issue's log
	// and by id in the whole log, as sightControl, who sees both, reads them.
	hiddenSeqs, seenSeqs, hiddenTypes := map[int]bool{}, map[int]bool{}, map[string]bool{}
	missingListed := false
	controlFeed, _ := events(feedV2+"?limit=200", sightControl)
	for _, event := range controlFeed {
		switch child := event.child(t); {
		case slices.Contains(hiddenChildren, child):
			hiddenSeqs[event.Seq], hiddenTypes[event.Type] = true, true
			missingListed = missingListed || child == missing
		case child == seenChild:
			seenSeqs[event.Seq] = true
		}
	}
	if !hiddenTypes["child.added"] || !hiddenTypes["child.status"] || !hiddenTypes["child.removed"] || !missingListed || len(seenSeqs) != 2 {
		t.Fatalf("UNKNOWN: %s as %s lists HIDDEN's children's events of the types %v, %s's event %t, and %d of the SEEN child's; want child.added, child.status and child.removed of HIDDEN's, %s's, and two of the SEEN child's, or nothing here can fail",
			feedV2, sightControl, hiddenTypes, missing, missingListed, len(seenSeqs), missing)
	}
	hiddenIDs, seenIDs := map[int64]bool{}, map[int64]bool{}
	controlLog, _ := events(fmt.Sprintf("/api/v1/events/log?limit=%d", maxEventReplay), sightControl)
	if len(controlLog) >= maxEventReplay {
		t.Fatalf("UNKNOWN: the event log %s reads holds %d events, want fewer than one page of %d", sightControl, len(controlLog), maxEventReplay)
	}
	firstChildEvent := int64(0)
	for _, event := range controlLog {
		if event.IssueKey == nil || *event.IssueKey != f.seen.issue {
			continue
		}
		switch child := event.child(t); {
		case slices.Contains(hiddenChildren, child):
			hiddenIDs[event.ID] = true
		case child == seenChild:
			seenIDs[event.ID] = true
		default:
			continue
		}
		if firstChildEvent == 0 {
			firstChildEvent = event.ID
		}
	}
	if len(hiddenIDs) != len(hiddenSeqs) || len(seenIDs) != len(seenSeqs) {
		t.Fatalf("UNKNOWN: the event log %s reads holds %d events of HIDDEN's children and %d of the SEEN child's, and %s %d and %d",
			sightControl, len(hiddenIDs), len(seenIDs), feedV2, len(hiddenSeqs), len(seenSeqs))
	}
	logAfter := firstChildEvent - 1

	// want holds a read login made to what login sees: every event of every child for sightControl,
	// and for sightOutsider no event of a HIDDEN child and every event of the SEEN child, each by its
	// id in the event log and by its seq in SEEN's issue's own.
	want := func(read, login string, listed []sightChildEvent, inLog bool) {
		t.Helper()
		hidden, seen := 0, 0
		for _, event := range listed {
			switch {
			case inLog && hiddenIDs[event.ID], !inLog && hiddenSeqs[event.Seq]:
				hidden++
			case inLog && seenIDs[event.ID], !inLog && seenSeqs[event.Seq]:
				seen++
			}
		}
		wantHidden := 0
		if login == sightControl {
			wantHidden = len(hiddenSeqs)
		}
		if hidden != wantHidden || seen != len(seenSeqs) {
			t.Errorf("%s as %s lists %d events of HIDDEN's children and %d of the SEEN child's, want %d and %d",
				read, login, hidden, seen, wantHidden, len(seenSeqs))
		}
	}
	same := func(read, login string, paged, whole []sightChildEvent) {
		t.Helper()
		if !slices.EqualFunc(paged, whole, func(a, b sightChildEvent) bool { return a.ID == b.ID && a.Seq == b.Seq && a.Type == b.Type }) {
			t.Errorf("%s as %s lists %d events, the read in one page %d: want the same events in the same order",
				read, login, len(paged), len(whole))
		}
	}

	for _, login := range []string{sightOutsider, sightControl} {
		whole, _ := events(feedV1+"?limit=200", login)
		want(feedV1, login, whole, false)
		var paged []sightChildEvent
		for after := 0; len(paged) <= len(whole); {
			page, _ := events(fmt.Sprintf("%s?after=%d&limit=1", feedV1, after), login)
			paged = append(paged, page...)
			if len(page) == 0 {
				break
			}
			after = page[0].Seq
		}
		same(feedV1+" paged after the last event", login, paged, whole)

		whole, total := events(feedV2+"?limit=200", login)
		want(feedV2, login, whole, false)
		if total == nil || *total != len(whole) {
			t.Errorf("%s as %s totals %v, want %d, the events it lists", feedV2, login, total, len(whole))
		}
		for offset := range len(whole) + 1 {
			read := fmt.Sprintf("%s?limit=1&offset=%d", feedV2, offset)
			page, pageTotal := events(read, login)
			same(read, login, page, whole[offset:min(offset+1, len(whole))])
			if pageTotal == nil || total == nil || *pageTotal != *total {
				t.Errorf("%s as %s totals %v, want %v, the total of the read in one page", read, login, pageTotal, total)
			}
		}

		logV1 := fmt.Sprintf("/api/v1/events/log?after=%d", logAfter)
		whole, _ = events(fmt.Sprintf("%s&limit=%d", logV1, maxEventReplay), login)
		want(logV1, login, whole, true)
		paged = nil
		for after := logAfter; len(paged) <= len(whole); {
			page, _ := events(fmt.Sprintf("/api/v1/events/log?after=%d&limit=1", after), login)
			paged = append(paged, page...)
			if len(page) == 0 {
				break
			}
			after = page[0].ID
		}
		same(logV1+" paged after the last event", login, paged, whole)

		logV2 := fmt.Sprintf("/api/v2/events?after=%d", logAfter)
		whole, _ = events(fmt.Sprintf("%s&limit=%d", logV2, maxEventReplay), login)
		want(logV2, login, whole, true)
		for offset := range len(whole) + 1 {
			read := fmt.Sprintf("%s&limit=1&offset=%d", logV2, offset)
			page, _ := events(read, login)
			same(read, login, page, whole[offset:min(offset+1, len(whole))])
		}

		whole = pageEvents(pages+"&events_limit=200", login)
		want(pages, login, whole, false)
		paged = nil
		for cursor := ""; len(paged) <= len(whole); {
			page := pageEvents(pages+"&events_limit=1"+cursor, login)
			paged = append(paged, page...)
			if len(page) == 0 {
				break
			}
			cursor = fmt.Sprintf("&issue_before=%s:%d", f.seen.issue, page[0].Seq)
		}
		same(pages+" paged before the last event", login, paged, whole)
	}

	t.Run("control: a prefix arm that answers false passes the missing child's event", func(t *testing.T) {
		viewer, err := access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor(sightOutsider))
		if err != nil {
			t.Fatalf("resolve %s's viewer: %v", sightOutsider, err)
		}
		judged := hiddenChildEvent("e", "$2")
		const arm = "projects named"
		if count := strings.Count(judged, arm); count != 1 {
			t.Fatalf("hiddenChildEvent holds %q %d times, want once: %s", arm, count, judged)
		}
		broken := strings.Replace(judged, arm, arm+" join (select where false) no_project on true", 1)
		hides := func(statement, child string) bool {
			t.Helper()
			var hidden bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select `+statement+`
				from (select 'child.added'::text as type, jsonb_build_object('child_key', $1::text) as payload) e`,
				child, access.VisibilityArgument(viewer)).Scan(&hidden); err != nil {
				t.Fatalf("judge the child.added of %s: %v", child, err)
			}
			return hidden
		}
		for _, row := range []struct {
			name, statement, child string
			want                   bool
		}{
			{"hiddenChildEvent", judged, missing, true},
			{"hiddenChildEvent", judged, f.hiddenChild, true},
			{"hiddenChildEvent", judged, "NOPE-99", false},
			{"hiddenChildEvent with no prefix arm", broken, missing, false},
			{"hiddenChildEvent with no prefix arm", broken, f.hiddenChild, true},
		} {
			if got := hides(row.statement, row.child); got != row.want {
				t.Errorf("%s judges the child.added of %s hidden from %s: %t, want %t", row.name, row.child, sightOutsider, got, row.want)
			}
		}
	})
}

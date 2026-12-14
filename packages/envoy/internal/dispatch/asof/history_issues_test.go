package asof_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// An issue event whose payload holds values its columns' types cannot hold commits, and its
// history row holds null in each such column, however PL/pgSQL plans the trigger's insert: it
// plans its first executions in a session with the event's values as constants, which the planner
// folds, and may cache a generic plan for later ones. The event is appended eight times on one
// connection, past the five custom plans PL/pgSQL makes before it may cache a generic one. A time
// or a date that a cast resolves when it runs (now, today, tomorrow, yesterday) is held as null
// too: the payload shadow read it at read time, which no row can hold.
func TestAnIssuePayloadItsColumnsCannotHoldCommitsUnderEveryPlan(t *testing.T) {
	w := newWorld(t)
	seedTracked(w)
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	for n := range 8 {
		id := w.eventThrough(tx, issueOwned(trackedIssue), "issue.updated", alice, unholdablePayload("Unholdable"), trackedAt("10:00:00").Add(time.Duration(n)*time.Second))
		row := historyRow(t, tx, historyEntities["issues"], id)
		if row == nil {
			t.Fatalf("append %d: the trigger wrote no history row of event %d", n+1, id)
		}
		for _, column := range []string{"updated_at", "closed_at", "priority", "due_date", "claimed_at"} {
			if row[column] != nil {
				t.Errorf("append %d: the history row of event %d holds %s %s, want null", n+1, id, column, shown(row[column]))
			}
		}
	}
}

// The rows of the four issue histories (issues, issue_links, issue_external_links and
// issue_components): the project TRACK and its document, the issue TRACK-1 whose writes each row
// makes, TRACK-2, created with its own issue.created, and TRACK-3, a row with no whole-issue
// event, as cmd/dispatch-seed writes one, which every issue shadow leaves out at every cut.
// TRACK-2 and TRACK-3 are the targets of TRACK-1's blocked_by.
const (
	trackedProject  = "TRACK"
	trackedIssue    = "TRACK-1"
	trackedBlocker  = "TRACK-2"
	trackedUnlogged = "TRACK-3"
	trackedHandbook = "00000000-0000-4000-8000-0000000a1101"
	trackedSpec     = "00000000-0000-4000-8000-0000000a1102"
)

// issueStateHistoryTypes are L of the three histories that read an issue's whole-issue events
// alone: issue_links, issue_external_links and issue_components.
var issueStateHistoryTypes = []string{"issue.created", "issue.updated", "issue.closed"}

// trackedOwners is P of the four issue histories: each shadow reads its issue's own events.
func trackedOwners(row string) string { return row + ".issue_key is not null" }

// trackedAt is a time of 2026-11-10, the day of the tracked issue's writes, in UTC.
func trackedAt(clock string) time.Time {
	at, err := time.Parse(time.RFC3339, "2026-11-10T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return at
}

// tracked is TRACK-1, made at 09:00, as a write that change describes leaves it.
func tracked(change func(issue *model.Issue)) model.Issue {
	issue := newIssue(trackedIssue, trackedProject, 1, "Tracked", trackedAt("09:00:00"))
	if change != nil {
		change(&issue)
	}
	return issue
}

// writtenTracked is TRACK-1 with a value in each field the issue shadows read, titled title.
func writtenTracked(title string) model.Issue {
	return tracked(func(issue *model.Issue) {
		priority, due, assignee, route := 2, "2026-12-01", "carol", "role:implementer"
		reason := "A spike"
		issue.Title, issue.Labels, issue.Priority, issue.DueDate = title, []string{"history"}, &priority, &due
		issue.Assignee, issue.Route = &assignee, &route
		issue.Claim = &model.IssueClaim{Actor: alice, At: trackedAt("10:00:00")}
		issue.BlockedBy = []string{trackedBlocker}
		issue.ExternalLinks = []model.ExternalLink{{URL: "https://example.com/track/1", Kind: "url"}}
		issue.Components = model.IssueComponents{Mode: "none", IDs: []string{}, Unknown: []string{}, Reason: &reason}
	})
}

// trackedClaim is the payload of an issue.claimed of TRACK-1 by session at at, or of its
// issue.released where session is "" (model.IssueClaimEventPayload).
func trackedClaim(session string, at time.Time) model.IssueClaimEventPayload {
	if session == "" {
		return model.IssueClaimEventPayload{Key: trackedIssue, Status: model.IssueStatusTriage, Reason: "released"}
	}
	claim := &model.IssueClaim{Actor: sessionActor(session), At: at}
	return model.IssueClaimEventPayload{Key: trackedIssue, Status: model.IssueStatusTriage, Claim: claim, Reason: "claimed"}
}

// trackedClaiming is an issue.claimed of TRACK-1 by session at clock, its claim's own time.
func trackedClaiming(session, clock string) historyStep {
	return func(w world) {
		w.event(issueOwned(trackedIssue), "issue.claimed", sessionActor(session), trackedClaim(session, trackedAt(clock)), trackedAt(clock))
	}
}

// unholdablePayload is a whole-issue payload titled title whose updated_at, priority and claim
// time are no values of their columns' types, and whose closed_at and due_date are inputs a cast
// resolves when it runs, as no build writes one.
func unholdablePayload(title string) map[string]any {
	return map[string]any{
		"key": trackedIssue, "title": title, "updated_at": "not a time", "closed_at": "tomorrow 10:00", "priority": 70000,
		"due_date": " Today ", "claim": map[string]any{"actor": alice, "at": "never"},
	}
}

// trackedEventOf is an event of eventType on TRACK-1: a whole-issue event carries the issue, a
// claim event the claim, and any other event the issue's key alone.
func trackedEventOf(eventType string) historyWrite {
	switch eventType {
	case "issue.created", "issue.updated", "issue.closed":
		return historyWrite{issueOwned(trackedIssue), eventType, model.NewIssueEventPayload(writtenTracked("Written by "+eventType), model.ReferenceChanges{})}
	case "issue.claimed":
		return historyWrite{issueOwned(trackedIssue), eventType, trackedClaim("s-1", trackedAt("10:00:00"))}
	case "issue.released":
		return historyWrite{issueOwned(trackedIssue), eventType, trackedClaim("", trackedAt("10:00:00"))}
	}
	return historyWrite{issueOwned(trackedIssue), eventType, map[string]any{"issue_key": trackedIssue}}
}

// seedTracked writes the project at 08:00 with its document, TRACK-2 at 08:30 with its
// issue.created, TRACK-3's row alone, and TRACK-1 at 09:00 with its issue.created.
func seedTracked(w world) {
	w.t.Helper()
	w.project(trackedProject, "carol", trackedAt("08:00:00"))
	w.exec(`insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		values ($1, $2, 'handbook', 'handbook.md', 'doc', $3, $4)`, trackedHandbook, trackedProject, w.encode(alice), trackedAt("08:00:00"))
	blocker := newIssue(trackedBlocker, trackedProject, 2, "Blocker", trackedAt("08:30:00"))
	w.insertIssue(blocker)
	w.issueEvent("issue.created", blocker, blocker.CreatedAt)
	w.insertIssue(newIssue(trackedUnlogged, trackedProject, 3, "Never logged", trackedAt("08:30:00")))
	w.insertIssue(tracked(nil))
	w.issueEvent("issue.created", tracked(nil), trackedAt("09:00:00"))
}

// seedTrackedSpec is seedTracked and TRACK-1's primary document, whose one version, made at
// 09:30, holds markdown.
func seedTrackedSpec(markdown string) historyStep {
	return func(w world) {
		w.t.Helper()
		seedTracked(w)
		w.exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
			values ($1, $2, $3, 'spec', 'spec.md', 'doc', true, $4, $5)`, trackedSpec, trackedIssue, trackedProject, w.encode(alice), trackedAt("09:30:00"))
		w.exec(`insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, 1, $2, $3)`,
			trackedSpec, markdown, trackedAt("09:30:00"))
	}
}

// The tables beside issues that a write of TRACK-1 can rewrite.
const (
	keepsLinks         = "issue_links"
	keepsExternalLinks = "issue_external_links"
	keepsComponents    = "issue_components"
)

// writeTracked is a write of TRACK-1 at at as api/issue_create.go and api/issue_patch.go make
// it: the row, then each table of kept rewritten from issue (writeBlockedBy's delete and insert at
// the write's now(); the external links' delete and insert, a link with no kind stored as url;
// writeIssueComponents' upsert at its now(), or its delete where the issue inherits its
// attachment), then the whole-issue event that carries issue as the write left it. A table the
// write leaves out keeps its rows and their times.
func writeTracked(w world, kind string, issue model.Issue, at time.Time, kept ...string) int64 {
	w.t.Helper()
	w.exec(`update issues set title = $2, status = $3, closed_at = $4 where key = $1`, issue.Key, issue.Title, issue.Status, issue.ClosedAt)
	for _, table := range kept {
		switch table {
		case keepsLinks:
			w.exec(`delete from issue_links where issue_key = $1 and kind = 'blocked_by'`, issue.Key)
			w.exec(`insert into issue_links (issue_key, kind, target_key, created_at)
				select $1, 'blocked_by', target_key, $3 from unnest($2::text[]) as target_key`, issue.Key, issue.BlockedBy, at)
		case keepsExternalLinks:
			w.exec(`delete from issue_external_links where issue_key = $1`, issue.Key)
			for _, link := range issue.ExternalLinks {
				stored := link.Kind
				if stored == "" {
					stored = "url"
				}
				w.exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $2, $3)`, issue.Key, link.URL, stored)
			}
		case keepsComponents:
			components := issue.Components
			if components.Mode == "inherit" || components.InheritedFrom != nil {
				w.exec(`delete from issue_components where issue_key = $1`, issue.Key)
				continue
			}
			w.exec(`delete from issue_component_members where issue_key = $1`, issue.Key)
			w.exec(`insert into issue_components (issue_key, mode, reason, created_at, updated_at) values ($1, $2, $3, $4, $4)
				on conflict (issue_key) do update set mode = excluded.mode, reason = excluded.reason,
					created_at = excluded.created_at, updated_at = excluded.updated_at`, issue.Key, components.Mode, components.Reason, at)
			if components.Mode == "explicit" {
				w.exec(`insert into issue_component_members (issue_key, project_key, component_id) select $1, $2, unnest($3::text[])`,
					issue.Key, issue.Project, components.IDs)
			}
		}
	}
	return w.issueEvent(kind, issue, at)
}

func writingTracked(kind, clock string, issue model.Issue, kept ...string) historyStep {
	return func(w world) { writeTracked(w, kind, issue, trackedAt(clock), kept...) }
}

// trackedEvent is an event of kind on TRACK-1 at clock whose payload is payload.
func trackedEvent(kind, clock string, payload any) historyStep {
	return func(w world) { w.event(issueOwned(trackedIssue), kind, alice, payload, trackedAt(clock)) }
}

// trackedPin is the answer of read at clock with $1 TRACK-1.
func trackedPin(read, clock string, want any) historyPin {
	return historyPin{cut: "2026-11-10T" + clock + "Z", read: read, args: []any{trackedIssue}, want: want}
}

// clockOf is the time column of a row as its time of day in UTC.
func clockOf(column string) string {
	return `to_char(` + column + ` at time zone 'UTC', 'HH24:MI:SS')`
}

func trackedTitleAt(clock string, want any) historyPin {
	return trackedPin(`select title from issues where key = $1`, clock, want)
}

func trackedSeqAt(clock string, want any) historyPin {
	return trackedPin(`select last_seq::text from issues where key = $1`, clock, want)
}

func trackedUpdatedAt(clock string, want any) historyPin {
	return trackedPin(`select `+clockOf("updated_at")+` from issues where key = $1`, clock, want)
}

func trackedClaimantAt(clock string, want any) historyPin {
	return trackedPin(`select claimed_by->>'id' from issues where key = $1`, clock, want)
}

// requireTrackedHistory fails w's test unless the history of table holds want rows of the events
// that where selects (alias e).
func requireTrackedHistory(w world, table, what, where string, want int) {
	w.t.Helper()
	var count int
	if err := w.database.Pool.QueryRow(w.t.Context(),
		`select count(*) from public.`+table+`_history h join public.events e on e.id = h.event_id where `+where).Scan(&count); err != nil {
		w.t.Fatalf("count the history rows of %s: %v", what, err)
	}
	if count != want {
		w.t.Errorf("%s: the history holds %d rows of %s, want %d", table, count, what, want)
	}
}

// trackedSameStart is design row 8 for table: two writes of TRACK-1 in transactions that began
// at one time, 10:00, the second written after the trigger in the straddling run.
func trackedSameStart(table string, first, second historyStep, pins ...historyPin) historyWorkloadRow {
	return historyWorkloadRow{
		name:     "two writes of the issue at one created_at",
		steps:    []historyStep{seedTracked, first, second},
		straddle: 2,
		pins:     pins,
		check: func(w world) {
			requireTrackedHistory(w, table, "the two writes at 10:00", `e.issue_key = '`+trackedIssue+`' and e.created_at = '2026-11-10T10:00:00Z'`, 2)
		},
	}
}

func init() {
	stateShapes := []historyShapeColumn{
		{"title", []string{"title"}}, {"status", []string{"status"}}, {"parent_key", []string{"parent"}},
		{"route", []string{"route"}}, {"rank", []string{"rank"}}, {"priority", []string{"priority"}},
		{"assignee", []string{"assignee"}}, {"repo", []string{"repo"}}, {"due_date", []string{"due_date"}},
		{"claimed_by", []string{"claim", "actor"}},
	}
	claimShapes := []historyShapeColumn{{"claimed_by", []string{"claim", "actor"}}}
	registerHistory(historyEntity{
		table: "issues",
		// updated_at and last_seq read every event of the issue, whatever its type.
		types:        slices.Clone(contracts.DispatchEventTypes),
		owners:       trackedOwners,
		ownerColumns: []string{"issue_key"},
		keys:         []string{"key"},
		oldShadow:    oldShadowIssues,
		times:        `select created_at from public.artifact_versions`,
		seed:         seedTracked,
		eventOf:      trackedEventOf,
		commits: []historyCommitRow{
			{
				name:     "a whole-issue event records the issue as the write left it",
				write:    trackedEventOf("issue.updated"),
				recorded: true,
				columns: map[string]any{
					"title": "Written by issue.updated", "status": "triage", "labels": `["history"]`, "parent_key": nil,
					"route": "role:implementer", "rank": "m", "priority": "2", "assignee": "carol", "repo": nil,
					"due_date": "2026-12-01", "closed_at": nil, "claimed_by": `{"id":"alice","kind":"user"}`,
				},
			},
			{
				name:     "a claim records the claim alone",
				write:    trackedEventOf("issue.claimed"),
				recorded: true,
				columns: map[string]any{
					"title": nil, "status": nil, "labels": nil, "updated_at": nil, "claimed_by": `{"id":"s-1","kind":"session"}`,
				},
			},
			{
				name:     "a payload whose values their columns cannot hold records them as null and commits",
				write:    historyWrite{issueOwned(trackedIssue), "issue.updated", unholdablePayload("Unholdable")},
				recorded: true,
				columns: map[string]any{
					"title": "Unholdable", "updated_at": nil, "closed_at": nil, "priority": nil, "due_date": nil,
					"claimed_by": `{"id":"alice","kind":"user"}`, "claimed_at": nil,
				},
			},
			{
				name: "an event of the issue whose payload the shadow reads nothing of records its seq and time alone",
				write: historyWrite{issueOwned(trackedIssue), "comment.created", map[string]any{
					"title": "Not the issue's", "claim": map[string]any{"actor": alice, "at": trackedAt("10:00:00")},
				}},
				recorded: true,
				columns:  map[string]any{"title": nil, "labels": nil, "claimed_by": nil, "claimed_at": nil},
			},
			{
				name:  "a comment on the project's document records nothing",
				write: historyWrite{artifactOwned(trackedHandbook), "comment.created", map[string]any{"artifact_id": trackedHandbook}},
			},
			{
				name:  "an event of the project records nothing",
				write: historyWrite{projectOwned(trackedProject), "project.updated", map[string]any{"key": trackedProject}},
			},
		},
		reads: []historyReadRow{
			{"the title of the newest whole-issue event at the cut", func(w world) historyRead {
				id := writeTracked(w, "issue.updated", tracked(func(issue *model.Issue) { issue.Title = "Retitled" }), trackedAt("10:00:00"))
				return historyRead{
					event: id, change: `update issues_history set title = 'From the history' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select title from issues where key = $1`, args: []any{trackedIssue},
					payload: "Retitled", history: "From the history",
				}
			}},
			{"the claim of the newest claim event at the cut", func(w world) historyRead {
				id := w.event(issueOwned(trackedIssue), "issue.claimed", sessionActor("s-1"), trackedClaim("s-1", trackedAt("10:00:00")), trackedAt("10:00:00"))
				return historyRead{
					event: id, change: `update issues_history set claimed_by = '{"kind":"session","id":"s-2"}' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select claimed_by->>'id' from issues where key = $1`, args: []any{trackedIssue},
					payload: "s-1", history: "s-2",
				}
			}},
			{"the seq of the issue's newest event at the cut", func(w world) historyRead {
				id := w.event(issueOwned(trackedIssue), "comment.created", alice, map[string]any{"issue_key": trackedIssue}, trackedAt("10:00:00"))
				return historyRead{
					event: id, change: `update issues_history set event_seq = 99 where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select last_seq::text from issues where key = $1`, args: []any{trackedIssue},
					payload: "2", history: "99",
				}
			}},
			{"the time of the issue's newest event at the cut", func(w world) historyRead {
				id := w.event(issueOwned(trackedIssue), "comment.created", alice, map[string]any{"issue_key": trackedIssue}, trackedAt("10:00:00"))
				return historyRead{
					event: id, change: `update issues_history set created_at = '2026-11-10T10:15:00Z' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select ` + clockOf("updated_at") + ` from issues where key = $1`, args: []any{trackedIssue},
					payload: "10:00:00", history: "10:15:00",
				}
			}},
		},
		workload: issuesWorkload(),
		rules:    issuesRules(),
		shapes: map[string][]historyShapeColumn{
			"issue.created": stateShapes, "issue.updated": stateShapes, "issue.closed": stateShapes,
			"issue.claimed": claimShapes, "issue.released": claimShapes,
		},
	})
}

// issuesWorkload are the design's workload rows that apply to the issues shadow: 1, 6, 7, 8, 9
// and 11.
func issuesWorkload() []historyWorkloadRow {
	everyType := []historyStep{seedTracked}
	at := trackedAt("10:00:00")
	moment := func(eventType string) string {
		return at.Add(time.Duration(slices.Index(contracts.DispatchEventTypes, eventType)) * time.Second).Format("15:04:05")
	}
	for index, eventType := range contracts.DispatchEventTypes {
		write := trackedEventOf(eventType)
		written := at.Add(time.Duration(index) * time.Second)
		everyType = append(everyType, func(w world) { w.event(write.owner, write.kind, alice, write.payload, written) })
	}
	last := moment(contracts.DispatchEventTypes[len(contracts.DispatchEventTypes)-1])
	claimed := trackedAt(moment("issue.claimed"))
	return []historyWorkloadRow{
		{
			// Row 1: the update that began at 10:30 commits first, so the one that began at 10:10
			// is the newer by seq; the claim at 10:20 is newer than both by seq.
			name: "writes whose later one began first",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:30:00", tracked(func(issue *model.Issue) {
					issue.Title, issue.UpdatedAt = "Second by seq, later by clock", trackedAt("10:30:00")
				})),
				writingTracked("issue.updated", "10:10:00", tracked(func(issue *model.Issue) {
					issue.Title, issue.UpdatedAt = "Third by seq, earlier by clock", trackedAt("10:10:00")
				})),
				trackedClaiming("s-1", "10:20:00"),
				writingTracked("issue.updated", "12:00:00", tracked(func(issue *model.Issue) {
					issue.Title, issue.UpdatedAt = "After the cut", trackedAt("12:00:00")
				})),
			},
			straddle: 2,
			pins: []historyPin{
				trackedTitleAt("11:00:00", "Third by seq, earlier by clock"), trackedSeqAt("11:00:00", "4"),
				trackedUpdatedAt("11:00:00", "10:30:00"), trackedClaimantAt("11:00:00", "s-1"),
				trackedTitleAt("10:20:00", "Third by seq, earlier by clock"), trackedTitleAt("10:05:00", "Tracked"),
				trackedClaimantAt("10:15:00", nil),
			},
		},
		{
			// Row 6: last_seq and updated_at read every type; the state and the claim read five.
			name:  "an event of each type of the when list on the issue",
			steps: everyType,
			pins: []historyPin{
				trackedSeqAt(last, strconv.Itoa(len(contracts.DispatchEventTypes)+1)), trackedUpdatedAt(last, last),
				trackedTitleAt(moment("issue.created"), "Written by issue.created"), trackedTitleAt(last, "Written by issue.updated"),
				trackedClaimantAt(claimed.Add(-time.Second).Format("15:04:05"), nil), trackedClaimantAt(moment("issue.claimed"), "s-1"),
			},
		},
		{
			// Row 7: written after the trigger, each write is the release before's, which writes no
			// history row; the trigger alone records it (historyRun.applyFill).
			name: "a patch and a close as the release before writes them",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(func(issue *model.Issue) {
					issue.Title, issue.BlockedBy = "Patched", []string{trackedBlocker}
				}), keepsLinks),
				writingTracked("issue.closed", "11:00:00", tracked(func(issue *model.Issue) {
					closed := trackedAt("11:00:00")
					issue.Title, issue.BlockedBy, issue.Status, issue.ClosedAt = "Patched", []string{trackedBlocker}, "done", &closed
				}), keepsLinks),
			},
			pins: []historyPin{
				trackedTitleAt("10:30:00", "Patched"),
				trackedPin(`select status || ' ' || coalesce(`+clockOf("closed_at")+`, '-') from issues where key = $1`, "10:30:00", "triage -"),
				trackedPin(`select status || ' ' || coalesce(`+clockOf("closed_at")+`, '-') from issues where key = $1`, "11:30:00", "done 11:00:00"),
			},
		},
		{
			// Row 1 for the claim read: the claim that began at 10:30 commits first, so the one that
			// began at 10:10 is the newer by seq; then a whole-issue event that began at 10:50
			// commits before a claim that began at 10:45, which is the newer by seq.
			name: "claims whose later one began first",
			steps: []historyStep{
				seedTracked,
				trackedClaiming("s-1", "10:30:00"),
				trackedClaiming("s-2", "10:10:00"),
				writingTracked("issue.updated", "10:50:00", tracked(func(issue *model.Issue) {
					issue.Claim = &model.IssueClaim{Actor: sessionActor("s-3"), At: trackedAt("10:50:00")}
				})),
				trackedClaiming("s-4", "10:45:00"),
			},
			straddle: 2,
			pins: []historyPin{
				trackedClaimantAt("10:40:00", "s-2"), trackedClaimantAt("11:00:00", "s-4"), trackedClaimantAt("10:47:00", "s-4"),
				trackedPin(`select `+clockOf("claimed_at")+` from issues where key = $1`, "11:00:00", "10:45:00"),
			},
		},
		trackedSameStart("issues",
			writingTracked("issue.updated", "10:00:00", tracked(func(issue *model.Issue) { issue.Title = "First at 10:00" })),
			writingTracked("issue.updated", "10:00:00", tracked(func(issue *model.Issue) { issue.Title = "Second at 10:00" })),
			trackedTitleAt("10:00:00", "Second at 10:00"), trackedSeqAt("10:00:00", "3"), trackedSeqAt("09:59:59", "1"),
		),
		{
			// Row 9: a comment's payload holds nothing the shadow reads, and alone it moves
			// last_seq and updated_at.
			name: "an event whose payload the shadow reads nothing of moves last_seq and updated_at",
			steps: []historyStep{
				seedTracked,
				trackedEvent("comment.created", "10:00:00", map[string]any{"issue_key": trackedIssue, "title": "Not the issue's"}),
			},
			pins: []historyPin{
				trackedSeqAt("09:59:59", "1"), trackedSeqAt("10:00:00", "2"),
				trackedUpdatedAt("09:59:59", "09:00:00"), trackedUpdatedAt("10:30:00", "10:00:00"), trackedTitleAt("10:30:00", "Tracked"),
			},
		},
		{
			// updated_at is the greatest of the events' times and the payload's own updated_at,
			// which a write can stamp later than its transaction's start, as production's
			// issue.updated-566769 does.
			name: "a write whose payload's updated_at is later than its event's time",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(func(issue *model.Issue) {
					issue.Title, issue.UpdatedAt = "Stamped later", trackedAt("10:45:00")
				})),
			},
			pins: []historyPin{trackedUpdatedAt("10:30:00", "10:45:00"), trackedUpdatedAt("09:59:59", "09:00:00")},
		},
		{
			// A whole-issue event and a claim whose payload values their columns cannot hold, each
			// followed in the same transaction start by a readable one, so neither is the newest at
			// any cut, where the payload shadow failed to read it.
			name: "payloads whose values their columns cannot hold",
			steps: []historyStep{
				seedTracked,
				trackedEvent("issue.updated", "10:00:00", unholdablePayload("Unholdable")),
				writingTracked("issue.updated", "10:00:00", tracked(func(issue *model.Issue) { issue.Title = "Readable" })),
				trackedEvent("issue.claimed", "10:30:00", map[string]any{"key": trackedIssue, "claim": map[string]any{"actor": alice, "at": "never"}}),
				trackedClaiming("s-1", "10:30:00"),
			},
			pins: []historyPin{trackedTitleAt("10:00:00", "Readable"), trackedClaimantAt("10:30:00", "s-1")},
			check: func(w world) {
				requireTrackedHistory(w, "issues", "the whole-issue payload its columns cannot hold, held as null",
					`e.payload->>'priority' = '70000' and h.updated_at is null and h.closed_at is null and h.priority is null and h.due_date is null`, 1)
				requireTrackedHistory(w, "issues", "the claims whose time is no timestamptz, held as null",
					`e.payload->'claim'->>'at' = 'never' and h.claimed_by is not null and h.claimed_at is null`, 2)
			},
		},
		{
			// Row 11: comment.created is the issue's on an issue and the document's own on a
			// project document, and the issues read only the former.
			name: "comment.created on the issue and on the project's document",
			steps: []historyStep{
				seedTracked,
				trackedEvent("comment.created", "10:00:00", map[string]any{"issue_key": trackedIssue}),
				func(w world) {
					w.event(artifactOwned(trackedHandbook), "comment.created", alice, map[string]any{"artifact_id": trackedHandbook}, trackedAt("10:00:01"))
				},
			},
			pins: []historyPin{trackedSeqAt("10:00:01", "2"), trackedUpdatedAt("10:00:01", "10:00:00")},
			check: func(w world) {
				requireTrackedHistory(w, "issues", "the issue's comment", `e.type = 'comment.created' and e.issue_key = '`+trackedIssue+`'`, 1)
				requireTrackedHistory(w, "issues", "the project document's comment", `e.type = 'comment.created' and e.artifact_id is not null`, 0)
			},
		},
	}
}

// issuesRules are the rules of the issues shadow that read a source other than the events, each
// source set after the fill, where the history reader still reads it live, and the rule that hides
// an issue with no whole-issue event at the cut whatever its present row holds. The row's key has
// none: events.issue_key references issues.
func issuesRules() []historyRuleRow {
	nothing := func(world) {}
	matches := `select (search @@ to_tsquery('english', 'zebra'))::text from issues where key = $1`
	return []historyRuleRow{
		{
			name: "an issue with no whole-issue event at the cut is in no shadow",
			seed: seedTracked, cut: "2026-11-10T10:00:00Z",
			read: `select count(*)::text from issues where key = $1`, args: []any{trackedUnlogged},
			variants: []historyRuleVariant{
				{name: "as written", vary: nothing, want: "0"},
				{name: "its row written again before the cut with no event", vary: func(w world) {
					w.exec(`update issues set title = 'Logged nowhere', updated_at = '2026-11-10T09:30:00Z' where key = $1`, trackedUnlogged)
				}, want: "0"},
			},
		},
		{
			name: "the columns no write changes are the row's",
			seed: seedTracked, cut: "2026-11-10T10:00:00Z",
			read: `select concat_ws('|', number, project_key, created_by->>'id', ` + clockOf("created_at") + `) from issues where key = $1`,
			args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "as written", vary: nothing, want: "1|TRACK|alice|09:00:00"},
				{name: "changed with no event", vary: func(w world) {
					w.exec(`insert into projects (key, name, default_assignee, created_at) values ('MOVED', 'MOVED', 'carol', '2026-11-10T08:00:00Z')`)
					w.exec(`update issues set number = 7, project_key = 'MOVED', created_by = '{"kind":"user","id":"bob"}',
						created_at = '2026-11-10T09:15:00Z' where key = $1`, trackedIssue)
				}, want: "7|MOVED|bob|09:15:00"},
			},
		},
		{
			name: "the task progress is the row's",
			seed: seedTracked, cut: "2026-11-10T10:00:00Z",
			read: `select concat_ws('|', coalesce(tasks_done::text, '-'), coalesce(tasks_total::text, '-'), coalesce(tasks_version::text, '-'))
				from issues where key = $1`,
			args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "never counted", vary: nothing, want: "-|-|-"},
				{name: "counted with no event", vary: func(w world) {
					w.exec(`update issues set tasks_done = 2, tasks_total = 3, tasks_version = 4 where key = $1`, trackedIssue)
				}, want: "2|3|4"},
			},
		},
		{
			name: "the newest-event pair is null at every cut",
			seed: seedTracked, cut: "2026-11-10T10:00:00Z",
			read: `select coalesce(last_event_at::text, 'null') || '|' || coalesce(last_event_at_seq::text, 'null') from issues where key = $1`,
			args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "the row's pair unset", vary: nothing, want: "null|null"},
				{name: "the row's pair set", vary: func(w world) {
					w.exec(`update issues set last_event_at = '2026-11-10T09:00:00Z', last_event_at_seq = 1 where key = $1`, trackedIssue)
				}, want: "null|null"},
			},
		},
		{
			name: "search reads the primary document's markdown at the cut",
			seed: seedTrackedSpec("The zebra spec."), cut: "2026-11-10T10:00:00Z",
			read: matches, args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "zebra", vary: nothing, want: "true"},
				{name: "yak", vary: func(w world) {
					w.exec(`update artifact_versions set markdown = 'The yak spec.' where artifact_id = $1`, trackedSpec)
				}, want: "false"},
			},
		},
		{
			name: "search reads the primary document's version made at or before the cut",
			seed: seedTrackedSpec("The zebra spec."), cut: "2026-11-10T10:00:00Z",
			read: matches, args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "made before the cut", vary: nothing, want: "true"},
				{name: "made after the cut", vary: func(w world) {
					w.exec(`update artifact_versions set created_at = '2026-11-10T10:30:00Z' where artifact_id = $1`, trackedSpec)
				}, want: "false"},
			},
		},
		{
			name: "search reads the issue's primary document alone",
			seed: seedTrackedSpec("The zebra spec."), cut: "2026-11-10T10:00:00Z",
			read: matches, args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "primary", vary: nothing, want: "true"},
				{name: "not primary", vary: func(w world) {
					w.exec(`update artifacts set is_primary = false where id = $1`, trackedSpec)
				}, want: "false"},
			},
		},
		{
			name: "search reads the issue's own document",
			seed: seedTrackedSpec("The zebra spec."), cut: "2026-11-10T10:00:00Z",
			read: matches, args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "the issue's", vary: nothing, want: "true"},
				{name: "another issue's", vary: func(w world) {
					w.exec(`update artifacts set issue_key = $2 where id = $1`, trackedSpec, trackedBlocker)
				}, want: "false"},
				{name: "its version moved to another document", vary: func(w world) {
					w.exec(`update artifact_versions set artifact_id = $2 where artifact_id = $1`, trackedSpec, trackedHandbook)
				}, want: "false"},
			},
		},
		{
			name: "search reads the newest version by number at the cut",
			seed: func(w world) {
				seedTrackedSpec("The zebra spec.")(w)
				w.exec(`insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, 2, 'The yak spec.', $2)`,
					trackedSpec, trackedAt("09:40:00"))
			},
			cut:  "2026-11-10T10:00:00Z",
			read: matches, args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "the yak version numbered last", vary: nothing, want: "false"},
				{name: "the zebra version numbered last", vary: func(w world) {
					w.exec(`update artifact_versions set number = 3 where artifact_id = $1 and number = 1`, trackedSpec)
				}, want: "true"},
			},
		},
	}
}

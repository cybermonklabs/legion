package asof_test

import (
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	trackedProject  = "TRACK"
	trackedIssue    = "TRACK-1"
	trackedBlocker  = "TRACK-2"
	trackedUnlogged = "TRACK-3"
	trackedHandbook = "00000000-0000-4000-8000-0000000a1101"
	trackedSpec     = "00000000-0000-4000-8000-0000000a1102"
)

func trackedOwners(row string) string { return row + ".issue_key is not null" }

func trackedAt(clock string) time.Time {
	at, err := time.Parse(time.RFC3339, "2026-11-10T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return at
}

func tracked(change func(issue *model.Issue)) model.Issue {
	issue := newIssue(trackedIssue, trackedProject, 1, "Tracked", trackedAt("09:00:00"))
	if change != nil {
		change(&issue)
	}
	return issue
}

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

func trackedClaim(session string, at time.Time) model.IssueClaimEventPayload {
	if session == "" {
		return model.IssueClaimEventPayload{Key: trackedIssue, Status: model.IssueStatusTriage, Reason: "released"}
	}
	claim := &model.IssueClaim{Actor: sessionActor(session), At: at}
	return model.IssueClaimEventPayload{Key: trackedIssue, Status: model.IssueStatusTriage, Claim: claim, Reason: "claimed"}
}

func trackedClaiming(session, clock string) historyStep {
	return func(w world) {
		w.event(issueOwned(trackedIssue), "issue.claimed", sessionActor(session), trackedClaim(session, trackedAt(clock)), trackedAt(clock))
	}
}

func unholdablePayload(title string) map[string]any {
	return map[string]any{
		"key": trackedIssue, "title": title, "updated_at": "not a time", "closed_at": "tomorrow 10:00", "priority": 70000,
		"due_date": " Today ", "claim": map[string]any{"actor": alice, "at": "never"},
	}
}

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

const (
	keepsLinks         = "issue_links"
	keepsExternalLinks = "issue_external_links"
	keepsComponents    = "issue_components"
)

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

func trackedEvent(kind, clock string, payload any) historyStep {
	return func(w world) { w.event(issueOwned(trackedIssue), kind, alice, payload, trackedAt(clock)) }
}

func trackedPin(read, clock string, want any) historyPin {
	return historyPin{cut: "2026-11-10T" + clock + "Z", read: read, args: []any{trackedIssue}, want: want}
}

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
		table:        "issues",
		types:        slices.Clone(contracts.DispatchEventTypes),
		owners:       trackedOwners,
		ownerColumns: []string{"issue_key"},
		keys:         []string{"key"},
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
			name:  "an event of each type of the when list on the issue",
			steps: everyType,
			pins: []historyPin{
				trackedSeqAt(last, strconv.Itoa(len(contracts.DispatchEventTypes)+1)), trackedUpdatedAt(last, last),
				trackedTitleAt(moment("issue.created"), "Written by issue.created"), trackedTitleAt(last, "Written by issue.updated"),
				trackedClaimantAt(claimed.Add(-time.Second).Format("15:04:05"), nil), trackedClaimantAt(moment("issue.claimed"), "s-1"),
			},
		},
		{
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

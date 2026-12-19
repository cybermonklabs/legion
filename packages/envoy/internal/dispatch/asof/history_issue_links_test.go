package asof_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func blockedBy(targets ...string) func(issue *model.Issue) {
	return func(issue *model.Issue) { issue.BlockedBy = targets }
}

func trackedTargetsAt(clock string, want any) historyPin {
	return trackedPin(`select string_agg(target_key, ',' order by target_key) from issue_links where issue_key = $1`, clock, want)
}

func trackedLinkTimesAt(clock string, want any) historyPin {
	return trackedPin(`select string_agg(target_key || ' ' || `+clockOf("created_at")+`, ',' order by target_key) from issue_links where issue_key = $1`, clock, want)
}

func init() {
	registerHistory(historyEntity{
		table:        "issue_links",
		types:        asof.IssueStateTypes(),
		owners:       trackedOwners,
		ownerColumns: []string{"issue_key"},
		keys:         []string{"issue_key", "target_key"},
		times:        `select created_at from public.issue_links`,
		seed:         seedTracked,
		eventOf:      trackedEventOf,
		commits: []historyCommitRow{
			{
				name:     "a whole-issue event records its blocked_by targets in order",
				write:    historyWrite{issueOwned(trackedIssue), "issue.updated", model.NewIssueEventPayload(tracked(blockedBy(trackedUnlogged, trackedBlocker)), model.ReferenceChanges{})},
				recorded: true,
				columns:  map[string]any{"target_keys": `["TRACK-3","TRACK-2"]`},
			},
			{
				// The history reader takes the issue's links from the newest whole-issue event's
				// row, so an emptied list must still write a row, or the targets before it read on.
				name:     "a whole-issue event that empties blocked_by records an empty list, which reads at its cut as no link",
				write:    historyWrite{issueOwned(trackedIssue), "issue.updated", model.NewIssueEventPayload(tracked(nil), model.ReferenceChanges{})},
				recorded: true,
				columns:  map[string]any{"target_keys": `[]`},
				read: &historyCommitRead{
					prior: historyWrite{issueOwned(trackedIssue), "issue.updated", model.NewIssueEventPayload(tracked(blockedBy(trackedBlocker)), model.ReferenceChanges{})},
					read:  `select string_agg(target_key, ',') from issue_links where issue_key = $1`, args: []any{trackedIssue},
					before: trackedBlocker, after: nil,
				},
			},
			{
				name:  "a whole-issue event of no issue records nothing",
				write: historyWrite{projectOwned(trackedProject), "issue.updated", map[string]any{"blocked_by": []string{trackedBlocker}}},
			},
		},
		reads: []historyReadRow{
			{"the targets of the newest whole-issue event at the cut", func(w world) historyRead {
				id := writeTracked(w, "issue.updated", tracked(blockedBy(trackedBlocker)), trackedAt("10:00:00"), keepsLinks)
				return historyRead{
					event: id, change: `update issue_links_history set target_keys = '{TRACK-3}' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select string_agg(target_key, ',') from issue_links where issue_key = $1`, args: []any{trackedIssue},
					payload: trackedBlocker, history: trackedUnlogged,
				}
			}},
			{"the time of the event of a link whose row is not at the cut", func(w world) historyRead {
				id := writeTracked(w, "issue.updated", tracked(blockedBy(trackedBlocker)), trackedAt("10:00:00"))
				return historyRead{
					event: id, change: `update issue_links_history set created_at = '2026-11-10T10:10:00Z' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select ` + clockOf("created_at") + ` from issue_links where issue_key = $1`, args: []any{trackedIssue},
					payload: "10:00:00", history: "10:10:00",
				}
			}},
		},
		workload: issueLinksWorkload(),
		rules:    issueLinksRules(),
	})
}

// issueLinksWorkload are the design's workload rows that apply to issue_links: 1, 5, 6, 7, 8 and
// 10.
func issueLinksWorkload() []historyWorkloadRow {
	return []historyWorkloadRow{
		{
			// Row 1: the write that began at 10:30 commits first, so the one that began at 10:10 is
			// the newer by seq, and its rows are the table's.
			name: "writes whose later one began first",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:30:00", tracked(blockedBy(trackedBlocker)), keepsLinks),
				writingTracked("issue.updated", "10:10:00", tracked(blockedBy(trackedUnlogged)), keepsLinks),
			},
			straddle: 2,
			pins: []historyPin{
				trackedTargetsAt("11:00:00", trackedUnlogged), trackedLinkTimesAt("11:00:00", "TRACK-3 10:10:00"),
				trackedTargetsAt("10:20:00", trackedUnlogged), trackedTargetsAt("10:05:00", nil),
			},
		},
		{
			// Row 5: the patch at 10:00 leaves blocked_by out, so it writes no link, and its event
			// carries the targets the row kept, written at 09:30.
			name: "a patch that leaves blocked_by out",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "09:30:00", tracked(blockedBy(trackedBlocker)), keepsLinks),
				writingTracked("issue.updated", "10:00:00", tracked(func(issue *model.Issue) {
					issue.Title, issue.BlockedBy = "Retitled", []string{trackedBlocker}
				})),
			},
			pins: []historyPin{trackedLinkTimesAt("10:30:00", "TRACK-2 09:30:00"), trackedLinkTimesAt("09:45:00", "TRACK-2 09:30:00")},
		},
		{
			// Row 6: the seed's issue.created, then an issue.updated and an issue.closed.
			name: "an event of each type of the when list on the issue",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(blockedBy(trackedBlocker)), keepsLinks),
				writingTracked("issue.closed", "11:00:00", tracked(func(issue *model.Issue) {
					closed := trackedAt("11:00:00")
					issue.BlockedBy, issue.Status, issue.ClosedAt = []string{trackedBlocker, trackedUnlogged}, "done", &closed
				}), keepsLinks),
			},
			pins: []historyPin{
				trackedTargetsAt("09:30:00", nil), trackedLinkTimesAt("10:30:00", "TRACK-2 10:00:00"),
				trackedLinkTimesAt("11:30:00", "TRACK-2 11:00:00,TRACK-3 11:00:00"),
			},
		},
		{
			// Row 7: written after the trigger, the patch is the release before's, which writes no
			// history row; the trigger alone records it.
			name: "a patch of blocked_by as the release before writes it",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(blockedBy(trackedBlocker, trackedUnlogged)), keepsLinks),
			},
			pins: []historyPin{trackedLinkTimesAt("10:30:00", "TRACK-2 10:00:00,TRACK-3 10:00:00"), trackedTargetsAt("09:59:59", nil)},
		},
		trackedSameStart("issue_links",
			writingTracked("issue.updated", "10:00:00", tracked(blockedBy(trackedBlocker)), keepsLinks),
			writingTracked("issue.updated", "10:00:00", tracked(blockedBy(trackedBlocker, trackedUnlogged)), keepsLinks),
			trackedTargetsAt("10:00:00", "TRACK-2,TRACK-3"),
		),
		{
			// Row 10: one event names two targets, and a later one clears them; the clear deletes
			// the rows, so the two read the time of their event.
			name: "an event that sets two links and a later one that clears them",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(blockedBy(trackedBlocker, trackedUnlogged)), keepsLinks),
				writingTracked("issue.updated", "11:00:00", tracked(nil), keepsLinks),
			},
			pins: []historyPin{
				trackedLinkTimesAt("10:30:00", "TRACK-2 10:00:00,TRACK-3 10:00:00"), trackedTargetsAt("11:30:00", nil),
			},
		},
		{
			// A payload that names one target twice, which both readers expand into two rows of
			// one key.
			name: "a payload that names one target twice",
			steps: []historyStep{
				seedTracked,
				trackedEvent("issue.updated", "10:00:00", model.NewIssueEventPayload(tracked(blockedBy(trackedBlocker, trackedBlocker)), model.ReferenceChanges{})),
			},
			pins: []historyPin{trackedPin(`select count(*)::text from issue_links where issue_key = $1 and target_key = 'TRACK-2'`, "10:30:00", "2")},
		},
	}
}

// issueLinksRules are the rules of the issue_links shadow that read a source other than the
// events, each source set after the fill.
func issueLinksRules() []historyRuleRow {
	return []historyRuleRow{
		{
			name: "created_at is the row's when the row was written at or before the cut",
			seed: func(w world) {
				seedTracked(w)
				writeTracked(w, "issue.updated", tracked(blockedBy(trackedBlocker)), trackedAt("09:30:00"), keepsLinks)
			},
			cut:  "2026-11-10T10:00:00Z",
			read: `select ` + clockOf("created_at") + ` from issue_links where issue_key = $1`, args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "written before the cut", vary: func(w world) {
					w.exec(`update issue_links set created_at = '2026-11-10T09:45:00Z' where issue_key = $1`, trackedIssue)
				}, want: "09:45:00"},
				{name: "written after the cut", vary: func(w world) {
					w.exec(`update issue_links set created_at = '2026-11-10T10:30:00Z' where issue_key = $1`, trackedIssue)
				}, want: "09:30:00"},
			},
		},
		{
			name: "created_at is the row of the link's own issue and target",
			seed: func(w world) {
				seedTracked(w)
				writeTracked(w, "issue.updated", tracked(blockedBy(trackedBlocker)), trackedAt("09:30:00"), keepsLinks)
				w.exec(`update issue_links set created_at = '2026-11-10T09:45:00Z' where issue_key = $1`, trackedIssue)
			},
			cut:  "2026-11-10T10:00:00Z",
			read: `select ` + clockOf("created_at") + ` from issue_links where issue_key = $1`, args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "the link's row", vary: func(world) {}, want: "09:45:00"},
				{name: "the row of another target", vary: func(w world) {
					w.exec(`update issue_links set target_key = $2 where issue_key = $1`, trackedIssue, trackedUnlogged)
				}, want: "09:30:00"},
				{name: "the row of another issue", vary: func(w world) {
					w.exec(`update issue_links set issue_key = $2 where issue_key = $1`, trackedIssue, trackedUnlogged)
				}, want: "09:30:00"},
			},
		},
	}
}

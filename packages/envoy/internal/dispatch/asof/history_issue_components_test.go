package asof_test

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// attached is an issue whose effective attachment is components (model.IssueComponents): its own
// where inherited is "", else its ancestor inherited's.
func attached(mode string, ids []string, reason, inherited string) func(issue *model.Issue) {
	return func(issue *model.Issue) {
		components := model.IssueComponents{Mode: mode, IDs: ids, Unknown: []string{}}
		if reason != "" {
			components.Reason = &reason
		}
		if inherited != "" {
			components.InheritedFrom = &inherited
		}
		issue.Components = components
	}
}

// trackedAttachmentAt is TRACK-1's attachment at clock as its mode, reason and times, SQL null for
// no row.
func trackedAttachmentAt(clock string, want any) historyPin {
	return trackedPin(`select max(mode || ' ' || coalesce(reason, '-') || ' ' || `+clockOf("created_at")+` || ' ' || `+clockOf("updated_at")+`)
		from issue_components where issue_key = $1`, clock, want)
}

func init() {
	registerHistory(historyEntity{
		table:        "issue_components",
		types:        slices.Clone(issueStateHistoryTypes),
		owners:       trackedOwners,
		ownerColumns: []string{"issue_key"},
		keys:         []string{"issue_key"},
		oldShadow:    oldShadowIssueComponents,
		times:        `select updated_at from public.issue_components`,
		seed:         seedTracked,
		eventOf:      trackedEventOf,
		commits: []historyCommitRow{
			{
				name:     "an explicit attachment records its mode and no member",
				write:    historyWrite{issueOwned(trackedIssue), "issue.updated", model.NewIssueEventPayload(tracked(attached("explicit", []string{"api", "store"}, "", "")), model.ReferenceChanges{})},
				recorded: true,
				columns:  map[string]any{"mode": "explicit", "reason": nil, "inherited_from": nil},
			},
			{
				name:     "an attachment of none records its reason",
				write:    historyWrite{issueOwned(trackedIssue), "issue.updated", model.NewIssueEventPayload(tracked(attached("none", []string{}, "A spike", "")), model.ReferenceChanges{})},
				recorded: true,
				columns:  map[string]any{"mode": "none", "reason": "A spike", "inherited_from": nil},
			},
			{
				name:     "an inherited attachment records the issue it is inherited from",
				write:    historyWrite{issueOwned(trackedIssue), "issue.updated", model.NewIssueEventPayload(tracked(attached("explicit", []string{"api"}, "", trackedBlocker)), model.ReferenceChanges{})},
				recorded: true,
				columns:  map[string]any{"mode": "explicit", "reason": nil, "inherited_from": trackedBlocker},
			},
			{
				name:  "a whole-issue event of no issue records nothing",
				write: historyWrite{projectOwned(trackedProject), "issue.updated", map[string]any{"components": map[string]any{"mode": "none", "reason": "A spike"}}},
			},
		},
		reads: []historyReadRow{
			{"the reason of the newest whole-issue event at the cut", func(w world) historyRead {
				id := writeTracked(w, "issue.updated", tracked(attached("none", []string{}, "A spike", "")), trackedAt("10:00:00"), keepsComponents)
				return historyRead{
					event: id, change: `update issue_components_history set reason = 'From the history' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select reason from issue_components where issue_key = $1`, args: []any{trackedIssue},
					payload: "A spike", history: "From the history",
				}
			}},
			{"the mode of the newest whole-issue event at the cut", func(w world) historyRead {
				id := writeTracked(w, "issue.updated", tracked(attached("none", []string{}, "A spike", "")), trackedAt("10:00:00"), keepsComponents)
				return historyRead{
					event: id, change: `update issue_components_history set mode = 'explicit' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select mode from issue_components where issue_key = $1`, args: []any{trackedIssue},
					payload: "none", history: "explicit",
				}
			}},
		},
		workload: issueComponentsWorkload(),
		rules:    issueComponentsRules(),
		shapes: map[string][]historyShapeColumn{
			"issue.created": componentShapes, "issue.updated": componentShapes, "issue.closed": componentShapes,
		},
	})
}

var componentShapes = []historyShapeColumn{
	{"mode", []string{"components", "mode"}}, {"reason", []string{"components", "reason"}},
	{"inherited_from", []string{"components", "inherited_from"}},
}

// issueComponentsWorkload are the design's workload rows that apply to issue_components: 1, 5,
// 6, 7, 8 and 10.
func issueComponentsWorkload() []historyWorkloadRow {
	return []historyWorkloadRow{
		{
			// Row 1: the write that began at 10:30 commits first, so the one that began at 10:10 is
			// the newer by seq, and its row is the table's.
			name: "writes whose later one began first",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:30:00", tracked(attached("none", []string{}, "Later by clock", "")), keepsComponents),
				writingTracked("issue.updated", "10:10:00", tracked(attached("explicit", []string{"api"}, "", "")), keepsComponents),
			},
			straddle: 2,
			pins: []historyPin{
				trackedAttachmentAt("11:00:00", "explicit - 10:10:00 10:10:00"), trackedAttachmentAt("10:20:00", "explicit - 10:10:00 10:10:00"),
				trackedAttachmentAt("10:05:00", nil),
			},
		},
		{
			// Row 5: the patch at 10:00 leaves the components out and writes no row of them.
			name: "a patch that leaves the components out",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "09:30:00", tracked(attached("none", []string{}, "A spike", "")), keepsComponents),
				writingTracked("issue.updated", "10:00:00", tracked(func(issue *model.Issue) {
					attached("none", []string{}, "A spike", "")(issue)
					issue.Title = "Retitled"
				})),
			},
			pins: []historyPin{trackedAttachmentAt("10:30:00", "none A spike 09:30:00 09:30:00")},
		},
		{
			// Row 6: the seed's issue.created, which inherits, then an issue.updated and an
			// issue.closed.
			name: "an event of each type of the when list on the issue",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(attached("none", []string{}, "A spike", "")), keepsComponents),
				writingTracked("issue.closed", "11:00:00", tracked(func(issue *model.Issue) {
					closed := trackedAt("11:00:00")
					attached("explicit", []string{"api"}, "", "")(issue)
					issue.Status, issue.ClosedAt = "done", &closed
				}), keepsComponents),
			},
			pins: []historyPin{
				trackedAttachmentAt("09:30:00", nil), trackedAttachmentAt("10:30:00", "none A spike 10:00:00 10:00:00"),
				trackedAttachmentAt("11:30:00", "explicit - 11:00:00 11:00:00"),
			},
		},
		{
			// Row 7: written after the trigger, the patch is the release before's, which writes no
			// history row; the trigger alone records it.
			name: "a patch of the components as the release before writes it",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(attached("explicit", []string{"api", "store"}, "", "")), keepsComponents),
			},
			pins: []historyPin{trackedAttachmentAt("10:30:00", "explicit - 10:00:00 10:00:00")},
		},
		trackedSameStart("issue_components",
			writingTracked("issue.updated", "10:00:00", tracked(attached("none", []string{}, "A spike", "")), keepsComponents),
			writingTracked("issue.updated", "10:00:00", tracked(attached("explicit", []string{"api"}, "", "")), keepsComponents),
			trackedAttachmentAt("10:00:00", "explicit - 10:00:00 10:00:00"),
		),
		{
			// Row 10: an explicit attachment with two members is one row with no member (reason
			// M), and an attachment inherited since is no row.
			name: "an explicit attachment of two members and a later inherited one",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(attached("explicit", []string{"api", "store"}, "", "")), keepsComponents),
				writingTracked("issue.updated", "11:00:00", tracked(attached("explicit", []string{"web"}, "", trackedBlocker)), keepsComponents),
			},
			pins: []historyPin{
				trackedAttachmentAt("10:30:00", "explicit - 10:00:00 10:00:00"),
				trackedPin(`select count(*)::text from issue_components where issue_key = $1`, "11:30:00", "0"),
			},
		},
	}
}

// issueComponentsRules are the rules of the issue_components shadow that read a source other
// than the events, each source set after the fill.
func issueComponentsRules() []historyRuleRow {
	return []historyRuleRow{
		{
			name: "the times are the row's when the row was last written at or before the cut",
			seed: func(w world) {
				seedTracked(w)
				writeTracked(w, "issue.updated", tracked(attached("none", []string{}, "A spike", "")), trackedAt("09:30:00"), keepsComponents)
			},
			cut:  "2026-11-10T10:00:00Z",
			read: `select ` + clockOf("created_at") + ` || ' ' || ` + clockOf("updated_at") + ` from issue_components where issue_key = $1`,
			args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "written before the cut", vary: func(w world) {
					w.exec(`update issue_components set created_at = '2026-11-10T09:35:00Z', updated_at = '2026-11-10T09:45:00Z' where issue_key = $1`, trackedIssue)
				}, want: "09:35:00 09:45:00"},
				{name: "written after the cut", vary: func(w world) {
					w.exec(`update issue_components set updated_at = '2026-11-10T10:30:00Z' where issue_key = $1`, trackedIssue)
				}, want: "09:30:00 09:30:00"},
				{name: "the row of another issue", vary: func(w world) {
					w.exec(`update issue_components set issue_key = $2, created_at = '2026-11-10T09:35:00Z', updated_at = '2026-11-10T09:45:00Z'
						where issue_key = $1`, trackedIssue, trackedBlocker)
				}, want: "09:30:00 09:30:00"},
			},
		},
	}
}

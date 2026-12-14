package asof_test

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func linkedTo(links ...model.ExternalLink) func(issue *model.Issue) {
	return func(issue *model.Issue) { issue.ExternalLinks = links }
}

var (
	trackedPullRequest = model.ExternalLink{URL: "https://example.com/track/pull/1", Kind: "github_pr"}
	trackedPage        = model.ExternalLink{URL: "https://example.com/track/page", Kind: "url"}
	// A link with no kind carries none in its payload (model.ExternalLink), which the shadow reads
	// as url.
	trackedUnkinded = model.ExternalLink{URL: "https://example.com/track/unkinded"}
)

func trackedExternalLinksAt(clock string, want any) historyPin {
	return trackedPin(`select string_agg(url || ' ' || kind, ',' order by url) from issue_external_links where issue_key = $1`, clock, want)
}

func init() {
	registerHistory(historyEntity{
		table:        "issue_external_links",
		types:        slices.Clone(issueStateHistoryTypes),
		owners:       trackedOwners,
		ownerColumns: []string{"issue_key"},
		keys:         []string{"issue_key", "url"},
		oldShadow:    oldShadowIssueExternalLinks,
		seed:         seedTracked,
		eventOf:      trackedEventOf,
		commits: []historyCommitRow{
			{
				name:     "a whole-issue event records each link's url and kind in order",
				write:    historyWrite{issueOwned(trackedIssue), "issue.updated", model.NewIssueEventPayload(tracked(linkedTo(trackedUnkinded, trackedPullRequest)), model.ReferenceChanges{})},
				recorded: true,
				columns: map[string]any{
					"urls":  `["https://example.com/track/unkinded","https://example.com/track/pull/1"]`,
					"kinds": `[null,"github_pr"]`,
				},
			},
			{
				name: "an element that is no object records no url and no kind, and an empty kind is kept",
				write: historyWrite{issueOwned(trackedIssue), "issue.updated", map[string]any{
					"key": trackedIssue, "external_links": []any{"https://example.com/track/bare", map[string]any{"url": trackedPage.URL, "kind": ""}},
				}},
				recorded: true,
				columns:  map[string]any{"urls": `[null,"https://example.com/track/page"]`, "kinds": `[null,""]`},
			},
			{
				name:  "a whole-issue event of no issue records nothing",
				write: historyWrite{projectOwned(trackedProject), "issue.updated", map[string]any{"external_links": []model.ExternalLink{trackedPage}}},
			},
		},
		reads: []historyReadRow{
			{"the url of a link of the newest whole-issue event at the cut", func(w world) historyRead {
				id := writeTracked(w, "issue.updated", tracked(linkedTo(trackedPage)), trackedAt("10:00:00"), keepsExternalLinks)
				return historyRead{
					event: id, change: `update issue_external_links_history set urls = '{https://example.com/track/history}' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select url from issue_external_links where issue_key = $1`, args: []any{trackedIssue},
					payload: trackedPage.URL, history: "https://example.com/track/history",
				}
			}},
			{"the kind of a link of the newest whole-issue event at the cut", func(w world) historyRead {
				id := writeTracked(w, "issue.updated", tracked(linkedTo(trackedPage)), trackedAt("10:00:00"), keepsExternalLinks)
				return historyRead{
					event: id, change: `update issue_external_links_history set kinds = '{github_issue}' where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select kind from issue_external_links where issue_key = $1`, args: []any{trackedIssue},
					payload: "url", history: "github_issue",
				}
			}},
		},
		workload: issueExternalLinksWorkload(),
		rules:    issueExternalLinksRules(),
	})
}

// issueExternalLinksWorkload are the design's workload rows that apply to issue_external_links:
// 1, 5, 6, 7, 8 and 10.
func issueExternalLinksWorkload() []historyWorkloadRow {
	return []historyWorkloadRow{
		{
			// Row 1: the write that began at 10:30 commits first, so the one that began at 10:10 is
			// the newer by seq.
			name: "writes whose later one began first",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:30:00", tracked(linkedTo(trackedPage)), keepsExternalLinks),
				writingTracked("issue.updated", "10:10:00", tracked(linkedTo(trackedPullRequest)), keepsExternalLinks),
			},
			straddle: 2,
			pins: []historyPin{
				trackedExternalLinksAt("11:00:00", "https://example.com/track/pull/1 github_pr"),
				trackedExternalLinksAt("10:20:00", "https://example.com/track/pull/1 github_pr"), trackedExternalLinksAt("10:05:00", nil),
			},
		},
		{
			// Row 5: the patch at 10:00 leaves the external links out and writes none of them.
			name: "a patch that leaves the external links out",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "09:30:00", tracked(linkedTo(trackedPage)), keepsExternalLinks),
				writingTracked("issue.updated", "10:00:00", tracked(func(issue *model.Issue) {
					issue.Title, issue.ExternalLinks = "Retitled", []model.ExternalLink{trackedPage}
				})),
			},
			pins: []historyPin{trackedExternalLinksAt("10:30:00", "https://example.com/track/page url")},
		},
		{
			// Row 6: the seed's issue.created, then an issue.updated and an issue.closed.
			name: "an event of each type of the when list on the issue",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(linkedTo(trackedPage)), keepsExternalLinks),
				writingTracked("issue.closed", "11:00:00", tracked(func(issue *model.Issue) {
					closed := trackedAt("11:00:00")
					issue.ExternalLinks, issue.Status, issue.ClosedAt = []model.ExternalLink{trackedPage, trackedPullRequest}, "done", &closed
				}), keepsExternalLinks),
			},
			pins: []historyPin{
				trackedExternalLinksAt("10:30:00", "https://example.com/track/page url"),
				trackedExternalLinksAt("11:30:00", "https://example.com/track/page url,https://example.com/track/pull/1 github_pr"),
			},
		},
		{
			// Row 7: written after the trigger, the patch is the release before's, which writes no
			// history row; the trigger alone records it.
			name: "a patch of the external links as the release before writes it",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(linkedTo(trackedPullRequest)), keepsExternalLinks),
			},
			pins: []historyPin{trackedExternalLinksAt("10:30:00", "https://example.com/track/pull/1 github_pr")},
		},
		trackedSameStart("issue_external_links",
			writingTracked("issue.updated", "10:00:00", tracked(linkedTo(trackedPage)), keepsExternalLinks),
			writingTracked("issue.updated", "10:00:00", tracked(linkedTo(trackedPullRequest)), keepsExternalLinks),
			trackedExternalLinksAt("10:00:00", "https://example.com/track/pull/1 github_pr"),
		),
		{
			// Row 10: one event names two (url, kind) pairs, one of them with no kind, and a later
			// one clears them.
			name: "an event that sets two links and a later one that clears them",
			steps: []historyStep{
				seedTracked,
				writingTracked("issue.updated", "10:00:00", tracked(linkedTo(trackedUnkinded, trackedPullRequest)), keepsExternalLinks),
				writingTracked("issue.updated", "11:00:00", tracked(nil), keepsExternalLinks),
			},
			pins: []historyPin{
				trackedExternalLinksAt("10:30:00", "https://example.com/track/pull/1 github_pr,https://example.com/track/unkinded url"),
				trackedExternalLinksAt("11:30:00", nil),
			},
		},
		{
			// A payload of another shape, as no route of this build writes one: an element that is
			// no object, one with no url, and one whose kind is empty, which the shadow reads as url.
			name: "a payload whose links are not each a url and a kind",
			steps: []historyStep{
				seedTracked,
				trackedEvent("issue.updated", "10:00:00", map[string]any{"key": trackedIssue, "external_links": []any{
					"https://example.com/track/bare", map[string]any{"kind": "github_pr"}, map[string]any{"url": trackedPage.URL, "kind": ""},
				}}),
			},
			pins: []historyPin{trackedExternalLinksAt("10:30:00", "https://example.com/track/page url")},
		},
		{
			// A payload that names one url twice, which both readers expand into two rows of one
			// key.
			name: "a payload that names one url twice",
			steps: []historyStep{
				seedTracked,
				trackedEvent("issue.updated", "10:00:00", model.NewIssueEventPayload(tracked(linkedTo(trackedPage, model.ExternalLink{URL: trackedPage.URL, Kind: "github_pr"})), model.ReferenceChanges{})),
			},
			pins: []historyPin{
				trackedPin(`select string_agg(kind, ',' order by kind) from issue_external_links where issue_key = $1 and url = 'https://example.com/track/page'`, "10:30:00", "github_pr,url"),
			},
		},
	}
}

// issueExternalLinksRules: the shadow reads no present row of issue_external_links, so a change
// of that row with no event changes no answer.
func issueExternalLinksRules() []historyRuleRow {
	return []historyRuleRow{
		{
			name: "no present row of the table is read",
			seed: func(w world) {
				seedTracked(w)
				writeTracked(w, "issue.updated", tracked(linkedTo(trackedPage)), trackedAt("09:30:00"), keepsExternalLinks)
			},
			cut:  "2026-11-10T10:00:00Z",
			read: `select string_agg(url || ' ' || kind, ',') from issue_external_links where issue_key = $1`, args: []any{trackedIssue},
			variants: []historyRuleVariant{
				{name: "the row kept", vary: func(world) {}, want: "https://example.com/track/page url"},
				{name: "the row deleted", vary: func(w world) {
					w.exec(`delete from issue_external_links where issue_key = $1`, trackedIssue)
				}, want: "https://example.com/track/page url"},
				{name: "the row changed", vary: func(w world) {
					w.exec(`update issue_external_links set url = 'https://example.com/track/moved', kind = 'github_issue' where issue_key = $1`, trackedIssue)
				}, want: "https://example.com/track/page url"},
			},
		},
	}
}

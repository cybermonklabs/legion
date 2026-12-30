package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The github_body_omitted marker on an issue's, a comment's or a sub-issue change's envelope (the
// listener sends one where the body lacks a field ctx-memory reads) owes the window nothing: the
// window reads none of those objects, so it takes the envelope as it takes one with no body, and
// reads nothing from GitHub for it. The control is a pull request's and a review's marker, which
// owe the pull request's repair.
func TestAMarkerOfAKindTheWindowDoesNotReadOwesNoRepair(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets"}
	for _, row := range []struct {
		event, kind, subject string
		owes                 string
		number               int
	}{
		{"pull_request", "pr", "pr.7", windowRepairMarker, 7},
		{"pull_request_review", "review", "pr.7.review", windowRepairMarker, 7},
		{"issues", "issue", "issue.7", "", 0},
		{"issue_comment", "comment", "issue.7.comment", "", 0},
		{"pull_request_review_comment", "comment", "pr.7.comment", "", 0},
		{"sub_issues", "sub_issue", "issue.7.sub_issue", "", 0},
	} {
		t.Run(row.event, func(t *testing.T) {
			t.Parallel()
			envelope := contracts.Envelope{
				EventID: "e-" + row.event, Source: "github", SourceEventID: "d-" + row.event, Topic: contracts.GithubSubject("acme", "widgets", row.subject),
				GithubEvent: row.event,
				GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{
					BodyOmitted: "the GitHub body lacks a field its readers need: comment.html_url", BodyBytes: 100, Event: row.event,
					Delivery: "d-" + row.event, Repository: "acme/widgets", Number: "7", ObjectID: "1000005",
				},
			}
			got, err := windowSourceOf(repos, &envelope, map[string]string{"kind": row.kind, "repo": "acme/widgets"}, nil)
			if err != nil {
				t.Fatalf("windowSourceOf: %v", err)
			}
			if got.owes != row.owes || got.number != row.number {
				t.Errorf("the %s marker owes %q of number %d, want %q of %d", row.event, got.owes, got.number, row.owes, row.number)
			}
		})
	}
}

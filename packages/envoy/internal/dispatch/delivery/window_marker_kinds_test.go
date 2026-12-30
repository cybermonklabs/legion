package delivery

import (
	"errors"
	"reflect"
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

// The body on an issue's, a comment's or a sub-issue change's envelope (the fields ctx-memory reads)
// changes nothing for the window, whatever it holds: the window reads none of those objects, so it
// takes the envelope as it took the same envelope without a body before the listener carried one,
// with no repair and no error. A malformed source would record a gap of the repository
// (parkWindowEvent), which owes a complete read of it from GitHub (windowColdStartOwed). The
// control is a pull request's body that does not decode, which the window reads and calls
// malformed.
func TestABodyOfAKindTheWindowDoesNotReadChangesNothing(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets"}
	for _, row := range []struct {
		event, kind, subject, body string
	}{
		{"issues", "issue", "issue.7", `{"action":"opened","repository":{"full_name":"acme/widgets"},"issue":{"number":7,"title":"t"}}`},
		{"issue_comment", "comment", "issue.7.comment", `{"action":"created","repository":{"full_name":"acme/widgets"},"issue":{"number":7},"comment":{"id":1000005,"body":"b"}}`},
		{"pull_request_review_comment", "comment", "pr.7.comment", `{"action":"created","repository":{"full_name":"acme/widgets"},"pull_request":{"number":7},"comment":{"id":1000005,"body":"b"}}`},
		{"sub_issues", "sub_issue", "issue.7.sub_issue", `{"action":"sub_issue_added","repository":{"full_name":"acme/widgets"},"parent_issue":{"number":7}}`},
	} {
		t.Run(row.event, func(t *testing.T) {
			t.Parallel()
			payload := map[string]string{"kind": row.kind, "repo": "acme/widgets"}
			bare := contracts.Envelope{EventID: "e-" + row.event, Source: "github", SourceEventID: "d-" + row.event, Topic: contracts.GithubSubject("acme", "widgets", row.subject)}
			want, err := windowSourceOf(repos, &bare, payload, nil)
			if err != nil {
				t.Fatalf("windowSourceOf without a body: %v", err)
			}
			for _, body := range []struct{ name, text string }{
				{"the fields ctx reads", row.body},
				{"a body that does not decode", `{"action":`},
				{"an action that is not a string", `{"action":1,"repository":{"full_name":"acme/widgets"}}`},
				{"another repository's body", `{"action":"created","repository":{"full_name":"acme/other"}}`},
			} {
				carried := bare
				carried.GithubEvent, carried.GithubBody = row.event, body.text
				got, err := windowSourceOf(repos, &carried, payload, nil)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("with %s the %s envelope gives %+v, %v; want %+v, as without a body", body.name, row.event, got, err, want)
				}
			}
		})
	}
	t.Run("control: a pull request's body that does not decode", func(t *testing.T) {
		t.Parallel()
		envelope := contracts.Envelope{
			EventID: "e-pr", Source: "github", SourceEventID: "d-pr", Topic: contracts.GithubSubject("acme", "widgets", "pr.7"),
			GithubEvent: "pull_request", GithubBody: `{"action":`,
		}
		if _, err := windowSourceOf(repos, &envelope, map[string]string{"kind": "pr", "repo": "acme/widgets"}, nil); !errors.Is(err, errWindowMalformed) {
			t.Errorf("a pull request's body that does not decode gives %v, want errWindowMalformed", err)
		}
	})
}

package displaymodel

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestACommentItemSaysWhetherItsThreadIsOpen(t *testing.T) {
	t.Parallel()
	const none = "no state"
	owner, parent, yes, no := "o1", "c1", true, false
	for name, row := range map[string]struct {
		comment model.Comment
		want    string
	}{
		"a comment on an issue":              {model.Comment{IssueKey: &owner}, "open"},
		"a comment on a document":            {model.Comment{ArtifactID: &owner}, "open"},
		"a resolved comment":                 {model.Comment{IssueKey: &owner, Resolved: true}, "resolved"},
		"a suggestion that nobody decided":   {model.Comment{ArtifactID: &owner, Suggestion: &model.Suggestion{}}, "open"},
		"an accepted suggestion":             {model.Comment{ArtifactID: &owner, Suggestion: &model.Suggestion{Accepted: &yes}}, "resolved"},
		"a rejected suggestion":              {model.Comment{ArtifactID: &owner, Suggestion: &model.Suggestion{Accepted: &no}}, "resolved"},
		"a reply":                            {model.Comment{IssueKey: &owner, ReplyTo: &parent}, none},
		"a comment under a question":         {model.Comment{IssueKey: &owner, AskID: &parent}, none},
		"a reply in a question's own thread": {model.Comment{IssueKey: &owner, AskID: &parent, ReplyTo: &parent}, none},
		"an answer that starts a thread":     {model.Comment{IssueKey: &owner, Answers: &parent}, "open"},
		"a post of a direct conversation":    {model.Comment{DirectSessionID: &owner}, none},
		"a reply in a direct conversation":   {model.Comment{DirectSessionID: &owner, ReplyTo: &parent}, none},
	} {
		got := none
		if state := NewCommentItem(ShapedComment{Comment: row.comment}, "1").State; state != nil {
			got = *state
		}
		if got != row.want {
			t.Errorf("%s has the state %s, want %s", name, got, row.want)
		}
	}
}

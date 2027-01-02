package commentcmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/issueref"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
)

var suggestSteps = docref.Steps{
	Issue:            "read-issue",
	IssueArtifacts:   "list-issue-artifact",
	ProjectArtifact:  "read-project-artifact",
	ProjectArtifacts: "list-project-artifact",
	Artifact:         "read-artifact",
}

func runCommentSuggest(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	raw, ref, err := suggestRef(x)
	if err != nil {
		return err
	}
	quote, _, err := textFlag(x, "quote", true)
	if err != nil {
		return err
	}
	replaceWith, _, err := textFlag(x, "replace-with", true)
	if err != nil {
		return err
	}
	body, hasBody, err := textFlag(x, "body", false)
	if err != nil {
		return err
	}
	occurrence, err := occurrenceOf(x)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	post := posts.SuggestionPost{Anchor: &posts.AnchorInput{Quote: &quote, Occurrence: occurrence}, Suggestion: posts.SuggestionChange{ReplaceWith: replaceWith}, Actor: actor}
	if hasBody {
		post.Body = &body
	}
	if x.DryRun() {
		var at any
		if occurrence != nil {
			at = *occurrence
		}
		return dryRun(x, field{"artifact", raw}, field{"quote", quote}, field{"replace_with", replaceWith}, field{"body", orNil(post.Body)}, field{"occurrence", at})
	}
	if ref.External != "" {
		if ref.Issue, err = issueref.ExistingKey(ctx, x, "list-issue-by-reference", ref.External); err != nil {
			return err
		}
		ref.External = ""
	}
	target, err := docref.ResolveRef(ctx, x, ref, "", suggestSteps)
	if err != nil {
		return err
	}
	post.Anchor.Artifact = target.ID
	return postSuggestion(ctx, x, target, post)
}

func suggestRef(x dispatchcli.Exec) (string, docref.Ref, error) {
	raw, given := flagValue(x, "artifact")
	if !given {
		return "", docref.Ref{}, clikit.Usage("--artifact REF is required: the document that holds the quoted text")
	}
	ref, err := docref.Parse(raw)
	switch {
	case err != nil:
		return "", docref.Ref{}, err
	case ref.Version != nil:
		return "", docref.Ref{}, clikit.Usage(fmt.Sprintf("dispatch comment suggest acts on the live document, so the version ref %s names would be dropped: drop its @v%d", raw, *ref.Version))
	case ref.Kind == docref.AgentFile:
		return "", docref.Ref{}, clikit.Usage(fmt.Sprintf("dispatch comment suggest suggests a change on a document of an issue or a project, and %s names a file of a session", raw))
	}
	return raw, ref, nil
}

func occurrenceOf(x dispatchcli.Exec) (*int, error) {
	if _, given := flagValue(x, "occurrence"); !given {
		return nil, nil
	}
	occurrence, err := x.Command().Flags().GetInt("occurrence")
	if err != nil || occurrence < 0 {
		return nil, clikit.Usage(fmt.Sprintf("--occurrence must be a whole number of zero or more, the zero-based occurrence of the quote, not %q", x.Command().Flag("occurrence").Value.String()))
	}
	return &occurrence, nil
}

func postSuggestion(ctx context.Context, x dispatchcli.Exec, target docref.Target, post posts.SuggestionPost) error {
	step, path := "create-document-comment", map[string]string{"id": target.ID}
	var owner *subscribe.Owner
	switch {
	case target.Issue != "":
		step, path = "create-issue-comment", map[string]string{"key": target.Issue}
		owner = new(subscribe.IssueTopic(target.Issue))
	case target.Project != "":
		owner = new(subscribe.DocumentTopic(target.Project, target.Slug))
	}
	var comment posts.Comment
	answer, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path, Body: post}, &comment)
	if err != nil {
		return err
	}
	head := "Posted suggestion " + comment.ID
	if owner != nil {
		head += subscribe.NotSubscribed(ctx, x, *owner)
	}
	x.Written(head)
	lines := []string{head}
	if comment.JoinedThread != nil {
		lines = append(lines, fmt.Sprintf(joinedThread, *comment.JoinedThread))
	}
	return x.Print(clikit.Resource, answer.Body, withRecipients(strings.Join(lines, "\n"), answer.Body))
}

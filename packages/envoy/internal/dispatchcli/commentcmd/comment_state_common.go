package commentcmd

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
	"github.com/spf13/cobra"
)

const (
	postIDProblem  = "ID must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> or dispatch://KEY/message/<id> reference"
	commentIDHelp  = "The comment's whole id or the start of it, at least 8 hex characters, or a dispatch://KEY/comment/<id> or dispatch://PROJECT/artifact/<document>/comment/<id> address."
	postIDHelp     = "The comment's whole id or the start of it, at least 8 hex characters, or a dispatch://KEY/comment/<id>, dispatch://PROJECT/artifact/<document>/comment/<id> or dispatch://KEY/message/<id> address."
	stateErrors    = "Exit 2 names a missing or invalid ID before any request. Exit 1 gives Dispatch's refusal, a start of an id that names no one comment, or an address whose comment stands on another owner."
	ownerNoticeFor = "set-state"
)

var (
	commentFields          = []string{"id", "issue_key", "artifact_id", "anchor", "reply_to", "body", "author", "/author/kind", "/author/id", "deleted_at", "write_recipients"}
	commentThroughDocument = regexp.MustCompile(`^dispatch://([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)/artifact/[^/@]+(?:@v\d+)?/(ask|comment)/([^/]+)$`)
	commentAtVersion       = regexp.MustCompile(`^dispatch://([A-Z][A-Z0-9]{1,9})/artifact/([^/@]+)@v\d+/(ask|comment)/([^/]+)$`)
)

type commentTarget struct {
	id       string
	kind     postref.Kind
	document *docref.Target
}

type stateLeaf struct {
	verb, tool, short, description, output, example string
	fields                                          []string
	run                                             dispatchcli.Run
}

func addStateLeaf(r dispatchcli.Registrar, leaf stateLeaf) {
	cmd := &cobra.Command{Use: leaf.verb + " ID", Short: leaf.short, Args: oneID("the comment's id, or a dispatch://KEY/comment/<id> or dispatch://PROJECT/artifact/<document>/comment/<id> address")}
	r.Add(r.Group("comment", commentGroup), cmd, dispatchcli.Command{Tool: leaf.tool, Run: leaf.run, Guards: ownerGuard(ownerNoticeFor), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: leaf.description,
		Arguments:   []clikit.Argument{{Name: "ID", Binding: "comment", Description: commentIDHelp, Required: true}},
		Input:       "None. The command does not read stdin.",
		Output:      leaf.output,
		Fields:      leaf.fields,
		Errors:      stateErrors,
		Authority:   authority,
		Examples:    []clikit.Example{{Command: leaf.example, Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}

func oneID(what string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != 1 {
			return clikit.Usage("Give one ID: " + what + ".")
		}
		return nil
	}
}

func ownerGuard(step string) map[string]dispatchcli.Guard {
	return map[string]dispatchcli.Guard{step: func(context.Context, dispatchcli.Exec, dispatchcli.StepInput) error { return nil }}
}

func checkCommentID(value string, messages bool) error {
	problem := postref.CommentProblem
	if messages {
		problem = postIDProblem
	}
	if !strings.HasPrefix(value, "dispatch://") {
		if _, whole := postref.Whole(value); whole || postref.IsStart(value) {
			return nil
		}
		return clikit.Usage(problem)
	}
	ref, ok := postref.Parse(value)
	switch {
	case ok && ref.Block == "" && ref.Kind == postref.Comment:
		return postref.CheckStart(postref.Comment, ref.ID)
	case ok && ref.Block == "" && ref.Kind == postref.Message && messages:
		return postref.CheckStart(postref.Message, ref.ID)
	}
	if text := throughDocumentProblem(value); text != "" {
		return clikit.Usage(text)
	}
	return clikit.Usage(problem)
}

func throughDocumentProblem(value string) string {
	if m := commentThroughDocument.FindStringSubmatch(value); m != nil {
		return fmt.Sprintf("%s names %s through its document, which Dispatch does not address; name it dispatch://%s/%s/%s", value, itemOf(m[2]), m[1], m[2], m[3])
	}
	if m := commentAtVersion.FindStringSubmatch(value); m != nil {
		item := itemOf(m[3])
		return fmt.Sprintf("%s names %s at a document version, which %s does not have; name it dispatch://%s/artifact/%s/%s/%s", value, item, item, m[1], m[2], m[3], m[4])
	}
	return ""
}

func itemOf(kind string) string {
	if kind == "ask" {
		return "an ask"
	}
	return "a comment"
}

func resolveCommentTarget(ctx context.Context, x dispatchcli.Exec, value string) (commentTarget, error) {
	if ref, ok := postref.Parse(value); ok && ref.Kind == postref.Message {
		session, err := hostSession(ctx, x)
		if err != nil {
			return commentTarget{}, err
		}
		id, err := postref.MessageID(ctx, x, "ID", value, session, postref.Steps{})
		return commentTarget{id: id, kind: postref.Message}, err
	}
	resolved, err := postref.CommentID(ctx, x, value, postref.Steps{})
	if err != nil {
		return commentTarget{}, err
	}
	return commentTarget{id: resolved.ID, kind: postref.Comment, document: resolved.Document}, nil
}

func commentOwner(ctx context.Context, x dispatchcli.Exec, c posts.Comment, document *docref.Target) (string, error) {
	switch {
	case c.IssueKey != nil && *c.IssueKey != "":
		return *c.IssueKey, nil
	case document != nil:
		return document.Project + "/" + document.Slug, nil
	case c.ArtifactID != nil && *c.ArtifactID != "":
		var address documents.ArtifactAddress
		if _, err := x.Step(ctx, "read-comment-artifact", dispatchcli.StepInput{Path: map[string]string{"id": *c.ArtifactID}}, &address); err != nil {
			return "", err
		}
		return address.Project + "/" + address.Slug, nil
	}
	return "", clikit.Failure(clikit.Problem{Code: "COMMENT_WITHOUT_OWNER", Applied: clikit.AppliedYes, Detail: fmt.Sprintf("comment %s names no issue and no document", c.ID)})
}

func runCommentState(ctx context.Context, x dispatchcli.Exec, value string, state posts.CommentState, say func(posts.Comment, string) string) error {
	if err := checkCommentID(value, false); err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"comment", value})
	}
	target, err := resolveCommentTarget(ctx, x, value)
	if err != nil {
		return err
	}
	var comment posts.Comment
	answer, err := x.Step(ctx, "set-state", dispatchcli.StepInput{Path: map[string]string{"id": target.id}, Body: posts.CommentStateChange{State: state, Actor: actor}}, &comment)
	if err != nil {
		return postref.Missing(err, postref.Comment, target.id)
	}
	owner, err := commentOwner(ctx, x, comment, target.document)
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, answer.Body, withRecipients(say(comment, owner), answer.Body))
}

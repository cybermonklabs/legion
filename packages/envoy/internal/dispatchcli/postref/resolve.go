package postref

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// CommentProblem is the refusal of a comment reference that is no comment id and no address of a
// comment.
const CommentProblem = "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> reference"

// Document is the project document that an address of a post names.
type Document struct {
	ID      string
	Project string
	Slug    string
}

// Resolved is the whole id of a post, the project document that its address named, or nil, and
// the comment that the resolution read, or nil when it read none.
type Resolved struct {
	ID       string
	Document *Document
	Comment  *posts.Comment
}

// CommentID resolves the comment that value names, as today's comment commands do. A value that is
// not a dispatch:// address goes to the server as it is. For an address, the start of an id is
// looked up among the comments of its owner (step list-comment-issue, or list-comment-document after
// the document is resolved), the comment is read (step read-comment), and a comment that stands on
// another owner is refused.
func CommentID(ctx context.Context, x dispatchcli.Exec, value string) (Resolved, error) {
	if !strings.HasPrefix(value, "dispatch://") {
		return Resolved{ID: value}, nil
	}
	ref, ok := Parse(value)
	if !ok || ref.Kind != Comment {
		return Resolved{}, clikit.Usage(CommentProblem)
	}
	if err := CheckStart(Comment, ref.ID); err != nil {
		return Resolved{}, err
	}
	var document *Document
	var id string
	var err error
	if ref.Issue != "" {
		id, err = startOf(ctx, x, ref.ID, ref.Issue, "list-comment-issue", map[string]string{"key": ref.Issue})
	} else {
		var d Document
		if d, err = documentOf(ctx, x, ref.DocumentAddress()); err != nil {
			return Resolved{}, err
		}
		document = &d
		id, err = startOf(ctx, x, ref.ID, ref.OwnerName(), "list-comment-document", map[string]string{"id": d.ID})
	}
	if err != nil {
		return Resolved{}, err
	}
	var read posts.CommentRead
	if _, err := x.Step(ctx, "read-comment", dispatchcli.StepInput{Path: map[string]string{"id": id}}, &read); err != nil {
		return Resolved{}, err
	}
	documentID := ""
	if document != nil {
		documentID = document.ID
	}
	if err := CheckStand(ref, value, commentStand(id, read.Comment), documentID); err != nil {
		return Resolved{}, err
	}
	return Resolved{ID: id, Document: document, Comment: &read.Comment}, nil
}

// CommentThread resolves the comment whose thread a follow, an unfollow or a list of followers
// names: an address as CommentID resolves it, a whole id as it is, and any other value through a
// read of the comment (step read-comment), whose answer gives the whole id.
func CommentThread(ctx context.Context, x dispatchcli.Exec, value string) (string, error) {
	if strings.HasPrefix(value, "dispatch://") {
		resolved, err := CommentID(ctx, x, value)
		return resolved.ID, err
	}
	if whole, ok := Whole(value); ok {
		return whole, nil
	}
	var read posts.CommentRead
	if _, err := x.Step(ctx, "read-comment", dispatchcli.StepInput{Path: map[string]string{"id": value}}, &read); err != nil {
		return "", err
	}
	return read.Comment.ID, nil
}

// MessageProblem is the refusal of a message reference that names no message, for the flag or
// operand argument.
func MessageProblem(argument string) string {
	return argument + " must be a full message id (uuid) or a dispatch://KEY/message/<id> reference"
}

// MessageID resolves the message that value names, as today's message commands do: a whole id
// goes as it is, and a dispatch://KEY/message/<id> address has the start of its id looked up among
// the issue's messages and their replies (step list-message), and the message read (step
// read-message, with session as its query when it is not empty) must stand on that issue.
// argument names the input in the refusal of any other value.
func MessageID(ctx context.Context, x dispatchcli.Exec, argument, value, session string) (string, error) {
	if !strings.HasPrefix(value, "dispatch://") {
		whole, ok := Whole(value)
		if !ok {
			return "", clikit.Usage(MessageProblem(argument))
		}
		return whole, nil
	}
	ref, ok := Parse(value)
	if !ok || ref.Kind != Message || ref.Block != "" {
		return "", clikit.Usage(MessageProblem(argument))
	}
	if _, whole := Whole(ref.ID); !whole && !IsStart(ref.ID) {
		return "", clikit.Usage(MessageProblem(argument))
	}
	if err := CheckStart(Message, ref.ID); err != nil {
		return "", err
	}
	id, ok := Whole(ref.ID)
	if !ok {
		var threads []posts.MessageRead
		if _, err := x.Step(ctx, "list-message", dispatchcli.StepInput{Path: map[string]string{"key": ref.Issue}}, &threads); err != nil {
			return "", err
		}
		var ids []string
		for _, thread := range threads {
			ids = append(ids, thread.Message.ID)
			for _, reply := range thread.Replies {
				ids = append(ids, reply.ID)
			}
		}
		var err error
		if id, err = Match(Message, ref.ID, ref.Issue, ids); err != nil {
			return "", err
		}
	}
	in := dispatchcli.StepInput{Path: map[string]string{"id": id}}
	if session != "" {
		in.Query = map[string][]string{"session": {session}}
	}
	var read posts.MessageRead
	if _, err := x.Step(ctx, "read-message", in, &read); err != nil {
		return "", err
	}
	stand := Stand{ID: id}
	if read.Message.IssueKey != nil {
		stand.Issue = *read.Message.IssueKey
	}
	if err := CheckStand(ref, value, stand, ""); err != nil {
		return "", err
	}
	return id, nil
}

func startOf(ctx context.Context, x dispatchcli.Exec, id, owner, step string, path map[string]string) (string, error) {
	if whole, ok := Whole(id); ok {
		return whole, nil
	}
	var comments []posts.Comment
	if _, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path}, &comments); err != nil {
		return "", err
	}
	ids := make([]string, len(comments))
	for i, c := range comments {
		ids[i] = c.ID
	}
	return Match(Comment, id, owner, ids)
}

func commentStand(id string, c posts.Comment) Stand {
	stand := Stand{ID: id}
	if c.IssueKey != nil {
		stand.Issue = *c.IssueKey
	}
	if c.ArtifactID != nil {
		stand.Documents = append(stand.Documents, *c.ArtifactID)
	}
	if c.Anchor != nil {
		stand.Documents = append(stand.Documents, c.Anchor.ArtifactID)
	}
	if c.BlockArtifact != nil {
		stand.Documents = append(stand.Documents, c.BlockArtifact.ID)
	}
	return stand
}

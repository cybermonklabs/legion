package postref

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

// CommentProblem is the refusal of a comment reference that is no comment id and no address of a
// comment.
const CommentProblem = "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> reference"

// Steps names the declared steps that a resolution sends. A zero field takes the name that the
// comment and message tools declare: list-issue-comment, list-document-comment, read-comment,
// list-issue-message, read-message and read-issue, and for the document of an address
// list-project-artifact-by-slug, list-project-artifact, read-reference-artifact, read-issue and
// list-issue-artifact.
type Steps struct {
	IssueComments    string
	DocumentComments string
	Comment          string
	IssueMessages    string
	Message          string
	Issue            string
	Document         docref.Steps
}

func (s Steps) filled() Steps {
	or := func(given *string, ordinary string) {
		if *given == "" {
			*given = ordinary
		}
	}
	or(&s.IssueComments, "list-issue-comment")
	or(&s.DocumentComments, "list-document-comment")
	or(&s.Comment, "read-comment")
	or(&s.IssueMessages, "list-issue-message")
	or(&s.Message, "read-message")
	or(&s.Issue, "read-issue")
	or(&s.Document.ProjectArtifact, "list-project-artifact-by-slug")
	or(&s.Document.ProjectArtifacts, "list-project-artifact")
	or(&s.Document.Artifact, "read-reference-artifact")
	or(&s.Document.Issue, "read-issue")
	or(&s.Document.IssueArtifacts, "list-issue-artifact")
	return s
}

// Resolved is the whole id of a post, the project document that its address named, or nil, and
// the comment that the resolution read, or nil when it read none.
type Resolved struct {
	ID       string
	Document *docref.Target
	Comment  *posts.Comment
}

// CommentID resolves the comment that value names, as today's comment commands do. A value that is
// not a dispatch:// address goes to the server as it is. For an address, the start of an id is
// looked up among the comments of its owner (steps IssueComments, or DocumentComments after the
// document is resolved), the comment is read (step Comment), and a comment that stands on another
// owner is refused. A comment that the read does not find is refused with the owner's own state:
// this Dispatch holds no such issue, or the owner holds no such comment.
func CommentID(ctx context.Context, x dispatchcli.Exec, value string, steps Steps) (Resolved, error) {
	steps = steps.filled()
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
	var document *docref.Target
	var id string
	var err error
	if ref.Issue != "" {
		id, err = commentStart(ctx, x, ref.ID, ref.Issue, steps.IssueComments, map[string]string{"key": ref.Issue})
	} else {
		var target docref.Target
		if target, err = documentOf(ctx, x, ref.DocumentAddress(), steps.Document); err != nil {
			return Resolved{}, err
		}
		document = &target
		id, err = commentStart(ctx, x, ref.ID, ref.OwnerName(), steps.DocumentComments, map[string]string{"id": target.ID})
	}
	if err != nil {
		return Resolved{}, err
	}
	var read posts.CommentThread
	if _, err := x.Step(ctx, steps.Comment, dispatchcli.StepInput{Path: map[string]string{"id": id}}, &read); err != nil {
		return Resolved{}, missingOfRef(ctx, x, err, ref, id, steps)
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
// read of the comment (step Comment), whose answer gives the whole id.
func CommentThread(ctx context.Context, x dispatchcli.Exec, value string, steps Steps) (string, error) {
	steps = steps.filled()
	if strings.HasPrefix(value, "dispatch://") {
		resolved, err := CommentID(ctx, x, value, steps)
		return resolved.ID, err
	}
	if whole, ok := Whole(value); ok {
		return whole, nil
	}
	var read posts.CommentThread
	if _, err := x.Step(ctx, steps.Comment, dispatchcli.StepInput{Path: map[string]string{"id": value}}, &read); err != nil {
		return "", Missing(err, Comment, value)
	}
	return read.Comment.ID, nil
}

// MessageProblem is the refusal of a message reference that names no message, for the flag or
// operand argument.
func MessageProblem(argument string) string {
	return argument + " must be a full message id (uuid) or a dispatch://KEY/message/<id> reference"
}

// CheckMessage refuses, with exit 2 and before any request, a message reference that MessageID
// would refuse: anything but a whole id or a dispatch://KEY/message/<id> address whose id is whole
// or the start of one.
func CheckMessage(argument, value string) error {
	if !strings.HasPrefix(value, "dispatch://") {
		if _, ok := Whole(value); !ok {
			return clikit.Usage(MessageProblem(argument))
		}
		return nil
	}
	ref, ok := Parse(value)
	if !ok || ref.Kind != Message || ref.Block != "" {
		return clikit.Usage(MessageProblem(argument))
	}
	if _, whole := Whole(ref.ID); !whole && !IsStart(ref.ID) {
		return clikit.Usage(MessageProblem(argument))
	}
	return CheckStart(Message, ref.ID)
}

// MessageID resolves the message that value names, as today's message commands do: a whole id
// goes as it is, and a dispatch://KEY/message/<id> address has the start of its id looked up among
// the issue's messages and their replies (step IssueMessages), and the message read (step Message,
// with session as its query when it is not empty) must stand on that issue. argument names the
// input in the refusal of any other value.
func MessageID(ctx context.Context, x dispatchcli.Exec, argument, value, session string, steps Steps) (string, error) {
	steps = steps.filled()
	if err := CheckMessage(argument, value); err != nil {
		return "", err
	}
	if !strings.HasPrefix(value, "dispatch://") {
		whole, _ := Whole(value)
		return whole, nil
	}
	ref, _ := Parse(value)
	id, ok := Whole(ref.ID)
	if !ok {
		var threads dispatchwire.Page[posts.MessageThread]
		if _, err := x.Step(ctx, steps.IssueMessages, dispatchcli.StepInput{Path: map[string]string{"key": ref.Issue}}, &threads); err != nil {
			return "", err
		}
		var ids []string
		for _, thread := range threads.Items {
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
		in.Query = url.Values{"session": {session}}
	}
	var read posts.MessageThread
	if _, err := x.Step(ctx, steps.Message, in, &read); err != nil {
		return "", missingOfRef(ctx, x, err, ref, id, steps)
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

var missingCodes = map[Kind]string{Comment: "COMMENT_NOT_FOUND", Message: "MESSAGE_NOT_FOUND", Ask: "ASK_NOT_FOUND"}

// NotFound reports whether err is Dispatch's answer 404 that no post of kind has the id: the code
// NOT_FOUND or the code of the kind.
func NotFound(err error, kind Kind) bool {
	return answered404(err, "NOT_FOUND", missingCodes[kind])
}

func answered404(err error, codes ...string) bool {
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) || remote.Problem.Status != 404 {
		return false
	}
	for _, code := range codes {
		if code != "" && remote.Problem.Code == code {
			return true
		}
	}
	return false
}

// Missing is err with the clause "this Dispatch holds no KIND ID" when it is the answer that no
// post of kind has the id, and err as it is otherwise. The code and the status stay.
func Missing(err error, kind Kind, id string) error {
	if !NotFound(err, kind) {
		return err
	}
	return WithClause(err, fmt.Sprintf("this Dispatch holds no %s %s", kind, id))
}

func missingOfRef(ctx context.Context, x dispatchcli.Exec, err error, ref Ref, id string, steps Steps) error {
	if !NotFound(err, ref.Kind) && !(ref.Issue != "" && answered404(err, "NOT_FOUND", "ISSUE_NOT_FOUND")) {
		return err
	}
	if ref.Issue != "" {
		if _, readErr := x.Step(ctx, steps.Issue, dispatchcli.StepInput{Path: map[string]string{"key": ref.Issue}}, nil); readErr != nil {
			if answered404(readErr, "NOT_FOUND", "ISSUE_NOT_FOUND") {
				return WithClause(err, "this Dispatch holds no issue "+ref.Issue)
			}
			return WithClause(err, fmt.Sprintf("the read of %s failed, so this does not say whether %s exists or holds %s %s: %s", ref.Issue, ref.Issue, ref.Kind, id, readErr.Error()))
		}
	}
	return WithClause(err, fmt.Sprintf("%s holds no %s %s", ref.OwnerName(), ref.Kind, id))
}

var sentenceEnd = regexp.MustCompile(`[.!?]$`)

// WithClause is err, when it is Dispatch's answer, with clause added to its detail: after "; ", or
// as a new sentence when the detail ends one. The code and the status stay; any other err is
// returned as it is.
func WithClause(err error, clause string) error {
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) {
		return err
	}
	told := *remote
	detail := told.Problem.Detail
	if detail == "" {
		detail = told.Problem.Error
	}
	if sentenceEnd.MatchString(detail) {
		detail += " " + strings.ToUpper(clause[:1]) + clause[1:]
	} else {
		detail += "; " + clause
	}
	told.Problem.Detail = detail
	return &told
}

func documentOf(ctx context.Context, x dispatchcli.Exec, address string, steps docref.Steps) (docref.Target, error) {
	ref, err := docref.Parse(address)
	if err != nil {
		return docref.Target{}, err
	}
	return docref.ResolveRef(ctx, x, ref, "", steps, docref.Options{Canonical: true})
}

func commentStart(ctx context.Context, x dispatchcli.Exec, id, owner, step string, path map[string]string) (string, error) {
	if whole, ok := Whole(id); ok {
		return whole, nil
	}
	var page dispatchwire.Page[posts.Comment]
	if _, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path}, &page); err != nil {
		return "", err
	}
	ids := make([]string, len(page.Items))
	for i, c := range page.Items {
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
	return stand
}

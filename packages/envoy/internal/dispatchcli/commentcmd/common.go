package commentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

const (
	deletedCommentReads = "No read of it gives its body again; the events of a reply's creation and of each edit of the " +
		"reply written before the delete keep the preview of it they carried, and the document's " +
		"events written before the delete keep the name an accepted suggestion gave its version."
	deletedMessageReads = "No read of it gives its body again; the events of a reply's creation and of each edit of the " +
		"reply written before the delete keep the preview of it they carried."
	deliveryWindowHours = 72
	source              = "Dispatch API"
	noInput             = "None. The command does not read stdin."
	commentIDHelp       = "A comment id: a whole uuid, a dispatch://KEY/comment/<id> or dispatch://PROJECT/artifact/<document>/comment/<id> address, or such an address with the start of the id, at least 8 hex characters."
)

var idArgument = clikit.Argument{Name: "ID", Binding: "comment", Required: true, Description: commentIDHelp}

func actorOf(ctx context.Context, x dispatchcli.Exec) (*issues.Actor, error) {
	id, err := x.Session(ctx)
	if err != nil || id.Session == "" {
		return nil, err
	}
	return &issues.Actor{Kind: "session", ID: id.Session}, nil
}

type field struct {
	name  string
	value any
}

func jsonText(v any, prefix string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent(prefix, "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

func dryRun(x dispatchcli.Exec, fields ...field) error {
	var b bytes.Buffer
	b.WriteString("{")
	n := 0
	for _, f := range fields {
		if f.value == nil {
			continue
		}
		name, err := jsonText(f.name, "")
		if err != nil {
			return err
		}
		value, err := jsonText(f.value, "  ")
		if err != nil {
			return err
		}
		if n > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n  ")
		b.Write(name)
		b.WriteString(": ")
		b.Write(value)
		n++
	}
	if n > 0 {
		b.WriteString("\n")
	}
	b.WriteString("}")
	return x.Print(clikit.Composite, b.Bytes(), b.String())
}

func flagString(x dispatchcli.Exec, name string) (string, bool) {
	f := x.Command().Flags().Lookup(name)
	if f == nil || !f.Changed {
		return "", false
	}
	return f.Value.String(), true
}

func flagStrings(x dispatchcli.Exec, name string) []string {
	values, err := x.Command().Flags().GetStringArray(name)
	if err != nil {
		return nil
	}
	return values
}

func optional(x dispatchcli.Exec, name string) any {
	if v, ok := flagString(x, name); ok {
		return v
	}
	return nil
}

func text(x dispatchcli.Exec, name string, required bool) (string, bool, error) {
	inline, hasInline := flagString(x, name)
	file, hasFile := flagString(x, name+"-file")
	switch {
	case hasInline && hasFile:
		return "", false, clikit.Usage(fmt.Sprintf("give --%s or --%s-file, not both", name, name))
	case !hasInline && !hasFile:
		if required {
			return "", false, clikit.Usage(fmt.Sprintf("--%s or --%s-file is required", name, name))
		}
		return "", false, nil
	}
	value, err := x.ReadText(name, inline, file)
	return value, err == nil, err
}

func withRecipients(text string, _ []byte) string { return text }

func adviceLines(_ []byte) []string { return nil }

func notSubscribed(context.Context, dispatchcli.Exec, string) string { return "" }

func ownerLabel(ctx context.Context, x dispatchcli.Exec, c posts.Comment, document *postref.Document) (string, error) {
	switch {
	case c.IssueKey != nil:
		return *c.IssueKey, nil
	case document != nil:
		return document.Project + "/" + document.Slug, nil
	case c.ArtifactID != nil:
		var d posts.CommentDocument
		if _, err := x.Step(ctx, "read-artifact", dispatchcli.StepInput{Path: map[string]string{"id": *c.ArtifactID}}, &d); err != nil {
			return "", err
		}
		return d.Project + "/" + d.Slug, nil
	}
	return "", clikit.Failure(clikit.Problem{
		Code: "COMMENT_OWNER_UNKNOWN", Title: "The comment names no owner", Applied: clikit.AppliedYes,
		Detail: fmt.Sprintf("comment %s names no issue and no document", c.ID),
	})
}

func contended(err error, kind, id, command string) error {
	var e *dispatchclient.Error
	if !errors.As(err, &e) || e.Problem.Status != 409 || e.Problem.Code != "DELETE_CONTENDED" {
		return err
	}
	return clikit.Failure(clikit.Problem{
		Code: "DELETE_CONTENDED", Status: 409, Title: "Another change holds the post", Applied: clikit.AppliedNo,
		Detail: fmt.Sprintf("%s %s stands: run the same %s command again", kind, id, command),
	})
}

func arrivalText(deliveries []posts.Delivery, post string) string {
	if len(deliveries) == 0 {
		return "Dispatch recorded no delivery attempt for it"
	}
	attempt := deliveries[len(deliveries)-1]
	switch attempt.State {
	case "failed":
		reason := "the listener gave no reason"
		if attempt.Error != nil {
			reason = *attempt.Error
		}
		return "its delivery failed: " + reason
	case "pending":
		return "its delivery is still on its way"
	case "queued":
		return fmt.Sprintf("that session is stopped, so its delivery is queued: it gets the %s if it runs again within %d hours", post, deliveryWindowHours)
	}
	return "it reached that session as " + attempt.Delivery
}

func readBack(id string) string {
	return fmt.Sprintf("dispatch read %s reads the conversation back.", id)
}

func writerLine(author *issues.Actor) string {
	if author == nil {
		return "Dispatch named no writer of the post."
	}
	return fmt.Sprintf("Written in the name of %s %s.", author.Kind, author.ID)
}

func sameButForLineEnds(stored, sent string) bool {
	lines := func(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n") }
	return lines(stored) == lines(sent)
}

func bodyOr(answer []byte, fallback map[string]string) []byte {
	if len(bytes.TrimSpace(answer)) > 0 {
		return answer
	}
	b, _ := json.Marshal(fallback)
	return b
}

func orDash(s *string) string {
	if s == nil || *s == "" {
		return "-"
	}
	return *s
}

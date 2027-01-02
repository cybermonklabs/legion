package commentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
)

const (
	source              = "Dispatch API"
	noStdin             = "Read stdin only when a -file flag is -."
	deliveryWindowHours = 72
	ownerRequired       = "issue is required; supply issue or set LEGION_ISSUE"
	authority           = "Uses the caller's Dispatch credential; Dispatch checks that the caller may write where the post goes."
	deliveryModes       = "btw, aside or steer"
)

var (
	nativeIssue   = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$`)
	externalIssue = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)
	bareNumber    = regexp.MustCompile(`^[1-9][0-9]*$`)
)

func flagValue(x dispatchcli.Exec, name string) (string, bool) {
	f := x.Command().Flags().Lookup(name)
	if f == nil || !f.Changed {
		return "", false
	}
	return f.Value.String(), true
}

func optional(x dispatchcli.Exec, name string) *string {
	if v, ok := flagValue(x, name); ok {
		return &v
	}
	return nil
}

func textFlag(x dispatchcli.Exec, name string, required bool) (string, bool, error) {
	inline, hasInline := flagValue(x, name)
	file, hasFile := flagValue(x, name+"-file")
	if !hasInline && !hasFile {
		if required {
			return "", false, clikit.Usage(fmt.Sprintf("--%s or --%s-file is required", name, name))
		}
		return "", false, nil
	}
	value, err := x.ReadText(name, inline, file)
	return value, err == nil, err
}

func deliveryOf(x dispatchcli.Exec) (string, bool, error) {
	mode, given := flagValue(x, "delivery")
	if given && mode != "btw" && mode != "aside" && mode != "steer" {
		return "", false, clikit.Usage(fmt.Sprintf("--delivery must be %s, not %q", deliveryModes, mode))
	}
	return mode, given, nil
}

type field struct {
	name  string
	value any
}

func dryRun(x dispatchcli.Exec, fields ...field) error {
	var b bytes.Buffer
	b.WriteString("{")
	n := 0
	for _, f := range fields {
		if f.value == nil {
			continue
		}
		value, err := jsonText(f.value, "  ")
		if err != nil {
			return err
		}
		name, _ := jsonText(f.name, "")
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

func orNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func issueOwner(ctx context.Context, x dispatchcli.Exec) (string, error) {
	given, named := flagValue(x, "issue")
	if named {
		if !nativeIssue.MatchString(strings.ToUpper(given)) && !externalIssue.MatchString(given) {
			return "", clikit.Usage("issue must be a native issue key (e.g. LEGION-3) or an external owner/repo#n reference")
		}
		return given, nil
	}
	given = x.Getenv("LEGION_ISSUE")
	switch {
	case given == "":
		return "", clikit.Usage(ownerRequired)
	case nativeIssue.MatchString(given) || externalIssue.MatchString(given):
		return given, nil
	case !bareNumber.MatchString(given):
		return "", clikit.Usage("LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number")
	}
	repo, found := x.CwdRepo(ctx)
	if !found {
		return "", clikit.Usage("issue is required; LEGION_ISSUE needs a GitHub repository in cwd")
	}
	return repo + "#" + given, nil
}

func issueKeyOf(ctx context.Context, x dispatchcli.Exec, owner string) (string, error) {
	if !externalIssue.MatchString(owner) {
		return strings.ToUpper(owner), nil
	}
	var page dispatchwire.Page[issues.IssueAddress]
	in := dispatchcli.StepInput{Query: url.Values{"ref": {owner}}}
	if _, err := x.Step(ctx, "list-issue-by-reference", in, &page); err != nil {
		return "", err
	}
	var keys []string
	for _, item := range page.Items {
		keys = append(keys, item.Key)
	}
	slices.Sort(keys)
	switch len(keys) {
	case 0:
		return "", clikit.Failure(clikit.Problem{Code: "ISSUE_NOT_FOUND", Applied: clikit.AppliedNo, Detail: fmt.Sprintf("no Dispatch issue is linked to %s; create it first with dispatch issue create --external %s --project <key> --title <title>", owner, owner)})
	case 1:
		return keys[0], nil
	}
	return "", clikit.Failure(clikit.Problem{Code: "AMBIGUOUS_ISSUE_REF", Applied: clikit.AppliedNo, Detail: fmt.Sprintf("external issue reference %q is linked to multiple Dispatch issues: %s", owner, strings.Join(keys, ", "))})
}

func hostSession(ctx context.Context, x dispatchcli.Exec) (string, error) {
	origin, err := x.Origin(ctx)
	return strings.TrimSpace(origin.SessionID), err
}

func refuseImages(x dispatchcli.Exec) error {
	images, _ := x.Command().Flags().GetStringArray("image")
	if len(images) == 0 {
		return nil
	}
	return clikit.Failure(clikit.Problem{Code: "IMAGES_NOT_SENT", Applied: clikit.AppliedNo, Detail: "this build of dispatch does not upload --image yet, so nothing was sent: post the text without --image, or upload the picture with dispatch artifact upload and link it in the body"})
}

func withRecipients(text string, answers ...[]byte) string {
	return recipients.Append(text, answers...)
}

func notSubscribed(ctx context.Context, x dispatchcli.Exec, issue string) string {
	return subscribe.NotSubscribed(ctx, x, subscribe.IssueTopic(issue))
}

func readBack(id string) string {
	return fmt.Sprintf("dispatch read %s reads the conversation back.", id)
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

func writerLine(author *issues.Actor) string {
	if author == nil || author.ID == "" {
		return "Dispatch named no writer of the post."
	}
	return fmt.Sprintf("Written in the name of %s %s.", author.Kind, author.ID)
}

func sameButForLineEnds(stored, sent string) bool {
	lines := func(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n") }
	return lines(stored) == lines(sent)
}

func answered(err error, status int, code string) bool {
	var remote *dispatchclient.Error
	return errors.As(err, &remote) && remote.Problem.Status == status && (code == "" || remote.Problem.Code == code)
}

func deleteContended(err error, kind, id string) error {
	if !answered(err, 409, "DELETE_CONTENDED") {
		return err
	}
	return postref.WithClause(err, fmt.Sprintf("%s %s stands: run the same dispatch delete-%s command again", kind, id, kind))
}

package projectcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
)

const inboxHead = 80

type inboxMe struct {
	Cut *string `json:"cut"`
}

type inboxKey struct {
	Key string `json:"key"`
}

type inboxAsk struct {
	ID               string          `json:"id"`
	Kind             string          `json:"kind"`
	Question         *string         `json:"question"`
	Issue            *inboxKey       `json:"issue"`
	IssueKey         *string         `json:"issue_key"`
	Document         *inboxDocument  `json:"document"`
	WaitingOn        *string         `json:"waiting_on"`
	SnoozedUntil     *string         `json:"snoozed_until"`
	Priority         *int64          `json:"priority"`
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
	PriorityFrom     *string         `json:"priority_from"`
}

type inboxDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
}

type inboxThread struct {
	Kind      string         `json:"kind"`
	ThreadID  string         `json:"thread_id"`
	Subject   string         `json:"subject"`
	EditedAt  *string        `json:"edited_at"`
	DeletedAt *string        `json:"deleted_at"`
	DeletedBy *issues.Actor  `json:"deleted_by"`
	Issue     *inboxKey      `json:"issue"`
	Document  *inboxDocument `json:"document"`
	Session   *struct {
		Name string `json:"name"`
	} `json:"session"`
	Reply struct {
		Author    issues.Actor `json:"author"`
		CreatedAt string       `json:"created_at"`
	} `json:"reply"`
	Ref string `json:"ref"`
}

type inboxPage struct {
	Items []struct {
		Kind   string       `json:"kind"`
		Ask    *inboxAsk    `json:"ask"`
		Thread *inboxThread `json:"thread"`
	} `json:"items"`
}

type credentialRow struct {
	RecordID       string          `json:"record_id"`
	Kind           string          `json:"kind"`
	Identifiers    []string        `json:"identifiers"`
	DispatchScopes json.RawMessage `json:"dispatch_scopes"`
	RequestedAt    string          `json:"requested_at"`
	State          *string         `json:"state"`
	ExpiresAt      *string         `json:"expires_at"`
	Reason         *string         `json:"reason"`
	Session        *struct {
		Request    *string `json:"request"`
		Enrollment *string `json:"enrollment"`
	} `json:"session"`
	ApproveURL *string `json:"approve_url"`
	raw        json.RawMessage
}

func (r *credentialRow) UnmarshalJSON(b []byte) error {
	type plain credentialRow
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*r = credentialRow(p)
	r.raw = bytes.Clone(b)
	return nil
}

func runInboxView(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	asOf, _ := x.Command().Flags().GetString("as-of")
	if asOf != "" {
		if _, err := time.Parse(time.RFC3339Nano, asOf); err != nil {
			return clikit.Usage(fmt.Sprintf("--as-of %q is not an RFC 3339 time, such as 2026-11-10T12:00:00Z.", asOf))
		}
	}
	if x.DryRun() {
		var named any
		if asOf != "" {
			named = asOf
		}
		return readsDryRun(x, readsInput{"as_of", named})
	}
	var me inboxMe
	if _, err := x.Step(ctx, "read-identity", dispatchcli.StepInput{}, &me); err != nil {
		return err
	}
	cut := asOf
	if me.Cut != nil && *me.Cut != "" {
		cut = *me.Cut
	}
	var requests []credentialRow
	var requestsErr error
	if cut == "" {
		requests, requestsErr = inboxCredentialRequests(ctx, x)
	}
	query := url.Values{"state": {"unread"}}
	if cut != "" {
		query.Set("as_of", cut)
	}
	var inbox inboxPage
	answer, err := x.Step(ctx, "read-inbox", dispatchcli.StepInput{Query: query}, &inbox)
	if err != nil {
		return err
	}
	if requestsErr != nil {
		return requestsErr
	}
	if cut != "" && answer.Header.Get("Dispatch-As-Of") == "" {
		return clikit.Failure(clikit.Problem{Code: "AS_OF_IGNORED", Applied: clikit.AppliedNo, Detail: fmt.Sprintf(
			"GET /api/v2/me/inbox was asked as of %s, and its answer has no Dispatch-As-Of header: this Dispatch server is older than as_of, so it ignored the cut and answered the present. Nothing of that answer was used.", cut)})
	}
	body, err := inboxBody(answer.Body, requests, cut == "")
	if err != nil {
		return err
	}
	text := formatInbox(inbox, requests, cut, x.Clock().Now())
	if cut != "" {
		line := fmt.Sprintf("Left out at %s: unread threads, credential requests, snoozes", cut)
		machine, _ := x.Command().Flags().GetBool("json")
		fields, _ := x.Command().Flags().GetString("fields")
		if machine || fields != "" {
			x.Warn(line)
		} else {
			text = line + "\n" + text
		}
	}
	return x.Print(clikit.Composite, body, text+"\n")
}

func inboxCredentialRequests(ctx context.Context, x dispatchcli.Exec) ([]credentialRow, error) {
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[credentialRow], error) {
		q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
		var page wholelist.Page[credentialRow]
		_, err := x.Step(ctx, "list-credential-request", dispatchcli.StepInput{Query: q}, &page)
		return page, err
	}
	rows, err := wholelist.Read(ctx, read, func(r credentialRow) string { return r.RecordID }, wholelist.KeptChanging)
	if err == nil {
		return rows, nil
	}
	problem, remote := readsRefusal(err)
	switch {
	case remote && problem.Status == 404 && problem.Code == "FEATURE_OFF":
		return []credentialRow{}, nil
	case remote && problem.Status == 403 && problem.Code == "OAUTH_SCOPE_REQUIRED":
		return nil, err
	case remote:
		x.Warn(fmt.Sprintf("dispatch: warning: credential requests could not be read: %s %s", problem.Code, problem.Detail))
	default:
		x.Warn("dispatch: warning: credential requests could not be read: " + err.Error())
	}
	return []credentialRow{}, nil
}

func inboxBody(answer []byte, requests []credentialRow, read bool) ([]byte, error) {
	if !read {
		return answer, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(answer, &object); err != nil || object == nil {
		return nil, invalidAnswer("the inbox")
	}
	rows := make([]json.RawMessage, 0, len(requests))
	for _, request := range requests {
		rows = append(rows, request.raw)
	}
	joined, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	object["credential_requests"] = joined
	return json.Marshal(object)
}

func formatInbox(inbox inboxPage, requests []credentialRow, cut string, now time.Time) string {
	var human, agent, later []inboxAsk
	var threads []inboxThread
	for _, item := range inbox.Items {
		switch {
		case item.Kind == "ask" && item.Ask != nil:
			ask := *item.Ask
			switch {
			case cut == "" && inboxSnoozed(ask, now):
				later = append(later, ask)
			case ask.WaitingOn != nil && *ask.WaitingOn == "human":
				human = append(human, ask)
			case ask.WaitingOn != nil && *ask.WaitingOn == "agent":
				agent = append(agent, ask)
			}
		case item.Kind == "thread" && item.Thread != nil:
			threads = append(threads, *item.Thread)
		}
	}
	pending := 0
	for _, request := range requests {
		if credentialPending(request) {
			pending++
		}
	}
	lines := []string{fmt.Sprintf("Needs you %d", len(human)+pending)}
	for _, ask := range human {
		lines = append(lines, inboxAskLine(ask, cut))
	}
	lines = append(lines, "", fmt.Sprintf("Waiting on agents %d", len(agent)))
	for _, ask := range agent {
		lines = append(lines, inboxAskLine(ask, cut))
	}
	lines = append(lines, "")
	if cut != "" {
		lines = append(lines, "Later left out at "+cut)
	} else {
		lines = append(lines, fmt.Sprintf("Later %d", len(later)))
		for _, ask := range later {
			lines = append(lines, inboxAskLine(ask, cut))
		}
		lines = append(lines, "", fmt.Sprintf("Unread threads %d", len(threads)))
		for _, thread := range threads {
			lines = append(lines, inboxThreadLine(thread, now))
		}
	}
	if requests != nil {
		lines = append(lines, "", fmt.Sprintf("Credential requests %d", len(requests)))
		for _, request := range requests {
			lines = append(lines, credentialLine(request))
		}
	}
	return strings.Join(lines, "\n")
}

func inboxSnoozed(ask inboxAsk, now time.Time) bool {
	if ask.SnoozedUntil == nil {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, *ask.SnoozedUntil)
	return err == nil && at.After(now)
}

func inboxAskLine(ask inboxAsk, cut string) string {
	label, ref := ask.ID, ask.ID
	key := ""
	if ask.Issue != nil {
		key = ask.Issue.Key
	} else if ask.IssueKey != nil {
		key = *ask.IssueKey
	}
	switch {
	case key != "":
		label, ref = key, "dispatch://"+key+"/ask/"+ask.ID
	case ask.Document != nil:
		label, ref = ask.Document.Slug, "dispatch://"+ask.Document.Project+"/artifact/"+ask.Document.Slug+"/ask/"+ask.ID
	}
	text := "left out by Dispatch"
	if ask.Question != nil {
		text = readsTextHead(*ask.Question, inboxHead)
	} else if cut != "" {
		text = "left out at " + cut
	}
	return fmt.Sprintf("- %s · %s · %s · %s · %s", label, inboxPriority(ask), ask.Kind, text, ref)
}

func inboxPriority(ask inboxAsk) string {
	if len(ask.ResolvedPriority) == 0 {
		if ask.Priority == nil {
			return "P-"
		}
		return fmt.Sprintf("P%d", *ask.Priority)
	}
	if string(ask.ResolvedPriority) == "null" {
		return "P-"
	}
	text := "P" + string(ask.ResolvedPriority)
	if ask.PriorityFrom != nil {
		text += " (from " + *ask.PriorityFrom + ")"
	}
	return text
}

func inboxThreadLine(thread inboxThread, now time.Time) string {
	label := thread.ThreadID
	switch {
	case thread.Kind == "agent" && thread.Session != nil:
		label = thread.Session.Name
	case thread.Issue != nil:
		label = thread.Issue.Key
	case thread.Document != nil:
		label = thread.Document.Slug
	}
	parts := []string{"- " + label, thread.Kind}
	if thread.DeletedAt == nil {
		parts = append(parts, readsTextHead(thread.Subject, inboxHead))
		if thread.EditedAt != nil {
			parts = append(parts, "edited "+*thread.EditedAt)
		}
	} else {
		by := "its author"
		if thread.DeletedBy != nil {
			by = inboxActorText(*thread.DeletedBy)
		}
		parts = append(parts, fmt.Sprintf("Deleted by %s at %s", by, *thread.DeletedAt))
	}
	parts = append(parts, inboxActorText(thread.Reply.Author), inboxAge(thread.Reply.CreatedAt, now), thread.Ref)
	return strings.Join(parts, " · ")
}

func inboxAge(at string, now time.Time) string {
	created, err := time.Parse(time.RFC3339Nano, at)
	minutes := 0
	if err == nil && now.After(created) {
		minutes = int(now.Sub(created) / time.Minute)
	}
	switch {
	case minutes < 1:
		return "<1m"
	case minutes < 60:
		return fmt.Sprintf("%dm", minutes)
	case minutes/60 < 24:
		return fmt.Sprintf("%dh", minutes/60)
	}
	return fmt.Sprintf("%dd", minutes/60/24)
}

func inboxActorText(actor issues.Actor) string {
	if actor.Kind == "user" {
		person := "user " + actor.ID
		act := actor.Act
		switch {
		case act == nil:
			return person
		case act.Agent == "command-bar" && act.TokenName != "":
			return person + ", through the command bar with token " + act.TokenName
		case act.Agent == "command-bar":
			return person + ", through the command bar"
		case act.Session != "":
			return person + ", acting through session " + act.Session
		case act.TokenName != "":
			return person + ", acting through token " + act.TokenName
		}
		return person
	}
	if actor.Kind != "session" || actor.Service == nil {
		return actor.Kind + " " + actor.ID
	}
	service := *actor.Service
	if parts := strings.Split(service, ":"); len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" && parts[2] != "" && parts[3] != "" {
		service = parts[2] + "/" + parts[3]
	}
	return fmt.Sprintf("%s %s (as %s)", actor.Kind, actor.ID, service)
}

func credentialPending(request credentialRow) bool {
	return request.State == nil || *request.State != "expired"
}

func credentialLine(request credentialRow) string {
	var scopes []string
	signIn := len(request.DispatchScopes) > 0 && request.DispatchScopes[0] == '[' && json.Unmarshal(request.DispatchScopes, &scopes) == nil
	pending := credentialPending(request)
	parts := []string{"- " + request.Kind}
	if signIn {
		parts[0] = "- Dispatch sign-in"
	}
	parts = append(parts, strings.Join(request.Identifiers, ", "))
	if signIn {
		asked := strings.Join(scopes, ", ")
		if asked == "" {
			asked = "no scope"
		}
		parts = append(parts, "asks for "+asked)
	}
	parts = append(parts, request.RequestedAt)
	if !pending {
		if request.ExpiresAt == nil {
			parts = append(parts, "expired")
		} else {
			parts = append(parts, "expired "+*request.ExpiresAt)
		}
	}
	switch {
	case signIn && (request.Reason == nil || *request.Reason == ""):
		parts = append(parts, "gives no reason")
	case signIn:
		parts = append(parts, "requester's words (unchecked): "+readsJSString(*request.Reason))
	case request.Session != nil:
		parts = append(parts, fmt.Sprintf("session request=%s, enrollment=%s", orDash(request.Session.Request), orDash(request.Session.Enrollment)))
	}
	if pending && request.ApproveURL != nil {
		parts = append(parts, *request.ApproveURL)
	}
	return strings.Join(parts, " · ")
}

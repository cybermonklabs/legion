package goingagent

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	pageLimit    = 200
	issuesMax    = 5000
	pageReads    = 4
	closestMax   = 100
	searchLimit  = 50
	queryUnits   = 500
	commentsRead = 50
	textUnits    = 24000
	agentsRead   = 200
	agentPages   = 25
)

var _ changeplan.Source = (*Work)(nil)

func (w *Work) read(ctx context.Context, path string, query url.Values, into any) (bool, error) {
	answer, err := w.answer(ctx, path, query)
	if err != nil {
		return false, err
	}
	return w.decode(ctx, path, answer, into)
}

func (w *Work) answer(ctx context.Context, path string, query url.Values) (agentwire.CallAnswer, error) {
	asked := path
	if len(query) != 0 {
		asked += "?" + query.Encode()
	}
	request := w.request(agentwire.KindRoute)
	request.Read = asked
	answer, refusal := w.call(ctx, request)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	return answer, nil
}

func (w *Work) readListed(ctx context.Context, path string, query url.Values, into any) (bool, error) {
	answer, err := w.answer(ctx, path, query)
	if err != nil || answer.Status == http.StatusForbidden {
		return false, err
	}
	return w.decode(ctx, path, answer, into)
}

func (w *Work) decode(ctx context.Context, path string, answer agentwire.CallAnswer, into any) (bool, error) {
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case answer.Status == http.StatusNotFound || answer.Status == http.StatusGone:
		return false, nil
	case answer.Status != http.StatusOK || answer.Cut:
		return false, &agentwire.Error{Code: agentwire.CodeCallFailed,
			Message: fmt.Sprintf("read %s: status %d, cut %t", path, answer.Status, answer.Cut)}
	}
	if err := json.Unmarshal(answer.Body, into); err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return true, nil
}

type readIssue struct {
	changeplan.Issue
	Claim             json.RawMessage `json:"claim"`
	PrimaryArtifactID string          `json:"primary_artifact_id"`
}

func (i readIssue) planned() changeplan.Issue {
	issue := i.Issue
	issue.Project, _, _ = strings.Cut(issue.Key, "-")
	issue.Claimed = len(i.Claim) != 0 && string(i.Claim) != "null"
	return issue
}

// Issue reads one issue by its key.
func (w *Work) Issue(ctx context.Context, key string) (changeplan.Issue, bool, error) {
	var issue readIssue
	found, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(key), nil, &issue)
	if err != nil || !found {
		return changeplan.Issue{}, false, err
	}
	return issue.planned(), true, nil
}

// Issues reads every page of the issues the filter picks, and how many there are in all.
func (w *Work) Issues(ctx context.Context, filter changeplan.Filter) ([]changeplan.Issue, int, error) {
	query := url.Values{"limit": {strconv.Itoa(pageLimit)}}
	for _, status := range filter.Statuses {
		query.Add("status", status)
	}
	for _, label := range filter.Labels {
		query.Add("label", label)
	}
	for _, priority := range filter.Priorities {
		query.Add("priority", strconv.Itoa(priority))
	}
	if filter.Parent != "" {
		query.Set("parent", filter.Parent)
	}
	if filter.Open {
		query.Set("open", "true")
	}
	type page struct {
		Items []readIssue `json:"items"`
		Total int         `json:"total"`
	}
	pageAt := func(ctx context.Context, offset int) (page, error) {
		var got page
		asked := url.Values{"offset": {strconv.Itoa(offset)}}
		for name, values := range query {
			asked[name] = values
		}
		path := "/api/v2/issues"
		if filter.Project != "" {
			path = "/api/v2/projects/" + url.PathEscape(filter.Project) + "/issues"
		}
		listed, err := w.read(ctx, path, asked, &got)
		if err == nil && !listed {
			err = &agentwire.Error{Code: agentwire.CodeCallFailed, Message: "read " + path + ": no such list"}
		}
		return got, err
	}
	first, err := pageAt(ctx, 0)
	if err != nil {
		return nil, 0, err
	}
	pages := make([]page, 1+max(0, min(first.Total, issuesMax)-1)/pageLimit)
	pages[0] = first
	reads, reading := errgroup.WithContext(ctx)
	reads.SetLimit(pageReads)
	for at := 1; at < len(pages); at++ {
		reads.Go(func() (err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					w.a.log().Error("dispatch: a read of a project's issues panicked", "run", w.run.ID, "stack", string(debug.Stack()))
					err = &agentwire.Error{Code: agentwire.CodeCallPanicked, Message: fmt.Sprint(recovered)}
				}
			}()
			pages[at], err = pageAt(reading, at*pageLimit)
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, 0, err
	}
	var issues []changeplan.Issue
	seen := make(map[string]bool)
	for _, got := range pages {
		for _, issue := range got.Items {
			if !seen[issue.Key] {
				seen[issue.Key] = true
				issues = append(issues, issue.planned())
			}
		}
	}
	return issues, max(first.Total, len(issues)), nil
}

// Labels reads the labels a project holds.
func (w *Work) Labels(ctx context.Context, project string) ([]string, error) {
	var answer struct {
		Labels []string `json:"labels"`
	}
	_, err := w.read(ctx, "/api/v2/projects/"+url.PathEscape(project)+"/labels", nil, &answer)
	return answer.Labels, err
}

// Closest gives the issues nearest the person's words. Its second answer says that the search was
// degraded, which means it could not look everywhere: the bar then never says that no issue fits
// as though it had read them all.
func (w *Work) Closest(ctx context.Context, project, words string) ([]string, bool, error) {
	asked, _ := text.HeadUnits16(words, queryUnits)
	var keys []string
	var incomplete bool
	for offset := 0; offset < closestMax; offset += searchLimit {
		var found struct {
			Items []struct {
				Issue *struct{ Key string } `json:"issue"`
			} `json:"items"`
			Degraded string `json:"degraded"`
		}
		_, err := w.read(ctx, "/api/v2/search-results", url.Values{"q": {asked}, "project": {project}, "kind": {"issue"},
			"limit": {strconv.Itoa(searchLimit)}, "offset": {strconv.Itoa(offset)}}, &found)
		if err != nil {
			return nil, false, err
		}
		incomplete = incomplete || found.Degraded != ""
		for _, item := range found.Items {
			if item.Issue != nil && !slices.Contains(keys, item.Issue.Key) {
				keys = append(keys, item.Issue.Key)
			}
		}
		if len(found.Items) < searchLimit {
			break
		}
	}
	return keys, incomplete, nil
}

// Text reads an issue's specification and its latest comments.
func (w *Work) Text(ctx context.Context, key string) (string, error) {
	var issue readIssue
	found, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(key), nil, &issue)
	if err != nil || !found {
		return "", err
	}
	var told strings.Builder
	if issue.PrimaryArtifactID != "" {
		var spec struct{ Markdown string }
		if _, err := w.read(ctx, "/api/v2/artifacts/"+url.PathEscape(issue.PrimaryArtifactID), url.Values{"include": {"text"}}, &spec); err != nil {
			return "", err
		}
		written, _ := text.HeadUnits16(spec.Markdown, textUnits)
		told.WriteString(written)
	}
	comments, err := w.comments(ctx, key, 0)
	if unread := comments.Total - commentsRead; err == nil && unread > 0 {
		comments, err = w.comments(ctx, key, unread)
	}
	if err != nil {
		return "", err
	}
	for _, comment := range slices.Backward(comments.Items) {
		fmt.Fprintf(&told, "\ncomment by %s: %s", comment.Author.ID, comment.Body)
	}
	all, _ := text.HeadUnits16(told.String(), 2*textUnits)
	return all, nil
}

type readComments struct {
	Items []struct {
		Author struct{ ID string }
		Body   string
	}
	Total int
}

func (w *Work) comments(ctx context.Context, key string, offset int) (readComments, error) {
	var found readComments
	_, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(key)+"/comments",
		url.Values{"limit": {strconv.Itoa(commentsRead)}, "offset": {strconv.Itoa(offset)}}, &found)
	return found, err
}

// Agents reads the agents on an issue from every page of its collaborators, a role holder another
// session replaced marked so, or, for no issue, the agents the person may list. A person who may
// not list agents (403), or a listener that does not answer (503), leaves the list empty, so the
// agents on the person's issues still count.
func (w *Work) Agents(ctx context.Context, issue string) ([]changeplan.Agent, error) {
	if issue == "" {
		return w.listedAgents(ctx)
	}
	size := cmp.Or(w.agentPage, agentsRead)
	var agents []changeplan.Agent
	for page := range agentPages {
		var worked struct {
			Items []struct {
				Kind      string `json:"kind"`
				SessionID string `json:"session_id"`
				Title     string `json:"title"`
				Legion    *struct {
					Role       string  `json:"role"`
					ReplacedBy *string `json:"replaced_by"`
				} `json:"legion"`
			}
			Total int `json:"total"`
		}
		query := url.Values{"limit": {strconv.Itoa(size)}, "offset": {strconv.Itoa(page * size)}}
		found, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(issue)+"/collaborators", query, &worked)
		if err != nil || !found {
			return agents, err
		}
		for _, one := range worked.Items {
			if one.Kind != "session" {
				continue
			}
			agent := changeplan.Agent{ID: one.SessionID, Title: one.Title, Issues: []string{issue}}
			if one.Legion != nil {
				agent.Role, agent.Replaced = one.Legion.Role, one.Legion.ReplacedBy != nil
			}
			agents = append(agents, agent)
		}
		if read := (page + 1) * size; len(worked.Items) < size || read >= worked.Total {
			return agents, nil
		}
	}
	return agents, w.Note(ctx, fmt.Sprintf("Read the first %d people and agents on %s", agentPages*size, issue))
}

func (w *Work) listedAgents(ctx context.Context) ([]changeplan.Agent, error) {
	const path = "/api/v2/agents"
	size := cmp.Or(w.agentPage, agentsRead)
	var agents []changeplan.Agent
	for page := range agentPages {
		answer, err := w.answer(ctx, path, url.Values{"limit": {strconv.Itoa(size)}, "offset": {strconv.Itoa(page * size)}})
		switch {
		case err != nil:
			return nil, err
		case answer.Status == http.StatusForbidden:
			return nil, nil
		case answer.Status == http.StatusServiceUnavailable:
			return nil, changeplan.ErrAgentsUnread
		}
		var listed struct {
			Items []struct {
				SessionID string   `json:"session_id"`
				Title     string   `json:"title"`
				State     string   `json:"state"`
				Roles     []string `json:"roles"`
			}
			Total int `json:"total"`
		}
		if _, err := w.decode(ctx, path, answer, &listed); err != nil {
			return nil, err
		}
		for _, agent := range listed.Items {
			agents = append(agents, changeplan.Agent{ID: agent.SessionID, Title: agent.Title, State: agent.State, Role: strings.Join(agent.Roles, ", ")})
		}
		if read := (page + 1) * size; len(listed.Items) < size || read >= listed.Total {
			return agents, nil
		}
	}
	return agents, w.Note(ctx, fmt.Sprintf("Read the first %d agents of the list", agentPages*size))
}

// People reads the people the person may list.
func (w *Work) People(ctx context.Context) ([]changeplan.Person, error) {
	var people []changeplan.Person
	_, err := w.readListed(ctx, "/api/v1/people", nil, &people)
	return people, err
}

// Projects reads the projects the person may list.
func (w *Work) Projects(ctx context.Context) ([]string, error) {
	var answer struct{ Items []struct{ Key, Name string } }
	_, err := w.readListed(ctx, "/api/v2/projects", url.Values{"limit": {strconv.Itoa(pageLimit)}}, &answer)
	keys := make([]string, len(answer.Items))
	for i, project := range answer.Items {
		keys[i] = strings.TrimSpace(project.Key + " " + project.Name)
	}
	return keys, err
}

// Decide asks the server's decision model the typed questions of one step.
func (w *Work) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	request := w.request(agentwire.KindDecision)
	request.Decision = &agentwire.DecisionRequest{State: state, Questions: questions}
	var fault agentloop.Fault
	for range tries {
		answer, refusal := w.retried(ctx, request)
		if refusal != nil {
			return nil, refusal
		}
		if answer.Decision == nil {
			return nil, &agentwire.Error{Code: agentwire.CodeCallFailed, Message: "the decision brought no answer"}
		}
		if fault = answer.Decision.Fault; fault == "" {
			return answer.Decision.Answers, nil
		}
		if err := pauseFor(ctx, retryPause); err != nil {
			return nil, err
		}
	}
	return nil, changeplan.ModelFault{Fault: fault, Detail: "a typed decision"}
}

// Write asks the agent's own model for the words a plan needs, once the server says that the
// person's grant still holds.
func (w *Work) Write(ctx context.Context, system, input string) (string, error) {
	if _, refusal := w.call(ctx, w.request(agentwire.KindGrant)); refusal != nil {
		return "", refusal
	}
	if w.a.Writer == nil {
		return "", &agentwire.Error{Code: agentwire.CodeCallRefused, Message: "no writing model is configured"}
	}
	written, tokens, err := w.a.Writer.Write(ctx, system, input)
	w.tokens += tokens
	return written, err
}

// Note shows the person one line about what the run just did.
func (w *Work) Note(ctx context.Context, label string) error {
	return w.show(ctx, label, "call", map[string]string{"label": label})
}

func (w *Work) show(ctx context.Context, note, frame string, data map[string]string) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	w.step++
	_, err = w.a.Wire.Step(ctx, agentwire.StepRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step,
		Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: note, Frames: []agentwire.Frame{{Name: frame, Data: encoded}}})
	if refusal := refusalOf(err); refusal != nil {
		return refusal
	}
	return nil
}

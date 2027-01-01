package goingagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	pageLimit    = 200
	issuesMax    = 5000
	pageReads    = 4
	peopleReads  = 3
	closestMax   = 100
	searchLimit  = 50
	queryUnits   = 500
	commentsRead = 50
	textUnits    = 24000
	projectsPath = "/api/v2/projects"

	namedProjectsRead = 8
)

var _ changeplan.Source = (*Work)(nil)

func (w *Work) answer(ctx context.Context, path string, query url.Values) (agentwire.CallAnswer, error) {
	asked := path
	if len(query) != 0 {
		asked += "?" + query.Encode()
	}
	answer, refusal := w.readAnswer(ctx, asked)
	switch {
	case refusal != nil:
		return answer, refusal
	case ctx.Err() != nil:
		return answer, ctx.Err()
	}
	return answer, nil
}

func (w *Work) read(ctx context.Context, path string, query url.Values, into any) (bool, error) {
	answer, err := w.answer(ctx, path, query)
	return decoded(path, answer, err, into)
}

func (w *Work) readList(ctx context.Context, path string, query url.Values, into any) (listed, restricted bool, err error) {
	answer, err := w.answer(ctx, path, query)
	var refused struct {
		Code string `json:"code"`
	}
	if err == nil && answer.Status == http.StatusForbidden && json.Unmarshal(answer.Body, &refused) == nil &&
		refused.Code == apicode.RestrictedMember.Name() {
		return false, true, nil
	}
	listed, err = decoded(path, answer, err, into)
	return listed, false, err
}

func decoded(path string, answer agentwire.CallAnswer, err error, into any) (bool, error) {
	switch {
	case err != nil:
		return false, err
	case answer.Status == http.StatusNotFound || answer.Status == http.StatusGone || answer.Status == http.StatusForbidden:
		return false, nil
	case answer.Status != http.StatusOK || answer.Cut:
		return false, readFailed(path, answer)
	}
	if err := json.Unmarshal(answer.Body, into); err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return true, nil
}

// Read reads a route of the plan's catalogue as the person. An answer the person may not have, a
// 4xx, and a read the server refuses, such as one whose sources it cannot name, read as nothing
// there.
func (w *Work) Read(ctx context.Context, path string, query url.Values) (json.RawMessage, bool, error) {
	answer, err := w.answer(ctx, path, query)
	var refused *agentwire.Error
	switch {
	case errors.As(err, &refused) && refused.Code == apicode.AgentCallRefused.FrameName():
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case answer.Status >= http.StatusBadRequest && answer.Status < http.StatusInternalServerError:
		return nil, false, nil
	case answer.Status != http.StatusOK || answer.Cut:
		return nil, false, readFailed(path, answer)
	}
	return answer.Body, true, nil
}

func readFailed(path string, answer agentwire.CallAnswer) *agentwire.Error {
	return &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(),
		Message: fmt.Sprintf("read %s: status %d, cut %t", path, answer.Status, answer.Cut)}
}

func readCall(path string) (json.RawMessage, *agentwire.Error) {
	refused := &agentwire.Error{Code: apicode.AgentBadRequest.FrameName(), Message: fmt.Sprintf("%q is no read of this server", path)}
	asked, err := url.Parse(path)
	if err != nil || !strings.HasPrefix(asked.Path, "/api/") || asked.Host != "" || asked.Scheme != "" || asked.Fragment != "" {
		return nil, refused
	}
	values, err := url.ParseQuery(asked.RawQuery)
	if err != nil {
		return nil, refused
	}
	call := goingapi.Call{Method: http.MethodGet, Path: asked.EscapedPath()}
	for key, sent := range values {
		if call.Query == nil {
			call.Query = map[string]goingapi.QueryValues{}
		}
		call.Query[key] = sent
	}
	raw, err := call.Raw()
	if err != nil {
		return nil, refused
	}
	return raw, nil
}

func (w *Work) readAnswer(ctx context.Context, path string) (agentwire.CallAnswer, *agentwire.Error) {
	defer w.took(&w.tool, w.a.now())
	arguments, refused := readCall(path)
	if refused != nil {
		return agentwire.CallAnswer{}, refused
	}
	request := w.request(agentwire.KindRoute)
	request.Tool, request.Arguments = agentwire.ToolDispatch, arguments
	answer, refusal := w.call(ctx, request)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	if answer.Unsaved {
		w.unsaved.Store(true)
	}
	w.offer(path, answer)
	return answer, nil
}

// offer keeps the projects a list of projects gave, by key and name. The server counts one as read
// once the words a model is given name it.
func (w *Work) offer(path string, answer agentwire.CallAnswer) {
	asked, err := url.Parse(path)
	if err != nil || asked.Path != projectsPath || answer.Status != http.StatusOK {
		return
	}
	var list struct{ Items []struct{ Key, Name string } }
	if json.Unmarshal(answer.Body, &list) != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.offered == nil {
		w.offered = make(map[string]string)
	}
	for _, project := range list.Items {
		w.offered[project.Key] = project.Name
	}
}

// namedProjects gives the keys of the listed projects whose key or name the words hold, as whole
// words.
func (w *Work) namedProjects(words string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var named []string
	for key, name := range w.offered {
		if text.NamesProject(words, key, name) {
			named = append(named, key)
		}
	}
	slices.Sort(named)
	return named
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
			err = &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "read " + path + ": no such list"}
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
					err = &agentwire.Error{Code: apicode.AgentCallPanicked.FrameName(), Message: "a read of the project's issues panicked"}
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

// Closest gives the issues nearest the person's words. The server reads the search as the run's
// search origin.
func (w *Work) Closest(ctx context.Context, project, words string) ([]string, error) {
	asked, _ := text.HeadUnits16(words, queryUnits)
	var keys []string
	for offset := 0; offset < closestMax; offset += searchLimit {
		var found struct {
			Items []struct {
				Issue *struct{ Key string } `json:"issue"`
			} `json:"items"`
		}
		_, err := w.read(ctx, "/api/v2/search-results", url.Values{"q": {asked}, "project": {project}, "kind": {"issue"},
			"limit": {strconv.Itoa(searchLimit)}, "offset": {strconv.Itoa(offset)}}, &found)
		if err != nil {
			return nil, err
		}
		for _, item := range found.Items {
			if item.Issue != nil && !slices.Contains(keys, item.Issue.Key) {
				keys = append(keys, item.Issue.Key)
			}
		}
		if len(found.Items) < searchLimit {
			break
		}
	}
	return keys, nil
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

// People reads the people the person may list, and whether they may list every person. A row can move
// or leave between two pages, so each page after the first starts at the last row of the page before
// it, and a reading counts only where nothing moved; it is made again otherwise, peopleReads times at
// most. The list of people refuses a restricted member (403 RESTRICTED_MEMBER): for one they are the
// member and the people that the access record of each project of sight names, the project's owner.
func (w *Work) People(ctx context.Context) ([]changeplan.Person, bool, error) {
	for range peopleReads {
		people, whole, restricted, err := w.readPeople(ctx)
		switch {
		case restricted:
			seen, err := w.sight(ctx)
			return seen.people, false, err
		case err != nil || whole:
			return people, true, err
		}
	}
	return nil, false, fmt.Errorf("the list of people changed in each of the %d times that it was read", peopleReads)
}

func (w *Work) readPeople(ctx context.Context) (people []changeplan.Person, whole, restricted bool, err error) {
	seen, total := make(map[string]bool), 0
	for {
		var answer struct {
			Items []struct {
				Login string  `json:"login"`
				Name  *string `json:"name"`
			} `json:"items"`
			Total int `json:"total"`
		}
		listed, restricted, err := w.readList(ctx, "/api/v2/users",
			url.Values{"limit": {strconv.Itoa(pageLimit)}, "offset": {strconv.Itoa(max(len(people)-1, 0))}}, &answer)
		if err != nil || !listed {
			return people, true, restricted, err
		}
		added := answer.Items
		if len(people) == 0 {
			total = answer.Total
		} else {
			if len(added) == 0 || added[0].Login != people[len(people)-1].Email {
				return nil, false, false, nil
			}
			added = added[1:]
		}
		for _, user := range added {
			seen[user.Login] = true
			person := changeplan.Person{Email: user.Login}
			if user.Name != nil {
				person.Name = *user.Name
			}
			people = append(people, person)
		}
		switch {
		case answer.Total != total || len(seen) != len(people) || len(people) > total:
			return nil, false, false, nil
		case len(people) == total:
			return people, true, false, nil
		case len(added) == 0:
			return nil, false, false, nil
		}
	}
}

// Projects reads the projects the person may list. The list of projects refuses a restricted member
// (403 RESTRICTED_MEMBER): for one they are the projects that the run's page or words name and whose
// access record (GET /api/v2/projects/{key}/access) the member reads.
func (w *Work) Projects(ctx context.Context) ([]string, error) {
	var answer struct{ Items []struct{ Key, Name string } }
	_, restricted, err := w.readList(ctx, projectsPath, url.Values{"limit": {strconv.Itoa(pageLimit)}}, &answer)
	if restricted {
		seen, err := w.sight(ctx)
		return seen.projects, err
	}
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
		started := w.a.now()
		w.calls.Add(1)
		answer, refusal := w.retried(ctx, request)
		w.took(&w.model, started)
		if refusal != nil {
			return nil, refusal
		}
		if answer.Decision == nil {
			return nil, &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "the decision brought no answer"}
		}
		w.counted(answer.Decision.CallsUsed)
		w.tokens.Add(int64(answer.Decision.Tokens))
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
// person's grant still holds and charges the call to the run's level.
func (w *Work) Write(ctx context.Context, system, input string) (string, error) {
	if w.a.Writer == nil {
		return "", errNoWriter
	}
	return w.checked(ctx, input, changeplan.WriteTime, func(ctx context.Context, bound going.Bound, _ func()) (changeplan.Written, error) {
		return w.a.Writer.Write(ctx, bound, system, input)
	})
}

func (w *Work) counted(used int) {
	for {
		held := w.calls.Load()
		if int64(used) <= held || w.calls.CompareAndSwap(held, int64(used)) {
			return
		}
	}
}

var (
	errNoWriter = &agentwire.Error{Code: apicode.AgentCallRefused.FrameName(), Message: "no writing model is configured"}
	errNoBound  = &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "the server charged a prose call and sent no bound"}
)

func (w *Work) checked(ctx context.Context, input string, deadline time.Duration,
	write func(context.Context, going.Bound, func()) (changeplan.Written, error)) (string, error) {
	projects := w.namedProjects(input)
	charge := w.request(agentwire.KindGrant)
	charge.Prose, charge.Projects = true, projects
	w.calls.Add(1)
	answer, refusal := w.call(ctx, charge)
	switch {
	case refusal != nil:
		return "", refusal
	case answer.Bound == nil:
		return "", errNoBound
	}
	check := &grantCheck{w: w, request: w.request(agentwire.KindGrant)}
	check.request.Projects = projects
	sent := func() { w.a.calling(w.run.ID, w.run.LeaseToken, deadline) }
	defer w.a.called(w.run.ID, w.run.LeaseToken)
	gate := func(ctx context.Context) error {
		if err := check.run(ctx); err != nil {
			return err
		}
		sent()
		return nil
	}
	started := w.a.now()
	written, err := write(agentloop.WithGate(ctx, gate), going.Bound{OutputTokens: answer.Bound.OutputTokens, Effort: answer.Bound.Effort}, sent)
	w.pace.Add(int64(written.Paced))
	w.model.Add(max(int64(w.a.now().Sub(started)-written.Paced), 0))
	w.tokens.Add(int64(written.Tokens))
	if refusal := check.refused(); refusal != nil {
		return "", refusal
	}
	return written.Words, err
}

type grantCheck struct {
	w       *Work
	request agentwire.CallRequest

	mu      sync.Mutex
	refusal *agentwire.Error
}

func (c *grantCheck) run(ctx context.Context) error {
	_, refusal := c.w.call(ctx, c.request)
	if refusal == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusal == nil {
		c.refusal = refusal
	}
	return refusal
}

func (c *grantCheck) refused() *agentwire.Error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refusal
}

func (w *Work) selection(ctx context.Context, page *agentwire.RunPage) (string, error) {
	named := page.Blocks
	if len(named) == 0 && page.Block != "" {
		named = []string{page.Block}
	}
	if len(named) == 0 || page.Selection == "" {
		return "", nil
	}
	held := make([]string, 0, len(named))
	for _, ref := range named {
		var answer struct {
			Node struct{ Text string } `json:"node"`
		}
		found, err := w.read(ctx, "/api/v2/references", url.Values{"to": {ref}, "limit": {"1"}}, &answer)
		if err != nil || !found {
			return "", err
		}
		held = append(held, answer.Node.Text)
	}
	if !selectionHeld(page.Selection, held) {
		return "", nil
	}
	return page.Selection, w.Note(ctx, "Read the selected text")
}

func selectionHeld(selection string, blocks []string) bool {
	var shown strings.Builder
	for _, markdown := range blocks {
		writeShownWords(pmdoc.ReadForDisplay(markdown, pmdoc.DisplayLatest), &shown)
	}
	want := strings.Join(strings.Fields(selection), " ")
	return want != "" && strings.Contains(strings.Join(strings.Fields(shown.String()), " "), want)
}

func writeShownWords(node *pmdoc.Node, into *strings.Builder) {
	switch {
	case node == nil:
	case node.Type == "text":
		into.WriteString(node.Text)
	case node.Type == "hardbreak":
		into.WriteString("\n")
	case len(node.Children) != 0:
		for _, child := range node.Children {
			writeShownWords(child, into)
		}
		into.WriteString("\n")
	}
}

type memberSight struct {
	projects []string
	people   []changeplan.Person
}

var namedProject = regexp.MustCompile(`(?i)\b(` + keyshape.ProjectKeyShape + `)(-[1-9][0-9]*)?\b`)

func (w *Work) sight(ctx context.Context) (memberSight, error) {
	w.sightMu.Lock()
	defer w.sightMu.Unlock()
	if w.seen != nil {
		return *w.seen, nil
	}
	var seen memberSight
	add := func(login string) {
		if login != "" && !slices.ContainsFunc(seen.people, func(person changeplan.Person) bool { return person.Email == login }) {
			seen.people = append(seen.people, changeplan.Person{Email: login})
		}
	}
	add(w.run.Person)
	for _, key := range w.runProjectKeys() {
		var record struct {
			Owner  string   `json:"owner"`
			People []string `json:"people"`
		}
		found, err := w.read(ctx, "/api/v2/projects/"+url.PathEscape(key)+"/access", nil, &record)
		if err != nil {
			return memberSight{}, err
		}
		if !found {
			continue
		}
		seen.projects = append(seen.projects, key)
		add(record.Owner)
		for _, login := range record.People {
			add(login)
		}
	}
	w.seen = &seen
	return seen, nil
}

func (w *Work) runProjectKeys() []string {
	var named []string
	name := func(words string) {
		for _, found := range namedProject.FindAllStringSubmatch(words, -1) {
			key := strings.ToUpper(found[1])
			if (found[2] != "" || found[1] == key) && text.IsProjectKey(key) && !slices.Contains(named, key) && len(named) < namedProjectsRead {
				named = append(named, key)
			}
		}
	}
	if page := w.run.Page; page != nil {
		name(page.Project)
		name(page.Issue)
		name(strings.Join(page.Issues, " "))
	}
	name(w.run.Words)
	for _, turn := range w.run.Earlier {
		name(turn.Words)
	}
	return named
}

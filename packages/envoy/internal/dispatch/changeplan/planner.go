// Package changeplan turns a person's words into the changes a command-bar plan proposes.
// Typed decisions choose the operations, the issues and every value. Code reads the issues
// and builds the rows. The writing model only words the titles of new issues.
package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

const (
	maxCandidates = 240
	batchSize     = 40
	groupSample   = 10
	decisionTries = 3
	sure          = 0.9
	firmly        = 0.87
	clearly       = 0.7
	likely        = 0.5
	perhaps       = 0.3
)

// Clearly is the share at which the planner takes a decision's answer as clear. The server asks a
// last question of a long choice where one part names an option below it while another part comes
// near another option.
const Clearly = clearly

type Issue struct {
	Key       string   `json:"key"`
	Project   string   `json:"project"`
	Title     string   `json:"title"`
	Status    string   `json:"status"`
	Priority  *int     `json:"priority"`
	Labels    []string `json:"labels"`
	Parent    *string  `json:"parent"`
	BlockedBy []string `json:"blocked_by"`
	Assignee  *string  `json:"assignee"`
	DueDate   *string  `json:"due_date"`
	Claimed   bool     `json:"claimed"`
}

type Person struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

// Filter picks existing issues by what they hold now. An empty field picks on nothing, so one
// without a project picks from every project the person may see.
type Filter struct {
	Project    string
	Parent     string
	Statuses   []string
	Labels     []string
	Priorities []int
	Open       bool
}

// Source reads for the person whose request it is, asks the two models, and shows each step. Read
// answers a read the catalogue offers, at path with query, as the person, and whether it found what
// the path names. People and Projects answer too whether they are every person and every project that
// the person may see: a restricted member may list only some, and a read of many pages stops at a
// bound. Starts shows the line of a read as it begins, in the present tense, and the Note that follows
// ends that line with its own label, in the past tense.
type Source interface {
	Issue(ctx context.Context, key string) (Issue, bool, error)
	Issues(ctx context.Context, filter Filter) (found []Issue, total int, err error)
	Labels(ctx context.Context, project string) ([]string, error)
	Closest(ctx context.Context, project, words string) ([]string, error)
	Text(ctx context.Context, key string) (string, error)
	People(ctx context.Context) (people []Person, everyone bool, err error)
	Projects(ctx context.Context) (projects []string, whole bool, err error)
	Read(ctx context.Context, path string, query url.Values) (json.RawMessage, bool, error)
	Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)
	Write(ctx context.Context, system, input string) (string, error)
	Starts(ctx context.Context, label string) error
	Note(ctx context.Context, label string) error
}

func reading(ctx context.Context, notes Source, label string, read func() (string, error)) error {
	if notes == nil {
		_, err := read()
		return err
	}
	if err := notes.Starts(ctx, label); err != nil {
		return err
	}
	ended, err := read()
	if noted := notes.Note(ctx, endedLabel(ended, label)); err == nil {
		err = noted
	}
	return err
}

func endedLabel(ended, started string) string {
	if ended == "" {
		return started
	}
	return ended
}

// Request is what the person asked, on which page, and what they asked before it in the same
// conversation, the oldest first. Page is the page: its path, its project and issue, the block
// selected on it and the agent session shown on it. Selected are the issues ticked in a list on the page.
// Selection is the text the person selected in a document, given only where the person may read
// every block that it touches and those blocks show the same words; nothing else of those blocks
// is given. Blocks are the references of those blocks, given with Selection alone and never shown
// to a model. Line holds the answers of the first line's one typed decision of the same words on
// the same page, AskLine's, by question: the planner takes each question of its own that Line
// answers from it and asks only the rest. Routed holds, by member of an issue change, the value
// that the write chooser already chose for it with a write that the issue change stands in for,
// such as the state of PUT /api/v2/issues/{key}/state; the issue planner changes that member and,
// for one issue, takes the value without asking again.
type Request struct {
	Words     string
	Earlier   []Turn
	Page      going.Page
	Selected  []string
	Selection string
	Blocks    []string
	Person    string
	Now       time.Time
	Line      map[string]agentloop.Decision
	Routed    map[string]string
	suggested []suggestion
}

func (r Request) selectionInto(input map[string]any) {
	if r.Selection != "" {
		input["selected_text"] = r.Selection
	}
}

// Turn is an earlier request of the conversation. Reply is what the bar asked back. Done says that
// its plan was carried out, and Dropped that the person rejected or undid it, so nothing of it is
// to be planned again. Outside says that it read GitHub or the web, so that its reply holds words
// from outside Dispatch, which a plan never takes. Question says that the bar took its words as a
// question and answered it, so that it asked for no change and Reply is the answer. Left holds the
// lines in which the bar told the person what the turn's plan left out of its words, so that a later
// "yes, that too" or "no, that is fine" answers them.
type Turn struct {
	Words    string
	Reply    string
	Done     bool
	Dropped  bool
	Outside  bool
	Question bool
	Left     []string
}

func (r Request) whole() (words, said string, done []string) {
	open := 0
	for at, turn := range r.Earlier {
		if turn.Done {
			done = append(done, turn.Words)
		}
		if turn.Done || turn.Dropped {
			open = at + 1
		}
	}
	var b strings.Builder
	var own, answered []string
	asked := ""
	if open > 0 {
		if last := r.Earlier[open-1]; last.Done && len(last.Left) != 0 {
			fmt.Fprintf(&b, "Earlier the person asked: %s\n\nA plan of that request was carried out. It made all of it but what the bar "+
				"then said it left out, and what it made is done and is not to be planned again.", last.Words)
			own, asked = append(own, last.Words), leftSaid(last.Left)
		}
	}
	add := func(words string) {
		own = append(own, words)
		switch {
		case b.Len() == 0:
		case asked != "":
			fmt.Fprintf(&b, "\n\nAsked %q, the person answered: ", asked)
		default:
			b.WriteString("\n\nThe person then corrected this, and where the two differ the correction holds: ")
		}
		b.WriteString(words)
	}
	for _, turn := range r.Earlier[open:] {
		if turn.Question {
			answered = append(answered, answeredTurn(turn))
			continue
		}
		add(turn.Words)
		asked = turn.Reply
		if turn.Outside {
			asked = ""
		}
		if len(turn.Left) != 0 {
			asked = strings.TrimSpace(asked + " " + leftSaid(turn.Left))
		}
	}
	add(r.Words)
	words = b.String()
	if len(answered) != 0 {
		words = "Before this request, the person asked questions, which asked for no change: " + strings.Join(answered, "; ") +
			". They only show what the request means by words such as it, that or them.\n\nThe request: " + words
	}
	return words, strings.Join(own, "\n"), done
}

// leftSaid is what the bar said a plan left out, in one line.
func leftSaid(left []string) string {
	return strings.Join(left, " ")
}

// lastOffer keeps of earlier the latest turn alone, where the bar said what its plan left out, and
// nothing otherwise: what the line decision reads of a conversation (AskLine).
func lastOffer(earlier []Turn) []Turn {
	if last := len(earlier) - 1; last >= 0 && len(earlier[last].Left) != 0 && !earlier[last].Dropped {
		return earlier[last:]
	}
	return nil
}

func (r Request) carriedOut() []string {
	var carried, open []string
	for _, turn := range r.Earlier {
		switch {
		case turn.Dropped:
			open = nil
		case !turn.Question:
			if open = append(open, turn.Words); turn.Done {
				carried, open = append(carried, open...), nil
			}
		}
	}
	return carried
}

func answeredTurn(turn Turn) string {
	if turn.Reply == "" || turn.Outside {
		return fmt.Sprintf("%q", turn.Words)
	}
	return fmt.Sprintf("%q (answered: %q)", turn.Words, turn.Reply)
}

// Outcome is what planning gave: a proposal, or a question for the person. NoChange says the words
// ask for no change at all, and Question is then the planner's offer of what it can change.
type Outcome struct {
	Proposal *agentwire.PlanProposal
	Question string
	NoChange bool
}

type askError struct {
	question string
	none     bool
}

func (e askError) Error() string { return e.question }

func ask(format string, args ...any) error { return askError{question: fmt.Sprintf(format, args...)} }

// Unfound is the question about a typed key of which the person can read no issue. It says the same of
// an issue that is hidden from them as of one that does not exist.
func Unfound(key string) string {
	return "I cannot find " + key + ". Which issue do you mean?"
}

// Plan plans the issue changes that request asks for: the issues it creates, and the fields and
// claims of those that exist.
func Plan(ctx context.Context, source Source, request Request) (Outcome, error) {
	return planIssues(ctx, source, request, false)
}

func planIssues(ctx context.Context, source Source, request Request, beside bool) (Outcome, error) {
	latest, typed := issueKeys(request.Words), request.Words
	words, said, done := request.whole()
	request.Words = words
	p := &planner{ctx: ctx, source: source, request: request, typed: typed, said: said, latest: latest, done: done, beside: beside,
		issues: map[string]*Issue{}, waits: map[string][]string{}, freed: map[string][]string{}, children: map[string]bool{}, planned: map[string]bool{}}
	proposal, err := p.plan()
	var asked askError
	if errors.As(err, &asked) {
		return Outcome{Question: asked.question, NoChange: asked.none}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Proposal: proposal}, nil
}

type planner struct {
	ctx       context.Context
	source    Source
	request   Request
	typed     string
	said      string
	beside    bool
	planned   map[string]bool
	waits     map[string][]string
	freed     map[string][]string
	latest    []string
	unknown   []string
	done      []string
	issues    map[string]*Issue
	named     []string
	projects  []string
	people    []Person
	everyone  bool
	labels    []string
	targets   []string
	children  map[string]bool
	grouped   bool
	empty     []string
	notParent map[string]bool
	created   []draftIssue
	texts     map[string]string
	changes   []agentwire.PlanChange
	ticked    map[string]*Issue
	selected  []string
	unseen    []string
	known     map[int]string
	labelLeft bool
}

func (p *planner) plan() (*agentwire.PlanProposal, error) {
	if err := p.read(); err != nil {
		return nil, err
	}
	asked, err := p.intent()
	if err != nil {
		return nil, err
	}
	if !asked.changes() && p.beside {
		return nil, p.source.Note(p.ctx, leftPrefix+"the change of an issue, as I found nothing in the request to change")
	}
	if !asked.changes() {
		return nil, askError{question: "I can create or split issues, and change their status, priority, assignee, labels, parent, blockers, title, due date or claim. What should change, and on which issue?", none: true}
	}
	if asked.beyond && !p.beside {
		if err := p.source.Note(p.ctx, leftPrefix+"what the request asks beside changes to issues, for which I found no write"); err != nil {
			return nil, err
		}
	}
	if err := p.mention(asked); err != nil {
		return nil, err
	}
	if err := p.target(asked); err != nil {
		return nil, err
	}
	if asked.relies {
		if err := p.readTexts(); err != nil {
			return nil, err
		}
	}
	if asked.create {
		if err := p.draft(); err != nil {
			return nil, err
		}
	}
	if err := p.values(asked); err != nil {
		return nil, err
	}
	if err := p.dropKnown(); err != nil {
		return nil, err
	}
	switch count := len(p.changes); {
	case count == 0 && len(p.known) != 0:
		return nil, ask("These issues are already there: %s. What else should change?", joined(slices.Sorted(maps.Values(p.known))))
	case count == 0 && len(p.empty) != 0 && !p.beside:
		return nil, ask("%s", strings.Join(p.empty, " "))
	case count == 0 && len(p.empty) != 0:
		return nil, p.noteEmpty()
	case count == 0 && len(p.targets) == 0:
		return nil, ask("Which issue do you mean?")
	case count == 0 && p.beside:
		return nil, p.source.Note(p.ctx, leftPrefix+"I found nothing to change on "+joined(p.targets))
	case count == 0:
		return nil, ask("I found nothing to change on %s. What should be different?", joined(p.targets))
	case count > goingplan.MaxRows:
		return nil, ask("That is %d changes, and one plan holds %d. Which issues come first?", count, goingplan.MaxRows)
	}
	if err := p.noteEmpty(); err != nil {
		return nil, err
	}
	if err := p.noteUnplanned(asked); err != nil {
		return nil, err
	}
	return &agentwire.PlanProposal{Summary: p.summary(), Changes: p.changes}, nil
}

func (p *planner) noteEmpty() error {
	for _, empty := range p.empty {
		if err := p.source.Note(p.ctx, leftPrefix+strings.TrimSuffix(empty, ".")); err != nil {
			return err
		}
	}
	return nil
}

func (p *planner) read() error {
	var err error
	if p.projects, _, err = p.source.Projects(p.ctx); err != nil {
		return err
	}
	if p.people, p.everyone, err = p.source.People(p.ctx); err != nil {
		return err
	}
	for _, key := range issueKeys(p.request.Words) {
		found, err := p.load(key)
		if err != nil {
			return err
		}
		if !found {
			if slices.Contains(p.latest, key) {
				p.unknown = append(p.unknown, key)
			}
			continue
		}
		p.named = append(p.named, key)
	}
	if p.request.Page.Issue != "" {
		found, err := p.load(p.request.Page.Issue)
		if err != nil {
			return err
		}
		if !found {
			p.request.Page.Issue = ""
		}
	}
	p.ticked = make(map[string]*Issue, len(p.request.Selected))
	if len(p.request.Selected) == 0 {
		return nil
	}
	return reading(p.ctx, p.source, "Read the selected issues", func() (string, error) {
		for _, key := range p.request.Selected {
			if issue := p.issues[key]; issue != nil {
				p.ticked[key] = issue
			} else if issue, found, err := p.source.Issue(p.ctx, key); err != nil {
				return "", err
			} else if found {
				p.ticked[key] = &issue
			} else {
				p.unseen = append(p.unseen, key)
				continue
			}
			p.selected = append(p.selected, key)
		}
		if len(p.selected) == 0 {
			return "", nil
		}
		return "Read " + counted(len(p.selected), "selected issue"), nil
	})
}

func (p *planner) load(key string) (bool, error) {
	if p.issues[key] != nil {
		return true, nil
	}
	found := false
	err := reading(p.ctx, p.source, "Read "+key, func() (string, error) {
		issue, held, err := p.source.Issue(p.ctx, key)
		if err == nil && held {
			p.issues[key], found = &issue, true
		}
		return "", err
	})
	return found && err == nil, err
}

func (p *planner) stated(state map[string]any) map[string]any {
	state["request"] = p.request.Words
	if len(p.done) != 0 {
		state["already_done"] = p.done
	}
	if page := p.issues[p.request.Page.Issue]; page != nil {
		state["this_issue"] = page
	} else if p.request.Page.Project != "" {
		state["this_project"] = p.request.Page.Project
	}
	p.request.selectionInto(state)
	return state
}

func (p *planner) decide(state map[string]any, questions map[string]agentloop.Question) (answers, error) {
	raw, err := json.Marshal(p.stated(state))
	if err != nil {
		return nil, err
	}
	return decided(p.ctx, p.source, raw, questions)
}

func decidedOnce(ctx context.Context, source decider, state json.RawMessage, questions map[string]agentloop.Question, beside ...string) (answers, error) {
	required := maps.Clone(questions)
	for _, id := range beside {
		delete(required, id)
	}
	for try := 1; ; try++ {
		found, err := source.Decide(ctx, state, questions)
		if err != nil {
			return nil, err
		}
		id := misanswered(required, found)
		if id == "" {
			for _, id := range beside {
				if misanswered(map[string]agentloop.Question{id: questions[id]}, found) != "" {
					delete(found, id)
				}
			}
			return found, nil
		}
		if try == decisionTries {
			return nil, ModelFault{Fault: agentloop.FaultMalformed, Detail: "a typed decision left " + id + " without an answer it offered"}
		}
	}
}

func misanswered(questions map[string]agentloop.Question, found answers) string {
	for id, question := range questions {
		answer, answered := found[id]
		if !answered {
			return id
		}
		if question.Type != "choice" {
			continue
		}
		var offered map[string]string
		if json.Unmarshal(question.Criteria, &offered) != nil {
			return id
		}
		if _, held := offered[answer.Choice]; !held {
			return id
		}
	}
	return ""
}

const issuesPath = "/api/v2/issues"

func (p *planner) update(key string, body map[string]any, needs ...int) error {
	return p.call(http.MethodPatch, issuesPath+"/"+key, body, needs...)
}

func (p *planner) call(method, path string, body map[string]any, needs ...int) error {
	arguments := map[string]any{"method": method, "path": path}
	if body != nil {
		arguments["body"] = body
	}
	raw, err := json.Marshal(arguments)
	if err != nil {
		return err
	}
	p.changes = append(p.changes, agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: raw, Needs: needs})
	if strings.HasSuffix(path, "/claim") {
		p.planned["claim"] = true
	}
	for name := range body {
		if method != http.MethodPost || name != "title" {
			p.planned[name] = true
		}
	}
	return nil
}

func changedIssue(change agentwire.PlanChange) string {
	var call struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	}
	_ = json.Unmarshal(change.Arguments, &call)
	if call.Method == http.MethodPost && call.Path == issuesPath {
		return ""
	}
	key, _, _ := strings.Cut(strings.TrimPrefix(call.Path, issuesPath+"/"), "/")
	return key
}

func (p *planner) summary() string {
	touched := map[string]bool{}
	created := 0
	for _, change := range p.changes {
		if key := changedIssue(change); key == "" {
			created++
		} else {
			touched[key] = true
		}
	}
	var parts []string
	if created != 0 {
		parts = append(parts, "File "+counted(created, "issue"))
	}
	if len(touched) != 0 {
		keys := slices.Sorted(maps.Keys(touched))
		verb := "Change "
		if created != 0 {
			verb = "change "
		}
		if len(keys) > 3 {
			parts = append(parts, verb+counted(len(keys), "issue"))
		} else {
			parts = append(parts, verb+joined(keys))
		}
	}
	return strings.Join(parts, " and ")
}

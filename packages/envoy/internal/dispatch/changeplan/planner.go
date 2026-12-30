// Package changeplan turns a person's words into the changes a command-bar plan proposes.
// Typed decisions choose the operations, the issues and every value. Code reads the issues
// and builds the rows. The writing model only words the titles of new issues.
package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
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

// Source reads for the person whose request it is, asks the two models, and shows each step.
type Source interface {
	Issue(ctx context.Context, key string) (Issue, bool, error)
	Issues(ctx context.Context, filter Filter) (found []Issue, total int, err error)
	Labels(ctx context.Context, project string) ([]string, error)
	Closest(ctx context.Context, project, words string) ([]string, error)
	Text(ctx context.Context, key string) (string, error)
	People(ctx context.Context) ([]Person, error)
	Projects(ctx context.Context) ([]string, error)
	Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)
	Agents(ctx context.Context, issue string) ([]Agent, error)
	Documents(ctx context.Context, owner string) ([]Document, error)
	FindDocuments(ctx context.Context, project, words string) ([]Document, error)
	DocumentBlocks(ctx context.Context, document string) ([]DocumentBlock, error)
	Write(ctx context.Context, system, input string) (string, error)
	Note(ctx context.Context, label string) error
}

// Request is what the person asked, on which page, and what they asked before it in the same
// conversation, the oldest first.
type Request struct {
	Words   string
	Earlier []Turn
	Issue   string
	Project string
	Path    string
	Person  string
	Now     time.Time
}

// Turn is an earlier request of the conversation. Reply is what the bar asked back. Done says that
// its plan was carried out, and Dropped that the person rejected or undid it, so nothing of it is
// to be planned again.
type Turn struct {
	Words   string
	Reply   string
	Done    bool
	Dropped bool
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
	var own []string
	asked := ""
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
		add(turn.Words)
		asked = turn.Reply
	}
	add(r.Words)
	return b.String(), strings.Join(own, "\n"), done
}

func (r Request) filed() bool {
	if fileSaid.MatchString(r.Words) {
		return true
	}
	for at := len(r.Earlier) - 1; at >= 0 && r.Earlier[at].Reply != "" && !r.Earlier[at].Done && !r.Earlier[at].Dropped; at-- {
		if fileSaid.MatchString(r.Earlier[at].Words) {
			return true
		}
	}
	return false
}

type Outcome struct {
	Proposal *agentwire.PlanProposal
	Question string
}

type askError struct{ question string }

func (e askError) Error() string { return e.question }

func ask(format string, args ...any) error { return askError{fmt.Sprintf(format, args...)} }

// Unfound is the question about a typed key of which the person can read no issue. It says the same of
// an issue that is hidden from them as of one that does not exist.
func Unfound(key string) string {
	return "I cannot find " + key + ". Which issue do you mean?"
}

func Plan(ctx context.Context, source Source, request Request) (Outcome, error) {
	latest, typed, filed := issueKeys(request.Words), request.Words, request.filed()
	words, said, done := request.whole()
	request.Words = words
	p := &planner{ctx: ctx, source: source, request: request, typed: typed, said: said, latest: latest, done: done, filed: filed, act: "change",
		issues: map[string]*Issue{}, waits: map[string][]string{}, freed: map[string][]string{}, children: map[string]bool{}, planned: map[string]bool{},
		createdRow: map[int]int{}, reopenRow: map[string]int{}, doubts: map[string]map[string]string{}, shut: map[string][]string{}, settled: map[string]bool{}}
	proposal, err := p.plan()
	var asked askError
	if errors.As(err, &asked) {
		return Outcome{Question: asked.question}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Proposal: proposal}, nil
}

type planner struct {
	ctx            context.Context
	source         Source
	request        Request
	typed          string
	said           string
	filed          bool
	act            string
	releaseDoubted bool
	planned        map[string]bool
	waits          map[string][]string
	freed          map[string][]string
	latest         []string
	unknown        []string
	done           []string
	issues         map[string]*Issue
	named          []string
	projects       []string
	people         []Person
	labels         []string
	targets        []string
	children       map[string]bool
	grouped        bool
	created        []draftIssue
	drafted        []map[string]any
	createdRow     map[int]int
	reopenRow      map[string]int
	doubts         map[string]map[string]string
	texts          map[string]string
	changes        []agentwire.PlanChange
	held           []heldValue
	shut           map[string][]string
	settled        map[string]bool
	edited         []string
	documented     []documentRows
	rewritten      []string
}

func (p *planner) plan() (*agentwire.PlanProposal, error) {
	if err := p.read(); err != nil {
		return nil, err
	}
	asked, err := p.intent()
	if err != nil {
		return nil, err
	}
	if !asked.changes() {
		return nil, ask("I can create or split issues, change their status, priority, assignee, labels, parent, blockers, title, due date or claim, comment on issues, message the agents that work on them, suggest changes to documents and write new ones. What should change, and on which issue?")
	}
	if asked.beyond {
		if err := p.source.Note(p.ctx, "Left out: I cannot ask people questions or delete anything, yet"); err != nil {
			return nil, err
		}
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
	if err := p.documents(asked); err != nil {
		return nil, err
	}
	if err := p.words(asked); err != nil {
		return nil, err
	}
	if err := p.leaveUnmade(); err != nil {
		return nil, err
	}
	switch count := len(p.changes); {
	case count == 0 && len(p.shut) != 0:
		return nil, ask("%s. Should I reopen %s first?", p.closedWords(), map[bool]string{true: "it", false: "them"}[len(p.shut) == 1])
	case count == 0 && len(p.held) != 0:
		return nil, ask("%s. What else should change?", p.heldWords())
	case count == 0 && len(p.targets) == 0:
		return nil, ask("Which issue do you mean?")
	case count == 0:
		return nil, ask("I found nothing to change on %s. What should be different?", joined(p.targets))
	case count > goingplan.MaxRows:
		return nil, ask("That is %d changes, and one plan holds %d. Which issues come first?", count, goingplan.MaxRows)
	}
	if err := p.noteUnplanned(asked); err != nil {
		return nil, err
	}
	p.changes = documentsBeforeClosing(p.changes)
	return &agentwire.PlanProposal{Summary: p.summary(), Changes: p.changes}, nil
}

func documentsBeforeClosing(changes []agentwire.PlanChange) []agentwire.PlanChange {
	issueOf := func(change agentwire.PlanChange) (issue string, closes bool) {
		var args struct{ Issue, Status string }
		_ = json.Unmarshal(change.Arguments, &args)
		return args.Issue, change.Tool == "dispatch_issue_update" && args.Status == "done"
	}
	placed := make(map[int]int, len(changes))
	order := make([]int, 0, len(changes))
	place := func(at int) {
		placed[at] = len(order)
		order = append(order, at)
	}
	for at, change := range changes {
		if _, done := placed[at]; done {
			continue
		}
		if closed, closes := issueOf(change); closes {
			for later := at + 1; later < len(changes); later++ {
				issue, _ := issueOf(changes[later])
				ready := !slices.ContainsFunc(changes[later].Needs, func(need int) bool { _, done := placed[need]; return !done })
				if issue == closed && documentTools[changes[later].Tool] && ready {
					place(later)
				}
			}
		}
		place(at)
	}
	ordered := make([]agentwire.PlanChange, len(changes))
	for to, from := range order {
		ordered[to] = changes[from]
		ordered[to].Needs = nil
		for _, need := range changes[from].Needs {
			ordered[to].Needs = append(ordered[to].Needs, placed[need])
		}
		slices.Sort(ordered[to].Needs)
	}
	return ordered
}

var documentTools = map[string]bool{"dispatch_artifact": true, "dispatch_suggest": true, "dispatch_doc_edit": true}

func (p *planner) read() error {
	var err error
	if p.projects, err = p.source.Projects(p.ctx); err != nil {
		return err
	}
	if p.people, err = p.source.People(p.ctx); err != nil {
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
	if p.request.Issue != "" {
		found, err := p.load(p.request.Issue)
		if err != nil {
			return err
		}
		if !found {
			p.request.Issue = ""
		}
	}
	return nil
}

func (p *planner) load(key string) (bool, error) {
	if p.issues[key] != nil {
		return true, nil
	}
	issue, found, err := p.source.Issue(p.ctx, key)
	if err != nil || !found {
		return false, err
	}
	p.issues[key] = &issue
	return true, p.source.Note(p.ctx, "Read "+key)
}

func (p *planner) decide(state map[string]any, questions map[string]agentloop.Question) (answers, error) {
	if _, set := state["request"]; !set {
		state["request"] = p.request.Words
	}
	if len(p.done) != 0 {
		state["already_done"] = p.done
	}
	if page := p.issues[p.request.Issue]; page != nil {
		state["this_issue"] = page
	} else if p.request.Project != "" {
		state["this_project"] = p.request.Project
	}
	p.openDocument(state)
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		found, err := p.source.Decide(p.ctx, raw, questions)
		if err != nil {
			return nil, err
		}
		id := misanswered(questions, found)
		if id == "" {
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

func (p *planner) change(tool string, arguments map[string]any, needs ...int) error {
	raw, err := json.Marshal(arguments)
	if err != nil {
		return err
	}
	p.changes = append(p.changes, agentwire.PlanChange{Tool: tool, Arguments: raw, Needs: needs})
	p.planned[tool] = true
	for name := range arguments {
		if tool != "dispatch_issue" || name != "title" {
			p.planned[name] = true
		}
	}
	return nil
}

func (p *planner) summary() string {
	touched, commented, messaged := map[string]bool{}, map[string]bool{}, map[string]bool{}
	created := 0
	for _, change := range p.changes {
		var arguments struct {
			Issue   string `json:"issue"`
			Session string `json:"session"`
		}
		_ = json.Unmarshal(change.Arguments, &arguments)
		switch {
		case documentTools[change.Tool]:
		case change.Tool == "dispatch_comment":
			commented[arguments.Issue] = true
		case change.Tool == "dispatch_send_to_agent":
			messaged[arguments.Session] = true
		case arguments.Issue == "":
			created++
		default:
			touched[arguments.Issue] = true
		}
	}
	var parts []string
	if created != 0 {
		parts = append(parts, "File "+counted(created, "issue"))
	}
	if len(touched) != 0 {
		keys := slices.Sorted(mapsKeys(touched))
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
	if len(commented) != 0 {
		keys := slices.Sorted(mapsKeys(commented))
		if len(keys) > 3 {
			parts = append(parts, "comment on "+counted(len(keys), "issue"))
		} else {
			parts = append(parts, "comment on "+joined(keys))
		}
	}
	if len(messaged) != 0 {
		parts = append(parts, "message "+counted(len(messaged), "agent"))
	}
	parts = append(parts, p.documentParts()...)
	summary := strings.Join(parts, " and ")
	if summary == "" {
		return ""
	}
	return strings.ToUpper(summary[:1]) + summary[1:]
}

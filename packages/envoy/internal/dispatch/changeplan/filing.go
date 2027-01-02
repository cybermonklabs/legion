package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	fileTitleMax = 120
	fileSpecMax  = 1200

	fileTitleQuestion = "What should the title of the new issue be?"
	fileAsks          = "asks:file"
	fileSpecUnsaid    = leftPrefix + "the spec, which says what neither your words nor the records I read say"
	fileTitleUnsaid   = leftPrefix + "the title I wrote, which says what neither your words nor the records I read say"
	fileFact          = "Does %s state a fact that none of `request`, `selected_text`, `this_issue` and `selected_issues` gives, such as a cause, an event, a state, a plan, an owner, a date, a number or the name of a person, a team or an organisation? Answer no when it only restates what they say in other words, or names the result they ask for."
)

const fileRules = `You write the title and the short spec of one new issue for an issue tracker, from what a person asked and from what is on their page.
The input is JSON: "request", the words the person typed; "selected_text", the text they selected in a document, when there is one; "page_issue", the issue whose page is open, when there is one; "selected_issues", the issues ticked on the page, when there are any.
Answer with JSON alone: {"title":"...","spec":"..."}.
The title states the problem or the result in at most 90 characters. When "request" gives a title, copy it exactly, without its quotation marks. Otherwise write a short, specific title that starts with a capital letter and ends with no full stop.
The spec is Markdown of at most 1200 characters. Write in it only what "request", "selected_text", "page_issue" and "selected_issues" say. Quote or restate their words; where "selected_text" holds the text the person selected, the spec restates that text.
Write no fact that they do not give: no cause, no plan, no owner, no date, no measurement, no issue key and no name of your own. Do not guess why the thing is wanted or how it is to be done.
When they give nothing beyond the title, answer "spec": "".`

var titleWords = regexp.MustCompile(`[\p{L}\p{N}]+`)

type filedIssue struct {
	Title string `json:"title"`
	Spec  string `json:"spec"`
}

// File plans the one issue that the command bar's File line creates from the person's words: one
// call of POST /api/v2/issues, whose body carries the title, the project, the parent, the priority
// and the spec. The writing model gives the title and a short spec of what the words and the page
// say; typed decisions choose the project, the parent and the priority. It asks a question, as
// Plan does, when no project can be found.
func File(ctx context.Context, source Source, request Request) (Outcome, error) {
	latest, typed := issueKeys(request.Words), request.Words
	words, said, done := request.whole()
	request.Words = words
	p := &planner{ctx: ctx, source: source, request: request, typed: typed, said: said, latest: latest, done: done,
		issues: map[string]*Issue{}, waits: map[string][]string{}, freed: map[string][]string{}, children: map[string]bool{}, planned: map[string]bool{}}
	proposal, err := p.file()
	var asked askError
	if errors.As(err, &asked) {
		return Outcome{Question: asked.question}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Proposal: proposal}, nil
}

func (p *planner) file() (*agentwire.PlanProposal, error) {
	if err := p.read(); err != nil {
		return nil, err
	}
	written, err := p.write()
	if err != nil {
		return nil, err
	}
	arguments, err := p.fileValues(&written)
	if err != nil {
		return nil, err
	}
	if written.Spec != "" {
		arguments["spec"] = written.Spec
	}
	if parent, held := arguments["parent"].(string); held {
		known, err := p.knownChild(map[string][]Issue{}, parent, written.Title)
		if err != nil {
			return nil, err
		}
		if err := p.noteKnown(known, parent, written.Title); err != nil {
			return nil, err
		}
	}
	if err := p.call(http.MethodPost, issuesPath, arguments); err != nil {
		return nil, err
	}
	return &agentwire.PlanProposal{Summary: p.summary(), Changes: p.changes}, nil
}

func (p *planner) write() (filedIssue, error) {
	input := map[string]any{"request": p.request.Words}
	p.request.selectionInto(input)
	if page := p.issues[p.request.Page.Issue]; page != nil {
		input["page_issue"] = page
	}
	if len(p.selected) != 0 {
		input["selected_issues"] = p.tickedShown()
	}
	answer, err := p.source.Write(p.ctx, fileRules, string(encoded(input)))
	if err != nil {
		return filedIssue{}, err
	}
	written, ok := filedFrom(answer)
	if !ok {
		return filedIssue{}, p.askTitle("Wrote no title for the new issue")
	}
	said := p.fileSaid()
	if _, claim, _ := strings.Cut(written.Title, " "); len(unsaid(written.Title, said)) != 0 || len(unsupported(claim, said)) != 0 {
		return filedIssue{}, p.askTitle(fileTitleUnsaid)
	}
	if text.Units16(written.Title) > fileTitleMax {
		written.Title = cutUnits(written.Title, fileTitleMax)
	}
	if written.Spec, err = p.keptSpec(written.Spec, said); err != nil {
		return filedIssue{}, err
	}
	if err := p.source.Note(p.ctx, "Wrote the title of the new issue"); err != nil {
		return filedIssue{}, err
	}
	return written, nil
}

func (p *planner) askTitle(note string) error {
	if err := p.source.Note(p.ctx, note); err != nil {
		return err
	}
	return ask(fileTitleQuestion)
}

func (p *planner) keptSpec(spec, said string) (string, error) {
	switch {
	case text.Units16(spec) > fileSpecMax:
		return "", p.source.Note(p.ctx, leftPrefix+"the spec, which came out longer than "+counted(fileSpecMax, "character"))
	case len(unsaid(spec, said)) != 0 || len(unsupported(spec, said)) != 0:
		return "", p.source.Note(p.ctx, fileSpecUnsaid)
	}
	return spec, nil
}

func (p *planner) leaveOutSpec(written *filedIssue) error {
	written.Spec = ""
	return p.source.Note(p.ctx, fileSpecUnsaid)
}

func (p *planner) fileSaid() string {
	said := []string{p.request.Words}
	if p.request.Selection != "" {
		said = append(said, p.request.Selection)
	}
	if page := p.issues[p.request.Page.Issue]; page != nil {
		said = append(said, plainJSON(page))
	}
	if len(p.selected) != 0 {
		said = append(said, plainJSON(p.tickedShown()))
	}
	return strings.Join(said, "\n")
}

func filedFrom(answer string) (filedIssue, bool) {
	from, to := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	var written filedIssue
	if from < 0 || to < from || json.Unmarshal([]byte(answer[from:to+1]), &written) != nil {
		return filedIssue{}, false
	}
	written.Title, written.Spec = strings.TrimSpace(written.Title), strings.TrimSpace(written.Spec)
	return written, written.Title != ""
}

func cutUnits(words string, units int) string {
	kept := make([]rune, 0, len(words))
	for _, letter := range words {
		if text.Units16(string(append(kept, letter))) > units {
			break
		}
		kept = append(kept, letter)
	}
	return strings.TrimSpace(string(kept))
}

func (p *planner) fileValues(written *filedIssue) (map[string]any, error) {
	projects := p.projectOptions()
	if len(projects) == 0 {
		return nil, ask("Which project should hold the new issue?")
	}
	p.created = []draftIssue{{Title: written.Title}}
	questions := map[string]agentloop.Question{"priority:$0": choice(with(priorityOptions(), none, "`request` states no priority for it."),
		"Which priority does `request` state for the new issue `new_issue`? Answer none unless `request` itself states one."),
		"unsaid:title": noul(fileFact, "the title `new_issue`"),
		fileAsks:       noul("Does `request` ask Dispatch to file, log, open, create, raise or track an issue, with words that are no part of the issue's own title, such as `please log a bug:` or `can you open a ticket for`? Answer no when `request` is only the issue's title or what it is about, with any prefix that names an area or a kind of issue, such as `Search:` or `Bug:`.")}
	state := map[string]any{"new_issue": written.Title}
	if written.Spec != "" {
		state["new_issue_spec"] = written.Spec
		questions["unsaid:spec"] = noul(fileFact, "the spec `new_issue_spec`")
	}
	if len(p.selected) != 0 {
		state["selected_issues"] = p.tickedShown()
	}
	if len(projects) > 1 {
		questions["project:$0"] = choice(projects, "In which project should the new issue `new_issue` be created?")
	}
	parents := p.relatives("")
	delete(parents, "$0")
	if len(parents) != 0 {
		state["parents"] = p.shown(append(p.named, p.request.Page.Issue))
		questions["parent:$0"] = choice(with(maps.Clone(parents), none, "No parent: the new issue stands on its own."), "%s", p.parentQuestion())
	}
	found, err := p.decide(state, questions)
	if err != nil {
		return nil, err
	}
	if typed := p.typedTitle(written.Title, found); typed != "" {
		written.Title = typed
		p.created[0].Title = typed
	} else if found.yes("unsaid:title") {
		return nil, p.askTitle(fileTitleUnsaid)
	}
	if found.yes("unsaid:spec") {
		if err := p.leaveOutSpec(written); err != nil {
			return nil, err
		}
	}
	project, err := p.filedProject(projects, found)
	if err != nil {
		return nil, err
	}
	arguments := map[string]any{"title": written.Title, "project": project}
	parent, err := p.filedParent(parents, found)
	if err != nil {
		return nil, err
	}
	if parent != "" {
		arguments["parent"] = parent
	}
	if answer := found["priority:$0"]; answer.Confidence > clearly && answer.Choice != none && answer.Choice != "" {
		arguments["priority"] = number(answer.Choice)
	}
	return arguments, nil
}

func (p *planner) typedTitle(written string, found answers) string {
	typed := strings.TrimSpace(p.typed)
	if found.yes(fileAsks) || text.Units16(typed) > fileTitleMax {
		return ""
	}
	left := map[string]int{}
	for _, word := range titleWords.FindAllString(strings.ToLower(typed), -1) {
		left[word]++
	}
	kept := titleWords.FindAllString(strings.ToLower(written), -1)
	for _, word := range kept {
		if left[word] == 0 {
			return ""
		}
		left[word]--
	}
	if len(kept) == 0 {
		return ""
	}
	return typed
}

func (p *planner) parentQuestion() string {
	if p.request.Page.Issue != "" && p.issues[p.request.Page.Issue] != nil {
		return "Under which issue does the new issue `new_issue` go? The page's issue " + p.request.Page.Issue +
			" holds it, since the person filed it from that page, unless `request` says the new issue is top-level, separate or under nothing, or `request` names another issue as its parent."
	}
	return "Under which issue does `request` ask to put the new issue `new_issue`, as its child, sub-issue, part or follow-up? Answer none unless `request` says so."
}

func (p *planner) filedParent(parents map[string]string, found answers) (string, error) {
	answer := found["parent:$0"]
	switch {
	case answer.Choice == none && answer.Confidence > clearly:
		return "", nil
	case answer.Choice != "" && answer.Choice != none && answer.Confidence > clearly:
		return answer.Choice, nil
	case slices.ContainsFunc(p.named, func(key string) bool { return key != p.request.Page.Issue }):
		return "", ask("Which issue should hold the new issue: %s or none?", strings.Join(slices.Sorted(maps.Keys(parents)), ", "))
	}
	return p.request.Page.Issue, nil
}

func (p *planner) filedProject(projects map[string]string, found answers) (string, error) {
	if len(projects) == 1 {
		for key := range projects {
			return key, nil
		}
	}
	if answer := found["project:$0"]; answer.Confidence > clearly && projects[answer.Choice] != "" {
		return answer.Choice, nil
	}
	return "", ask("Which project should hold the new issue: %s?", either(slices.Sorted(maps.Keys(projects))))
}

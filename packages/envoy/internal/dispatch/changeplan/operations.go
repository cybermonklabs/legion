package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	noWrite       = "nothing"
	noRoute       = "none"
	issueGroup    = "issues"
	groupFloor    = 0.1
	groupsWeighed = 3
	routeFloor    = 0.4
	summaryRunes  = 400
)

var (
	sentenceEnd   = regexp.MustCompile(`\.(\s|$)`)
	parenthetical = regexp.MustCompile(`\s*\([^()]*\)`)
)

const askedOn = "`request` was typed by a person in Dispatch's command bar on `page`. "

const writesNothing = "No write. The words name or describe something to find or open: a key, a title or a few words of one (a " +
	"title can read like an instruction or a bug report), a topic, a person, a document's name, or words quoted from an item. " +
	"Or they only ask a question, or ask for an answer that Dispatch's records give: a fact, a status, a summary, an " +
	"explanation, a list, a count, a table, a chart or a trend, also about changes that were made. Or they ask for a write " +
	"that only an agent session makes, such as a phase handoff."

const instructsQuestion = "Does `request` tell or ask the assistant to do something: an instruction, a polite request, or a " +
	"statement of a fact for Dispatch to record, such as who owns an issue now or that a check passed? Answer no when it is " +
	"only a few words that name or describe something to find, such as a title, a topic, a name, a bug as its title would " +
	"say it, or words quoted from an item, and when it only asks a question."

const severalQuestion = "Does `request` ask the assistant for two or more different writes in Dispatch, such as a change of " +
	"an issue and a comment, a claim and a new priority, or a new project and a new issue in it? Answer no when it asks for " +
	"one write, also when it asks for it on several records, when it asks for one write and a question that the assistant " +
	"answers, and when it asks for no write."

const countQuestion = "How many different kinds of write in Dispatch does `request` ask the assistant to make? Count kinds " +
	"of write, not records: one write made on several records, or one request that makes several like records, such as " +
	"three new issues or a comment on each of two issues, is one write. A question that the assistant answers is no write."

var writeCounts = map[string]string{
	"0": "No write.",
	"1": "One kind of write, also one made on several records or one that makes several like records.",
	"2": "Two different kinds of write.",
	"3": "Three different kinds of write.",
	"4": "Four or more different kinds of write.",
}

const sessionMessage = "POST /api/v2/agents/{session_id}/messages"

const sessionOnIssueQuestion = "Does the AI agent session that `request` speaks of work on an issue that `request` or " +
	"`page` names, or hold that issue's claim? Answer no when `request` speaks of no agent session."

type postRule struct{ id, question, rule string }

var postRules = []postRule{
	{"agent", "Does `request` ask to tell, ask or hand work to an AI agent session, such as the session that holds an issue's " +
		"claim or works on it? Answer no when the words only ask the assistant that reads them to do something, and when they " +
		"ask something of a person.",
		"A message, a request or work for an agent session is a message on the issue that the session works on, never a " +
			"message to the session itself, which is only for a session that works on no issue. "},
	{"suggest", "Does `request` ask to suggest or propose new words for a document, for its author to accept or reject, " +
		"rather than to change the document at once?",
		"A suggested or proposed wording for a document, which its author accepts or rejects, is a comment on the quote it " +
			"would replace, never an edit of the document. "},
	{"feedback", "Does `request` ask to comment on, reply to, or leave feedback on a document, a section, a paragraph or a " +
		"quote of it?",
		"A comment, a reply or feedback on one of an issue's documents (its spec, plan, design or notes) is a comment on that " +
			"issue; only a project's own documents take comments of their own. "},
}

// Choice is what ChooseOperations chose: the names of the catalogue's write operations, in the order
// chosen; Asked, how many writes the first call counted in the words, where 4 stands for four or
// more; and Planner, true when at least one write was chosen and Asked is more, so that only the
// planner's full run can hold every write the words ask for.
type Choice struct {
	Operations []string
	Asked      int
	Planner    bool
}

// ChooseOperations chooses the catalogue's write operations that request asks for, in the order
// chosen, and none when it asks for no write (Choice). Chained typed judgments choose them from the
// catalogue's own words, against the request and the page it was typed on. The first call asks
// together which group of records the first write falls in, with an explicit answer that the words
// ask for no write; whether they tell the assistant to do something; whether they ask for more than
// one write; how many writes they ask for; whether they ask for a comment, a suggestion or a message
// to an agent, which the bar posts on an issue; and whether the agent session they speak of works on
// an issue that they or the page name. The second asks the route among the operations of the groups
// that the first answer weighs, with an explicit answer that none fits, and, when the words ask for
// more than one write, the group of the next one; a next group that is the group of the chosen route
// is read as the first answer's group. The third asks the next route among that group's operations,
// and the issue group's where the first answer asks for a write the bar posts on an issue. Where the
// words ask for three writes, or four or more, the next group and its route are asked again, once
// or until no other write is chosen. A message to an agent session that works on a named issue is
// never offered the message to the session itself. Words that tell the assistant nothing choose no
// operation, and so does a route chosen with a probability under 0.4 where the words ask for one
// write. Where the first call counts more writes in the words than the ones chosen, and one was
// chosen at least, the choice says so in Planner.
func ChooseOperations(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue) (Choice, error) {
	writes := map[string][]goingapi.Operation{}
	for _, operation := range catalogue.Operations() {
		if operation.Writes() {
			writes[operation.Group] = append(writes[operation.Group], operation)
		}
	}
	if len(writes) == 0 {
		return Choice{}, nil
	}
	words, _, _ := request.whole()
	page := going.Page{Path: request.Path, Project: request.Project, Issue: request.Issue, Block: request.Block}
	state, err := json.Marshal(map[string]string{"request": words, "page": page.Words()})
	if err != nil {
		return Choice{}, err
	}
	c := chooser{ctx: ctx, source: source, state: state, writes: writes}
	return c.choose()
}

type chooser struct {
	ctx    context.Context
	source Source
	state  json.RawMessage
	writes map[string][]goingapi.Operation
}

func (c chooser) choose() (Choice, error) {
	first := map[string]agentloop.Question{
		"group":            choice(c.groupOptions(true), "%sWhich write in Dispatch does `request` ask the assistant to make? When it asks for several writes, choose the group of the first.", askedOn),
		"instructs":        noul("%s", instructsQuestion),
		"several":          noul("%s%s", askedOn, severalQuestion),
		"count":            choice(writeCounts, "%s%s", askedOn, countQuestion),
		"session-on-issue": noul("%s%s", askedOn, sessionOnIssueQuestion),
	}
	for _, rule := range postRules {
		first["rule:"+rule.id] = noul("%s%s", askedOn, rule.question)
	}
	found, err := c.decide(first)
	if err != nil {
		return Choice{}, err
	}
	asked, _ := strconv.Atoi(found.pick("count"))
	choose := func(chosen ...goingapi.Operation) (Choice, error) {
		return Choice{Operations: names(chosen), Asked: asked, Planner: len(chosen) > 0 && len(chosen) < asked}, nil
	}
	group := found.pick("group")
	if group == noWrite || !found.yes("instructs") {
		return choose()
	}
	var rules strings.Builder
	weighed := c.weighed(found["group"])
	for _, rule := range postRules {
		if found.yes("rule:" + rule.id) {
			rules.WriteString(rule.rule)
			if _, held := c.writes[issueGroup]; held && !slices.Contains(weighed, issueGroup) {
				weighed = append(weighed, issueGroup)
			}
		}
	}
	onIssue := found.yes("rule:agent") && found.yes("session-on-issue")
	offer := func(groups ...string) []goingapi.Operation {
		var operations []goingapi.Operation
		for _, held := range groups {
			for _, operation := range c.writes[held] {
				if !onIssue || operation.Name != sessionMessage {
					operations = append(operations, operation)
				}
			}
		}
		return operations
	}
	offered := offer(weighed...)
	second := map[string]agentloop.Question{
		"route": choice(routeOptions(offered, nil, "None of these: `request` asks for no write of these kinds."), "%s%sWhich of these writes does `request` ask the assistant to make?", askedOn, rules.String()),
	}
	several := found.yes("several")
	more := 0
	switch found.pick("count") {
	case "3":
		more = 1
	case "4":
		more = len(c.writes)
	}
	if several {
		second["next"] = choice(c.groupOptions(false), "%sBeside a write of this kind: %s which other write in Dispatch does `request` also ask the assistant to make?",
			askedOn, described(c.writes[group]))
	}
	routed, err := c.decide(second)
	if err != nil {
		return Choice{}, err
	}
	route := routed.pick("route")
	if route == noRoute || !several && chosenLikelihood(routed["route"]) < routeFloor {
		return choose()
	}
	chosen := []goingapi.Operation{offered[slices.IndexFunc(offered, func(operation goingapi.Operation) bool { return operation.Name == route })]}
	next := routed.pick("next")
	if !several || next == noRoute {
		return choose(chosen...)
	}
	if next != group && chosen[0].Group == next {
		next = group
	}
	for {
		groups := []string{next}
		if rules.Len() > 0 && next != issueGroup {
			groups = append(groups, issueGroup)
		}
		nextOffered := offer(groups...)
		routed, err = c.decide(map[string]agentloop.Question{
			"route": choice(routeOptions(nextOffered, names(chosen), "None of these: `request` asks for no other write of these kinds."), "%s%sBeside %s which other write does `request` also ask the assistant to make?",
				askedOn, rules.String(), beside(chosen)),
		})
		if err != nil {
			return Choice{}, err
		}
		also := routed.pick("route")
		if also == noRoute {
			break
		}
		chosen = append(chosen, nextOffered[slices.IndexFunc(nextOffered, func(operation goingapi.Operation) bool { return operation.Name == also })])
		if more == 0 {
			break
		}
		more--
		routed, err = c.decide(map[string]agentloop.Question{
			"more": choice(c.groupOptions(false), "%sBeside %s which other write in Dispatch does `request` also ask the assistant to make?", askedOn, beside(chosen)),
		})
		if err != nil {
			return Choice{}, err
		}
		if next = routed.pick("more"); next == noRoute {
			break
		}
	}
	return choose(chosen...)
}

func names(operations []goingapi.Operation) []string {
	var named []string
	for _, operation := range operations {
		named = append(named, operation.Name)
	}
	return named
}

func beside(chosen []goingapi.Operation) string {
	said := make([]string, len(chosen))
	for at, operation := range chosen {
		said[at] = summary(operation)
	}
	if len(chosen) == 1 {
		return "this write: " + said[0]
	}
	return "these writes: " + strings.Join(said, "; ")
}

func (c chooser) decide(questions map[string]agentloop.Question) (answers, error) {
	for try := 1; ; try++ {
		found, err := c.source.Decide(c.ctx, c.state, questions)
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

func (c chooser) groupOptions(first bool) map[string]string {
	options := map[string]string{noRoute: "No other write."}
	if first {
		options = map[string]string{noWrite: writesNothing}
	}
	for group, operations := range c.writes {
		options[group] = "A write in " + group + ": " + described(operations)
	}
	return options
}

func (c chooser) weighed(answer agentloop.Decision) []string {
	ranked := slices.Collect(maps.Keys(c.writes))
	slices.SortStableFunc(ranked, func(a, b string) int {
		switch pa, pb := answer.Probabilities[a], answer.Probabilities[b]; {
		case pa > pb:
			return -1
		case pa < pb:
			return 1
		}
		return strings.Compare(a, b)
	})
	weighed := []string{answer.Choice}
	for _, group := range ranked[:min(groupsWeighed, len(ranked))] {
		if answer.Probabilities[group] >= groupFloor && group != answer.Choice {
			weighed = append(weighed, group)
		}
	}
	return weighed
}

func routeOptions(operations []goingapi.Operation, taken []string, unfit string) map[string]string {
	options := map[string]string{noRoute: unfit}
	for _, operation := range operations {
		if !slices.Contains(taken, operation.Name) {
			options[operation.Name] = summary(operation)
		}
	}
	return options
}

func described(operations []goingapi.Operation) string {
	var b strings.Builder
	for at, operation := range operations {
		if at > 0 {
			b.WriteString(" ")
		}
		b.WriteString("- " + summary(operation))
	}
	return b.String()
}

func summary(operation goingapi.Operation) string {
	said := operation.Description
	if end := sentenceEnd.FindStringIndex(said); end != nil {
		said = said[:end[0]+1]
	}
	said = parenthetical.ReplaceAllString(said, "")
	if runes := []rune(said); len(runes) > summaryRunes {
		cut := string(runes[:summaryRunes])
		if space := strings.LastIndex(cut, " "); space > 0 {
			cut = cut[:space]
		}
		said = cut + "…"
	}
	for _, member := range slices.Sorted(maps.Keys(operation.Picks)) {
		value, _ := json.Marshal(operation.Picks[member])
		said += " This one is " + member + " " + strings.Trim(string(value), `"`) + "."
	}
	return said
}

func chosenLikelihood(answer agentloop.Decision) float64 {
	if len(answer.Probabilities) == 0 {
		return answer.Confidence
	}
	return answer.Probabilities[answer.Choice]
}

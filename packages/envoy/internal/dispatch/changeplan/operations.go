package changeplan

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	noWrite       = "nothing"
	noRoute       = "none"
	documentText  = "text of a document"
	maxWrites     = 4
	nothingMargin = 1.5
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

const writeRules = "A message, a request or work for an AI agent session is a message on the issue that the session works on; " +
	"a message to the session itself is only for a session that works on no issue. A comment, a reply or feedback on one of " +
	"an issue's documents (its spec, plan, design or notes) is a comment on that issue; only a project's own documents take " +
	"comments of their own. A change of what a document says, also a suggested one, is a change of the text of a document. "

const documentWords = "Change the text of a document: add, replace or remove words in an issue's spec, plan, design or notes, " +
	"or in a project's document, directly or as a suggestion for its author to accept. For example: “in the spec, add at the end " +
	"that exports keep 30 days”."

const severalQuestion = "Does `request` ask the assistant for two or more different writes in Dispatch, such as a change of " +
	"an issue and a comment, a claim and a new priority, or a new project and a new issue in it? Answer no when it asks for " +
	"one write, also when it asks for it on several records, when it asks for one write and a question that the assistant " +
	"answers, and when it asks for no write."

const nextRules = "Answer no when `request` asks for nothing beyond those writes. One change is one write: a comment is " +
	"never also a message, and a change of an issue's state, priority, assignee or labels that a write above makes is not " +
	"asked again. "

// ChooseOperations is the names of the catalogue's write operations that request asks for, in the
// order chosen, and none when it asks for no write. Typed judgments choose them, against the request
// and the page it was typed on, from one choice that holds every write of the catalogue and an
// explicit answer that the words ask for none. Each write is offered as what it does to which kind
// of record, the first sentence of its route's description, and an example of words that ask for
// it. Every write that changes a document's text is one option, and code chooses which of them
// plans the change; a write whose route names another that makes its change is not offered. A
// first write chosen with less than one and a half times the likelihood of the answer that there
// is none counts as none. The first call also asks whether the words ask for more than one write;
// when they do, each further call asks whether they ask for one more beside those chosen, and
// which among the writes not chosen yet, until the answer is no, or four writes are chosen.
func ChooseOperations(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue) ([]string, error) {
	var writes []goingapi.Operation
	for _, operation := range catalogue.Operations() {
		if operation.Writes() {
			writes = append(writes, operation)
		}
	}
	if len(writes) == 0 {
		return nil, nil
	}
	words, _, _ := request.whole()
	page := going.Page{Path: request.Path, Project: request.Project, Issue: request.Issue, Block: request.Block, Session: request.Session}
	state, err := json.Marshal(map[string]string{"request": words, "page": page.Words()})
	if err != nil {
		return nil, err
	}
	c := chooser{ctx: ctx, source: source, state: state, catalogue: catalogue, writes: writes}
	return c.choose()
}

type chooser struct {
	ctx       context.Context
	source    decider
	state     json.RawMessage
	catalogue goingapi.Catalogue
	writes    []goingapi.Operation
	groups    map[string][]goingapi.Operation
}

func (c chooser) choose() ([]string, error) {
	found, err := c.decide(map[string]agentloop.Question{
		"route":   choice(c.options(nil, noWrite, writesNothing), "%s%sWhich write in Dispatch does `request` ask the assistant to make? When it asks for several writes, choose the first.", askedOn, writeRules),
		"several": noul("%s%s", askedOn, severalQuestion),
	})
	if err != nil {
		return nil, err
	}
	route := found.pick("route")
	if route == noWrite || found["route"].Probabilities[noWrite]*nothingMargin > chosenLikelihood(found["route"]) {
		return nil, nil
	}
	chosen := []string{route}
	if !found.yes("several") {
		return c.named(chosen), nil
	}
	for len(chosen) < maxWrites {
		asked := c.listed(chosen)
		found, err := c.decide(map[string]agentloop.Question{
			"more": noul("%s%sBeside these writes, which it asks for: %s does `request` also ask the assistant for another write in Dispatch? %s", askedOn, writeRules, asked, nextRules),
			"next": choice(c.options(chosen, noRoute, "None: `request` asks for no other write."), "%s%sBeside these writes, which it asks for: %s which other write in Dispatch does `request` also ask the assistant to make?",
				askedOn, writeRules, asked),
		})
		if err != nil {
			return nil, err
		}
		next := found.pick("next")
		if !found.yes("more") || next == noRoute {
			break
		}
		chosen = append(chosen, next)
	}
	return c.named(chosen), nil
}

func (c chooser) options(taken []string, unfit, said string) map[string]string {
	options := map[string]string{unfit: said}
	for _, operation := range c.writes {
		name := operation.Name
		if operation.Edits != "" {
			name = documentText
		}
		if _, same := c.catalogue.Named(operation.Same); !same && !slices.Contains(taken, name) {
			options[name] = c.offered(operation)
		}
	}
	return options
}

func (c chooser) offered(operation goingapi.Operation) string {
	if operation.Edits != "" {
		return documentWords
	}
	said := summary(operation)
	if operation.Row != "" {
		said = rowHead(c.catalogue, operation) + ". " + said
	}
	if operation.Example != "" {
		said += " For example: “" + operation.Example + "”."
	}
	return said
}

func rowHead(catalogue goingapi.Catalogue, operation goingapi.Operation) string {
	head := operation.Head()
	if operation.Row == "" {
		return head
	}
	segments := strings.Split(operation.Pattern, "/")
	for at := len(segments) - 1; at > 0; at-- {
		name, placeholder := strings.CutPrefix(segments[at], "{")
		if !placeholder {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		if noun := cmp.Or(catalogue.Noun(operation.Pattern, name), operation.Words[name], memberWords(singular(segments[at-1]))); noun != "" {
			return head + " " + withArticle(noun)
		}
		break
	}
	return head
}

func withArticle(noun string) string {
	if strings.ContainsRune("aeiou", rune(noun[0])) {
		return "an " + noun
	}
	return "a " + noun
}

func (c chooser) listed(chosen []string) string {
	var b strings.Builder
	for _, name := range chosen {
		for _, operation := range c.writes {
			if operation.Name == name || name == documentText && operation.Edits != "" {
				b.WriteString("- " + c.offered(operation) + " ")
				break
			}
		}
	}
	return b.String()
}

func (c chooser) named(chosen []string) []string {
	names := make([]string, 0, len(chosen))
	for _, name := range chosen {
		if name != documentText {
			names = append(names, name)
			continue
		}
		for _, operation := range c.writes {
			if operation.Edits == goingapi.EditOps {
				names = append(names, operation.Name)
				break
			}
		}
	}
	return names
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

func (c chooser) weighed(answer agentloop.Decision) []string {
	ranked := slices.Collect(maps.Keys(c.groups))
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

package changeplan

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	noWrite       = "none"
	noRoute       = "none"
	documentText  = "text of a document"
	maxWrites     = 4
	nothingMargin = 1.5
	groupFloor    = 0.1
	groupsWeighed = 3
	routeFloor    = 0.4
	summaryRunes  = 400
	nothingPlace  = 45
)

var (
	sentenceEnd   = regexp.MustCompile(`\.(\s|$)`)
	parenthetical = regexp.MustCompile(`\s*\([^()]*\)`)
	groupOrder    = []string{"issues", "comments", "messages", "agents", "broadcasts", "asks", "artifacts", "projects",
		"priorities", "results", "me", "settings", "members", "deploys", "definitions"}
)

const askedOn = "`request` was typed by a person in Dispatch's command bar on `page`. "

const writesNothing = "No write. The words name or describe something to find or open: a key, a title or a few words of one (a " +
	"title can read like an instruction or a bug report), a topic, a person, a document's name, or words quoted from an item. " +
	"Or they only ask the assistant a question, also one about people or agent sessions, or ask for what Dispatch's records " +
	"tell: a fact, a status, a summary, an explanation, a list, a count, a table, a chart or a trend, also about changes " +
	"that were made. Or they ask for a write that only an agent session makes, such as a phase handoff."

const writeRules = "A message, a request or work for an AI agent session, which words often name by its role on an issue, " +
	"such as its architect, planner or tester, is a message on the issue that the session works on; a message to the " +
	"session itself is only for a session that works on no issue. Words that ask an agent session to do something, such " +
	"as to review, check or rerun what is on the page, are a message to it; a review of a document is only the person's " +
	"own verdict on it. A comment, a reply or feedback on one of an issue's " +
	"documents (its spec, plan, design or notes), or a reply on one of its asks that does not answer the ask, is a comment " +
	"on that issue; only a project's own documents take comments of their own. A change of what a document says, also a " +
	"suggested one, is a change of the text of a document. Words that ask to file, add or log a bug, a task, an idea, a " +
	"follow-up or a sub-issue ask for a new issue, also one that is to go under another issue; a problem told with no ask " +
	"to record it names something to find. The reason a person gives for a change of an issue, such as why it closes, is " +
	"a comment on that issue beside the change. "

const documentWords = "Change the text of a document: add, replace or remove words in an issue's spec, plan, design or notes, " +
	"or in a project's document, directly or as a suggestion for its author to accept. For example: “in the spec, add at the end " +
	"that exports keep 30 days”."

const severalQuestion = "Does `request` ask the assistant for two or more different writes in Dispatch, such as a change of " +
	"an issue and a comment, a claim and a new priority, or a new project and a new issue in it? Answer yes when it asks for " +
	"a change of an issue and gives the reason for it, since that reason is kept as a comment. Answer no when it asks for " +
	"one write, also when it asks for it on several records, when it asks for one write and a question that the assistant " +
	"answers, and when it asks for no write."

const changeQuestion = "Count the changes in Dispatch that `request` asks the assistant to make, one by one in the order " +
	"its words say them: each new or changed record is one change, and so is each field of an issue that it changes, such " +
	"as its assignee, its state or its priority. The words that a comment, a message or a new issue is to hold are no " +
	"change of their own, and neither is a question that the assistant answers; the reason given for a change of an issue " +
	"is a comment, a change of its own. %sWhich write makes change number %d? " +
	"When a write chosen for an earlier change makes this one too, such as one change of an issue that sets its assignee " +
	"and its state, choose that write."

const fewerChanges = "None: `request` asks for fewer than %d changes."

// ChooseOperations is the names of the catalogue's write operations that request asks for, in the
// order chosen, and none when it asks for no write. Typed judgments choose them, against the request
// and the page it was typed on, from one choice that holds every write of the catalogue and an
// explicit answer that the words ask for none. Each write is offered as what it does to which kind
// of record, the first sentence of its route's description, and an example of words that ask for
// it. Every write that changes a document's text is one option, and code chooses which of them
// plans the change. A write whose route names another that makes its change is offered only for
// the members it alone carries, and the other write's offer names the changes it makes for it;
// when such a write is chosen, a further call asks whether the words ask for one of those members,
// and the other write stands in for it when they do not. The words ask for no write when the
// answer that there is none, taken one and a half times, is more likely than every write
// together; otherwise the most likely write is the first, so that near writes which share the
// likelihood do not lose to none. The first call also asks whether the words ask for more than one write.
// When they do, one further call shows the write chosen for the first change and asks, for each
// change up to the fourth, which write makes it, among every write and the answer that there is no
// such change; these questions do not wait on each other's answers. Each change whose chosen write
// is more likely than that there is no such change is kept, also after an earlier change that
// answered there is none, since the questions are asked apart and one can miss a change another
// finds. A write chosen for an earlier change may make a later one too, and is then not chosen twice.
func ChooseOperations(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue) ([]string, error) {
	chosen, _, err := chooseWrites(ctx, source, request, catalogue)
	return chosen, err
}

func chooseWrites(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue) ([]string, []string, error) {
	c, err := newChooser(ctx, source, request, catalogue)
	if err != nil || len(c.writes) == 0 {
		return nil, nil, err
	}
	return c.choose()
}

func newChooser(ctx context.Context, source decider, request Request, catalogue goingapi.Catalogue) (chooser, error) {
	var writes []goingapi.Operation
	for _, operation := range catalogue.Operations() {
		if operation.Writes() {
			writes = append(writes, operation)
		}
	}
	words, _, _ := request.whole()
	page := going.Page{Path: request.Path, Project: request.Project, Issue: request.Issue, Block: request.Block, Session: request.Session}
	state, err := json.Marshal(map[string]string{"request": words, "page": page.Words()})
	return chooser{ctx: ctx, source: source, state: state, catalogue: catalogue, writes: writes}, err
}

type chooser struct {
	ctx       context.Context
	source    decider
	state     json.RawMessage
	catalogue goingapi.Catalogue
	writes    []goingapi.Operation
	groups    map[string][]goingapi.Operation
}

func (c chooser) choose() ([]string, []string, error) {
	found, err := c.decide(map[string]agentloop.Question{
		"route":   c.choice(c.options(nil, noWrite, writesNothing), "%s%sWhich write in Dispatch does `request` ask the assistant to make? When it asks for several writes, choose the first.", askedOn, writeRules),
		"several": noul("%s%s", askedOn, severalQuestion),
	})
	if err != nil {
		return nil, nil, err
	}
	route, writes := bestWrite(found["route"])
	if route == "" || found["route"].Probabilities[noWrite]*nothingMargin > writes {
		return nil, nil, nil
	}
	changes := []string{route}
	if found.yes("several") {
		questions := map[string]agentloop.Question{}
		for number := 2; number <= maxWrites; number++ {
			questions[changeID(number)] = c.choice(c.options(changes, noRoute, fmt.Sprintf(fewerChanges, number)), "%s%s"+changeQuestion, askedOn, writeRules, c.listed(changes), number)
		}
		later, err := c.decide(questions)
		if err != nil {
			return nil, nil, err
		}
		for number := 2; number <= maxWrites; number++ {
			if next := later.pick(changeID(number)); next != noRoute {
				changes = append(changes, next)
			}
		}
	}
	var chosen []string
	for _, name := range changes {
		if !slices.Contains(chosen, name) {
			chosen = append(chosen, name)
		}
	}
	return c.beyondAsked(c.named(chosen))
}

func changeID(number int) string { return fmt.Sprintf("change:%d", number) }

func (c chooser) beyondAsked(chosen []string) ([]string, []string, error) {
	questions := map[string]agentloop.Question{}
	for _, name := range chosen {
		operation, _ := c.catalogue.Named(name)
		if _, same := c.catalogue.Named(operation.Same); same && len(operation.Beyond) != 0 {
			head := rowHead(c.catalogue, operation)
			questions["beyond:"+name] = noul("%sDoes `request` ask the assistant to %s %s? Answer no when the words ask for that change "+
				"without any of these.", askedOn, strings.ToLower(head[:1])+head[1:], oneOf(beyondWords(operation)))
		}
	}
	if len(questions) == 0 {
		return chosen, nil, nil
	}
	found, err := c.decide(questions)
	if err != nil {
		return nil, nil, err
	}
	var kept, folded []string
	for _, name := range chosen {
		if _, asked := questions["beyond:"+name]; asked && !found.yes("beyond:"+name) {
			folded = append(folded, name)
			operation, _ := c.catalogue.Named(name)
			other, _ := c.catalogue.Named(operation.Same)
			name = other.Name
		}
		if !slices.Contains(kept, name) {
			kept = append(kept, name)
		}
	}
	return kept, folded, nil
}

func sameValues(catalogue goingapi.Catalogue, folded []string) map[string]string {
	values := map[string]string{}
	several := map[string]bool{}
	for _, name := range folded {
		operation, _ := catalogue.Named(name)
		same, held := catalogue.Named(operation.Same)
		var body map[string]any
		if !held || json.Unmarshal(same.Body, &body) != nil {
			continue
		}
		properties, _ := resolvedSchema(catalogue, body)["properties"].(map[string]any)
		for _, picked := range operation.Picks {
			value, text := picked.(string)
			for member, schema := range properties {
				sub, _ := schema.(map[string]any)
				allowed, _ := resolvedSchema(catalogue, sub)["enum"].([]any)
				if !text || !slices.Contains(allowed, any(value)) {
					continue
				}
				if earlier, held := values[member]; held && earlier != value {
					several[member] = true
				}
				values[member] = value
			}
		}
	}
	for member := range several {
		delete(values, member)
	}
	return values
}

func beyondWords(operation goingapi.Operation) []string {
	words := make([]string, 0, len(operation.Beyond))
	for _, member := range operation.Beyond {
		words = append(words, cmp.Or(operation.Words[member], memberWords(member)))
	}
	return words
}

func (c chooser) options(changes []string, unfit, said string) map[string]string {
	options := map[string]string{unfit: said}
	for _, operation := range c.writes {
		name := operation.Name
		if operation.Edits != "" {
			name = documentText
		}
		if _, same := c.catalogue.Named(operation.Same); same && len(operation.Beyond) == 0 {
			continue
		}
		options[name] = c.offered(operation)
		if at := slices.Index(changes, name); at >= 0 {
			options[name] = fmt.Sprintf("The write chosen for change %d. %s", at+1, options[name])
		}
	}
	return options
}

func (c chooser) choice(options map[string]string, format string, args ...any) agentloop.Question {
	question := choice(options, format, args...)
	question.Criteria = c.inOrder(options)
	return question
}

func (c chooser) inOrder(options map[string]string) json.RawMessage {
	var names, middle []string
	for name := range options {
		if _, write := c.catalogue.Named(name); write {
			names = append(names, name)
		} else {
			middle = append(middle, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(c.rank(a), c.rank(b)), strings.Compare(placeKey(a), placeKey(b)))
	})
	slices.SortFunc(middle, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == noWrite:
			return -1
		case b == noWrite:
			return 1
		}
		return strings.Compare(a, b)
	})
	at := min(nothingPlace-1, len(names))
	var b strings.Builder
	b.WriteByte('{')
	for place, name := range slices.Concat(names[:at], middle, names[at:]) {
		if place > 0 {
			b.WriteByte(',')
		}
		b.Write(encoded(name))
		b.WriteByte(':')
		b.Write(encoded(options[name]))
	}
	b.WriteByte('}')
	return json.RawMessage(b.String())
}

func (c chooser) rank(name string) int {
	operation, _ := c.catalogue.Named(name)
	if at := slices.Index(groupOrder, operation.Group); at >= 0 {
		return at
	}
	return len(groupOrder)
}

func placeKey(name string) string {
	fields := strings.Fields(name)
	if len(fields) < 2 {
		return name
	}
	return strings.Join(slices.Concat(fields[1:2], fields[:1], fields[2:]), " ")
}

func (c chooser) offered(operation goingapi.Operation) string {
	if operation.Edits != "" {
		return documentWords
	}
	said := described(operation) + picksSaid(operation)
	if operation.Row != "" {
		said = cmp.Or(operation.Lead, rowHead(c.catalogue, operation)) + ". " + said
	}
	if other, same := c.catalogue.Named(operation.Same); same && len(operation.Beyond) != 0 {
		said = rowHead(c.catalogue, operation) + " " + oneOf(beyondWords(operation)) + ". Only for those: “" + rowHead(c.catalogue, other) +
			"” makes every other such change." + picksSaid(operation)
	}
	said += c.alsoMade(operation)
	if operation.Example != "" {
		said += " For example: “" + operation.Example + "”."
	}
	return said
}

func (c chooser) alsoMade(operation goingapi.Operation) string {
	var heads []string
	values := map[string][]string{}
	for _, other := range c.writes {
		if named, same := c.catalogue.Named(other.Same); !same || named.Name != operation.Name {
			continue
		}
		head := rowHead(c.catalogue, other)
		if !slices.Contains(heads, head) {
			heads = append(heads, head)
		}
		for _, member := range slices.Sorted(maps.Keys(other.Picks)) {
			value, _ := json.Marshal(other.Picks[member])
			values[head] = append(values[head], strings.Trim(string(value), `"`))
		}
	}
	if len(heads) == 0 {
		return ""
	}
	made := make([]string, 0, len(heads))
	for _, head := range heads {
		one := strings.ToLower(head[:1]) + head[1:]
		if len(values[head]) != 0 {
			one += " to " + oneOf(values[head])
		}
		made = append(made, one)
	}
	return " It also makes by itself each change of these writes: " + strings.Join(made, "; ") + "."
}

func oneOf(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	case 2:
		return words[0] + " or " + words[1]
	}
	return strings.Join(words[:len(words)-1], ", ") + ", or " + words[len(words)-1]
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

func (c chooser) listed(changes []string) string {
	var b strings.Builder
	for at, name := range changes {
		for _, operation := range c.writes {
			if operation.Name == name || name == documentText && operation.Edits != "" {
				fmt.Fprintf(&b, "Change %d is made by this write: %s ", at+1, c.offered(operation))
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
	return described(operation) + picksSaid(operation)
}

func described(operation goingapi.Operation) string {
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
	return said
}

func picksSaid(operation goingapi.Operation) string {
	var said string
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

func bestWrite(answer agentloop.Decision) (string, float64) {
	if len(answer.Probabilities) == 0 {
		if answer.Choice == noWrite {
			return "", 0
		}
		return answer.Choice, answer.Confidence
	}
	best, writes := "", 0.0
	for _, name := range slices.Sorted(maps.Keys(answer.Probabilities)) {
		if name == noWrite {
			continue
		}
		writes += answer.Probabilities[name]
		if best == "" || answer.Probabilities[name] > answer.Probabilities[best] {
			best = name
		}
	}
	if writes == 0 {
		return "", 0
	}
	return best, writes
}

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
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	documentText  = "text of a document"
	maxWrites     = 4
	nothingMargin = 1.5
	nearEven      = 1.3
	secondOffer   = 0.25
	lineFloor     = 0.25
	nothingSure   = 0.9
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

const changeQuestion = "Count the changes in Dispatch that `request` asks the assistant to make, one by one in the order " +
	"its words say them: each new or changed record is one change, and so is each field of an issue that it changes, such " +
	"as its assignee, its state or its priority. The words that a comment, a message or a new issue is to hold are no " +
	"change of their own, and neither is a question that the assistant answers; the reason given for a change of an issue " +
	"is a comment, a change of its own. A change that `request` asks an agent session or a person to make is theirs to " +
	"make, not the assistant's: only the message that asks them for it is a change for the assistant. %sWhich write makes " +
	"change number %d? " +
	"When a write chosen for an earlier change makes this one too, such as one change of an issue that sets its assignee " +
	"and its state, choose that write."

const fewerChanges = "None: `request` asks for fewer than %d changes."

const furtherWrite = "Does `request`, typed by a person in Dispatch's command bar on `page`, ask for a write besides the ones " +
	"in `chosen`? A write changes or posts something: it changes an issue or a document, or sends a message, a comment, an ask " +
	"or a review to somebody. Words that ask to be told or shown something, a reason, and a remark about a person are not writes."

const sayToo = " Say so if you want it too."

const leftPart = leftPrefix + "a part of your request." + sayToo

const furtherID = "further"

var furtherOptions = json.RawMessage(`{"yes":"It asks for a write that none of ` + "`chosen`" + ` makes.","no":"` + "`chosen`" +
	` makes every write it asks for."}`)

func chooseWrites(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue) ([]string, []string, furtherChange, error) {
	c, err := newChooser(ctx, source, request, catalogue)
	if err != nil || len(c.writes) == 0 {
		return nil, nil, nothingFurther, err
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
	page := request.Page
	state, err := json.Marshal(map[string]string{"request": words, "page": page.Words()})
	return chooser{ctx: ctx, source: source, state: state, words: words, page: page.Words(), catalogue: catalogue, writes: writes}, err
}

type chooser struct {
	ctx       context.Context
	source    decider
	state     json.RawMessage
	words     string
	page      string
	catalogue goingapi.Catalogue
	writes    []goingapi.Operation
	groups    map[string][]goingapi.Operation
}

type furtherChange func(held func(string) bool, made []string) (question, line string)

func nothingFurther(func(string) bool, []string) (string, string) { return "", "" }

func (c chooser) choose() ([]string, []string, furtherChange, error) {
	found, err := c.decide(map[string]agentloop.Question{
		"route": c.choice(c.options(nil, none, writesNothing), "%s%sWhich write in Dispatch does `request` ask the assistant to make? When it asks for several writes, choose the first.", askedOn, writeRules),
	})
	if err != nil {
		return nil, nil, nil, err
	}
	route := chosenWrite(found["route"])
	if route == "" {
		return nil, nil, nothingFurther, nil
	}
	changes := []string{route}
	questions := map[string]agentloop.Question{}
	for number := 2; number <= maxWrites; number++ {
		questions[changeID(number)] = c.choice(c.options(changes, none, fmt.Sprintf(fewerChanges, number)), "%s%s"+changeQuestion, askedOn, writeRules, c.listed(changes), number)
	}
	questions[furtherID] = agentloop.Question{Type: "choice", Instructions: furtherWrite, Criteria: furtherOptions}
	state, err := c.chosenState(changes)
	if err != nil {
		return nil, nil, nil, err
	}
	later, err := decided(c.ctx, c.source, state, questions, furtherID)
	if err != nil {
		return nil, nil, nil, err
	}
	var unpicked []int
	for number := 2; number <= maxWrites; number++ {
		if next := chosenWrite(later[changeID(number)]); next != "" && !slices.Contains(changes, next) {
			changes = append(changes, next)
		} else {
			unpicked = append(unpicked, number)
		}
	}
	further := func(held func(string) bool, made []string) (string, string) {
		for _, number := range unpicked {
			if question := c.nearEven(later[changeID(number)], changes, held); question != "" {
				return question, ""
			}
		}
		chosen := changes
		if len(made) != 0 && slices.ContainsFunc(changes, func(name string) bool { return !c.madeBy(name, made) }) {
			chosen = made
		}
		dropped := !slices.Equal(chosen, changes)
		answer, answered := later[furtherID]
		if len(chosen) > 1 || dropped {
			answer, answered = c.besides(chosen)
		}
		share, shared := yesShare(answer)
		nothing := 0.0
		if len(unpicked) != 0 && !dropped {
			nothing = later[changeID(unpicked[0])].Probabilities[none]
		}
		if answered && shared && share < lineFloor || nothing >= nothingSure {
			return "", ""
		}
		return "", leftPart
	}
	kept, folded, err := c.beyondAsked(c.named(changes))
	return kept, folded, further, err
}

func (c chooser) nearEven(answer agentloop.Decision, changes []string, held func(string) bool) string {
	fresh, writes := map[string]float64{}, 0.0
	for name, share := range answer.Probabilities {
		if name != none && !slices.Contains(changes, name) && !held(name) {
			fresh[name], writes = share, writes+share
		}
	}
	nothing := answer.Probabilities[none]
	if nothing >= nearEven*writes {
		return ""
	}
	ranked := slices.SortedFunc(maps.Keys(fresh), func(a, b string) int { return cmp.Or(cmp.Compare(fresh[b], fresh[a]), strings.Compare(a, b)) })
	var heads []string
	for at, name := range ranked[:min(2, len(ranked))] {
		if at == 1 && fresh[name] < secondOffer*fresh[ranked[0]] {
			break
		}
		for _, operation := range c.writes {
			if head := lowered(rowHead(c.catalogue, operation)); (operation.Name == name || name == documentText && operation.Edits != "") && !slices.Contains(heads, head) {
				heads = append(heads, head)
				break
			}
		}
	}
	return "Should I also " + strings.Join(heads, " or ") + ", or is that all?"
}

func changeID(number int) string { return fmt.Sprintf("change:%d", number) }

func (c chooser) chosenState(changes []string) (json.RawMessage, error) {
	options := c.options(nil, none, "")
	heads := make([]string, 0, len(changes))
	for _, name := range changes {
		head := options[name]
		if end := strings.Index(head, ". "); end >= 0 {
			head = head[:end]
		}
		heads = append(heads, strings.TrimSuffix(head, "."))
	}
	return json.Marshal(struct {
		Page    string   `json:"page"`
		Request string   `json:"request"`
		Chosen  []string `json:"chosen"`
	}{c.page, c.words, heads})
}

func (c chooser) besides(changes []string) (agentloop.Decision, bool) {
	state, err := c.chosenState(changes)
	if err != nil {
		return agentloop.Decision{}, false
	}
	found, err := decided(c.ctx, c.source, state, map[string]agentloop.Question{
		furtherID: {Type: "choice", Instructions: furtherWrite, Criteria: furtherOptions},
	})
	if err != nil {
		return agentloop.Decision{}, false
	}
	answer, answered := found[furtherID]
	return answer, answered
}

func (c chooser) madeBy(name string, made []string) bool {
	issue := func(name string) bool {
		operation, held := c.catalogue.Named(name)
		if !held {
			return false
		}
		same, folded := c.catalogue.Named(operation.Same)
		return operation.Kept != "" || folded && same.Kept != ""
	}
	return slices.Contains(made, name) || issue(name) && slices.ContainsFunc(made, issue)
}

func yesShare(answer agentloop.Decision) (float64, bool) {
	if share, given := answer.Probabilities["yes"]; given {
		return share, true
	}
	switch answer.Choice {
	case "yes":
		return answer.Confidence, true
	case "no":
		return 1 - answer.Confidence, true
	}
	return 0, false
}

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
		case a == none:
			return -1
		case b == none:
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
	return decided(c.ctx, c.source, c.state, questions)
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

func chosenWrite(answer agentloop.Decision) string {
	best, writes := bestWrite(answer)
	if best == "" || answer.Probabilities[none]*nothingMargin > writes {
		return ""
	}
	return best
}

func bestWrite(answer agentloop.Decision) (string, float64) {
	if len(answer.Probabilities) == 0 {
		if answer.Choice == none {
			return "", 0
		}
		return answer.Choice, answer.Confidence
	}
	best, writes := "", 0.0
	for _, name := range slices.Sorted(maps.Keys(answer.Probabilities)) {
		if name == none {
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

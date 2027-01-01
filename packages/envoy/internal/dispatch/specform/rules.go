package specform

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts/keyshape"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform/ste"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	ruleSentences     Rule = "sentences"
	ruleSentenceWords Rule = "sentence-words"
	ruleInstructions  Rule = "instructions"
	ruleDispatchLink  Rule = "dispatch-link"
	ruleIncident      Rule = "incident"
	rulePullRequest   Rule = "pull-request"
	rulePerson        Rule = "person"
)

const ruleTermLine Rule = "term-line"

const ruleUnreadable Rule = "unreadable"

const termLineDetail = `it is no term line, and a term line has the form "- **<term>**: <definition>". ` +
	`Move a line that defines no term, such as an example or a note, out from under the heading Terms. ` +
	`Put a decision block above the heading Terms, and after the answer, write the chosen definition under the heading`

const maxWords = 25

func MaxWords() int { return maxWords }

var steRules = map[string]string{
	"semicolon":            "a semicolon",
	"phrasal-verb":         "the phrasal verb",
	"marketing-adjective":  "the marketing adjective",
	"nominalization":       "an action frozen into a noun",
	"long-sentence":        "a sentence of more than 25 words",
	"synonym-rotation":     "two verbs for one action",
	"dangling-conjunction": "a list item that ends with and or or",
}

const wordClass = `\p{L}\p{M}\p{Nd}\p{Pc}`

var otherWordNotions = []string{`\w`, `\W`, `\b`, `\B`, `[:word:]`}

func wordRegexp(expr string) *regexp.Regexp {
	for _, notion := range otherWordNotions {
		if strings.Contains(expr, notion) {
			panic(fmt.Sprintf("specform: %q holds %s, a notion of a word other than wordClass", expr, notion))
		}
	}
	return regexp.MustCompile(expr)
}

var nameWord = wordRegexp(`[` + wordClass + `]+`)

var (
	bareKey  = newWordForm(keyshape.IssueKeyShape, "", "")
	recordID = newWordForm(`(?i:(?:message:)?[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`, "", "")
	incident = newWordForm(`(?i:incident\s*#[0-9]+|incident\s+(?:number\s+#?[0-9]+|[0-9]{4}-[0-9]{2}-[0-9]{2}|\p{L}[`+
		wordClass+`]*-[0-9]+))|INC-[0-9]+`, "", "")
	pullRequestName    = newWordForm(`(?i:(?:pr|pull request)(?:\s*#[0-9]+|\s+number\s+#?[0-9]+))|#[0-9]+`, "", "")
	pullRequestRepo    = newWordForm(`[A-Za-z0-9][A-Za-z0-9_.\-]*/[A-Za-z0-9_.\-]+#[0-9]+`, `./\-`, "")
	pullRequestAddress = newWordForm(`(?i:(?:www\.)?github\.com)/[A-Za-z0-9_.\-]+/[A-Za-z0-9_.\-]+/pull/[0-9]+`, `.\-`, "")
	email              = newWordForm(`[`+wordClass+`.+\-]+@(?:[`+wordClass+`\-]+\.)+\p{L}[\p{L}\p{M}]+`, "/",
		`:(?:[^`+addressEnd+`"']|["'][^`+addressEnd+`"'])`)
	handle = newWordForm(`@\p{L}[`+wordClass+`\-]*`, "@", `[/@]`)
)

type wordForm struct {
	pattern, continues *regexp.Regexp
}

func newWordForm(form, left, right string) wordForm {
	continues := `^[` + wordClass + `]`
	if right != "" {
		continues = `^(?:[` + wordClass + `]|` + right + `)`
	}
	return wordForm{
		pattern:   wordRegexp(`(?:^|[^` + wordClass + left + `])(` + form + `)`),
		continues: wordRegexp(continues),
	}
}

func (form wordForm) find(line string) []span {
	var found []span
	for _, match := range form.pattern.FindAllStringSubmatchIndex(line, -1) {
		if !form.continues.MatchString(line[match[3]:]) {
			found = append(found, span{start: match[2], end: match[3]})
		}
	}
	return found
}

const (
	incidentForms    = "Dispatch reads these forms as the name of an incident: #<n>, number <n>, a key such as INC-<n> and a date"
	pullRequestForms = "Dispatch reads these forms as the name of a pull request: #<n>, number <n>, <owner>/<repo>#<n> and its address"
)

const addressEnd = `\s\v\x{85}\p{Z}\p{Pe}\p{Pf},;!?`

type broken struct {
	rule   Rule
	detail string
	record text.Ref
	named  naming
	issue  string
}

type naming struct {
	form, value string
}

const (
	byLink = "link"
	byKey  = "key"
	byID   = "id"
)

func recordBreak(form, value string, record text.Ref) broken {
	named := naming{form: form, value: value}
	return broken{rule: ruleDispatchLink, detail: named.said("it"), record: record, named: named}
}

func (n naming) said(subject string) string {
	links, names := "links", "names"
	if subject != "it" {
		links, names = "link", "name"
	}
	if n.form == byLink {
		return fmt.Sprintf("%s %s to a record of Dispatch: %q", subject, links, n.value)
	}
	return fmt.Sprintf("%s %s a record of Dispatch by its %s: %q", subject, names, n.form, n.value)
}

const kindFootnote Kind = "footnote"

func prose(kind Kind) bool {
	return kind != KindFailingExample && kind != KindName && kind != KindTerm
}

func breaks(c Context, people [][]string, text Text, notes *footnoteJudge) []broken {
	switch text.Kind {
	case KindLine:
		return []broken{{rule: ruleTermLine, detail: termLineDetail}}
	case KindHeading:
		return []broken{{rule: ruleTermsHeading, detail: termsHeadingDetail}}
	}
	var found []broken
	if prose(text.Kind) {
		found, _, _ = formBreaks(text.Kind, proseLine(text.Body), notes.held(text))
	}
	found = append(found, heldBreaks(c, people, text.Body, text.Held)...)
	found = append(found, notes.owned(text)...)
	seen := map[broken]bool{}
	unique := found[:0]
	for _, each := range found {
		if !seen[each] {
			seen[each] = true
			unique = append(unique, each)
		}
	}
	return unique
}

func heldBreaks(c Context, people [][]string, body string, held Held) []broken {
	var addressed []broken
	gave := map[text.Ref]bool{}
	linked := map[text.Ref]int{}
	for _, address := range held.Addresses {
		for _, each := range addressBreaks(c, people, address) {
			if each.rule == ruleDispatchLink {
				if gave[each.record] {
					continue
				}
				gave[each.record] = true
				for _, name := range namedBy(each.record) {
					if _, ok := linked[name]; !ok {
						linked[name] = len(addressed)
					}
				}
			}
			addressed = append(addressed, each)
		}
	}
	shown := held.Shown
	if shown == "" {
		shown = body
	}
	line := oneLine(shown)
	var found []broken
	type also struct {
		finding int
		named   naming
	}
	var named map[also]bool
	for _, each := range referenceBreaks(c, people, line, false) {
		index, ok := linked[each.record]
		if each.rule != ruleDispatchLink || !ok {
			found = append(found, each)
			continue
		}
		if key := (also{index, each.named}); each.named != addressed[index].named && !named[key] {
			if named == nil {
				named = map[also]bool{}
			}
			named[key] = true
			addressed[index].detail += ", and " + each.named.said("its words")
		}
	}
	for _, title := range held.Titles {
		found = append(found, referenceBreaks(c, people, oneLine(title), false)...)
	}
	return append(found, addressed...)
}

func namedBy(record text.Ref) []text.Ref {
	names := []text.Ref{record}
	if record.IssueKey != "" {
		names = append(names, text.Ref{Kind: "issue", IssueKey: record.IssueKey, ID: record.IssueKey})
	}
	switch {
	case record.Kind == "ask" || record.Kind == "comment" || record.Kind == "message",
		record.Kind == "block" && record.Item != "":
		names = append(names, text.Ref{Kind: "id", ID: strings.ToLower(record.ID)})
	}
	return names
}

func addressBreaks(c Context, people [][]string, address string) []broken {
	record, page := serverPage(c, address)
	if !page {
		return referenceBreaks(c, people, address, true)
	}
	found := []broken{recordBreak(byLink, address, record)}
	for _, each := range referenceBreaks(c, people, address, true) {
		if each.rule != ruleDispatchLink {
			found = append(found, each)
		}
	}
	return found
}

const standInServer = "https://dispatch.invalid"

var standInOrigins = text.ServerOrigins(standInServer, nil, nil)

func serverPage(c Context, address string) (text.Ref, bool) {
	if written, err := url.Parse(address); err != nil || written.Scheme != "" {
		return text.Ref{}, false
	}
	origins, serverURL := c.Origins, c.Origins.Canonical()
	if serverURL == "" {
		origins, serverURL = standInOrigins, standInServer
	}
	base, err := url.Parse(serverURL)
	if err != nil {
		return text.Ref{}, false
	}
	relative, err := url.Parse(strings.ReplaceAll(address, `\`, "/"))
	if err != nil {
		return text.Ref{}, false
	}
	origin := &url.URL{Scheme: base.Scheme, Host: base.Host}
	if record, ok := text.ParseRef(origin.ResolveReference(relative).String(), origins); ok {
		return record, true
	}
	for _, path := range c.Pages {
		page, err := url.Parse(strings.TrimSuffix(serverURL, "/") + path)
		if err != nil {
			continue
		}
		if record, ok := text.ParseRef(page.ResolveReference(relative).String(), origins); ok {
			return record, true
		}
	}
	return text.Ref{}, false
}

func formBreaks(kind Kind, line string, noted footnotesHeld) ([]broken, int, ste.Verbs) {
	sentences := sentencesOf(line)
	lint, verbs := ste.LintVerbs(line)
	var found []broken
	for _, sentence := range sentences {
		for _, word := range sentence.stopsWithNoSpace() {
			found = append(found, stopNoSpaceBreak(word))
		}
	}
	if count := len(sentences) + noted.count; kind == KindStatement && (count < 1 || count > maxSentences) {
		found = append(found, broken{rule: ruleSentences, detail: sentencesDetail(count, noted)})
	}
	for _, sentence := range sentences {
		bound, of := maxWords, "a sentence"
		if kind == KindProcedure && sentence.isInstruction(line) {
			bound, of = maxProcedureWords, "an instruction"
		}
		if words := sentence.words; len(words) > bound {
			found = append(found, broken{rule: ruleSentenceWords, detail: fmt.Sprintf("a sentence has %d words, and %s has at most %d: %q",
				len(words), of, bound, strings.Join(words[:8], " "))})
		}
	}
	if kind == KindProcedure {
		found = append(found, instructionBreaks(line)...)
	}
	for _, finding := range lint {
		found = append(found, steBreak(finding))
	}
	found = append(found, rotationBreaks(ste.Rotations(verbs, noted.verbs), "its footnotes")...)
	return found, len(sentences), verbs
}

func steBreak(finding ste.Finding) broken {
	return broken{rule: Rule("ste100-" + finding.Rule), detail: fmt.Sprintf("ASD-STE100 does not permit %s: %q", steRules[finding.Rule], finding.Match)}
}

func rotationBreaks(rotated ste.Verbs, what string) []broken {
	var found []broken
	for _, words := range rotated.Words() {
		found = append(found, broken{rule: "ste100-" + steSynonymRotation, detail: fmt.Sprintf("with the words of %s: ASD-STE100 does not permit %s: %s",
			what, steRules[steSynonymRotation], quotedList(words))})
	}
	return found
}

const steSynonymRotation = "synonym-rotation"

func sentencesDetail(count int, noted footnotesHeld) string {
	if len(noted.adds) == 0 {
		return fmt.Sprintf("it has %d sentences, and a statement has one or two", count)
	}
	total := fmt.Sprint(count)
	if noted.atLeast {
		total = "at least " + total
	}
	adds := make([]string, len(noted.adds))
	for index, each := range noted.adds {
		adds[index] = fmt.Sprintf("[^%s] adds %d", each.label, each.sentences)
	}
	detail := fmt.Sprintf("it has %s sentences with those of its footnotes, and a statement has one or two: %s", total, joinList(adds))
	if noted.atLeast {
		detail += ", and Dispatch stops the count there"
	}
	return detail
}

func quotedList(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = fmt.Sprintf("%q", word)
	}
	return joinList(quoted)
}

func joinList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func hasLetter(word string) bool {
	return strings.ContainsFunc(word, unicode.IsLetter)
}

type span struct {
	start, end int
	broken
}

type covered []bool

func newCovered(line string) covered {
	return make(covered, len(line))
}

func (c covered) mark(spans ...span) {
	for _, each := range spans {
		for at := each.start; at < each.end; at++ {
			c[at] = true
		}
	}
}

func (c covered) holds(at int) bool {
	return c[at]
}

func referenceBreaks(c Context, people [][]string, line string, address bool) []broken {
	var forms []span
	if !address && strings.ContainsFunc(line, isFormat) {
		forms = formatForms(c, people, line)
	} else {
		forms = referenceForms(c, people, line, address)
	}
	found := make([]broken, 0, len(forms))
	for _, each := range forms {
		words := line[each.start:each.end]
		switch each.rule {
		case ruleDispatchLink:
			found = append(found, recordBreak(each.named.form, words, each.record))
		case ruleIncident:
			found = append(found, broken{rule: ruleIncident, detail: fmt.Sprintf("it names an incident: %q. %s", words, incidentForms)})
		case rulePullRequest:
			found = append(found, broken{rule: rulePullRequest, detail: fmt.Sprintf("it names a pull request: %q. %s", words, pullRequestForms)})
		case rulePerson:
			found = append(found, personBreak(words))
		}
	}
	return found
}

func referenceForms(c Context, people [][]string, line string, address bool) []span {
	var links []span
	references := newCovered(line)
	for _, located := range text.ExtractAt(line, c.Origins) {
		raw := text.ReferenceAt(line, located.Offset)
		references.mark(span{start: located.Offset, end: located.Offset + len(raw)})
		if located.Kind != "url" {
			links = append(links, span{located.Offset, located.Offset + len(raw), recordBreak(byLink, raw, located.Ref)})
		}
	}
	for _, each := range bareKey.find(line) {
		key := line[each.start:each.end]
		project := key[:strings.LastIndexByte(key, '-')]
		ref, ok := text.ParseRef("dispatch://"+key, text.Origins{})
		if !references.holds(each.start) && ok && ref.Kind == "issue" && c.IsProjectKey != nil && c.IsProjectKey(project) {
			links = append(links, span{each.start, each.end, recordBreak(byKey, key, ref)})
		}
	}
	for _, each := range recordID.find(line) {
		if !references.holds(each.start) {
			id := line[each.start:each.end]
			links = append(links, span{each.start, each.end, recordBreak(byID, id, text.Ref{Kind: "id", ID: strings.ToLower(id)})})
		}
	}
	sort.SliceStable(links, func(a, b int) bool { return links[a].start < links[b].start })
	found := links
	pullRequests := pullRequestAddress.find(line)
	if !address {
		named := newCovered(line)
		named.mark(pullRequests...)
		for _, each := range incident.find(line) {
			named.mark(each)
			found = append(found, span{each.start, each.end, broken{rule: ruleIncident}})
		}
		for _, form := range []wordForm{pullRequestRepo, pullRequestName} {
			for _, each := range form.find(line) {
				if !references.holds(each.start) && !named.holds(each.start) {
					named.mark(each)
					pullRequests = append(pullRequests, each)
				}
			}
		}
	}
	sort.SliceStable(pullRequests, func(a, b int) bool { return pullRequests[a].start < pullRequests[b].start })
	for _, each := range pullRequests {
		found = append(found, span{each.start, each.end, broken{rule: rulePullRequest}})
	}
	var names []span
	if address {
		for _, each := range email.find(line) {
			if !references.holds(each.start) {
				names = append(names, each)
			}
		}
	} else {
		names = personNames(people, line, references)
	}
	for _, each := range names {
		found = append(found, span{each.start, each.end, broken{rule: rulePerson}})
	}
	return found
}

func isFormat(r rune) bool {
	return unicode.Is(unicode.Cf, r)
}

var formRank = map[Rule]int{ruleDispatchLink: 0, ruleIncident: 1, rulePullRequest: 2, rulePerson: 3}

func formatForms(c Context, people [][]string, line string) []span {
	var joined strings.Builder
	spaced := []byte(line)
	at := make([]int, 0, len(line))
	for offset := 0; offset < len(line); {
		r, size := utf8.DecodeRuneInString(line[offset:])
		if isFormat(r) {
			for index := offset; index < offset+size; index++ {
				spaced[index] = ' '
			}
		} else {
			joined.WriteString(line[offset : offset+size])
			for index := offset; index < offset+size; index++ {
				at = append(at, index)
			}
		}
		offset += size
	}
	forms := referenceForms(c, people, joined.String(), false)
	for index := range forms {
		forms[index].start, forms[index].end = at[forms[index].start], at[forms[index].end-1]+1
	}
	held := map[Rule]covered{}
	for _, each := range forms {
		if held[each.rule] == nil {
			held[each.rule] = newCovered(line)
		}
		held[each.rule].mark(each)
	}
	for _, each := range referenceForms(c, people, string(spaced), false) {
		taken := held[each.rule]
		if taken == nil || !slices.ContainsFunc(taken[each.start:each.end], func(held bool) bool { return held }) {
			forms = append(forms, each)
		}
	}
	sort.SliceStable(forms, func(a, b int) bool {
		if rankA, rankB := formRank[forms[a].rule], formRank[forms[b].rule]; rankA != rankB {
			return rankA < rankB
		}
		return forms[a].start < forms[b].start
	})
	return forms
}

func personBreak(name string) broken {
	user, _, found := strings.Cut(name, "@")
	if !found || user == "" {
		return broken{rule: rulePerson, detail: fmt.Sprintf("it names a person: %q", name)}
	}
	return broken{rule: rulePerson, detail: fmt.Sprintf("it names a person: %q. Dispatch reads an address user@host with no path after it as the address of a person", name)}
}

func peopleNames(c Context, in Input) [][]string {
	system := map[string]bool{}
	addWords := func(name string) {
		for _, word := range nameWord.FindAllString(name, -1) {
			system[strings.ToLower(word)] = true
		}
	}
	for _, name := range c.SystemNames {
		addWords(name)
	}
	for _, term := range in.List {
		addWords(term.Name)
	}
	var names [][]string
	for _, address := range c.PersonNames {
		local, _, _ := strings.Cut(address, "@")
		var name []string
		for _, part := range strings.FieldsFunc(local, func(r rune) bool { return r == '.' || r == '_' || r == '-' }) {
			letters := 0
			for _, r := range part {
				if unicode.IsLetter(r) {
					letters++
				}
			}
			if part = strings.ToLower(part); letters >= 3 && !system[part] {
				name = append(name, part)
			}
		}
		if len(name) > 1 {
			names = append(names, name)
		}
	}
	return names
}

func personNames(people [][]string, line string, references covered) []span {
	var found []span
	named := newCovered(line)
	keep := func(each span) {
		named.mark(each)
		found = append(found, each)
	}
	for _, each := range email.find(line) {
		if !references.holds(each.start) {
			keep(each)
		}
	}
	for _, each := range handle.find(line) {
		if !references.holds(each.start) && !named.holds(each.start) {
			keep(each)
		}
	}
	var words []span
	for _, each := range nameWord.FindAllStringIndex(line, -1) {
		words = append(words, span{start: each[0], end: each[1]})
	}
	writes := func(at int, name []string) bool {
		for index, part := range name {
			word := words[at+index]
			first, _ := utf8.DecodeRuneInString(line[word.start:])
			if !unicode.IsUpper(first) || strings.ToLower(line[word.start:word.end]) != part || references.holds(word.start) {
				return false
			}
			if index > 0 && strings.TrimFunc(line[words[at+index-1].end:word.start], unicode.IsSpace) != "" {
				return false
			}
		}
		return true
	}
	for _, name := range people {
		for at := 0; at+len(name) <= len(words); at++ {
			if !named.holds(words[at].start) && writes(at, name) {
				keep(span{start: words[at].start, end: words[at+len(name)-1].end})
			}
		}
	}
	sort.SliceStable(found, func(a, b int) bool { return found[a].start < found[b].start })
	return found
}

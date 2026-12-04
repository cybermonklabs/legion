package askreplay

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
)

// timeLayout writes a time as the export writes one: RFC 3339 in UTC with six fraction digits.
const timeLayout = "2006-01-02T15:04:05.000000Z07:00"

// AskRef is the reference of the ask id as the gate names an ask (refs.AskRef): under its issue,
// dispatch://KEY/ask/<id>, or under the project document that owns it,
// dispatch://PROJECT/artifact/<slug>/ask/<id>; "" where the export holds neither owner.
func (c *Corpus) AskRef(id string) string {
	ask := c.Asks[id]
	switch {
	case ask == nil:
		return ""
	case ask.IssueKey != nil:
		return "dispatch://" + *ask.IssueKey + "/ask/" + id
	case ask.ArtifactID != nil:
		if document := c.Documents[*ask.ArtifactID]; document != nil && document.IssueKey == nil && document.Project != "" {
			return "dispatch://" + document.Project + "/artifact/" + document.Slug + "/ask/" + id
		}
	}
	return ""
}

// DecisionName names a decision section as the gate names it (api askRepeatDecisionMatches): the
// reference of the version it was read from, dispatch://KEY/artifact/<slug>@v<n>, its heading and
// its occurrence. The export records no document as its issue's primary one, the spec, whose
// reference the gate writes dispatch://KEY/spec: a decisions document is read as no spec.
func (c *Corpus) DecisionName(item DecisionItem) ItemName {
	return ItemName{
		Kind:       ItemDecision,
		Ref:        "dispatch://" + item.Issue + "/artifact/" + c.Documents[item.Document].Slug + "@v" + strconv.Itoa(item.Version),
		Heading:    item.Heading,
		Occurrence: item.Occurrence,
	}
}

// standing is one item that stood at a time, as a judge reads it: its name, its text as printed
// under that name, and the words of that text, case-folded.
type standing struct {
	name  ItemName
	lines []string
	words map[string]bool
}

// standingAt is every item of the project that stood at t, but the ask except: each ask answered
// then (AskItems) and each decision section (DecisionItems), the items the replay reads, by the
// same state timeline, so an ask answered after t, or retracted at t, is none.
func (c *Corpus) standingAt(project string, t time.Time, except string) ([]standing, error) {
	var items []standing
	for _, id := range c.AskItems(project, t, except) {
		ref := c.AskRef(id)
		if ref == "" {
			return nil, fmt.Errorf("the answered ask %s has no reference: the export holds no issue or project document that owns it", id)
		}
		var text itemText
		at := c.AskAt(id, t)
		if at.Known {
			text.body("question:", at.Question)
			if len(at.Options) > 0 {
				label := "options, one of:"
				if at.Multiple {
					label = "options, any of:"
				}
				text.label(label)
				for _, option := range at.Options {
					line := option.Label
					if option.Description != "" {
						line += ": " + option.Description
					}
					text.indented("- "+line, option.Label, option.Description)
				}
			}
		} else {
			text.label("question: unknown at this time: no record holds the ask's wording then")
		}
		text.label("answered at " + at.Answer.At.UTC().Format(timeLayout))
		if len(at.Answer.Selected) > 0 {
			text.label("chosen: " + strings.Join(at.Answer.Selected, "; "))
			text.words = append(text.words, at.Answer.Selected...)
		}
		if at.Answer.Text != nil && strings.TrimSpace(*at.Answer.Text) != "" {
			text.body("answer:", *at.Answer.Text)
		}
		items = append(items, text.item(ItemName{Kind: ItemAsk, Ref: ref}))
	}
	decisions, err := c.DecisionItems(project, t)
	if err != nil {
		return nil, err
	}
	for _, decision := range decisions {
		var text itemText
		text.label(fmt.Sprintf("version %d of %s, from %s", decision.Version, c.Documents[decision.Document].Slug,
			c.VersionAt(decision.Document, t).At.UTC().Format(timeLayout)))
		text.body("", decision.Text())
		items = append(items, text.item(c.DecisionName(decision)))
	}
	return items, nil
}

// itemText builds an item's printed lines and the text its words are read from: the item's own
// text, never a label the printing adds.
type itemText struct {
	lines []string
	words []string
}

func (t *itemText) label(line string) { t.lines = append(t.lines, line) }

// indented adds one line under the last label, and the texts it shows.
func (t *itemText) indented(line string, texts ...string) {
	t.lines = append(t.lines, "  "+line)
	t.words = append(t.words, texts...)
}

// body adds a label, where there is one, and the text under it, each of its lines indented.
func (t *itemText) body(label, text string) {
	if label != "" {
		t.lines = append(t.lines, label)
	}
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		t.lines = append(t.lines, strings.TrimRight("  "+line, " "))
	}
	t.words = append(t.words, text)
}

func (t *itemText) item(name ItemName) standing {
	words := map[string]bool{}
	for _, text := range t.words {
		for _, word := range wordsOf(text) {
			words[word] = true
		}
	}
	return standing{name: name, lines: t.lines, words: words}
}

// wordsOf is the words of a text: each run of letters and digits, case-folded.
func wordsOf(text string) []string {
	return strings.FieldsFunc(cases.Fold().String(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// holds reports whether the item holds every word, or with anyWord, one of them at least.
func (s standing) holds(words []string, anyWord bool) bool {
	for _, word := range words {
		if s.words[word] == anyWord {
			return anyWord
		}
	}
	return !anyWord
}

// write prints the item as one block: its name, the name a verdict cites, and its text.
func (s standing) write(w io.Writer) error {
	head := s.name.Kind + " " + s.name.Ref
	if s.name.Kind == ItemDecision {
		head += fmt.Sprintf(", heading %q, occurrence %d", s.name.Heading, s.name.Occurrence)
	}
	cite, err := json.Marshal(s.name)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, head+"\ncite: "+string(cite)+"\n"+strings.Join(s.lines, "\n")+"\n")
	return err
}

// askNamed is the id of the ask a name gives: its id, or its reference.
func (c *Corpus) askNamed(name string) (string, error) {
	id := name
	if index := strings.LastIndex(name, "/ask/"); strings.HasPrefix(name, "dispatch://") && index >= 0 {
		id = name[index+len("/ask/"):]
	}
	if c.Asks[id] == nil || id != name && c.AskRef(id) != name {
		return "", fmt.Errorf("the export holds no ask %s", name)
	}
	return id, nil
}

// itemsUsage is ask-repeat-items' help.
const itemsUsage = `usage:
  ask-repeat-items -corpus <export> -before <ask> -query '<words>' [-any]
  ask-repeat-items -corpus <export> -before <ask> -show <ask ref>
  ask-repeat-items -corpus <export> -before <ask> -show <version ref> -heading '<heading>' [-occurrence <k>]

The judges' search of the ask repeat replay (dispatch://INFRA-7188, plan Step 5), over the replay's
export alone. The items are those that stood when the ask -before names (its id or its reference)
was opened, as the replay reads them: each ask of that ask's own project answered at that time,
with its answer then, and each decision section of the decisions document each issue of that
project had then, at the version current then. An ask answered later, or retracted then, is none,
and the export holds no item reserved to its author.

-query lists every item that holds the words, by its text and not by the gate's score: each word
is a run of letters and digits, matched case-folded and whole against the words of the item's own
text (an ask's question, options, chosen options and answer text; a decision section's heading and
text), every word required, or with -any one of them at least.

-show prints one item whole as it stood then: an ask by its reference; a decision by the reference
of the version it was read from, its heading (-heading) and its place among the sections of that
heading in that version (-occurrence, 0 for the first), as the trial file names it.

Each item is one block: its name, the "cite:" line a verdict names it by, and its text.

`

// RunItems is the command ask-repeat-items (itemsUsage).
func RunItems(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("ask-repeat-items", flag.ContinueOnError)
	flags.SetOutput(stderr)
	corpusPath := flags.String("corpus", "", "the replay's export (packages/envoy/scripts/ask-repeat-replay.sh)")
	before := flags.String("before", "", "the ask, by its id or its reference, before which the items stood")
	query := flags.String("query", "", "the words to look for")
	anyWord := flags.Bool("any", false, "with -query, list the items that hold any one of the words")
	show := flags.String("show", "", "the reference of the item to print whole")
	heading := flags.String("heading", "", "with -show, the decision section's heading")
	occurrence := flags.Int("occurrence", 0, "with -show, the decision section's place among the sections of its heading, 0 for the first")
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), itemsUsage)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected arguments %q", flags.Args())
	case *corpusPath == "" || *before == "":
		return errors.New("-corpus and -before are required")
	case (*query == "") == (*show == ""):
		return errors.New("give one of -query and -show")
	case given["any"] && *query == "":
		return errors.New("-any goes with -query")
	case (given["heading"] || given["occurrence"]) && *show == "":
		return errors.New("-heading and -occurrence go with -show")
	}
	var wanted ItemName
	if *show != "" {
		wanted = ItemName{Kind: ItemAsk, Ref: *show}
		if strings.Contains(*show, "@v") {
			wanted = ItemName{Kind: ItemDecision, Ref: *show, Heading: *heading, Occurrence: *occurrence}
		}
		if err := wanted.check(); err != nil {
			return fmt.Errorf("-show: %w", err)
		}
	}
	words := wordsOf(*query)
	if *query != "" && len(words) == 0 {
		return fmt.Errorf("-query %q holds no word", *query)
	}

	corpus, err := ReadCorpus(*corpusPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", *corpusPath, err)
	}
	defer corpus.Close()
	id, err := corpus.askNamed(*before)
	if err != nil {
		return fmt.Errorf("-before: %w", err)
	}
	opened, project := corpus.OpenedAt(id), corpus.ProjectOf(id)
	items, err := corpus.standingAt(project, opened, id)
	if err != nil {
		return err
	}
	when := fmt.Sprintf("when ask %s was opened, at %s", corpus.AskRef(id), opened.UTC().Format(timeLayout))

	if *show != "" {
		for _, item := range items {
			if item.name == wanted {
				if _, err := fmt.Fprintf(stdout, "the item of project %s as it stood %s\n\n", project, when); err != nil {
					return err
				}
				return item.write(stdout)
			}
		}
		return fmt.Errorf("%s stood as no item of project %s %s", wanted.describe(), project, when)
	}
	var held []standing
	for _, item := range items {
		if item.holds(words, *anyWord) {
			held = append(held, item)
		}
	}
	which := "every word"
	if *anyWord {
		which = "any one word"
	}
	if _, err := fmt.Fprintf(stdout, "the items of project %s that stood %s and hold %s of %q: %d of %d\n",
		project, when, which, strings.Join(words, " "), len(held), len(items)); err != nil {
		return err
	}
	for _, item := range held {
		if _, err := io.WriteString(stdout, "\n"); err != nil {
			return err
		}
		if err := item.write(stdout); err != nil {
			return err
		}
	}
	return nil
}

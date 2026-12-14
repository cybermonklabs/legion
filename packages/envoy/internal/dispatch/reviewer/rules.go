package reviewer

import (
	"cmp"
	"embed"
	"fmt"
	"slices"
	"strings"
	"sync"
	"text/template"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck/plainwords"
)

// RuleSet is one set of rules a call applies (DISPATCH_REVIEWER_RULES).
type RuleSet string

// The rule sets.
const (
	// RuleNoslop is ce-noslop's tests, its pattern catalog and its terminology: skills/plain-words
	// without the six phrases (plainwords).
	RuleNoslop RuleSet = "noslop"
	// RulePhrases is the six phrase shapes skills/plain-words tells agents to stop: the last
	// section of that skill.
	RulePhrases RuleSet = "phrases"
	// RuleReaderWords is each use of a word the reader asked about before, unless the text
	// defines it (Record.ReaderWords).
	RuleReaderWords RuleSet = "reader_words"
	// RuleAskParts is an ask's five parts: the decision, why it is needed now, the facts, a
	// recommendation, and what each option causes. It applies to an ask and a decision block.
	RuleAskParts RuleSet = "ask_parts"
)

// AllRuleSets is every rule set, in the order DISPATCH_REVIEWER_RULES's description names them.
var AllRuleSets = []RuleSet{RuleNoslop, RulePhrases, RuleReaderWords, RuleAskParts}

// DefaultRules are the rule sets DISPATCH_REVIEWER_RULES names unset: cmd/dispatch's default.
var DefaultRules = []RuleSet{RuleNoslop, RulePhrases, RuleReaderWords, RuleAskParts}

// phrasesTitle is the title of skills/plain-words' level-2 section of the six phrases.
const phrasesTitle = "The phrases to stop"

// ruleTexts is skills/plain-words split into the two rule sets (splitSkill), read once, on the
// first prompt built; an error is the Markdown engine's.
var ruleTexts = sync.OnceValues(func() (ruleSetTexts, error) {
	skill, err := plainwords.Skill()
	if err != nil {
		return ruleSetTexts{}, err
	}
	return splitSkill(skill)
})

// ruleSetTexts is the text of the noslop rule set, ce-noslop's SKILL.md body with its pattern
// catalog and its terminology, and the text of the phrases rule set, the table of the six phrases.
type ruleSetTexts struct {
	noslop, phrases string
}

// splitSkill is skill, SKILL.md after its frontmatter, as the noslop rule set's text, with
// plainwords' two references after it, and the text of the six phrases' section: what stands under
// the top-level heading of level 2 titled phrasesTitle, up to the next heading of level 2 or
// above, as the editor's parser reads the headings. A skill with no such section is noslop's
// whole. An error is the Markdown engine's.
func splitSkill(skill string) (ruleSetTexts, error) {
	references := strings.TrimSpace(plainwords.Patterns) + "\n\n" + strings.TrimSpace(plainwords.Terminology)
	tree, err := dispatchtext.SyntaxTree(skill)
	if err != nil {
		return ruleSetTexts{}, err
	}
	heading, next := -1, len(skill)
	for index := range tree.Children {
		node := &tree.Children[index]
		if node.Type != "heading" || node.Depth == nil || node.From < 0 || node.To < node.From {
			continue
		}
		if heading >= 0 && *node.Depth <= 2 {
			next = node.From
			break
		}
		if heading < 0 && *node.Depth == 2 && headingTitle(skill, node) == phrasesTitle {
			heading = index
		}
	}
	if heading < 0 {
		return ruleSetTexts{noslop: strings.TrimSpace(skill) + "\n\n" + plainwords.Patterns + "\n" + plainwords.Terminology}, nil
	}
	section := &tree.Children[heading]
	noslop := strings.TrimSpace(skill[:section.From])
	if next < len(skill) {
		noslop += "\n\n" + strings.TrimSpace(skill[next:])
	}
	return ruleSetTexts{noslop: noslop + "\n\n" + references, phrases: strings.TrimSpace(skill[section.To:next])}, nil
}

// headingTitle is the source of a heading's content in markdown, from its first inline node to its
// last, trimmed: the title as the skill writes it.
func headingTitle(markdown string, heading *pmdoc.SyntaxNode) string {
	content := heading.Children
	if len(content) == 0 || content[0].From < 0 || content[len(content)-1].To < content[0].From {
		return ""
	}
	return strings.TrimSpace(markdown[content[0].From:content[len(content)-1].To])
}

// prompts are the templates of every prompt this package sends.
//
//go:embed prompts/*.md
var promptFiles embed.FS

var prompts = template.Must(template.New("prompts").ParseFS(promptFiles, "prompts/*.md"))

// render is the template name filled from data.
func render(name string, data any) (string, error) {
	var b strings.Builder
	if err := prompts.ExecuteTemplate(&b, name, data); err != nil {
		return "", fmt.Errorf("reviewer: fill the %s prompt: %w", name, err)
	}
	return strings.TrimSpace(b.String()) + "\n", nil
}

// promptData is what a system prompt is filled from.
type promptData struct {
	// Kind is the text's kind as a reader says it.
	Kind string
	// On holds each rule set the call applies, by name.
	On map[string]bool
	// Ask, Block, Comment and Issue say what the text is, for the rules a rewrite keeps:
	// an ask or a decision block, a decision block, a comment, an issue.
	Ask, Block, Comment, Issue bool
	// Answer says the call reads the writer's answer, and Define that it defines words.
	Answer, Define bool
	// Noslop and Phrases are the texts of those two rule sets.
	Noslop, Phrases string
}

// kindNames are the kinds as a reader says them.
var kindNames = map[Kind]string{KindDecisionBlock: "decision block"}

// spoken is kind as a reader says it.
func (k Kind) spoken() string { return cmp.Or(kindNames[k], string(k)) }

// applies is the rule sets of rules that apply to a text of kind, each once, in AllRuleSets'
// order: ask_parts only to an ask or a decision block, and only to a call that writes one.
func applies(rules []RuleSet, kind Kind, define bool) []RuleSet {
	var on []RuleSet
	for _, set := range AllRuleSets {
		if !slices.Contains(rules, set) || (set == RuleAskParts && (!kind.asks() || define)) {
			continue
		}
		on = append(on, set)
	}
	return on
}

// prepared is a call's system prompt and its user message.
type prepared struct {
	system, input string
}

// systemPrompt is the data of the system prompt for a text of kind by rules, with the rule sets
// of rules that apply to it on: answer says the call reads the writer's answer, and define that
// it defines words. An error is the Markdown engine's, which reads the rule texts (ruleTexts).
func systemPrompt(rules []RuleSet, kind Kind, answer, define bool) (promptData, error) {
	texts, err := ruleTexts()
	if err != nil {
		return promptData{}, fmt.Errorf("reviewer: read the plain-words rules: %w", err)
	}
	data := promptData{
		Kind: kind.spoken(), On: map[string]bool{},
		Ask: kind.asks(), Block: kind == KindDecisionBlock, Comment: kind == KindComment, Issue: kind == KindIssue,
		Answer: answer, Define: define,
		Noslop: texts.noslop, Phrases: texts.phrases,
	}
	for _, set := range applies(rules, kind, define) {
		data.On[string(set)] = true
	}
	return data, nil
}

// prepare builds the call named prompt about record: its system prompt by the rule sets of rules
// that apply, and the user message with the parts of x the call reads.
func prepare(prompt string, rules []RuleSet, record Record, x extra) (prepared, error) {
	data, err := systemPrompt(rules, record.Text.Kind, x.answer != "", x.words != nil)
	if err != nil {
		return prepared{}, err
	}
	x.readerWords = data.On[string(RuleReaderWords)]
	system, err := render(prompt, data)
	if err != nil {
		return prepared{}, err
	}
	return prepared{system: system, input: record.input(x)}, nil
}

// LeastSystemPromptRunes is how many characters the shortest system prompt has that a call of one
// of purposes (PurposeRewrite, PurposeDefine, each the name of its prompt) sends by rules, for any
// kind of text (Kinds) and with no answer of the writer's, and 0 where purposes names none. Every
// such call is charged at least modelpace.Charge of it and the call's reply bound, so
// cmd/dispatch refuses a model group's minute's quota that is not more than that charge of the
// calls the group makes.
func LeastSystemPromptRunes(rules []RuleSet, purposes ...string) (int, error) {
	least := -1
	for _, kind := range Kinds {
		for _, purpose := range purposes {
			data, err := systemPrompt(rules, kind, false, purpose == PurposeDefine)
			if err != nil {
				return 0, err
			}
			system, err := render(purpose, data)
			if err != nil {
				return 0, err
			}
			if n := utf8.RuneCountInString(system); least < 0 || n < least {
				least = n
			}
		}
	}
	return max(least, 0), nil
}

// OptionWords is options as a model call reads and writes them: each option's label and
// description, with no id, and an empty list where there are none, so JSON shows [] and never
// null. An option's id is the server's, not the text's: the ask's row holds none, the part index
// gives each option one on a read (refs.QueueAskPartIDs), and an edit that rewords an option in its
// place keeps it (itemblocks.Align). So a rewrite keeps an ask's options by their labels, their
// number and their order (Preserve), and no model reads or writes an id.
func OptionWords(options []model.AskOption) []model.AskOption {
	words := make([]model.AskOption, len(options))
	for i, option := range options {
		words[i] = model.AskOption{Label: option.Label, Description: option.Description}
	}
	return words
}

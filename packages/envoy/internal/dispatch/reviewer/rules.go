package reviewer

import (
	"cmp"
	"embed"
	"fmt"
	"slices"
	"strings"
	"text/template"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck/plainwords"
)

type RuleSet string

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

var AllRuleSets = []RuleSet{RuleNoslop, RulePhrases, RuleReaderWords, RuleAskParts}

var DefaultRules = []RuleSet{RuleNoslop, RulePhrases, RuleReaderWords, RuleAskParts}

const phrasesHeading = "## The phrases to stop"

var noslopText, phrasesText = splitSkill(plainwords.Skill)

func splitSkill(skill string) (noslop, phrases string) {
	before, rest, found := strings.Cut(skill, "\n"+phrasesHeading+"\n")
	if !found {
		return strings.TrimSpace(skill) + "\n\n" + plainwords.Patterns + "\n" + plainwords.Terminology, ""
	}
	section, after, more := strings.Cut(rest, "\n## ")
	noslop = strings.TrimSpace(before)
	if more {
		noslop += "\n\n## " + strings.TrimSpace(after)
	}
	return noslop + "\n\n" + strings.TrimSpace(plainwords.Patterns) + "\n\n" + strings.TrimSpace(plainwords.Terminology), strings.TrimSpace(section)
}

//go:embed prompts/*.md
var promptFiles embed.FS

var prompts = template.Must(template.New("prompts").ParseFS(promptFiles, "prompts/*.md"))

func render(name string, data any) (string, error) {
	var b strings.Builder
	if err := prompts.ExecuteTemplate(&b, name, data); err != nil {
		return "", fmt.Errorf("reviewer: fill the %s prompt: %w", name, err)
	}
	return strings.TrimSpace(b.String()) + "\n", nil
}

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
	// Instructions says the call reads the reader's own instructions for a rewrite, and Keeps
	// are then the rules of a text of its kind that its reply names where it kept one against
	// them (keptRules).
	Instructions bool
	Keeps        []keepLine
	// Noslop and Phrases are the texts of those two rule sets.
	Noslop, Phrases string
}

type keepLine struct {
	Name, Sentence string
}

var kindNames = map[Kind]string{KindDecisionBlock: "decision block"}

func (k Kind) spoken() string { return cmp.Or(kindNames[k], string(k)) }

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

type prepared struct {
	system, input string
	cut           int
}

func systemPrompt(rules []RuleSet, kind Kind, answer, define bool) promptData {
	data := promptData{
		Kind: kind.spoken(), On: map[string]bool{},
		Ask: kind.asks(), Block: kind == KindDecisionBlock, Comment: kind == KindComment, Issue: kind == KindIssue,
		Answer: answer, Define: define,
		Noslop: noslopText, Phrases: phrasesText,
	}
	for _, set := range applies(rules, kind, define) {
		data.On[string(set)] = true
	}
	return data
}

func prepare(prompt string, rules []RuleSet, record Record, x extra) (prepared, error) {
	data := systemPrompt(rules, record.Text.Kind, x.answer != "", x.words != nil)
	if data.Instructions = x.instructions != ""; data.Instructions {
		for _, keep := range keptRules(record.Text.Kind) {
			data.Keeps = append(data.Keeps, keepLine{Name: string(keep), Sentence: keep.Sentence()})
		}
	}
	x.readerWords = data.On[string(RuleReaderWords)]
	system, err := render(prompt, data)
	if err != nil {
		return prepared{}, err
	}
	input, cut := record.input(x)
	return prepared{system: system, input: input, cut: cut}, nil
}

func LeastSystemPromptRunes(rules []RuleSet, purposes ...string) (int, error) {
	least := -1
	for _, kind := range Kinds {
		for _, purpose := range purposes {
			system, err := render(purpose, systemPrompt(rules, kind, false, purpose == PurposeDefine))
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

func OptionWords(options []model.AskOption) []model.AskOption {
	words := make([]model.AskOption, len(options))
	for i, option := range options {
		words[i] = model.AskOption{Label: option.Label, Description: option.Description}
	}
	return words
}

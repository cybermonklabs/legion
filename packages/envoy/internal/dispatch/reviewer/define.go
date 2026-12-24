package reviewer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Definition struct {
	Words   string   `json:"words"`
	Meaning string   `json:"meaning"`
	Links   []string `json:"links"`
}

type Defined struct {
	Definitions []Definition
	Calls       []Call
}

type defineReply struct {
	Definitions []Definition `json:"definitions"`
}

var ErrNoWords = errors.New("reviewer: define names no words")

func Define(ctx context.Context, m Model, rules []RuleSet, record Record, words []string, answer Answer, draft func([]Definition)) (Defined, error) {
	selected := make([]string, 0, len(words))
	for _, word := range words {
		if word = strings.TrimSpace(word); word != "" {
			selected = append(selected, word)
		}
	}
	if len(selected) == 0 {
		return Defined{}, ErrNoWords
	}
	p, err := prepare(PurposeDefine, rules, record, extra{question: answer.Question, answer: answer.Text, words: selected})
	if err != nil {
		return Defined{}, err
	}
	shown := drafting(draft, func(reply defineReply) ([]Definition, bool) {
		definitions := readDefinitions(reply.Definitions)
		return definitions, slices.ContainsFunc(definitions, func(d Definition) bool { return strings.TrimSpace(d.Meaning) != "" })
	})
	reply, c, err := call(ctx, m, PurposeDefine, p, defineSchema, func(reply defineReply) string {
		if len(reply.Definitions) == 0 {
			return "the reply defines none of the words"
		}
		return ""
	}, shown)
	if err == nil {
		reply.Definitions = readDefinitions(reply.Definitions)
		for i, definition := range reply.Definitions {
			if strings.TrimSpace(definition.Words) == "" || strings.TrimSpace(definition.Meaning) == "" {
				err = malformed(&c, fmt.Sprintf("definition %d of the reply has no words or no meaning", i+1))
				break
			}
		}
	}
	defined := Defined{Calls: []Call{c}}
	if err != nil {
		return defined, err
	}
	defined.Definitions = reply.Definitions
	return defined, nil
}

func readDefinitions(definitions []Definition) []Definition {
	for i := range definitions {
		definition := &definitions[i]
		definition.Words, definition.Meaning = unembedded(definition.Words), unembedded(definition.Meaning)
		if definition.Links == nil {
			definition.Links = []string{}
		}
	}
	return definitions
}

func DefineQuestion(id string, kind Kind, words []string) (string, error) {
	return render("define-question", questionData{ID: id, Kind: kind.spoken(), Words: words})
}

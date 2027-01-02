package reviewer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Definition is what words mean where the text uses them: the words as the person selected them,
// their meaning, and the links of the record to the place that defines them.
type Definition struct {
	Words   string   `json:"words"`
	Meaning string   `json:"meaning"`
	Links   []string `json:"links"`
}

// Defined is what one Define answered.
type Defined struct {
	// Definitions are one definition for each item of the words, in their order.
	Definitions []Definition
	// Calls are the model calls Define made.
	Calls []Call
}

// defineReply is a definition's reply as its schema has it.
type defineReply struct {
	Definitions []Definition `json:"definitions"`
}

// ErrNoWords is a Define of no words, which makes no call.
var ErrNoWords = errors.New("reviewer: define names no words")

// Define says what words mean where record's text uses them, by rules,
// from the record and, where answer holds one, the writer's answer. Each item of words is one
// selection of the person's. draft, where it is not nil, is given the definitions as the model
// writes them (call). A model call that gives no usable answer is a *ModelError, and the
// Defined then still carries the calls made. A reply with an item whose words or meaning is empty
// or white space alone defines nothing: it is FaultMalformed, and none of its definitions is kept.
// Unlike a reply that defines none of the words, it is not asked again, so a Define asks its model
// once for such a reply.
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
	reply, c, err := call(ctx, m, aid(PurposeDefine, defineSchema), p, objectReply(func(reply defineReply) string {
		if len(reply.Definitions) == 0 {
			return "the reply defines none of the words"
		}
		return ""
	}), shown)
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

// readDefinitions is definitions as a reply wrote them, read back as the text holds them: each
// one's words and meaning unembedded, and an empty list of links where it wrote none.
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

// DefineQuestion is the side question Dispatch sends the writer session of a text of kind, whose
// id is id, for a person's Define of words in it: what the session means by
// those words.
func DefineQuestion(id string, kind Kind, words []string) (string, error) {
	return render("define-question", questionData{ID: id, Kind: kind.spoken(), Words: words})
}

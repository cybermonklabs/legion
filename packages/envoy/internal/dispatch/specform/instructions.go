package specform

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/sentence"
	"github.com/sjawhar/envoy/internal/dispatch/specform/ste"
)

const maxProcedureWords = 20

func MaxProcedureWords() int { return maxProcedureWords }

const instructionQuote = 8

const codeWord = "\uE000"

//go:embed instruction-verbs.txt
var instructionVerbsFile string

func wordSet(words ...string) map[string]bool {
	set := make(map[string]bool, len(words))
	for _, word := range words {
		set[word] = true
	}
	return set
}

var (
	instructionVerbs = func() map[string]bool {
		verbs := map[string]bool{}
		for line := range strings.Lines(instructionVerbsFile) {
			if word := strings.TrimSpace(line); word != "" && !strings.HasPrefix(word, "#") {
				verbs[word] = true
			}
		}
		return verbs
	}()
	conditions   = wordSet("if", "when", "after", "before", "once", "unless", "until", "while")
	objectStarts = wordSet("the", "a", "an", "each", "every", "all", "any", "both", "no", "its", "their",
		"this", "these", "those", "it", "them", codeWord)
	wholePhrases = wordSet("it", "them", codeWord)
	auxiliaries  = wordSet("is", "are", "was", "were", "has", "have", "had", "does", "do", "did", "can", "could",
		"may", "might", "must", "shall", "should", "will", "would")
	relatives = wordSet("that", "which", "who", "whom", "whose")
	joiners   = wordSet("and", "or", "then")
)

func instructionBreaks(line string) []broken {
	var found []broken
	coded, spans := codeAsWords(line)
	for _, each := range sentencesOf(coded) {
		sentence := each.words
		words, commas := sentenceWords(sentence)
		starts := instructionStarts(words, commas)
		if len(starts) < 2 {
			continue
		}
		second := starts[1]
		quoted := strings.TrimRight(spans.Replace(strings.Join(sentence[second:min(len(sentence), second+instructionQuote)], " ")), ".!?")
		found = append(found, broken{rule: ruleInstructions,
			detail: fmt.Sprintf("a sentence gives two instructions, and a sentence of a procedure gives one: %q", quoted)})
	}
	return found
}

func codeAsWords(line string) (string, *strings.Replacer) {
	var written strings.Builder
	var spans []string
	for {
		start := strings.IndexByte(line, '`')
		if start < 0 {
			break
		}
		end := strings.IndexByte(line[start+1:], '`')
		if end < 0 {
			break
		}
		word := fmt.Sprintf("%s%d%s", codeWord, len(spans)/2, codeWord)
		spans = append(spans, word, line[start:start+1+end+1])
		written.WriteString(line[:start])
		written.WriteString(word)
		line = line[start+1+end+1:]
	}
	written.WriteString(line)
	return written.String(), strings.NewReplacer(spans...)
}

func sentenceWords(sentence []string) ([]string, []bool) {
	words := make([]string, len(sentence))
	commas := make([]bool, len(sentence))
	for index, word := range sentence {
		words[index], commas[index] = wordCore(word)
	}
	return words, commas
}

func instructionStart(words []string, commas []bool) (int, bool) {
	start := 0
	if len(words) > 0 && conditions[words[0]] {
		start = slices.Index(commas, true) + 1
		if start == 0 {
			return 0, false
		}
	}
	return start, opensInstruction(words, commas, start)
}

func opensInstruction(words []string, commas []bool, at int) bool {
	return at+1 < len(words) && instructionVerbs[words[at]] && !commas[at] && objectStarts[words[at+1]] &&
		!contactClause(words, commas, at)
}

func contactClause(words []string, commas []bool, at int) bool {
	phrase := at + 1
	if !wholePhrases[words[phrase]] {
		phrase++
	}
	if phrase+1 >= len(words) || commas[phrase] {
		return false
	}
	next := words[phrase+1]
	return auxiliaries[next] || inflected(next)
}

func inflected(word string) bool {
	if len(word) < 3 || strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsLetter(r) }) {
		return false
	}
	switch {
	case strings.HasSuffix(word, "ed"):
		return true
	case strings.HasSuffix(word, "s"):
		return !strings.HasSuffix(word, "ss") && !strings.HasSuffix(word, "us") && !strings.HasSuffix(word, "is")
	}
	return false
}

func eachInstruction(words []string, commas []bool, visit func(at int) bool) {
	start, ok := instructionStart(words, commas)
	if !ok || !visit(start) {
		return
	}
	for at := start + 2; at+1 < len(words); at++ {
		if relatives[words[at-1]] {
			return
		}
		if (commas[at-1] || joiners[words[at-1]]) && opensInstruction(words, commas, at) && !visit(at) {
			return
		}
	}
}

func instructionStarts(words []string, commas []bool) []int {
	var starts []int
	eachInstruction(words, commas, func(at int) bool {
		starts = append(starts, at)
		return true
	})
	return starts
}

func (s judgedSentence) isInstruction(line string) bool {
	coded, _ := codeAsWords(line[s.start:s.end])
	var sentence []string
	for _, piece := range ste.Words(coded) {
		for _, word := range piece {
			sentence = append(sentence, word.Text)
		}
	}
	words, commas := sentenceWords(sentence)
	_, ok := instructionStart(words, commas)
	return ok
}

func wordCore(word string) (string, bool) {
	word = strings.TrimLeft(word, sentence.OpeningMarks)
	word = strings.TrimRight(word, sentence.ClosingMarks+".!?:;")
	comma := strings.HasSuffix(word, ",")
	word = strings.TrimRight(word, sentence.ClosingMarks+",")
	if strings.HasPrefix(word, codeWord) || strings.HasPrefix(word, "`") {
		return codeWord, comma
	}
	return strings.ToLower(word), comma
}

package specgraph

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	backtickSpan        = regexp.MustCompile("`[^`\n]+`")
	fileEnding          = regexp.MustCompile(`(?i)\.(?:go|ts|tsx|js|jsx|mjs|cjs|py|md|yaml|yml|json|jsonl|toml|sh|bash|sql|rs|lean|v|txt|html|css|proto|lock|mod|cfg|ini|env)$`)
	slashBetweenLetters = regexp.MustCompile(`[A-Za-z]/[A-Za-z]`)
	endsWithCall        = regexp.MustCompile(`[\p{L}\p{N}_]\(\)`)
	underscoreBetween   = regexp.MustCompile(`[A-Za-z0-9]_[A-Za-z0-9]`)
)

var (
	lowerCamel    = regexp.MustCompile(`^[a-z][a-z0-9]+[A-Z][a-z][A-Za-z0-9]*$`)
	packageSymbol = regexp.MustCompile(`^[a-z][a-z0-9]*\.[A-Z][A-Za-z0-9_]*$`)
)

var productNames = []string{"GitHub", "PostgreSQL", "OpenAI", "JavaScript", "TypeScript", "Kubernetes", "Node.js", "Next.js", "Vue.js"}

func CodeNames(text string) []string {
	var found []string
	rest := text
	if strings.Contains(text, "`") {
		found = backtickSpan.FindAllString(text, -1)
		rest = backtickSpan.ReplaceAllString(text, " ")
	}
	for token := range strings.FieldsSeq(rest) {
		word := strings.TrimLeftFunc(token, func(r rune) bool { return strings.ContainsRune(`"'<`, r) || quoteOrBracket(r) })
		if strings.Contains(word, "(") && endsWithCall.MatchString(word) {
			found = append(found, strings.TrimRightFunc(word, func(r rune) bool {
				return strings.ContainsRune(`.,;:!?"'`, r) || unicode.Is(unicode.Pf, r)
			}))
			continue
		}
		word = strings.TrimRightFunc(word, func(r rune) bool { return strings.ContainsRune(`"'>.,;:!?`, r) || quoteOrBracket(r) })
		word = strings.TrimSuffix(strings.TrimSuffix(word, "'s"), "\u2019s")
		if word == "" || slices.Contains(productNames, word) {
			continue
		}
		dot := strings.Contains(word, ".")
		capital := hasASCIICapital(word)
		if dot && fileEnding.MatchString(word) ||
			strings.Contains(word, "/") && slashBetweenLetters.MatchString(word) ||
			strings.Contains(word, "_") && underscoreBetween.MatchString(word) ||
			capital && lowerCamel.MatchString(word) ||
			dot && capital && packageSymbol.MatchString(word) {
			found = append(found, word)
			continue
		}
		if !strings.Contains(word, "Test") {
			continue
		}
		for _, name := range nameRun.FindAllString(word, -1) {
			if goTestName(name) {
				found = append(found, name)
			}
		}
	}
	return found
}

func hasASCIICapital(s string) bool {
	for i := range len(s) {
		if 'A' <= s[i] && s[i] <= 'Z' {
			return true
		}
	}
	return false
}

func quoteOrBracket(r rune) bool {
	return unicode.In(r, unicode.Pi, unicode.Pf, unicode.Ps, unicode.Pe)
}

var nameRun = regexp.MustCompile(`[\p{L}\p{N}_]+`)

func goTestName(name string) bool {
	return name != "Test" && topLevelTestName.MatchString(name)
}

var slug = func() *regexp.Regexp {
	var schema struct {
		Defs struct {
			ID struct {
				Pattern string `json:"pattern"`
			} `json:"id"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(schemaJSON, &schema); err != nil || schema.Defs.ID.Pattern == "" {
		panic(fmt.Sprintf("specgraph: the node schema gives no pattern of $defs/id: %v", err))
	}
	return regexp.MustCompile(schema.Defs.ID.Pattern)
}()

var positionWord = regexp.MustCompile(`^(?:[0-9]+|[a-z][0-9]+)$`)

// IsID reports whether s is a valid id of a node: words of lower-case ASCII letters and digits
// joined by single hyphens, with no word that states a position, since an id never changes and a
// position does.
func IsID(s string) bool {
	if !slug.MatchString(s) {
		return false
	}
	for _, word := range strings.Split(s, "-") {
		if positionWord.MatchString(word) {
			return false
		}
	}
	return true
}

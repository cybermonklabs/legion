package plainwords

import "strings"

//go:generate go run generate.go ../../../../../../skills/plain-words

const Patterns = patternReferences

const Terminology = terminologyReference

var Skill = withoutFrontmatter(skillFile)

func withoutFrontmatter(text string) string {
	rest, found := strings.CutPrefix(text, "---\n")
	if !found {
		return text
	}
	_, body, found := strings.Cut(rest, "\n---\n")
	if !found {
		return text
	}
	return strings.TrimLeft(body, "\n")
}

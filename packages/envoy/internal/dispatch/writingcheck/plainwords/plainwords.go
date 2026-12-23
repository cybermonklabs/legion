// Package plainwords is the text of the plain-words rules agents write by:
// ce-noslop's tests, its pattern catalog and its terminology, and the six phrases it tells agents
// to stop. Rewrite's and Define's prompts (internal/dispatch/reviewer) hold these rules.
//
// Regenerate skill_generated.go from skills/plain-words after editing the skill.
package plainwords

import "strings"

//go:generate go run generate.go ../../../../../../skills/plain-words

// Patterns holds the skill's pattern, presentation and editing references.
const Patterns = patternReferences

// Terminology is the skill's references/terminology.md: how to choose the words of a sentence.
const Terminology = terminologyReference

// Skill is SKILL.md after its frontmatter: ce-noslop's modes, register and tests, then the six
// phrases it tells agents to stop.
var Skill = withoutFrontmatter(skillFile)

// withoutFrontmatter is text after its leading `---` frontmatter block and the blank lines that
// follow it; text with no such block is answered whole.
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

// Package plainwords holds Dispatch's copy of Legion's plain-words skill (skills/plain-words).
// skill/ is that directory's text, its SKILL.md as rules.md, copied by go generate; run it after the skill changes.
package plainwords

//go:generate sh -c "rm -rf skill.new && mkdir -p skill.new/references && cp ../../../../../../skills/plain-words/SKILL.md skill.new/rules.md && cp ../../../../../../skills/plain-words/LICENSE skill.new/ && cp ../../../../../../skills/plain-words/references/patterns.md ../../../../../../skills/plain-words/references/presentation.md ../../../../../../skills/plain-words/references/editing.md ../../../../../../skills/plain-words/references/terminology.md skill.new/references/ && rm -rf skill && mv skill.new skill"

import (
	_ "embed"
	"strings"
)

//go:embed skill/rules.md
var skillFile string

//go:embed skill/references/patterns.md
var Patterns string

//go:embed skill/references/presentation.md
var Presentation string

//go:embed skill/references/editing.md
var Editing string

//go:embed skill/references/terminology.md
var Terminology string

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

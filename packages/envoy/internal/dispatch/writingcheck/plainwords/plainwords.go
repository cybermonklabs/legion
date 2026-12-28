package plainwords

import (
	_ "embed"
	"strings"
)

//go:embed skill/SKILL.md
var skillFile string

//go:embed skill/references/patterns.md
var Patterns string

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

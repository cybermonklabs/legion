// Package plainwords is the text of the plain-words rules agents write by:
// ce-noslop's tests, its pattern catalog and its terminology, and the six phrases it tells agents
// to stop. Rewrite's and Define's prompts (internal/dispatch/reviewer) hold these rules.
//
// The text is embedded from skill/, since a Go embed cannot read a file outside its module:
// ce-noslop's SKILL.md (EveryInc/compound-engineering-plugin, skills/ce-noslop at ee46dde75a40)
// with the six phrases below it, its two references and its MIT license (skill/LICENSE), which
// the image's third-party notices carry.
package plainwords

import (
	_ "embed"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// skillFile is the skill's SKILL.md whole, its frontmatter included.
//
//go:embed skill/SKILL.md
var skillFile string

// Patterns is the skill's references/patterns.md: ce-noslop's catalog of the patterns that mark
// a text as an agent's, each with its fix.
//
//go:embed skill/references/patterns.md
var Patterns string

// Terminology is the skill's references/terminology.md: how to choose the words of a sentence.
//
//go:embed skill/references/terminology.md
var Terminology string

// Skill is SKILL.md after its frontmatter: ce-noslop's modes, register and tests, then the six
// phrases it tells agents to stop. It is read once, on its first call; an error is the Markdown
// engine's.
var Skill = sync.OnceValues(func() (string, error) { return withoutFrontmatter(skillFile) })

// withoutFrontmatter is markdown after the front matter block the editor's parser reads at its
// start, and the blank lines that follow it; markdown in which the parser reads no front matter is
// answered whole. An error is the Markdown engine's.
func withoutFrontmatter(markdown string) (string, error) {
	tree, err := text.SyntaxTree(markdown)
	if err != nil {
		return "", err
	}
	if len(tree.Children) == 0 || tree.Children[0].Type != "yaml" || tree.Children[0].To < 0 || tree.Children[0].To > len(markdown) {
		return markdown, nil
	}
	return strings.TrimLeft(markdown[tree.Children[0].To:], "\n"), nil
}

package plainwords

import (
	"os"
	"testing"
)

func TestTheRulesAreThePlainWordsSkill(t *testing.T) {
	for file, got := range map[string]string{
		"SKILL.md":                   Skill,
		"references/patterns.md":     Patterns,
		"references/presentation.md": Presentation,
		"references/editing.md":      Editing,
		"references/terminology.md":  Terminology,
	} {
		source, err := os.ReadFile("../../../../../../skills/plain-words/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if want := withoutFrontmatter(string(source)); got != want {
			t.Errorf("Dispatch's copy of skills/plain-words/%s has other text than its source: change the source, then run go generate in packages/envoy/internal/dispatch/writingcheck/plainwords", file)
		}
	}
}

func TestWithoutFrontmatter(t *testing.T) {
	for text, want := range map[string]string{
		"---\nname: x\n---\n\n# Body\n": "# Body\n",
		"# Body\n":                      "# Body\n",
		"---\nname: x\n# Body\n":        "---\nname: x\n# Body\n",
	} {
		if got := withoutFrontmatter(text); got != want {
			t.Errorf("withoutFrontmatter(%q) = %q, want %q", text, got, want)
		}
	}
}

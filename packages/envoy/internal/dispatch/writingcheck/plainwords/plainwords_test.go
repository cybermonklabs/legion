package plainwords

import (
	"strings"
	"testing"
)

func TestTheRulesAreTheSkillsBodyAndItsReferences(t *testing.T) {
	skill, err := Skill()
	if err != nil {
		t.Fatalf("read the skill: %v", err)
	}
	if !strings.HasPrefix(skill, "# Write without slop\n") {
		t.Fatalf("Skill starts %q, want SKILL.md's first heading after its frontmatter", skill[:min(len(skill), 60)])
	}
	if strings.Contains(skill, "name: plain-words") {
		t.Fatal("Skill holds the frontmatter")
	}
	for _, want := range []string{
		"## The tests",
		"## The phrases to stop",
		"| land the change, land the PR |",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("Skill does not hold %q", want)
		}
	}
	if !strings.HasPrefix(Patterns, "# Pattern catalog\n") || !strings.HasPrefix(Terminology, "# Terminology\n") {
		t.Fatalf("the references start %q and %q", Patterns[:min(len(Patterns), 30)], Terminology[:min(len(Terminology), 30)])
	}
}

// withoutFrontmatter takes off the front matter the editor's parser reads: a block closed by its
// own `---` line at the start, and the blank lines after it. An unclosed block is no front matter,
// and neither is one that does not open the text.
func TestWithoutFrontmatter(t *testing.T) {
	for text, want := range map[string]string{
		"---\nname: x\n---\n\n# Body\n": "# Body\n",
		"# Body\n":                      "# Body\n",
		"---\nname: x\n# Body\n":        "---\nname: x\n# Body\n",
		"# Body\n\n---\nname: x\n---\n": "# Body\n\n---\nname: x\n---\n",
	} {
		got, err := withoutFrontmatter(text)
		if err != nil || got != want {
			t.Errorf("withoutFrontmatter(%q) = %q, %v, want %q", text, got, err, want)
		}
	}
}

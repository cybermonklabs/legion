package plainwords

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

const canonicalSkill = "../../../../../../skills/plain-words/"

func TestRulesMatchCanonicalSkill(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		text, err := os.ReadFile(canonicalSkill + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	patterns := strings.Join([]string{
		read("references/patterns.md"),
		read("references/presentation.md"),
		read("references/editing.md"),
	}, "\n")
	for _, check := range []struct {
		name      string
		got, want string
	}{
		{"SKILL.md", skillFile, read("SKILL.md")},
		{"pattern, presentation and editing references", Patterns, patterns},
		{"references/terminology.md", Terminology, read("references/terminology.md")},
	} {
		if check.got != check.want {
			t.Errorf("%s differs from skills/plain-words; run go generate ./packages/envoy/internal/dispatch/writingcheck/plainwords", check.name)
		}
	}
}

func TestLicenseMatchesCanonicalSkill(t *testing.T) {
	local, err := os.ReadFile("skill/LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := os.ReadFile(canonicalSkill + "LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(local, canonical) {
		t.Fatal("skill/LICENSE differs from skills/plain-words/LICENSE")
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

package plainwords

import "testing"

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

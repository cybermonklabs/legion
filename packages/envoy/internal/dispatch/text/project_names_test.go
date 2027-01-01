package text

import "testing"

func TestNamesProjectTakesOnlyWholeWords(t *testing.T) {
	for _, c := range []struct {
		words, key, name string
		want             bool
	}{
		{"add a webhook", "WEB", "Web", false},
		{"the thief vaulted the gate", "VAULT", "Vault", false},
		{"open issues in web", "WEB", "Web", true},
		{"what does the vault hold?", "VAULT", "Vault", true},
		{"WEB's open issues", "WEB", "", true},
		{"open issues on the Demo board", "DEMO", "Demo board", true},
		{"is DEMO-12 done", "DEMO", "Demo board", false},
		{"is DEMO-12 done, and what else is in DEMO", "DEMO", "", true},
		{"the Überblick issues", "UB", "Über", false},
		{"open issues of über", "UB", "Über", true},
		{"what does the übar hold", "BAR", "Bar", false},
		{"what does the bar hold", "", "", false},
	} {
		if got := NamesProject(c.words, c.key, c.name); got != c.want {
			t.Errorf("NamesProject(%q, %q, %q) = %v, want %v", c.words, c.key, c.name, got, c.want)
		}
	}
}

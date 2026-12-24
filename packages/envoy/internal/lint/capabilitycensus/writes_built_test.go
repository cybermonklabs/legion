package capabilitycensus

import "testing"

func TestAJoinKeepsTheQualifiedNamesAtItsEnds(t *testing.T) {
	t.Parallel()
	for joined, want := range map[string]string{
		`select key from other.`:            `select $0 other.`,
		`select key from "other:schema" .`:  `select $0 "other:schema" .`,
		`select key from u&"other" .`:       `select $0 u&"other" .`,
		`other . now(), key from steps`:     `other . now( $0 steps`,
		`u&"other" . now(), key from steps`: `u&"other" . now( $0 steps`,
	} {
		if got := ends(joined); got != want {
			t.Errorf("ends(%q) = %q, want %q", joined, got, want)
		}
	}
}

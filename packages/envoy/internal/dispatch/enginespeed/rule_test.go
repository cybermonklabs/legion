package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

func TestARuleIsWrittenAsItsPlaceAsks(t *testing.T) {
	engine := newEngine(mdengine.Config{Instances: 1})
	defer engine.Close()
	typed := ":::callout{#c1 kind=\"note\" title=\"t\"}\none road\n\n" + strings.Repeat("a gate by the river ", 20) + "end\n:::\n"
	for _, one := range []struct{ name, stored, next, want string }{
		{"the block before it goes", "one road\n\n---\n\na gate\n", "\n---\n\na gate\n", "***\n\na gate\n"},
		{"the block before it goes, and another rule follows", "one road\n\n---\n\na gate\n\n---\n", "\n---\n\na gate\n\n---\n", "***\n\na gate\n\n---\n"},
		{"a block comes before it", "***\n\na gate\n", "one road\n\n***\n\na gate\n", "one road\n\n---\n\na gate\n"},
		{"it becomes the first of a typed block", typed, strings.Replace(typed, "one road", "***", 1), strings.Replace(typed, "one road", "---", 1)},
	} {
		for _, r := range []reader{goReader{}, engineReader{engine}} {
			s := newSubjectOf(r, one.stored)
			got, whole := s.uploadParts(r, one.next, largeNeighbour, "", newClock()), s.uploadWhole(r, one.next, newClock())
			if got.err != nil || whole.err != nil || strings.Join(got.texts, "\n\n") != strings.Join(whole.texts, "\n\n") {
				t.Errorf("%s, %s: %q (%v), and the whole document %q (%v)", r.name(), one.name, got.texts, got.err, whole.texts, whole.err)
			}
			if _, is := r.(engineReader); is && (got.whole != "" || got.markdown != one.want) {
				t.Errorf("%s: %q (read as a whole: %q), want %q", one.name, got.markdown, got.whole, one.want)
			}
		}
	}
}

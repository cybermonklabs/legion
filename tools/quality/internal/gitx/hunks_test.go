package gitx

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// numbered is lines first to last, each "line <n>".
func numbered(first, last int) string {
	var b strings.Builder
	for n := first; n <= last; n++ {
		b.WriteString("line " + string(rune('0'+n/10)) + string(rune('0'+n%10)) + "\n")
	}
	return b.String()
}

func TestMapLineFollowsInsertionsDeletionsAndRewrites(t *testing.T) {
	// Base lines 1-20. The head inserts two lines after line 3, rewrites line 8 as three lines and
	// deletes lines 15-16.
	hunks := []Hunk{
		{OldStart: 3, OldCount: 0, NewStart: 4, NewCount: 2},
		{OldStart: 8, OldCount: 1, NewStart: 10, NewCount: 3},
		{OldStart: 15, OldCount: 2, NewStart: 16, NewCount: 0},
	}
	for _, c := range []struct {
		line, want int
		ok         bool
	}{
		{1, 1, true}, {3, 3, true}, {4, 6, true}, {7, 9, true},
		{8, 0, false},
		{9, 13, true}, {14, 18, true},
		{15, 0, false}, {16, 0, false},
		{17, 19, true}, {20, 22, true},
	} {
		if got, ok := MapLine(hunks, c.line); got != c.want || ok != c.ok {
			t.Errorf("MapLine(%d) = %d, %v; want %d, %v", c.line, got, ok, c.want, c.ok)
		}
	}
	if got, ok := MapLine(nil, 12); got != 12 || !ok {
		t.Errorf("MapLine of an unchanged file = %d, %v; want 12, true", got, ok)
	}
}

// Hunks reads what git diff writes: the ranges of a modified file, a renamed one under its head
// path, and a deleted one under its base path; MapLine over them gives each kept base line's
// place at the head.
func TestHunksReadsGitsRangesAndMapLineFollowsThem(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		"a.ts":        numbered(1, 20),
		"old/b.ts":    numbered(1, 20),
		"gone.ts":     numbered(1, 3),
		"spaced x.ts": numbered(1, 4),
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	edited := strings.Replace(numbered(1, 20), "line 03\n", "line 03\nadded 1\nadded 2\n", 1)
	edited = strings.Replace(edited, "line 08\n", "rewrote 8\n", 1)
	head := testgit.Commit(t, repo, map[string]string{
		"a.ts":        edited,
		"new/b.ts":    "first\n" + numbered(1, 20),
		"spaced x.ts": numbered(1, 4) + "line 05\n",
	}, []string{"old/b.ts", "gone.ts"}, "edit")
	hunks, err := Hunks(context.Background(), repo, base, head, []string{"a.ts", "old/b.ts", "new/b.ts", "gone.ts", "spaced x.ts"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]Hunk{
		"a.ts":        {{OldStart: 3, OldCount: 0, NewStart: 4, NewCount: 2}, {OldStart: 8, OldCount: 1, NewStart: 10, NewCount: 1}},
		"new/b.ts":    {{OldStart: 0, OldCount: 0, NewStart: 1, NewCount: 1}},
		"gone.ts":     {{OldStart: 1, OldCount: 3, NewStart: 0, NewCount: 0}},
		"spaced x.ts": {{OldStart: 4, OldCount: 0, NewStart: 5, NewCount: 1}},
	}
	if !reflect.DeepEqual(hunks, want) {
		t.Fatalf("Hunks = %+v, want %+v", hunks, want)
	}
	for _, c := range []struct {
		path       string
		line, want int
		ok         bool
	}{
		{"a.ts", 5, 7, true}, {"a.ts", 8, 0, false}, {"a.ts", 9, 11, true},
		{"new/b.ts", 1, 2, true}, {"gone.ts", 2, 0, false}, {"spaced x.ts", 4, 4, true},
	} {
		if got, ok := MapLine(hunks[c.path], c.line); got != c.want || ok != c.ok {
			t.Errorf("%s line %d -> %d, %v; want %d, %v", c.path, c.line, got, ok, c.want, c.ok)
		}
	}
}

func TestParseHunksRefusesAHunkWithNoFile(t *testing.T) {
	if _, err := parseHunks([]byte("@@ -1 +1 @@\n")); err == nil {
		t.Fatal("parseHunks took a hunk header before any file")
	}
}

package text

import (
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"
)

func TestUnifiedDiff(t *testing.T) {
	got := UnifiedDiff("before\nsame\n", "after\nsame\n")
	want := "--- previous\n+++ current\n@@ -1,2 +1,2 @@\n-before\n+after\n same\n"
	if got != want {
		t.Fatalf("unified diff = %q, want %q", got, want)
	}
}

func TestUnifiedDiffTruncatesAtFourKilobytes(t *testing.T) {
	got := UnifiedDiff(strings.Repeat("before\n", 1_000), strings.Repeat("after\n", 1_000))
	if len(got) > 4<<10 {
		t.Fatalf("truncated diff has %d bytes, want at most %d", len(got), 4<<10)
	}
	if !strings.HasSuffix(got, "\n… (truncated)\n") {
		t.Fatalf("truncated diff = %q, want trailing truncation line", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncated diff is not valid UTF-8: %q", got)
	}
}

func TestUnifiedDiffCutUsesAByteLimit(t *testing.T) {
	const before, after = "café\nsame\n", "téa\nsame\n"
	const whole = "--- previous\n+++ current\n@@ -1,2 +1,2 @@\n-café\n+téa\n same\n"
	const withoutLastLine = "--- previous\n+++ current\n@@ -1,2 +1,2 @@\n-café\n+téa\n"
	for _, tc := range []struct {
		name  string
		limit int
		want  string
		cut   bool
	}{
		{"exact fit", len(whole), whole, false},
		{"one byte short", len(whole) - 1, withoutLastLine, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, cut := UnifiedDiffCut(before, after, tc.limit)
			if got != tc.want {
				t.Errorf("diff = %q, want %q", got, tc.want)
			}
			if cut != tc.cut {
				t.Errorf("cut = %t, want %t", cut, tc.cut)
			}
		})
	}
}

func TestUnifiedDiffCutCutsAtTheLastLineEndUnderTheLimit(t *testing.T) {
	previous := strings.Repeat("before ünïcode line\n", 400)
	current := strings.Repeat("after ünïcode line\n", 400)
	const limit = 4096
	got, cut := UnifiedDiffCut(previous, current, limit)
	whole, _ := UnifiedDiffCut(previous, current, 1<<30)
	if !cut || len(whole) <= limit {
		t.Fatalf("cut = %t with a whole diff of %d bytes; want a cut of a diff over %d bytes", cut, len(whole), limit)
	}
	if len(got) > limit || !strings.HasSuffix(got, "\n") || !strings.HasPrefix(whole, got) {
		t.Fatalf("cut diff of %d bytes (ends %q) is not a line-ended prefix of the whole diff within %d bytes", len(got), got[max(0, len(got)-8):], limit)
	}
	next := strings.IndexByte(whole[len(got):], '\n')
	if next < 0 || len(got)+next+1 <= limit {
		t.Fatalf("the cut at %d bytes leaves the next line (ending at %d) out though it fits within %d", len(got), len(got)+next+1, limit)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("cut diff is not valid UTF-8")
	}
}

func TestTheDiffOfAShortTextIsTheMatchers(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	for _, lines := range []int{0, 1, 7, 150, 700, maxMatchedLines} {
		for _, kinds := range []int{2, 40, 5_000} {
			previous := randomLines(random, lines, kinds)
			current := changedLines(random, previous, kinds)
			current = current[:min(len(current), maxMatchedLines)]
			want, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{A: previous, B: current, Context: 3, FromFile: "previous", ToFile: "current"})
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := UnifiedDiffCut(strings.Join(previous, ""), strings.Join(current, ""), 1<<30); got != want {
				t.Errorf("%d lines of %d kinds: the diff has %d bytes, want the matcher's %d", lines, kinds, len(got), len(want))
			}
		}
	}
}

func TestTheDiffOfALongTextTurnsTheFirstIntoTheSecond(t *testing.T) {
	random := rand.New(rand.NewSource(2))
	const lines = 3 * maxMatchedLines
	unique := make([]string, lines)
	for index := range unique {
		unique[index] = fmt.Sprintf("line %d\n", index)
	}
	few, many := randomLines(random, lines, 2), randomLines(random, lines, 110)
	for _, row := range []struct {
		name              string
		previous, current []string
	}{
		{"two kinds of line", few, changedLines(random, few, 2)},
		{"110 kinds of line", many, changedLines(random, many, 110)},
		{"no line twice", unique, changedLines(random, unique, 110)},
		{"no line in common", few, unique},
		{"one line more on one side", unique[:maxMatchedLines], unique[:maxMatchedLines+1]},
		{"from the empty text", nil, unique},
		{"to the empty text", unique, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			previous, current := strings.Join(row.previous, ""), strings.Join(row.current, "")
			got, _ := UnifiedDiffCut(previous, current, 1<<30)
			if after := appliedDiff(t, row.previous, got); !slices.Equal(after, row.current) {
				t.Fatalf("the diff applied to the first text gives %d lines, want the second's %d", len(after), len(row.current))
			}
			if unended, _ := UnifiedDiffCut(strings.TrimSuffix(previous, "\n"), strings.TrimSuffix(current, "\n"), 1<<30); unended != got {
				t.Errorf("without a last line end the diff differs: %d bytes, want %d", len(unended), len(got))
			}
			if same, _ := UnifiedDiffCut(previous, previous, 1<<30); same != "" {
				t.Errorf("the diff of a text with itself has %d bytes, want none", len(same))
			}
		})
	}
}

func randomLines(random *rand.Rand, count, kinds int) []string {
	lines := make([]string, count)
	for index := range lines {
		lines[index] = "kind " + strconv.Itoa(random.Intn(kinds)) + "\n"
	}
	return lines
}

func changedLines(random *rand.Rand, lines []string, kinds int) []string {
	var changed []string
	for _, line := range lines {
		switch random.Intn(20) {
		case 0:
		case 1:
			changed = append(changed, line, "kind "+strconv.Itoa(random.Intn(kinds))+"\n")
		case 2:
			changed = append(changed, "other "+strconv.Itoa(random.Intn(kinds))+"\n")
		default:
			changed = append(changed, line)
		}
	}
	return changed
}

func appliedDiff(t *testing.T, previous []string, diff string) []string {
	t.Helper()
	rest, found := strings.CutPrefix(diff, "--- previous\n+++ current\n@@ ")
	if !found {
		t.Fatalf("the diff starts %q, want its two names and its first hunk", diff[:min(len(diff), 80)])
	}
	var after []string
	next := 0
	for line := range strings.Lines("@@ " + rest) {
		if header, hunk := strings.CutPrefix(line, "@@ -"); hunk {
			start, count := 0, 1
			from, _, _ := strings.Cut(header, " ")
			if first, length, both := strings.Cut(from, ","); both {
				from, count = first, atoi(t, length)
			}
			if start = atoi(t, from); count > 0 {
				start--
			}
			after, next = append(after, previous[next:start]...), start
			continue
		}
		if line[0] != '+' {
			if next >= len(previous) || previous[next] != line[1:] {
				t.Fatalf("the diff takes %q as line %d of the first text", line, next+1)
			}
			next++
		}
		if line[0] != '-' {
			after = append(after, line[1:])
		}
	}
	return append(after, previous[next:]...)
}

func atoi(t *testing.T, digits string) int {
	t.Helper()
	number, err := strconv.Atoi(digits)
	if err != nil {
		t.Fatalf("a hunk's number: %v", err)
	}
	return number
}

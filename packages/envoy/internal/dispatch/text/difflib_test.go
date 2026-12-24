package text

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/pmezard/go-difflib/difflib"
)

// difflibUnifiedDiff is go-difflib's output for the same two texts, split into lines.
// wholeUnifiedDiff must equal it byte for byte.
func difflibUnifiedDiff(t testing.TB, previous, current string) string {
	t.Helper()
	previousLines := []string{}
	if previous != "" {
		previousLines = difflib.SplitLines(strings.TrimSuffix(previous, "\n"))
	}
	currentLines := []string{}
	if current != "" {
		currentLines = difflib.SplitLines(strings.TrimSuffix(current, "\n"))
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        previousLines,
		B:        currentLines,
		Context:  3,
		FromFile: "previous",
		ToFile:   "current",
	})
	if err != nil {
		t.Fatalf("difflib's diff: %v", err)
	}
	return diff
}

// requireDifflibDiff fails t unless the port writes difflib's diff of previous and current.
func requireDifflibDiff(t testing.TB, name, previous, current string) {
	t.Helper()
	want := difflibUnifiedDiff(t, previous, current)
	if got := wholeUnifiedDiff(previous, current); got != want {
		at := 0
		for at < len(got) && at < len(want) && got[at] == want[at] {
			at++
		}
		t.Fatalf("%s: the diff differs from difflib's at byte %d of %d and %d:\ngot  %q\nwant %q",
			name, at, len(got), len(want), got[at:min(len(got), at+200)], want[at:min(len(want), at+200)])
	}
}

// TestTheUnifiedDiffIsDifflibs holds the port to difflib on the texts its rules are hard on: no
// lines, a line feed alone, text with and without its final line feed, a block that matches
// across the other text (difflib's own `ab` against `acab`), equal lines repeated on both sides,
// and texts of 200 lines and more, where a line more than one in a hundred lines of the second
// text carry is popular.
func TestTheUnifiedDiffIsDifflibs(t *testing.T) {
	t.Parallel()
	lines := func(words ...string) string { return strings.Join(words, "\n") + "\n" }
	repeated := func(line string, times int) string { return strings.Repeat(line+"\n", times) }
	popular := func(times, unique int) string {
		var text strings.Builder
		for at := range times {
			text.WriteString("blank\n")
			if at%unique == 0 {
				fmt.Fprintf(&text, "unique %d\n", at)
			}
		}
		return text.String()
	}
	for _, row := range []struct{ name, previous, current string }{
		{"two empty texts", "", ""},
		{"an empty text before", "", "one\n"},
		{"an empty text after", "one\n", ""},
		{"a line feed alone", "\n", "one\n"},
		{"line feeds alone", "\n\n\n", "\n\n"},
		{"no final line feed", "one\ntwo", "one\ntwo\n"},
		{"two final line feeds", "one\ntwo\n\n", "one\ntwo\n"},
		{"the same text", lines("a", "b", "c"), lines("a", "b", "c")},
		{"a block matched across", lines("a", "b"), lines("a", "c", "a", "b")},
		{"lines repeated on both sides", lines("x", "y", "x", "y", "x"), lines("y", "x", "y", "x", "y", "z")},
		{"a long equal run between two changes", lines("a", "1", "2", "3", "4", "5", "6", "7", "8", "b"), lines("c", "1", "2", "3", "4", "5", "6", "7", "8", "d")},
		{"199 lines, none popular", repeated("same", 150) + repeated("other", 49), repeated("same", 149) + repeated("other", 50)},
		{"200 lines, one popular", repeated("same", 151) + repeated("other", 49), repeated("same", 150) + repeated("other", 50)},
		{"popular lines between unique ones", popular(400, 7), popular(401, 9)},
		{"a popular line on one side alone", repeated("first", 300), repeated("second", 300)},
	} {
		requireDifflibDiff(t, row.name, row.previous, row.current)
	}
}

// TestTheUnifiedDiffIsDifflibsOverTheCorpus holds the port to difflib over the corpus pmdoc
// renders: each document against the next, each way, and each document against itself with a
// line changed, a line removed and a block of its lines moved.
func TestTheUnifiedDiffIsDifflibsOverTheCorpus(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no corpus under ../pmdoc/testdata/corpus (%v)", err)
	}
	sort.Strings(paths)
	texts := make([]string, len(paths))
	for index, path := range paths {
		read, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		texts[index] = string(read)
	}
	for index, text := range texts {
		next := texts[(index+1)%len(texts)]
		requireDifflibDiff(t, paths[index]+" against the next", text, next)
		requireDifflibDiff(t, paths[index]+" from the next", next, text)
		split := strings.SplitAfter(text, "\n")
		middle := len(split) / 2
		changed := append(append(append([]string{}, split[:middle]...), "a line the edit wrote\n"), split[middle+1:]...)
		requireDifflibDiff(t, paths[index]+" with a line changed", text, strings.Join(changed, ""))
		removed := append(append([]string{}, split[:middle]...), split[middle+1:]...)
		requireDifflibDiff(t, paths[index]+" with a line removed", text, strings.Join(removed, ""))
		moved := append(append([]string{}, split[middle:]...), split[:middle]...)
		requireDifflibDiff(t, paths[index]+" with its halves swapped", text, strings.Join(moved, ""))
	}
}

// TestTheUnifiedDiffIsDifflibsOverTheBenchEdits replays the named edits of the agent-edit route
// benchmark (api's BenchmarkAgentEditRoute): its prose of 100 KiB and of 1 MiB, the paragraph of
// the middle section rewritten as each of its iterations rewrites it, and two edits more in a row;
// and random edits of one block of each prose, the block rewritten, deleted, copied before another
// or moved, so its lines stand once more or once less among the popular lines of the sections.
func TestTheUnifiedDiffIsDifflibsOverTheBenchEdits(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 2))
	// The lengths api's agentEditRouteProseBytes holds for the two sizes.
	for _, size := range []struct{ bytes, length int }{{100 << 10, 101_112}, {1 << 20, 1_048_360}} {
		prose, sections := benchProse(size.bytes)
		if len(prose) != size.length {
			t.Fatalf("the prose of %d bytes is %d bytes, want the benchmark's %d", size.bytes, len(prose), size.length)
		}
		phrase := fmt.Sprintf("Paragraph %d holds", sections/2)
		previous := prose
		for iteration := range 3 {
			current := strings.Replace(previous, phrase, fmt.Sprintf("Paragraph %d keeps edit %d of %08d", sections/2, iteration, iteration), 1)
			requireDifflibDiff(t, fmt.Sprintf("%d bytes, edit %d", size.bytes, iteration), previous, current)
			previous, phrase = current, fmt.Sprintf("Paragraph %d keeps edit %d of %08d", sections/2, iteration, iteration)
		}
		blocks := strings.SplitAfter(prose, "\n\n")
		blocks = blocks[:len(blocks)-1]
		for run := range 25 {
			at, other := random.IntN(len(blocks)), random.IntN(len(blocks))
			edited := slices.Clone(blocks)
			var edit string
			switch random.IntN(4) {
			case 0:
				edit = "rewrites"
				line, rest, _ := strings.Cut(blocks[at], "\n")
				edited[at] = fmt.Sprintf("%s rewritten %d\n%s", line, run, rest)
			case 1:
				edit = "deletes"
				edited = slices.Delete(edited, at, at+1)
			case 2:
				edit = fmt.Sprintf("copies block %d before", other)
				edited = slices.Insert(edited, at, blocks[other])
			default:
				edit = fmt.Sprintf("moves to %d", other)
				rest := slices.Delete(edited, at, at+1)
				edited = slices.Insert(rest, min(other, len(rest)), blocks[at])
			}
			requireDifflibDiff(t, fmt.Sprintf("%d bytes, random edit %d %s block %d", size.bytes, run, edit, at), prose, strings.Join(edited, ""))
		}
	}
}

// benchProse is the prose of the agent-edit benchmarks, written as api's agentEditRouteProse
// writes it, of up to size bytes, and how many sections it holds.
func benchProse(size int) (string, int) {
	padding := " " + strings.Repeat("word ", 279) + "word"
	var markdown, next strings.Builder
	sections := 0
	for section := 0; ; section++ {
		next.Reset()
		fmt.Fprintf(&next, "## Section %d\n\n", section)
		fmt.Fprintf(&next, "Paragraph %d holds **bold text**, `inline code`, *emphasis* and a "+
			"[link](https://example.com/%d) among the ordinary words a spec's paragraph runs to.%s\n\n",
			section, section, padding)
		next.WriteString("- the first item\n- the second item with `code`\n- the third item\n\n")
		fmt.Fprintf(&next, "| Column | Value |\n| --- | --- |\n| row %d | cell |\n| other | cell |\n\n", section)
		next.WriteString("```go\nfunc example() int {\n\treturn 1\n}\n```\n\n")
		if markdown.Len()+next.Len() > size {
			break
		}
		markdown.WriteString(next.String())
		sections++
	}
	return markdown.String(), sections
}

// diffLinesOf is two texts of lines read from data: its first byte says whether each text ends
// in a line feed, and each later byte is a line of the first text or, past the byte 0xff, of the
// second, from a vocabulary of a few lines, some long, some empty, so lines repeat and, in a text
// of 200 lines or more, some are popular.
func diffLinesOf(data []byte) (string, string) {
	vocabulary := []string{"", "a", "b", "the same line", "x y z", "word word word word", "c", "a"}
	var sides [2]strings.Builder
	side := 0
	flags := byte(0)
	for index, value := range data {
		if index == 0 {
			flags = value
			continue
		}
		if value == 0xff {
			side = 1
			continue
		}
		line := vocabulary[int(value)%len(vocabulary)]
		if value >= 0x80 {
			line = fmt.Sprintf("%s %d", line, value%5)
		}
		sides[side].WriteString(line)
		sides[side].WriteByte('\n')
	}
	texts := [2]string{sides[0].String(), sides[1].String()}
	for at := range texts {
		if flags&(1<<at) != 0 {
			texts[at] = strings.TrimSuffix(texts[at], "\n")
		}
	}
	return texts[0], texts[1]
}

// TestTheUnifiedDiffIsDifflibsOverRandomLines holds the port to difflib over a thousand pairs of
// random texts drawn as the fuzz target draws them, of up to 600 lines a side.
func TestTheUnifiedDiffIsDifflibsOverRandomLines(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 1))
	for run := range 1000 {
		data := make([]byte, 1+random.IntN(1200))
		for at := range data {
			data[at] = byte(random.IntN(256))
		}
		if random.IntN(3) == 0 {
			// Mostly one side's lines, then the other's, so the two are long.
			data[len(data)/2] = 0xff
		}
		previous, current := diffLinesOf(data)
		requireDifflibDiff(t, fmt.Sprintf("run %d", run), previous, current)
	}
}

// FuzzTheUnifiedDiffIsDifflibs is the differential test over any texts of lines the fuzzer draws.
func FuzzTheUnifiedDiffIsDifflibs(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 0xff, 1, 3, 2})
	f.Add([]byte{3, 0xff})
	f.Add(append(append([]byte{0}, make([]byte, 250)...), append([]byte{0xff}, make([]byte, 260)...)...))
	f.Fuzz(func(t *testing.T, data []byte) {
		previous, current := diffLinesOf(data)
		requireDifflibDiff(t, "fuzzed", previous, current)
	})
}

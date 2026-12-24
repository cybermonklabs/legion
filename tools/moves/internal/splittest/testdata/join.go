// Command join is the moves tests' joiner of a file_split map: it puts each entry of a split back
// at the skeleton line that stands for it. It reads the split as the splitter writes it, each path
// and each content followed by a NUL byte: one <path> <content> pair for each entry, and last the
// skeleton at the shared file's path. It writes, each followed by a NUL byte, the shared file, then
// one <path> <start line> pair for each entry, in the order it read them, where the start line is
// the 1-based line of the shared file at which the entry's content starts: the joiner protocol of
// the file_split transform (tools/moves/internal/transform/split.go).
//
// Usage: go run join.go <placeholder regexp> <shared path>
//
// A skeleton line that the placeholder regexp matches stands for the entry whose path its first
// group holds: "^@entry (.+)$" for split.go's skeleton. A placeholder that names no entry it read,
// or one it already placed, an entry no placeholder names, and input that is not the protocol's
// are refused, each named, and the joiner exits 1. The shared path comes last because go run takes
// each argument ending in .go before the first other one for a source file to build.
package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: join <placeholder regexp> <shared path>")
		os.Exit(2)
	}
	shared := os.Args[2]
	placeholder, err := regexp.Compile(os.Args[1])
	if err != nil || placeholder.NumSubexp() < 1 {
		fmt.Fprintln(os.Stderr, "join: the placeholder regexp must compile and have a group for the entry's path:", err)
		os.Exit(2)
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "join:", err)
		os.Exit(2)
	}
	if len(input) == 0 || input[len(input)-1] != 0 {
		fail("the input does not end with a NUL byte after the skeleton")
	}
	fields := strings.Split(string(input[:len(input)-1]), "\x00")
	if len(fields)%2 != 0 {
		fail(fmt.Sprintf("record %d (%s): a path with no content after it", len(fields)/2+1, fields[len(fields)-1]))
	}
	if last := fields[len(fields)-2]; last != shared {
		fail(fmt.Sprintf("the last record is at %s, and the skeleton is at %s", last, shared))
	}

	var problems []string
	var paths []string
	contents := map[string]string{}
	for i := 0; i+2 < len(fields); i += 2 {
		p := fields[i]
		if _, again := contents[p]; again {
			problems = append(problems, fmt.Sprintf("record %d: entry %s again", i/2+1, p))
			continue
		}
		paths = append(paths, p)
		contents[p] = fields[i+1]
	}
	var out strings.Builder
	starts := map[string]int{}
	line := 1
	for n, l := range strings.SplitAfter(fields[len(fields)-1], "\n") {
		if l == "" {
			continue
		}
		match := placeholder.FindStringSubmatch(strings.TrimSuffix(l, "\n"))
		if match == nil {
			out.WriteString(l)
			line += strings.Count(l, "\n")
			continue
		}
		p := match[1]
		content, known := contents[p]
		switch {
		case !known:
			problems = append(problems, fmt.Sprintf("skeleton line %d names no entry it was given: %s", n+1, p))
		case starts[p] != 0:
			problems = append(problems, fmt.Sprintf("skeleton line %d names entry %s again", n+1, p))
		default:
			starts[p] = line
			out.WriteString(content)
			line += strings.Count(content, "\n")
		}
	}
	for _, p := range paths {
		if starts[p] == 0 {
			problems = append(problems, fmt.Sprintf("entry %s: no skeleton line names it", p))
		}
	}
	if len(problems) > 0 {
		fail(problems...)
	}
	fmt.Fprintf(os.Stdout, "%s\x00", out.String())
	for _, p := range paths {
		fmt.Fprintf(os.Stdout, "%s\x00%d\x00", p, starts[p])
	}
}

// fail names each problem on standard error and exits 1.
func fail(problems ...string) {
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "join:", p)
	}
	os.Exit(1)
}

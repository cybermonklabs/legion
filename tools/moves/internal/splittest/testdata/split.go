// Command split is the moves tests' splitter of a file_split map. It reads the shared file on
// standard input and writes, each path and each content followed by a NUL byte, one <path>
// <content> pair for each of the file's entries, and last the skeleton the shared file keeps, at
// the shared file's path: the protocol of the file_split transform
// (tools/moves/internal/transform/split.go).
//
// Usage: go run split.go <shared path> <entry directory> <start regexp>
//
// An entry starts at a line the start regexp matches, with the comment lines (#) right above it,
// and runs to the next entry's first line or the end of the file. Its path is the entry directory
// and its start line's slug: the line's ASCII letters and digits, lower-cased, each other run of
// bytes one dash. The skeleton is the file with each entry replaced by one line, "@entry <path>",
// so splitting a skeleton again gives the skeleton alone. A NUL byte, a start line with no slug
// and two entries with one slug are refused, every such line named, and the splitter exits 1.
//
// Where SPLITTEST_RUNS names a file, each run appends one line to it, so a test can see that the
// carry ran the splitter rather than reusing an earlier run's output.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: split <shared path> <entry directory> <start regexp>")
		os.Exit(2)
	}
	shared, dir := os.Args[1], os.Args[2]
	start, err := regexp.Compile(os.Args[3])
	if err != nil {
		fmt.Fprintln(os.Stderr, "split:", err)
		os.Exit(2)
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "split:", err)
		os.Exit(2)
	}
	if runs := os.Getenv("SPLITTEST_RUNS"); runs != "" {
		f, err := os.OpenFile(runs, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = fmt.Fprintln(f, "run")
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "split:", err)
			os.Exit(2)
		}
	}
	lines := strings.SplitAfter(string(input), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	// starts[n] is entry n's start line, and firsts[n] its first line: the comment lines right
	// above the start line, if any.
	var starts, firsts []int
	var problems []string
	for i, line := range lines {
		if strings.IndexByte(line, 0) >= 0 {
			problems = append(problems, fmt.Sprintf("line %d: a NUL byte, which the protocol cannot carry", i+1))
		}
		if !start.MatchString(strings.TrimSuffix(line, "\n")) {
			continue
		}
		first := i
		for first > 0 && strings.HasPrefix(lines[first-1], "#") && (len(starts) == 0 || first-1 > starts[len(starts)-1]) {
			first--
		}
		starts, firsts = append(starts, i), append(firsts, first)
	}

	var out bytes.Buffer
	var skeleton strings.Builder
	seen := map[string]int{}
	next := 0
	for n, s := range starts {
		end := len(lines)
		if n+1 < len(firsts) {
			end = firsts[n+1]
		}
		for _, line := range lines[next:firsts[n]] {
			skeleton.WriteString(line)
		}
		next = end
		name := slug(lines[s])
		if name == "" {
			problems = append(problems, fmt.Sprintf("line %d: a start line with no letter or digit to name its entry: %q", s+1, strings.TrimSuffix(lines[s], "\n")))
			continue
		}
		if earlier, dup := seen[name]; dup {
			problems = append(problems, fmt.Sprintf("line %d: entry %s again, first at line %d", s+1, name, earlier))
			continue
		}
		seen[name] = s + 1
		path := dir + "/" + name
		fmt.Fprintf(&out, "%s\x00%s\x00", path, strings.Join(lines[firsts[n]:end], ""))
		fmt.Fprintf(&skeleton, "@entry %s\n", path)
	}
	for _, line := range lines[next:] {
		skeleton.WriteString(line)
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "split:", p)
		}
		os.Exit(1)
	}
	fmt.Fprintf(&out, "%s\x00%s\x00", shared, skeleton.String())
	if _, err := os.Stdout.Write(out.Bytes()); err != nil {
		fmt.Fprintln(os.Stderr, "split:", err)
		os.Exit(2)
	}
}

// slug is line's ASCII letters and digits, lower-cased, with each other run of bytes one dash,
// and no dash at either end, cut to 100 bytes.
func slug(line string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(line) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(c)
			dash = false
			continue
		}
		dash = true
	}
	s := b.String()
	if len(s) > 100 {
		s = strings.TrimRight(s[:100], "-")
	}
	return s
}

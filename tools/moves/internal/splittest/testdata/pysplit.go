// Command pysplit is the moves tests' splitter of a Python module, in the protocol of split.go.
// Each top-level def or class is an entry: its def or class line, the decorator and comment lines
// right above it, and the lines after it up to its last indented one. Its path is the entry
// directory, its name and ".py". The skeleton keeps every other line of the module, its own import
// lines included, and puts in place of each entry one import of it,
// "from <package>.<name> import <name>  # entry <path>", where the package is the entry directory
// with dots for slashes. So the skeleton is a Python module with imports between its entries, and
// splitting it again gives it alone. A NUL byte and two entries of one name are refused, every such
// line named, and the splitter exits 1.
//
// Usage: go run pysplit.go <shared path> <entry directory>
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var definition = regexp.MustCompile(`^(?:async\s+)?(?:def|class)\s+([A-Za-z_][A-Za-z0-9_]*)`)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: pysplit <shared path> <entry directory>")
		os.Exit(2)
	}
	shared, dir := os.Args[1], os.Args[2]
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pysplit:", err)
		os.Exit(2)
	}
	lines := strings.SplitAfter(string(input), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	var problems []string
	var out bytes.Buffer
	var skeleton strings.Builder
	seen := map[string]int{}
	done := 0 // the lines before it are in an entry or in the skeleton
	for i := 0; i < len(lines); i++ {
		if strings.IndexByte(lines[i], 0) >= 0 {
			problems = append(problems, fmt.Sprintf("line %d: a NUL byte, which the protocol cannot carry", i+1))
		}
		match := definition.FindStringSubmatch(lines[i])
		if match == nil {
			continue
		}
		first := i
		for first > done && (strings.HasPrefix(lines[first-1], "@") || strings.HasPrefix(lines[first-1], "#")) {
			first--
		}
		end := i + 1
		for j := i + 1; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "" {
				continue
			}
			if lines[j][0] != ' ' && lines[j][0] != '\t' {
				break
			}
			end = j + 1
		}
		for _, line := range lines[done:first] {
			skeleton.WriteString(line)
		}
		name := match[1]
		if earlier, dup := seen[name]; dup {
			problems = append(problems, fmt.Sprintf("line %d: entry %s again, first at line %d", i+1, name, earlier))
		}
		seen[name] = i + 1
		path := dir + "/" + name + ".py"
		fmt.Fprintf(&out, "%s\x00%s\x00", path, strings.Join(lines[first:end], ""))
		fmt.Fprintf(&skeleton, "from %s.%s import %s  # entry %s\n", strings.ReplaceAll(dir, "/", "."), name, name, path)
		done = end
		i = end - 1
	}
	for _, line := range lines[done:] {
		skeleton.WriteString(line)
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "pysplit:", p)
		}
		os.Exit(1)
	}
	fmt.Fprintf(&out, "%s\x00%s\x00", shared, skeleton.String())
	if _, err := os.Stdout.Write(out.Bytes()); err != nil {
		fmt.Fprintln(os.Stderr, "pysplit:", err)
		os.Exit(2)
	}
}

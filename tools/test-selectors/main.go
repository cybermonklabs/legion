// Command test-selectors answers, for each question on its standard input, how go test reads a
// selector and which names it takes: one line of JSON each.
//
// The testing package's own matcher splits, rewrites and checks the pattern, through RunBenchmarks.
// It asks its matchString about every element of the pattern before it asks about a name, and about
// a top-level name it asks each alternative's first element alone. The matchString here answers no
// match, so every alternative is asked and no benchmark runs.
//
// A | separates two names of an anchored list, ^(A|B)$, where the text before it is a whole
// expression and a ( after that text would open a group: it stands outside a character class, an
// escape and a quoted text. A list that holds a group or a flag is one alternative, since either
// reaches past a |.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
)

// Question asks how go test reads Pattern, and which of Names it takes.
type Question struct {
	Pattern string   `json:"pattern"`
	Names   []string `json:"names"`
}

// Selector is how go test reads a -test.run, -test.skip or -test.bench: why it refuses it, whether
// it names a subtest, and its alternatives.
type Selector struct {
	Refused      string        `json:"refused"`
	Subtest      bool          `json:"subtest"`
	Alternatives []Alternative `json:"alternatives"`
}

// Alternative is one pattern of a selector and the names it takes. Each name of an anchored list,
// ^(A|B)$, is an alternative of its own.
type Alternative struct {
	Text  string   `json:"text"`
	Names []string `json:"names"`
}

func main() {
	if err := answer(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "test-selectors: %v\n", err)
		os.Exit(1)
	}
}

func answer(in io.Reader, out io.Writer) error {
	testing.Init()
	if err := flag.CommandLine.Parse(nil); err != nil {
		return err
	}
	questions, answers := json.NewDecoder(in), json.NewEncoder(out)
	for {
		var asked Question
		if err := questions.Decode(&asked); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		read, err := readSelector(asked.Pattern, asked.Names)
		if err != nil {
			return err
		}
		if err := answers.Encode(read); err != nil {
			return err
		}
	}
}

func readSelector(pattern string, names []string) (Selector, error) {
	const name = "BenchmarkName"
	read := Selector{Alternatives: []Alternative{}}
	var elements, tops []string
	matchString := func(element, asked string) (bool, error) {
		if asked == name {
			tops = append(tops, element)
			return false, nil
		}
		elements = append(elements, element)
		if _, err := regexp.Compile(element); err != nil && read.Refused == "" {
			read.Refused = err.Error()
		}
		return false, nil
	}
	bench := flag.Lookup("test.bench").Value
	before := bench.String()
	if err := bench.Set(pattern); err != nil {
		return read, err
	}
	testing.RunBenchmarks(matchString, []testing.InternalBenchmark{{Name: name}})
	if err := bench.Set(before); err != nil {
		return read, err
	}
	read.Subtest = len(elements) > len(tops)
	if read.Refused != "" {
		return read, nil
	}
	for _, top := range tops {
		for _, text := range listed(top) {
			whole := text
			if text != top {
				whole = "^(?:" + text + ")$"
			}
			matches, err := regexp.Compile(whole)
			if err != nil {
				return read, err
			}
			taken := []string{}
			for _, name := range names {
				if matches.MatchString(name) {
					taken = append(taken, name)
				}
			}
			read.Alternatives = append(read.Alternatives, Alternative{Text: text, Names: taken})
		}
	}
	return read, nil
}

func listed(pattern string) []string {
	names, opens := strings.CutPrefix(pattern, "^(")
	names, closes := strings.CutSuffix(names, ")$")
	if !opens || !closes || strings.HasPrefix(names, "?") || strings.Contains(names, "(") {
		return []string{pattern}
	}
	var each []string
	start := 0
	for i := range names {
		if names[i] == '|' && separates(names[start:i]) {
			each = append(each, names[start:i])
			start = i + 1
		}
	}
	return append(each, names[start:])
}

func separates(before string) bool {
	_, whole := syntax.Parse(before, syntax.Perl)
	_, group := syntax.Parse(before+"(", syntax.Perl)
	return whole == nil && group != nil
}

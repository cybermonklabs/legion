package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func runTaggedTests(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bazel-shards tagged-tests", flag.ContinueOnError)
	flags.SetOutput(stderr)
	tag := flags.String("tag", "", "the Go build tag whose tests the filter runs")
	root := flags.String("root", defaultRoot(), "the root of the checkout, which targets and relative directories are read from")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *tag == "" || flags.NArg() == 0 {
		fmt.Fprintf(stderr, "bazel-shards tagged-tests: takes --tag and at least one target or directory\n%s", usage)
		return 2
	}
	filter, err := taggedFilter(*root, *tag, flags.Args())
	if err != nil {
		fmt.Fprintf(stderr, "bazel-shards tagged-tests: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, filter)
	return 0
}

// taggedFilter is the --test_filter that runs only the tests a build tag adds to the directories
// of the given targets or directories: each directory's anchored alternation, in the order given
// and once each, joined by commas. A directory with no *_test.go file adds nothing; where none
// adds a test, it is refused.
func taggedFilter(root, tag string, inputs []string) (string, error) {
	var dirs []string
	for _, input := range inputs {
		dir, err := directoryOf(root, input)
		if err != nil {
			return "", err
		}
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	var parts []string
	for _, dir := range dirs {
		names, hasTests, err := taggedNames(dir, tag)
		if err != nil {
			return "", err
		}
		if hasTests {
			parts = append(parts, "^("+strings.Join(names, "|")+")$")
		}
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("no *_test.go file in '%s' is constrained by '//go:build %s' alone", strings.Join(dirs, "', '"), tag)
	}
	return strings.Join(parts, ","), nil
}

// directoryOf is the directory a target names (its package's) or a directory, from the root.
func directoryOf(root, input string) (string, error) {
	switch {
	case strings.HasPrefix(input, "-"):
		return "", fmt.Errorf("%s subtracts a target, and a tag's filter reads the directories of the targets that run", input)
	case strings.HasPrefix(input, "@"):
		return "", fmt.Errorf("%s is another repository's target, and a tag's filter reads this checkout's files", input)
	case strings.HasSuffix(input, "...") || strings.Contains(input, "/...:"):
		return "", fmt.Errorf("%s names a tree, and a tag's filter reads one directory a target, as go-tagged-tests.sh did", input)
	}
	path := input
	if rest, ok := strings.CutPrefix(input, "//"); ok {
		path, _, _ = strings.Cut(rest, ":")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, filepath.FromSlash(path))
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return "", fmt.Errorf("'%s' is not a directory", path)
	}
	return path, nil
}

var (
	buildLine   = regexp.MustCompile(`^[[:space:]]*//go:build`)
	packageLine = regexp.MustCompile(`^[[:space:]]*package[[:space:]]`)
	testFunc    = regexp.MustCompile(`^func[[:space:]]+(Test|Fuzz|Example)([^a-z][A-Za-z0-9_]*)?[[:space:]]*\(`)
	funcPrefix  = regexp.MustCompile(`^func[[:space:]]+`)
	funcRest    = regexp.MustCompile(`[[:space:]]*\(.*$`)
	notTagChar  = regexp.MustCompile(`[^[:alnum:]_.]`)
)

// taggedNames is the sorted tests of the *_test.go files directly in dir whose constraint is the
// bare tag, and whether dir holds a *_test.go file at all. It refuses a constraint that names the
// tag in another shape, test files none of which is the tag's, and tagged files of no test, as
// go-tagged-tests.sh refuses them.
func taggedNames(dir, tag string) ([]string, bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	var files, tagged []string
	for _, e := range entries {
		// The glob *_test.go: no name that starts with a dot, and no directory.
		if strings.HasSuffix(e.Name(), "_test.go") && !strings.HasPrefix(e.Name(), ".") && !e.IsDir() {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	if len(files) == 0 {
		return nil, false, nil
	}
	for _, file := range files {
		constraint, err := constraintOf(file)
		if err != nil {
			return nil, true, err
		}
		if constraint == tag {
			tagged = append(tagged, file)
		} else if constraint != "" && slices.Contains(strings.Fields(notTagChar.ReplaceAllString(constraint, " ")), tag) {
			return nil, true, fmt.Errorf("%s: '//go:build %s' names '%s' in a shape this command will not read. "+
				"Only the bare '//go:build %s' contributes its tests, so this file would be left out of "+
				"a filter that claims to cover the tag. Put the tag's tests in a file constrained by the tag "+
				"alone, or teach this command the shape", file, constraint, tag, tag)
		}
	}
	if len(tagged) == 0 {
		return nil, true, fmt.Errorf("no *_test.go file in '%s' is constrained by '//go:build %s' alone", dir, tag)
	}
	var names []string
	for _, file := range tagged {
		found, err := testNames(file)
		if err != nil {
			return nil, true, err
		}
		names = append(names, found...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 0 {
		return nil, true, fmt.Errorf("the %d file(s) in '%s' constrained by '//go:build %s' declare no Test, Fuzz or Example function", len(tagged), dir, tag)
	}
	return names, true, nil
}

// constraintOf is the constraint of a file's `//go:build` line, trimmed, or "" when it has none
// before its package clause: the directive binds only in the leading comment block.
func constraintOf(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if buildLine.MatchString(line) {
			return strings.TrimSpace(buildLine.ReplaceAllString(line, "")), nil
		}
		if packageLine.MatchString(line) {
			return "", nil
		}
	}
	return "", scanner.Err()
}

// testNames is each top-level `func Test…(`, `func Fuzz…(` and `func Example…(` of a file but
// TestMain: a method's `func` is followed by its receiver, and go runs a TestXxx only where Xxx
// does not start with a lower-case letter, so `func Testify(` is no test.
func testNames(file string) ([]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var names []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !testFunc.MatchString(line) {
			continue
		}
		name := funcRest.ReplaceAllString(funcPrefix.ReplaceAllString(line, ""), "")
		if name != "TestMain" {
			names = append(names, name)
		}
	}
	return names, scanner.Err()
}

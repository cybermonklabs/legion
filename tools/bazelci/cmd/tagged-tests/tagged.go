package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	buildLine   = regexp.MustCompile(`^[[:space:]]*//go:build`)
	packageLine = regexp.MustCompile(`^[[:space:]]*package[[:space:]]`)
	testFunc    = regexp.MustCompile(`^func[[:space:]]+(Test|Fuzz|Example)([^a-z][A-Za-z0-9_]*)?[[:space:]]*\(`)
	funcPrefix  = regexp.MustCompile(`^func[[:space:]]+`)
	funcRest    = regexp.MustCompile(`[[:space:]]*\(.*$`)
	notTagChar  = regexp.MustCompile(`[^[:alnum:]_.]`)
)

// TaggedFilter preserves the native tagged-only invocation: only tests of files constrained by
// the exact bare tag contribute, or by the tag and testhooks (`<tag> && testhooks`, a test of the
// tag that uses a test hook, which Bazel compiles with testhooks beside the tag in the envoy
// module), and unfamiliar constraints that mention it are refused.
func TaggedFilter(root, tag string, inputs []string) (string, error) {
	var dirs, parts []string
	for _, input := range inputs {
		if strings.HasPrefix(input, "-") || strings.HasPrefix(input, "@") || strings.Contains(input, "...") {
			return "", fmt.Errorf("%s: tagged mode requires a concrete package", input)
		}
		dir := input
		if strings.HasPrefix(input, "//") {
			dir, _, _ = strings.Cut(input[2:], ":")
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, filepath.FromSlash(dir))
		}
		if slices.Contains(dirs, dir) {
			continue
		}
		dirs = append(dirs, dir)
		names, hasTests, err := taggedNames(dir, tag)
		if err != nil {
			return "", err
		}
		if hasTests {
			parts = append(parts, "^("+strings.Join(names, "|")+")$")
		}
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("no test files constrained by //go:build %s", tag)
	}
	return strings.Join(parts, ","), nil
}

func taggedNames(dir, tag string) ([]string, bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	var names []string
	hasTests, hasTagged := false, false
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		hasTests = true
		path := filepath.Join(dir, entry.Name())
		constraint, err := constraintOf(path)
		if err != nil {
			return nil, true, err
		}
		if constraint != tag && constraint != tag+" && testhooks" {
			if slices.Contains(strings.Fields(notTagChar.ReplaceAllString(constraint, " ")), tag) {
				return nil, true, fmt.Errorf("%s: //go:build %s mentions %s in an unsupported shape", path, constraint, tag)
			}
			continue
		}
		hasTagged = true
		found, err := testNames(path)
		if err != nil {
			return nil, true, err
		}
		names = append(names, found...)
	}
	if hasTests && (!hasTagged || len(names) == 0) {
		return nil, true, fmt.Errorf("%s: no tests constrained by //go:build %s alone or with testhooks", dir, tag)
	}
	slices.Sort(names)
	return slices.Compact(names), hasTests, nil
}

func constraintOf(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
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

func testNames(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var names []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if testFunc.MatchString(line) {
			name := funcRest.ReplaceAllString(funcPrefix.ReplaceAllString(line, ""), "")
			if name != "TestMain" {
				names = append(names, name)
			}
		}
	}
	return names, scanner.Err()
}

package configurations

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// baseTag is the Go tag every test of the Envoy module builds with beside its own: a tagged
// configuration's flags name a combined .bazelrc config (memory_testhooks), so a file of a tag
// that names a symbol only the test hooks' build declares carries `<tag> && testhooks`.
const baseTag = "testhooks"

var (
	buildLine   = regexp.MustCompile(`^[[:space:]]*//go:build`)
	packageLine = regexp.MustCompile(`^[[:space:]]*package[[:space:]]`)
	testFunc    = regexp.MustCompile(`^func[[:space:]]+(Test|Fuzz|Example)([^a-z][A-Za-z0-9_]*)?[[:space:]]*\(`)
	funcPrefix  = regexp.MustCompile(`^func[[:space:]]+`)
	funcRest    = regexp.MustCompile(`[[:space:]]*\(.*$`)
	notTagChar  = regexp.MustCompile(`[^[:alnum:]_.]`)
	baseJoined  = regexp.MustCompile(`^(?:([[:alnum:]_.]+)[[:space:]]*&&[[:space:]]*` + baseTag +
		`|` + baseTag + `[[:space:]]*&&[[:space:]]*([[:alnum:]_.]+))$`)
)

// TaggedFilter preserves the native tagged-only invocation: only tests of files constrained by
// the bare tag, by the tag joined with the base tag (`<tag> && testhooks` or
// `testhooks && <tag>`), or by a disjunction of bare tags one of whose terms is the tag,
// contribute, and unfamiliar constraints that mention it are refused.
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
		if !inDisjunction(tagOf(constraint), tag) {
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
		return nil, true, fmt.Errorf("%s: no tests constrained by //go:build %s, alone or in a disjunction of bare tags, or joined with %s", dir, tag, baseTag)
	}
	slices.Sort(names)
	return slices.Compact(names), hasTests, nil
}

// tagOf is the tag a constraint stands for in a build that passes the base tag: the other term
// of `<tag> && testhooks` or `testhooks && <tag>`; otherwise the constraint itself.
func tagOf(constraint string) string {
	if m := baseJoined.FindStringSubmatch(constraint); m != nil {
		return m[1] + m[2]
	}
	return constraint
}

// inDisjunction reports whether constraint is a disjunction of bare tags one of whose terms is
// tag, as `multiprocess || failover`: every term between the `||`s is a build-tag word,
// whitespace aside, and one of them is exactly tag. The bare tag is the disjunction of one term.
// Go builds such a file when any one of its terms holds, so `-tags <tag>` compiles it as surely
// as a bare-tag file, and its tests belong to the tag's run; a file of helpers two tags share
// declares no test and adds no name. A term holding `!`, `&&` or a parenthesis is no tag word,
// so `!memory || linux` and `(memory || x) && linux` are no such disjunction, and neither is a
// line with an empty term (`memory ||`): reading those takes evaluating the expression.
func inDisjunction(constraint, tag string) bool {
	named := false
	for _, term := range strings.Split(constraint, "||") {
		term = strings.TrimSpace(term)
		if term == "" || notTagChar.MatchString(term) {
			return false
		}
		named = named || term == tag
	}
	return named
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

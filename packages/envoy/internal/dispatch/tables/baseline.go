package tables

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

// BaselineDir is relative to the repository root.
const BaselineDir = PackageDir + "/baseline"

// Go takes no package from a directory whose name starts with _, so no package's list has one of
// these names.
const (
	FunctionBaselineFile = "_functions.txt"
	CutoffFile           = "_cutoff.txt"
	RulesFile            = "_rules.txt"
	otherTree            = "_tree"
)

// BaselineFile names the list, in BaselineDir, of the package in dir, a repository-relative
// directory in packages/envoy. A list below Dispatch's tree takes its path from there, so moving
// that tree renames no list.
func BaselineFile(dir string) string {
	if rel, ok := strings.CutPrefix(dir, dispatchDir+"/"); ok {
		return rel + ".txt"
	}
	rel, _ := EnvoyRel(dir)
	return path.Join(otherTree, rel) + ".txt"
}

// Cutoff holds the first pull request and the first migration that the rules judge with no
// exception: a pull request below it may add its own lines, and a migration below it needs no owner.
type Cutoff struct {
	PullRequest int
	Migration   int
}

// ReadCutoff reads the cutoff of the baseline directory dir. It fails with fs.ErrNotExist where the
// directory holds none.
func ReadCutoff(dir fs.FS) (Cutoff, error) {
	data, err := fs.ReadFile(dir, CutoffFile)
	if err != nil {
		return Cutoff{}, err
	}
	var cutoff Cutoff
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return Cutoff{}, fmt.Errorf("%s: want pull-request=<number> and migration=<version>", CutoffFile)
	}
	for i, want := range []struct {
		name string
		to   *int
	}{{"pull-request=", &cutoff.PullRequest}, {"migration=", &cutoff.Migration}} {
		text, ok := strings.CutPrefix(fields[i], want.name)
		n, err := strconv.Atoi(text)
		if !ok || err != nil || n < 1 {
			return Cutoff{}, fmt.Errorf("%s: %q is not %s<number>", CutoffFile, fields[i], want.name)
		}
		*want.to = n
	}
	return cutoff, nil
}

// ReadRules reads the names of the rules that the baseline directory dir knows, one on each line. A
// rule it does not name has no lines there, so a change that adds a rule may write the first ones.
func ReadRules(dir fs.FS) (map[string]bool, error) {
	data, err := fs.ReadFile(dir, RulesFile)
	if err != nil {
		return nil, err
	}
	rules := map[string]bool{}
	for _, rule := range strings.Fields(string(data)) {
		if rules[rule] {
			return nil, fmt.Errorf("%s names rule %q twice", RulesFile, rule)
		}
		rules[rule] = true
	}
	return rules, nil
}

// ReadBaselines reads each list of the baseline directory dir by its file name.
func ReadBaselines(dir fs.FS) (map[string]Baseline, error) {
	rules, err := ReadRules(dir)
	if err != nil {
		return nil, err
	}
	files := map[string]Baseline{}
	err = fs.WalkDir(dir, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || name == CutoffFile || name == RulesFile {
			return err
		}
		if !entry.Type().IsRegular() || path.Ext(name) != ".txt" {
			return fmt.Errorf("%s is not a list", name)
		}
		data, err := fs.ReadFile(dir, name)
		if err != nil {
			return err
		}
		files[name], err = ParseBaselineFile(name, bytes.NewReader(data), func(rule string) bool { return rules[rule] })
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	})
	return files, err
}

// ReadFunctionBaseline reads the writes that a listed SQL function makes to other owners' tables, or
// none where the baseline directory dir lists no function.
func ReadFunctionBaseline(dir fs.FS) (map[string][]string, error) {
	data, err := fs.ReadFile(dir, FunctionBaselineFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	baseline, err := ParseBaselineFile(FunctionBaselineFile, bytes.NewReader(data), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", FunctionBaselineFile, err)
	}
	writes := make(map[string][]string, len(baseline))
	for key, allowance := range baseline {
		writes[key.Name] = allowance.Writes
	}
	return writes, nil
}

// ParseBaselineFile reads a baseline file named relative to BaselineDir.
func ParseBaselineFile(name string, r io.Reader, knownRule func(string) bool) (Baseline, error) {
	if name == FunctionBaselineFile {
		return parseBaseline(r, func(rule string) bool { return rule == "owner" }, true)
	}
	return parseBaseline(r, knownRule, false)
}

// Holder identifies a function, method, package declaration, Go package or SQL function.
type Holder struct {
	Kind string
	Name string
}

// BaselineKey identifies the allowance for one rule in one holder.
type BaselineKey struct {
	Rule string
	Holder
}

// Allowance bounds the number of violating sites and the tables they may write.
// For SQL functions, Sites is zero because the line bounds the whole body.
type Allowance struct {
	Sites       int
	Writes      []string
	PullRequest int // The pull request below the cutoff that added the line, or zero.
}

type Baseline map[BaselineKey]Allowance

// FormatBaseline writes canonical lines in lexical order.
func FormatBaseline(b Baseline) string {
	lines := make([]string, 0, len(b))
	for key, allowance := range b {
		fields := []string{key.Rule, key.Kind, key.Name}
		if key.Kind != "function" {
			fields = append(fields, "sites="+strconv.Itoa(allowance.Sites))
		}
		fields = append(fields, "writes="+strings.Join(allowance.Writes, ","))
		if allowance.PullRequest != 0 {
			fields = append(fields, "pr="+strconv.Itoa(allowance.PullRequest))
		}
		lines = append(lines, strings.Join(fields, " "))
	}
	slices.Sort(lines)
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func parseBaseline(r io.Reader, knownRule func(string) bool, functions bool) (Baseline, error) {
	baseline := Baseline{}
	scanner := bufio.NewScanner(r)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		key, allowance, err := parseBaselineLine(strings.Fields(text), knownRule, functions)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		if _, exists := baseline[key]; exists {
			return nil, fmt.Errorf("line %d: duplicate %s baseline for %s %s", line, key.Rule, key.Kind, key.Name)
		}
		baseline[key] = allowance
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read baseline: %w", err)
	}
	return baseline, nil
}

func parseBaselineLine(fields []string, knownRule func(string) bool, functions bool) (BaselineKey, Allowance, error) {
	var allowance Allowance
	if number, ok := strings.CutPrefix(fields[len(fields)-1], "pr="); ok {
		n, err := strconv.Atoi(number)
		if err != nil || n < 1 {
			return BaselineKey{}, allowance, fmt.Errorf("pr=%s is no pull request number", number)
		}
		allowance.PullRequest = n
		fields = fields[:len(fields)-1]
	}
	want := "<rule> (func|decl|package) <name> sites=<n> writes=<table>,… [pr=<n>]"
	valid := len(fields) == 5 && slices.Contains([]string{"func", "decl", "package"}, fields[1]) &&
		strings.HasPrefix(fields[3], "sites=")
	if functions {
		want = "owner function <name> writes=<table>,… [pr=<n>]"
		valid = len(fields) == 4 && fields[0] == "owner" && fields[1] == "function"
	}
	if !valid || !strings.HasPrefix(fields[len(fields)-1], "writes=") {
		return BaselineKey{}, allowance, fmt.Errorf("expected %s", want)
	}
	key := BaselineKey{Rule: fields[0], Holder: Holder{Kind: fields[1], Name: fields[2]}}
	if !knownRule(key.Rule) {
		return key, allowance, fmt.Errorf("unknown rule %q", key.Rule)
	}
	if !functions {
		sites := strings.TrimPrefix(fields[3], "sites=")
		n, err := strconv.Atoi(sites)
		if err != nil || n < 1 || sites != strconv.Itoa(n) {
			return key, allowance, fmt.Errorf("%s %s needs a positive site count", key.Kind, key.Name)
		}
		allowance.Sites = n
	}
	list := strings.TrimPrefix(fields[len(fields)-1], "writes=")
	if list != "" || functions || key.Rule == "owner" {
		writes := strings.Split(list, ",")
		slices.Sort(writes)
		if writes[0] == "" || len(slices.Compact(writes)) != len(writes) {
			return key, allowance, fmt.Errorf("%s %s has an empty or repeated table", key.Kind, key.Name)
		}
		allowance.Writes = writes
	}
	return key, allowance, nil
}

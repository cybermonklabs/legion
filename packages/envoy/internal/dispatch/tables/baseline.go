package tables

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// BaselineDir is relative to the repository root.
const BaselineDir = "packages/envoy/internal/dispatch/tables/baseline"

const (
	FunctionBaselineFile = "functions.txt"
	LintPackagesFile     = "lint-packages.txt"
)

// ParseBaselineFile reads a baseline file named relative to BaselineDir.
func ParseBaselineFile(name string, r io.Reader, knownRule func(string) bool) (Baseline, error) {
	if name == FunctionBaselineFile {
		return parseFunctionBaseline(r)
	}
	return ParseBaseline(r, knownRule)
}

// Holder identifies a function, method, package declaration or SQL function.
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
	Sites  int
	Writes []string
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
		lines = append(lines, strings.Join(fields, " "))
	}
	slices.Sort(lines)
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// ParseBaseline reads the Go form of the baseline. knownRule is the registry of
// the revision the baseline comes from.
func ParseBaseline(r io.Reader, knownRule func(string) bool) (Baseline, error) {
	return parseBaseline(r, knownRule, false)
}

// FunctionBaseline holds the foreign-table writes allowed for each SQL function.
type FunctionBaseline map[string][]string

func (b FunctionBaseline) Allows(function, table string) bool {
	return slices.Contains(b[function], table)
}

// ParseFunctionBaseline reads the SQL function form of the owner baseline:
// owner function <name> writes=<table>,…
func ParseFunctionBaseline(r io.Reader) (FunctionBaseline, error) {
	b, err := parseFunctionBaseline(r)
	if err != nil {
		return nil, err
	}
	baseline := make(FunctionBaseline, len(b))
	for key, allowance := range b {
		baseline[key.Name] = allowance.Writes
	}
	return baseline, nil
}

func parseFunctionBaseline(r io.Reader) (Baseline, error) {
	return parseBaseline(r, func(rule string) bool { return rule == "owner" }, true)
}

func parseBaseline(r io.Reader, knownRule func(string) bool, functions bool) (Baseline, error) {
	baseline := Baseline{}
	scanner := bufio.NewScanner(r)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Fields(text)
		key, allowance, err := parseBaselineLine(fields, knownRule, functions)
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
	want := "<rule> (func|decl) <name> sites=<n> writes=<table>,…"
	valid := len(fields) == 5 && (fields[1] == "func" || fields[1] == "decl") &&
		strings.HasPrefix(fields[3], "sites=")
	if functions {
		want = "owner function <name> writes=<table>,…"
		valid = len(fields) == 4 && fields[0] == "owner" && fields[1] == "function"
	}
	if !valid || !strings.HasPrefix(fields[len(fields)-1], "writes=") {
		return BaselineKey{}, Allowance{}, fmt.Errorf("expected %s", want)
	}
	key := BaselineKey{Rule: fields[0], Holder: Holder{Kind: fields[1], Name: fields[2]}}
	if !knownRule(key.Rule) {
		return key, Allowance{}, fmt.Errorf("unknown rule %q", key.Rule)
	}
	var allowance Allowance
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

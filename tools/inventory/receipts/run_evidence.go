package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

type runEvidence struct {
	StdoutSHA256 string           `json:"stdout_sha256"`
	StdoutMember string           `json:"stdout_member"`
	Revision     string           `json:"source"`
	Tree         string           `json:"tree"`
	Directory    string           `json:"cwd"`
	Toolchain    string           `json:"toolchain"`
	Args         []string         `json:"go_args"`
	Packages     []string         `json:"packages"`
	GoFlags      *string          `json:"go_flags"`
	Exit         *int             `json:"exit"`
	Selection    []selectedGoTest `json:"selected_tests"`
}

type selectedGoTest struct {
	Package string `json:"package"`
	Test    string `json:"test"`
}

type recordedRun struct {
	selected map[testID]bool
	packages map[string]bool
	run      testSelector
	skip     testSelector
	exit     int
}

type archivedRun struct {
	name       string
	stdout     log
	invocation recordedRun
}

func readRunEvidence(archives, pins []string, revision, tree string, toolchains []string) (map[string]archivedRun, error) {
	if len(archives) != len(pins) {
		return nil, errors.New("supply one authenticated publication digest for each --current-evidence archive")
	}
	if len(archives) == 0 {
		return nil, nil
	}
	runs := make(map[string]archivedRun)
	for i, archive := range archives {
		records, members, err := readRunArchive(archive, pins[i])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", archive, err)
		}
		for _, record := range records {
			if _, duplicate := runs[record.StdoutSHA256]; duplicate {
				return nil, fmt.Errorf("%s: runner receipts repeat stdout SHA-256 %s", archive, record.StdoutSHA256)
			}
			run := archivedRun{
				name: archive + "#" + record.StdoutMember, stdout: members[record.StdoutMember],
			}
			if record.Revision == revision && record.Tree == tree && slices.Contains(toolchains, record.Toolchain) {
				run.invocation = validateInvocation(record)
			}
			runs[record.StdoutSHA256] = run
		}
	}
	return runs, nil
}

func readRunArchive(name, pin string) ([]runEvidence, map[string]log, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	archive, err := os.CreateTemp("", "receipt-archive-*")
	if err != nil {
		return nil, nil, err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(archive, sum), f); err != nil {
		return nil, nil, err
	}
	if fmt.Sprintf("%x", sum.Sum(nil)) != pin {
		return nil, nil, errors.New("runner archive does not match the independently retained SHA-256")
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return nil, nil, err
	}
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return nil, nil, err
	}
	defer gz.Close()
	bundle := tar.NewReader(gz)
	seen := make(map[string]bool)
	members := make(map[string]log)
	var records []runEvidence
	for {
		member, err := bundle.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		memberName := path.Clean(member.Name)
		if seen[memberName] {
			return nil, nil, fmt.Errorf("duplicate archive member %q", memberName)
		}
		seen[memberName] = true
		receipt := strings.HasSuffix(memberName, ".runner.json")
		stdout := strings.HasSuffix(memberName, ".jsonl")
		if !receipt && !stdout {
			continue
		}
		if member.Typeflag != tar.TypeReg || !strings.HasPrefix(memberName, "out/") {
			return nil, nil, fmt.Errorf("invalid runner evidence member %q", memberName)
		}
		if receipt {
			if member.Size > 8<<20 {
				return nil, nil, fmt.Errorf("%s: runner receipt is too large", memberName)
			}
			raw, err := io.ReadAll(bundle)
			if err != nil {
				return nil, nil, err
			}
			var record runEvidence
			if err := json.Unmarshal(raw, &record, json.RejectUnknownMembers(true)); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", memberName, err)
			}
			records = append(records, record)
			continue
		}
		loaded, err := readLogFrom(name+"#"+memberName, bundle)
		if err != nil {
			return nil, nil, err
		}
		members[memberName] = loaded
	}
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return nil, nil, err
	}
	if len(records) == 0 {
		return nil, nil, errors.New("runner archive contains no process receipts")
	}
	accounted := make(map[string]bool)
	for _, record := range records {
		member := record.StdoutMember
		if digest := members[member].digest; digest == "" || digest != record.StdoutSHA256 {
			return nil, nil, fmt.Errorf("%s: runner receipt does not match the archived stdout SHA-256", member)
		}
		if accounted[member] {
			return nil, nil, fmt.Errorf("%s: more than one runner receipt accounts for the same stdout", member)
		}
		accounted[member] = true
	}
	for member := range members {
		if !accounted[member] {
			return nil, nil, fmt.Errorf("%s: archived stdout is missing its runner receipt", member)
		}
	}
	return records, members, nil
}

func validateInvocation(record runEvidence) recordedRun {
	if record.GoFlags == nil || *record.GoFlags != "" ||
		record.Exit == nil || (*record.Exit != 0 && *record.Exit != 1) {
		return recordedRun{}
	}
	patterns, run, skip := goTestSelection(record.Args)
	if len(patterns) == 0 || len(record.Packages) == 0 {
		return recordedRun{}
	}
	packages := make(map[string]bool, len(record.Packages))
	for _, pkg := range record.Packages {
		if !validName(pkg) || packages[pkg] || !slices.ContainsFunc(patterns, func(pattern string) bool {
			return matchesPackage(pattern, pkg)
		}) {
			return recordedRun{}
		}
		packages[pkg] = true
	}
	invocation := recordedRun{
		selected: make(map[testID]bool, len(record.Selection)),
		packages: packages, run: run, skip: skip, exit: *record.Exit,
	}
	for _, test := range record.Selection {
		id := testID{test.Package, test.Test}
		if !packages[id.pkg] || !validName(id.name) || invocation.selected[id] || !invocation.selectsTest(id.name) {
			return recordedRun{}
		}
		invocation.selected[id] = true
	}
	return invocation
}

func (r recordedRun) selectsTest(test string) bool {
	parts := strings.Split(test, "/")
	selected, _ := r.run.matches(parts)
	excluded, partial := r.skip.matches(parts)
	return selected && (!excluded || partial)
}

func (r recordedRun) coversTree(test string) bool {
	parts := strings.Split(test, "/")
	selected, partial := r.run.matches(parts)
	excluded, _ := r.skip.matches(parts)
	return selected && !partial && !excluded
}

func (r recordedRun) matches(loaded log) bool {
	if len(r.packages) == 0 || len(r.packages) != len(loaded.packages) || loaded.failed != (r.exit == 1) {
		return false
	}
	count := 0
	for pkg, runs := range loaded.packages {
		if !r.packages[pkg] || len(runs) != 1 {
			return false
		}
		for name, test := range runs[0].tests {
			if test.start != 0 {
				if !r.selected[testID{pkg, name}] {
					return false
				}
				count++
			}
		}
	}
	return count == len(r.selected)
}

func goTestSelection(args []string) (packages []string, run, skip testSelector) {
	if len(args) < 2 || filepath.Base(args[0]) != "go" || args[1] != "test" {
		return nil, nil, nil
	}
	var jsonOutput, count, runPattern, skipPattern string
	for i := 2; i < len(args); i++ {
		flag, value, assigned := strings.Cut(args[i], "=")
		if !strings.HasPrefix(flag, "-") {
			packages = append(packages, args[i])
			continue
		}
		if len(packages) != 0 {
			return nil, nil, nil
		}
		name := strings.TrimPrefix(strings.TrimPrefix(flag, "-"), "-")
		switch name {
		case "json":
			if !assigned {
				value = "true"
			}
			jsonOutput = value
		case "count", "test.count", "run", "test.run", "skip", "test.skip", "p", "parallel", "tags", "timeout", "coverpkg", "vet", "mod":
			if !assigned {
				i++
				if i == len(args) {
					return nil, nil, nil
				}
				value = args[i]
			}
			switch name {
			case "count", "test.count":
				count = value
			case "run", "test.run":
				runPattern = value
			case "skip", "test.skip":
				skipPattern = value
			}
		case "cover", "race", "trimpath", "v", "failfast":
		default:
			return nil, nil, nil
		}
	}
	var err error
	run, err = compileSelector(runPattern)
	if err != nil || jsonOutput != "true" || count != "1" {
		return nil, nil, nil
	}
	if skipPattern != "" {
		skip, err = compileSelector(skipPattern)
		if err != nil {
			return nil, nil, nil
		}
	}
	return packages, run, skip
}

func matchesPackage(pattern, pkg string) bool {
	if pattern == "." || pattern == "./..." {
		return true
	}
	relative := strings.HasPrefix(pattern, "./")
	pattern = strings.TrimPrefix(pattern, "./")
	if prefix, recursive := strings.CutSuffix(pattern, "/..."); recursive {
		if relative {
			return strings.Contains("/"+pkg+"/", "/"+prefix+"/")
		}
		return pkg == prefix || strings.HasPrefix(pkg, prefix+"/")
	}
	return pkg == pattern || relative && strings.HasSuffix(pkg, "/"+pattern)
}

type testSelector [][]*regexp.Regexp

func compileSelector(pattern string) (testSelector, error) {
	pattern = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return '_'
		}
		return r
	}, pattern)
	var alternatives testSelector
	var components []*regexp.Regexp
	classes, groups, start := 0, 0, 0
	for i := 0; i <= len(pattern); i++ {
		c := byte('|')
		if i < len(pattern) {
			c = pattern[i]
			switch c {
			case '\\':
				i++
				continue
			case '[':
				classes++
			case ']':
				classes = max(0, classes-1)
			case '(':
				if classes == 0 {
					groups++
				}
			case ')':
				if classes == 0 {
					groups--
				}
			}
			if classes != 0 || groups != 0 || c != '|' && c != '/' {
				continue
			}
		}
		expression, err := regexp.Compile(pattern[start:i])
		if err != nil {
			return nil, err
		}
		components = append(components, expression)
		if c == '|' {
			alternatives = append(alternatives, components)
			components = nil
		}
		start = i + 1
	}
	if start != len(pattern)+1 {
		return nil, errors.New("incomplete Go test pattern")
	}
	return alternatives, nil
}

func (s testSelector) matches(parts []string) (matches, partial bool) {
	for _, filter := range s {
		ok := true
		for i := range min(len(parts), len(filter)) {
			if !filter[i].MatchString(parts[i]) {
				ok = false
				break
			}
		}
		if ok {
			return true, len(parts) < len(filter)
		}
	}
	return false, false
}

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/sqlcheck"
	"gopkg.in/yaml.v3"
)

const (
	registryPath   = "packages/envoy/sqlcheck/rules.go"
	boundariesPath = "packages/envoy/.golangci-boundaries.yml"
)

type baselineFiles map[string]tables.Baseline

func decodeBaseline(name string, data []byte, known func(string) bool) (tables.Baseline, error) {
	if name != "functions.txt" {
		return tables.ParseBaseline(bytes.NewReader(data), known)
	}
	functions, err := tables.ParseFunctionBaseline(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := make(tables.Baseline, len(functions))
	for name, tablesWritten := range functions {
		b[tables.BaselineKey{Rule: "owner", Holder: tables.Holder{Kind: "function", Name: name}}] = tables.Allowance{Writes: tablesWritten}
	}
	return b, nil
}

func readFiles(dir string, known func(string) bool) (baselineFiles, error) {
	files := make(baselineFiles)
	err := filepath.WalkDir(dir, func(file string, entry fs.DirEntry, err error) error {
		if file == dir && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("baseline path %s is a symbolic link", file)
		}
		if entry.IsDir() || !strings.HasSuffix(file, ".txt") {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("baseline %s is not a regular file", file)
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		b, err := decodeBaseline(name, data, known)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		files[name] = b
		return nil
	})
	return files, err
}

func refuseExistingRule(existing baselineFiles, rule string) error {
	for _, file := range slices.Sorted(maps.Keys(existing)) {
		for key := range existing[file] {
			if key.Rule == rule {
				return fmt.Errorf("rule %q already has a baseline in %s", rule, file)
			}
		}
	}
	return nil
}

func updateFiles(dir string, existing, current baselineFiles, init string, all bool, out io.Writer) error {
	if all && init == "" {
		for name := range existing {
			if _, scanned := current[name]; !scanned {
				current[name] = nil // A package that left the lint scope has no sites.
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(current)) {
		before := tables.FormatBaseline(existing[name])
		after := maps.Clone(existing[name])
		if after == nil {
			after = make(tables.Baseline)
		}
		if init != "" {
			for key, allowance := range current[name] {
				if key.Rule == init {
					after[key] = allowance
				}
			}
		} else {
			for key, allowance := range after {
				actual, needed := current[name][key]
				if !needed {
					delete(after, key)
				} else {
					allowance.Sites = min(allowance.Sites, actual.Sites)
					after[key] = allowance
				}
			}
		}
		text := tables.FormatBaseline(after)
		if before == text {
			continue
		}
		file := filepath.Join(dir, filepath.FromSlash(name))
		if text == "" {
			if err := os.Remove(file); err != nil {
				return err
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(out, "%s: %d baseline lines\n", name, len(after)); err != nil {
			return err
		}
	}
	return nil
}

func checkBaseline(ctx context.Context, root, dir, rev string) error {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		data, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(exit.Stderr)))
		}
		return data, err
	}
	commit, err := git("rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return err
	}
	base := strings.TrimSpace(string(commit))
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return errors.New("-check requires a baseline directory inside the repository")
	}
	baselinePath := filepath.ToSlash(rel)
	files, err := git("ls-tree", "-rz", "--full-tree", "--name-only", base, "--", baselinePath, registryPath, boundariesPath)
	if err != nil {
		return err
	}
	baseFiles := strings.Split(strings.TrimSuffix(string(files), "\x00"), "\x00")
	var baseRules map[string]bool
	if slices.Contains(baseFiles, registryPath) {
		data, err := git("show", base+":"+registryPath)
		if err != nil {
			return err
		}
		baseRules, err = readRegistry(data)
		if err != nil {
			return fmt.Errorf("%s:%s: %w", rev, registryPath, err)
		}
	}
	before := make(baselineFiles)
	for _, name := range baseFiles {
		if !strings.HasPrefix(name, baselinePath+"/") || !strings.HasSuffix(name, ".txt") {
			continue
		}
		data, err := git("show", base+":"+name)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(name, baselinePath+"/")
		b, err := decodeBaseline(rel, data, func(rule string) bool { return baseRules[rule] })
		if err != nil {
			return fmt.Errorf("%s:%s: %w", rev, name, err)
		}
		before[rel] = b
	}
	after, err := readFiles(dir, sqlcheck.IsRule)
	if err != nil {
		return err
	}
	if err := compareFiles(before, after, baseRules); err != nil {
		return err
	}
	if !slices.Contains(baseFiles, boundariesPath) {
		return nil
	}
	oldConfig, err := git("show", base+":"+boundariesPath)
	if err != nil {
		return err
	}
	old, err := pgxExceptions(oldConfig)
	if err != nil {
		return fmt.Errorf("%s:%s: %w", rev, boundariesPath, err)
	}
	if old == nil {
		return nil // This change installs the depguard rule.
	}
	newConfig, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(boundariesPath)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil // No exception was added.
	}
	if err != nil {
		return err
	}
	new, err := pgxExceptions(newConfig)
	if err != nil {
		return fmt.Errorf("%s: %w", boundariesPath, err)
	}
	for _, glob := range slices.Sorted(maps.Keys(new)) {
		if new[glob] > old[glob] {
			return fmt.Errorf("%s: new dispatch-pgx-in-stores exemption %q", boundariesPath, glob)
		}
	}
	return nil
}

func readRegistry(data []byte) (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), registryPath, data, 0)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			values := spec.(*ast.ValueSpec)
			if len(values.Names) != len(values.Values) {
				return nil, errors.New("registry constants must each have a string value")
			}
			for _, value := range values.Values {
				literal, ok := value.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return nil, errors.New("registry constants must be literal strings")
				}
				name, err := strconv.Unquote(literal.Value)
				if err != nil || name == "" || names[name] {
					return nil, fmt.Errorf("invalid or repeated rule %s", literal.Value)
				}
				names[name] = true
			}
		}
	}
	return names, nil
}

func compareFiles(before, after baselineFiles, baseRules map[string]bool) error {
	type key struct {
		tables.BaselineKey
		writes string
	}
	type entry struct {
		file  string
		sites int
	}
	group := func(files baselineFiles) map[key][]entry {
		counts := make(map[key][]entry)
		for file, b := range files {
			for k, a := range b {
				id := key{k, strings.Join(a.Writes, ",")}
				counts[id] = append(counts[id], entry{file, a.Sites})
			}
		}
		for _, entries := range counts {
			slices.SortFunc(entries, func(a, b entry) int {
				if a.sites != b.sites {
					return b.sites - a.sites
				}
				return strings.Compare(a.file, b.file)
			})
		}
		return counts
	}
	old, new := group(before), group(after)
	var findings []string
	for k, head := range new {
		if !baseRules[k.Rule] {
			continue // A rule can add its first lines only on the change that registers it.
		}
		base := old[k]
		for i, line := range head {
			location := fmt.Sprintf("%s: %s %s %s writes=%s", line.file, k.Rule, k.Kind, k.Name, k.writes)
			switch {
			case i >= len(base):
				findings = append(findings, location+": new baseline line")
			case line.sites > base[i].sites:
				findings = append(findings, fmt.Sprintf("%s: site count rose from %d to %d", location, base[i].sites, line.sites))
			}
		}
	}
	slices.Sort(findings)
	if len(findings) != 0 {
		return errors.New(strings.Join(findings, "\n"))
	}
	return nil
}

func pgxExceptions(data []byte) (map[string]int, error) {
	var config struct {
		Linters struct {
			Settings struct {
				Depguard struct {
					Rules map[string]struct {
						Files []string `yaml:"files"`
					} `yaml:"rules"`
				} `yaml:"depguard"`
			} `yaml:"settings"`
		} `yaml:"linters"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	rule, ok := config.Linters.Settings.Depguard.Rules["dispatch-pgx-in-stores"]
	if !ok {
		return nil, nil
	}
	// Check every negation, including the platform and baseline groups. Moving
	// an exemption above a comment does not make it stop being an exemption.
	globs := make(map[string]int)
	for _, glob := range rule.Files {
		if strings.HasPrefix(glob, "!") {
			globs[glob]++
		}
	}
	return globs, nil
}

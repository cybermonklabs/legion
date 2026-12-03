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
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/sqlcheck"
)

const (
	registryPath   = "packages/envoy/sqlcheck/rules.go"
	boundariesPath = "packages/envoy/.golangci-boundaries.yml"
)

type baselineFiles map[string]tables.Baseline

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
		b, err := tables.ParseBaselineFile(name, bytes.NewReader(data), known)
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

func updateFiles(dir string, existing, current baselineFiles, init string, all, add bool, out io.Writer) error {
	if all && init == "" && !add {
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
		if add {
			maps.Copy(after, current[name])
		} else if init != "" {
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
					continue
				}
				writes := intersectWrites(allowance.Writes, actual.Writes)
				if key.Rule == "owner" && len(writes) == 0 {
					// An owner line without a write is not a valid allowance.
					delete(after, key)
					continue
				}
				allowance.Sites = min(allowance.Sites, actual.Sites)
				allowance.Writes = writes
				after[key] = allowance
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

// intersectWrites keeps the allowed tables that the holder still writes.
// Both lists are sorted, and the original allowance must remain unchanged.
func intersectWrites(allowed, actual []string) []string {
	for i, table := range allowed {
		if _, found := slices.BinarySearch(actual, table); found {
			continue
		}
		kept := append(make([]string, 0, len(allowed)-1), allowed[:i]...)
		for _, table := range allowed[i+1:] {
			if _, found := slices.BinarySearch(actual, table); found {
				kept = append(kept, table)
			}
		}
		return kept
	}
	return allowed
}

func checkBaseline(ctx context.Context, root, dir, rev string, admission fileAdmission) error {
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
	lintPackagesPath := path.Join(path.Dir(tables.BaselineDir), tables.LintPackagesFile)
	files, err := git("ls-tree", "-rz", "--full-tree", "--name-only", base, "--", baselinePath, registryPath, boundariesPath, lintPackagesPath)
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
		b, err := tables.ParseBaselineFile(rel, bytes.NewReader(data), func(rule string) bool { return baseRules[rule] })
		if err != nil {
			return fmt.Errorf("%s:%s: %w", rev, name, err)
		}
		before[rel] = b
	}
	after, err := readFiles(dir, sqlcheck.IsRule)
	if err != nil {
		return err
	}
	repo := os.DirFS(root)
	if err := compareFiles(before, after, baseRules, repo, admission); err != nil {
		return err
	}
	if _, err := fs.Stat(repo, lintPackagesPath); errors.Is(err, fs.ErrNotExist) {
		if slices.Contains(baseFiles, lintPackagesPath) {
			return fmt.Errorf("%s: file exists at the base but is missing at the head", lintPackagesPath)
		}
	} else if err != nil {
		return err
	} else if err := checkStaleBaseline(ctx, root, dir, after); err != nil {
		return err
	}
	var oldConfig []byte
	if slices.Contains(baseFiles, boundariesPath) {
		oldConfig, err = git("show", base+":"+boundariesPath)
		if err != nil {
			return err
		}
	}
	readRenames := func() (map[string]string, error) {
		data, err := git("diff", "--find-renames", "--diff-filter=R", "-z", "--name-status", base, "HEAD")
		if err != nil {
			return nil, err
		}
		renames := make(map[string]string)
		for records := string(data); records != ""; {
			// -z --name-status writes the status, old path and new path as NUL-terminated fields.
			_, paths, hasStatus := strings.Cut(records, "\x00")
			from, paths, hasOld := strings.Cut(paths, "\x00")
			to, rest, hasNew := strings.Cut(paths, "\x00")
			if !hasStatus || !hasOld || !hasNew {
				return nil, errors.New("git diff returned an incomplete rename record")
			}
			renames[to] = from
			records = rest
		}
		return renames, nil
	}
	if err := checkPGXExceptions(repo, rev, oldConfig, admission, readRenames); err != nil {
		return err
	}
	return checkLintEscapes(repo, base, git)
}

func checkStaleBaseline(ctx context.Context, root, dir string, head baselineFiles) error {
	if len(head) == 0 {
		return nil // -baseline cannot add a line, so there is nothing to scan for.
	}

	copyDir, err := os.MkdirTemp("", "sqlbaseline-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(copyDir)
	for name := range head {
		rel := filepath.FromSlash(name)
		if err := copyBaselineFile(filepath.Join(dir, rel), filepath.Join(copyDir, rel)); err != nil {
			return err
		}
	}
	if err := scanPackages(ctx, root, copyDir, nil, "", false, head, nil, io.Discard); err != nil {
		return fmt.Errorf("scan SQL baseline: %w", err)
	}
	scanned, err := readFiles(copyDir, sqlcheck.IsRule)
	if err != nil {
		return err
	}
	var findings []string
	for file, lines := range head {
		for key, allowance := range lines {
			current, kept := scanned[file][key]
			// -baseline only removes writes, so equal lengths mean equal lists.
			if kept && allowance.Sites == current.Sites && len(allowance.Writes) == len(current.Writes) {
				continue
			}
			location := fmt.Sprintf("%s: %s %s %s", filepath.Join(dir, file), key.Rule, key.Kind, key.Name)
			if !kept {
				findings = append(findings, fmt.Sprintf("%s: baseline count %d, head count 0 (no matching sites)", location, allowance.Sites))
			} else if allowance.Sites != current.Sites {
				findings = append(findings, fmt.Sprintf("%s: baseline count %d, head count %d", location, allowance.Sites, current.Sites))
			}
			if len(allowance.Writes) > len(current.Writes) {
				stale := make([]string, 0, len(allowance.Writes)-len(current.Writes))
				for _, table := range allowance.Writes {
					if _, found := slices.BinarySearch(current.Writes, table); !found {
						stale = append(stale, table)
					}
				}
				findings = append(findings, fmt.Sprintf("%s: baseline lists tables the holder no longer writes: %s", location, strings.Join(stale, ", ")))
			}
		}
	}
	if len(findings) == 0 {
		return nil
	}
	slices.Sort(findings)
	return fmt.Errorf("stale SQL baseline lines:\n%s\n"+
		"From packages/envoy, run go run ./sqlcheck/cmd/sqlbaseline -baseline.\n"+
		"If two pull requests lowered the same line and Git kept a count above the merge group's sites, merge main forward, then run the same command again.", strings.Join(findings, "\n"))
}

func copyBaselineFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func checkPGXExceptions(repo fs.FS, rev string, oldConfig []byte, admission fileAdmission, readRenames func() (map[string]string, error)) error {
	old, err := pgxExceptions(oldConfig)
	if err != nil {
		return fmt.Errorf("%s:%s: %w", rev, boundariesPath, err)
	}
	newConfig, err := fs.ReadFile(repo, boundariesPath)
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
	var findings []string
	var renames map[string]string
	for _, section := range []string{pgxCommon, pgxPlatform, pgxBaseline, pgxShared} {
		before, after := old[section], new[section]
		for _, glob := range slices.Sorted(maps.Keys(after)) {
			name, exact := anchoredPGXPath(glob)
			file := exact && strings.HasSuffix(name, ".go")
			imports := false
			if file {
				imports, err = importsPGX(repo, name)
				switch {
				case errors.Is(err, fs.ErrNotExist):
					findings = append(findings, fmt.Sprintf("%s: stale dispatch-pgx-in-stores exemption %q in %s: file does not exist", boundariesPath, glob, section))
				case err != nil:
					if info, statErr := fs.Stat(repo, name); statErr != nil || !info.IsDir() {
						return fmt.Errorf("%s: dispatch-pgx-in-stores exemption %q in %s: %w", boundariesPath, glob, section, err)
					}
					findings = append(findings, fmt.Sprintf("%s: stale dispatch-pgx-in-stores exemption %q in %s: names a directory, not a Go file", boundariesPath, glob, section))
					file = false
				case !imports:
					findings = append(findings, fmt.Sprintf("%s: stale dispatch-pgx-in-stores exemption %q in %s: file imports no pgx", boundariesPath, glob, section))
				}
			}
			extra := after[glob] - before[glob]
			// The change that installs the rule can record its first exemptions.
			if old == nil || section == pgxShared || extra <= 0 {
				continue
			}
			note := ""
			keptOldGlob := false
			if file {
				if renames == nil {
					renames, err = readRenames()
					if err != nil {
						return err
					}
				}
				from, renamed := renames[name]
				if oldGlob, ok := pgxGlob(from); ok && before[oldGlob] > 0 {
					if extra == 1 && before[oldGlob] > after[oldGlob] && imports {
						if _, err := fmt.Fprintf(admission.out, "Dispatch pgx baseline: %s moved from %s\n", glob, oldGlob); err != nil {
							return err
						}
						renames[name] = "" // Keep the rename record, but use its old glob only once.
						continue
					}
					if before[oldGlob] <= after[oldGlob] {
						keptOldGlob = true
						note = fmt.Sprintf(". Remove the old glob %q in the same change", oldGlob)
					}
				}
				if !renamed {
					note = ". Git pairs paths at 50% similarity or more by default, so a file rewritten below that threshold counts as a new exemption"
				}
			}
			if !keptOldGlob && section == pgxBaseline && imports && isNonTestGo(name) && admission.files[name] && before[glob] == 0 && after[glob] == 1 {
				if _, err := fmt.Fprintf(admission.out, "Dispatch pgx baseline: PR #%d admits %s\n", admission.pr, glob); err != nil {
					return err
				}
				continue
			}
			findings = append(findings, fmt.Sprintf("%s: new dispatch-pgx-in-stores exemption %q in %s%s", boundariesPath, glob, section, note))
		}
	}
	if len(findings) > 0 {
		return errors.New(strings.Join(findings, "\n"))
	}
	if err := new.checkShared(repo); err != nil {
		return fmt.Errorf("%s: %w", boundariesPath, err)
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

type baselineEntry struct {
	file string
	tables.Allowance
}

// coversWrites reports whether every needed table is in the sorted allowance.
func coversWrites(allowed, needed []string) bool {
	if len(needed) > len(allowed) {
		return false
	}
	for _, table := range needed {
		i, found := slices.BinarySearch(allowed, table)
		if !found {
			return false
		}
		allowed = allowed[i+1:]
	}
	return true
}

// matchBaselineEntries assigns each head line to at most one base line, with
// zero for an extra. A match stores the base index plus one.
func matchBaselineEntries(base, head []baselineEntry, candidates []bool, matches []int) {
	clear(matches)
	if len(base) == 0 {
		return
	}
	type slot struct {
		head int // Head index plus one, or zero if unused.
		seen int // Try each slot once per search.
	}
	var one [1]slot
	slots := slices.Grow(one[:0], len(base))[:len(base)]
	attempt := 0
	var claim func(int, bool) bool
	claim = func(i int, requireSites bool) bool {
		line := head[i]
		for j, old := range base {
			slot := &slots[j]
			if slot.seen == attempt || (requireSites && line.Sites > old.Sites) || !coversWrites(old.Writes, line.Writes) {
				continue
			}
			slot.seen = attempt
			// A broader allowance may be the only match for another line.
			// Move its current match if another base line can cover it.
			if slot.head != 0 {
				other := slot.head - 1
				if !claim(other, head[other].Sites <= old.Sites) {
					continue
				}
			}
			slot.head = i + 1
			matches[i] = j + 1
			return true
		}
		return false
	}
	// Give lines that cannot use the exception first claim on the base.
	// For each group, match writes and count before looking for writes-only
	// matches, which report count increases instead of admitting them.
	for _, candidate := range [...]bool{false, true} {
		if candidate && len(candidates) == 0 {
			break
		}
		for _, requireSites := range [...]bool{true, false} {
			for i := range head {
				if matches[i] != 0 || (len(candidates) != 0 && candidates[i]) != candidate {
					continue
				}
				attempt++
				claim(i, requireSites)
			}
		}
	}
}

func compareFiles(before, after baselineFiles, baseRules map[string]bool, repo fs.FS, admission fileAdmission) error {
	group := func(files baselineFiles) map[tables.BaselineKey][]baselineEntry {
		groups := make(map[tables.BaselineKey][]baselineEntry)
		for file, b := range files {
			for key, allowance := range b {
				groups[key] = append(groups[key], baselineEntry{file, allowance})
			}
		}
		for _, entries := range groups {
			slices.SortFunc(entries, func(a, b baselineEntry) int {
				if a.Sites != b.Sites {
					return b.Sites - a.Sites
				}
				return strings.Compare(a.file, b.file)
			})
		}
		return groups
	}
	old, new := group(before), group(after)
	holders := changedHolders{repo: repo, files: admission.files}
	var findings, admitted []string
	var matches []int
	var candidates []bool
	for k, head := range new {
		if !baseRules[k.Rule] {
			continue // A rule can add its first lines only on the change that registers it.
		}
		base := old[k]
		matches = slices.Grow(matches[:0], len(head))[:len(head)]
		matchBaselineEntries(base, head, nil, matches)
		candidates = candidates[:0]
		if len(admission.files) > 0 && slices.Contains(matches, 0) {
			// Prefer covering lines that cannot use the PR exception. Only
			// unmatched lines can need it, never an increased count.
			for i, line := range head {
				if slices.ContainsFunc(base, func(old baselineEntry) bool {
					return old.file == line.file && coversWrites(old.Writes, line.Writes)
				}) {
					continue
				}
				ok, err := holders.contains(line.file, k)
				if err != nil {
					return err
				}
				if ok {
					if len(candidates) == 0 {
						candidates = slices.Grow(candidates, len(head))[:len(head)]
						clear(candidates)
					}
					candidates[i] = true
				}
			}
			if len(candidates) != 0 && len(base) != 0 {
				matchBaselineEntries(base, head, candidates, matches)
			}
		}
		for i, line := range head {
			match := matches[i]
			if match != 0 && line.Sites <= base[match-1].Sites {
				continue
			}
			writes := strings.Join(line.Writes, ",")
			switch {
			case match != 0:
				findings = append(findings, fmt.Sprintf("%s: %s %s %s writes=%s: site count rose from %d to %d",
					line.file, k.Rule, k.Kind, k.Name, writes, base[match-1].Sites, line.Sites))
			case len(candidates) != 0 && candidates[i]:
				admitted = append(admitted, fmt.Sprintf("%s: %s %s %s sites=%d writes=%s", line.file, k.Rule, k.Kind, k.Name, line.Sites, writes))
			default:
				findings = append(findings, fmt.Sprintf("%s: %s %s %s writes=%s: new baseline line", line.file, k.Rule, k.Kind, k.Name, writes))
			}
		}
	}
	slices.Sort(findings)
	if len(findings) != 0 {
		return errors.New(strings.Join(findings, "\n"))
	}
	slices.Sort(admitted)
	for _, line := range admitted {
		if _, err := fmt.Fprintf(admission.out, "Dispatch SQL baseline: PR #%d admits %s\n", admission.pr, line); err != nil {
			return err
		}
	}
	return nil
}

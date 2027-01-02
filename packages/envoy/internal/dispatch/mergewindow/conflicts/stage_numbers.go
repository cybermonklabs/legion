package conflicts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// StageNumbers asks the worker to compare the numbers of numbered files, such as database
// migrations, as it merges each member of a staging request. Dir is the repository's directory of
// those files, relative to its root, and Pattern a regular expression (Go's RE2 syntax): the text
// it matches in a file's base name is that file's number. A file whose base name it does not match
// has no number. Each repository's values are a setting of the caller; the worker names none.
type StageNumbers struct {
	Dir     string `json:"dir"`
	Pattern string `json:"pattern"`
}

// Check refuses a directory or pattern that the worker refuses in a request (parseNumbers), so a
// setting that carries them can be refused before any request is made.
func (n StageNumbers) Check() error {
	_, err := parseNumbers(&n)
	return err
}

// StageNumbersAnswer is what the worker found for StageRequest.Numbers. Compared counts the
// members whose added files it compared, in order. Clash is the first member that adds a numbered
// file directly under Dir whose number a file of the tip it merged onto holds under another name,
// where the merge keeps that file: the base (the trunk) and the members before it in the request.
// The name of a file is its base name up to its first dot, so a migration's up and down files
// share one name. The worker stops at a clash, as it stops at a conflict, and builds no commit for
// that member or any after it.
type StageNumbersAnswer struct {
	Compared int          `json:"compared"`
	Clash    *NumberClash `json:"clash,omitempty"`
}

// NumberClash is a numbered file that member Number adds, Added, and the file of the tip, Held,
// that holds the same number, Value, under another name. Both are paths from the repository root.
// HeldBy is the member of the request before Number that added Held, or 0 where the base holds it.
type NumberClash struct {
	Number int    `json:"number"`
	Added  string `json:"added"`
	Held   string `json:"held"`
	HeldBy int    `json:"held_by,omitempty"`
	Value  string `json:"value"`
}

type numberRule struct {
	dir     string
	pattern *regexp.Regexp
}

// parseNumbers checks a request's StageNumbers: Dir a clean relative directory path with no
// leading, trailing or doubled slash and no "." or ".." element, and Pattern an RE2 expression
// that matches no empty name, since every file would then share the empty number.
func parseNumbers(numbers *StageNumbers) (*numberRule, error) {
	if numbers == nil {
		return nil, nil
	}
	if err := checkNumbersDir(numbers.Dir); err != nil {
		return nil, err
	}
	pattern, err := compileNumberPattern(numbers.Pattern)
	if err != nil {
		return nil, fmt.Errorf("the number pattern %q: %w", numbers.Pattern, err)
	}
	return &numberRule{dir: numbers.Dir, pattern: pattern}, nil
}

func checkNumbersDir(dir string) error {
	if dir == "" || dir == "." || path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsAny(dir, "\\\x00") ||
		slices.Contains(strings.Split(dir, "/"), "..") {
		return fmt.Errorf("the directory %q must be a clean path relative to the repository root", dir)
	}
	return nil
}

// compileNumberPattern compiles a number pattern as the worker reads StageNumbers.Pattern: RE2
// syntax, and no match of the empty string.
func compileNumberPattern(raw string) (*regexp.Regexp, error) {
	if raw == "" {
		return nil, errors.New("want a regular expression")
	}
	pattern, err := regexp.Compile(raw)
	if err != nil {
		return nil, err
	}
	if pattern.MatchString("") {
		return nil, errors.New("it matches an empty name, so every file would share one number")
	}
	return pattern, nil
}

// numberClash compares the numbered files that the merge of a member onto tip adds directly under
// the rule's directory, in merged, with the files of tip there that merged keeps. It answers the
// first added file, in path order, whose number a kept file holds under another name, and the
// numbered files the merge adds.
func (g *gitRunner) numberClash(ctx context.Context, rule *numberRule, tip, merged string) (*NumberClash, []string, error) {
	out, err := g.local(ctx, "--literal-pathspecs", "diff-tree", "-r", "--no-renames", "--raw", "--no-abbrev", "-z", "--diff-filter=A",
		"--end-of-options", tip, merged, "--", rule.dir+"/")
	if err != nil {
		return nil, nil, fmt.Errorf("list the files the merge adds under %s: %w", rule.dir, err)
	}
	entries, err := parseDiffTreeRaw(out)
	if err != nil {
		return nil, nil, err
	}
	added := map[string]bool{}
	for _, entry := range entries {
		if entry.status == 'A' && isBlobMode(entry.newMode) && path.Dir(entry.path) == rule.dir && rule.pattern.MatchString(path.Base(entry.path)) {
			added[entry.path] = true
		}
	}
	if len(added) == 0 {
		return nil, nil, nil
	}
	files, err := g.filesIn(ctx, merged, rule.dir)
	if err != nil {
		return nil, nil, err
	}
	kept := slices.DeleteFunc(files, func(file string) bool { return added[file] })
	paths := slices.Sorted(maps.Keys(added))
	for _, file := range paths {
		base := path.Base(file)
		value := rule.pattern.FindString(base)
		for _, held := range kept {
			other := path.Base(held)
			if rule.pattern.FindString(other) == value && numberedName(other) != numberedName(base) {
				return &NumberClash{Added: file, Held: held, Value: value}, paths, nil
			}
		}
	}
	return nil, paths, nil
}

// filesIn lists the paths of the files directly under dir in treeish, in path order. An absent
// dir holds none.
func (g *gitRunner) filesIn(ctx context.Context, treeish, dir string) ([]string, error) {
	out, err := g.local(ctx, "--literal-pathspecs", "ls-tree", "-z", "--full-tree", "--end-of-options", treeish, "--", dir+"/")
	if err != nil {
		return nil, fmt.Errorf("list the files under %s: %w", dir, err)
	}
	var files []string
	for entry := range bytes.SplitSeq(bytes.TrimSuffix(out, []byte{0}), []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		meta, file, ok := bytes.Cut(entry, []byte{'\t'})
		fields := bytes.Fields(meta)
		if !ok || len(fields) != 3 || len(file) == 0 {
			return nil, fmt.Errorf("git ls-tree returned an unread entry under %s", dir)
		}
		if string(fields[1]) == "blob" && path.Dir(string(file)) == dir {
			files = append(files, string(file))
		}
	}
	slices.Sort(files)
	return files, nil
}

// numberedName is a file's name for the number comparison: its base name up to its first dot.
func numberedName(base string) string {
	name, _, _ := strings.Cut(base, ".")
	return name
}

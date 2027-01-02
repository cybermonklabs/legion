package conflicts

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchsettings"
)

// StageNumbers asks the worker to compare the numbers of numbered files, such as database
// migrations, as it merges each member of a staging request. Dir is the repository's directory of
// those files, relative to its root, and Pattern a regular expression (Go's RE2 syntax): the text
// of its first match in a file's base name is that file's number. A file whose base name it does
// not match, or whose first match is empty, has no number. Each repository's values are a setting
// of the caller; the worker names none.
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
// file directly under Dir whose number another migration holds: a file of the tip it merged onto
// (the base, the trunk, and the members before it in the request), also one that the member
// deletes, since a database that applied that number skips a new file of it; or another file that
// the member adds. Two files of one number are one migration only where they are the ".up" and
// ".down" files of one name and extension, such as x.up.sql and x.down.sql, or of one name with no
// other extension, such as x.up and x.down. The worker stops at a clash, as it stops at a conflict,
// and builds no commit for that member or any after it.
type StageNumbersAnswer struct {
	Compared int          `json:"compared"`
	Clash    *NumberClash `json:"clash,omitempty"`
}

// NumberClash is a numbered file that member Number adds, Added, and the file, Held, that holds the
// same number, Value, under another name. Both are paths from the repository root. HeldBy is the
// member of the request that added Held: a member before Number, Number itself where the member
// adds both files, or 0 where the base holds Held.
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

func (r *numberRule) number(base string) (string, bool) {
	match := r.pattern.FindStringIndex(base)
	if match == nil || match[0] == match[1] {
		return "", false
	}
	return base[match[0]:match[1]], true
}

func parseNumbers(numbers *StageNumbers) (*numberRule, error) {
	if numbers == nil {
		return nil, nil
	}
	if err := dispatchsettings.CheckNumberedDir(numbers.Dir); err != nil {
		return nil, fmt.Errorf("the directory %q %w", numbers.Dir, err)
	}
	pattern, err := dispatchsettings.CompileNumberPattern(numbers.Pattern)
	if err != nil {
		return nil, fmt.Errorf("the number pattern %q %w", numbers.Pattern, err)
	}
	return &numberRule{dir: numbers.Dir, pattern: pattern}, nil
}

func (g *gitRunner) numberClash(ctx context.Context, rule *numberRule, tip, merged string) (*NumberClash, []string, error) {
	out, err := g.local(ctx, "--literal-pathspecs", "diff-tree", "-r", "--no-renames", "--raw", "--no-abbrev", "-z", "--diff-filter=AT",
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
		if !isBlobMode(entry.newMode) || isBlobMode(entry.oldMode) || path.Dir(entry.path) != rule.dir {
			continue
		}
		if _, numbered := rule.number(path.Base(entry.path)); numbered {
			added[entry.path] = true
		}
	}
	if len(added) == 0 {
		return nil, nil, nil
	}
	held, err := g.filesIn(ctx, tip, rule.dir)
	if err != nil {
		return nil, nil, err
	}
	paths := slices.Sorted(maps.Keys(added))
	for i, file := range paths {
		base := path.Base(file)
		value, _ := rule.number(base)
		for _, other := range slices.Concat(held, paths[:i]) {
			if number, numbered := rule.number(path.Base(other)); numbered && number == value && !oneMigration(base, path.Base(other)) {
				return &NumberClash{Added: file, Held: other, Value: value}, paths, nil
			}
		}
	}
	return nil, paths, nil
}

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

func oneMigration(a, b string) bool {
	for _, ext := range []string{path.Ext(a), ""} {
		for _, pair := range [][2]string{{".up", ".down"}, {".down", ".up"}} {
			stem, first := strings.CutSuffix(a, pair[0]+ext)
			other, second := strings.CutSuffix(b, pair[1]+ext)
			if first && second && stem == other {
				return true
			}
		}
	}
	return false
}

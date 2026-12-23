package specgraph

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// Tie is the files that a check's test reads (R18), as repository paths in three forms: a path,
// "<dir>/*" (the files directly in dir) and "<dir>/**" (every file under dir). Known is false when
// no tie could be derived (R18: "A tie that Dispatch cannot derive reads as unknown, not as
// none").
type Tie struct {
	Paths []string `input:"zero: a tie that is not known has no path; Input.check refuses a known tie with none, and a tie that is not known with one"`
	Known bool     `input:"zero: a tie that is not known, which limits no planted fault (R18); Input.check refuses one that holds a path"`
}

// NewTie is the known tie of paths, sorted and unique. It refuses an entry in any other form, naming
// it: an entry is relative, its parts are separated by "/", none of them is empty, "." or "..",
// and none holds "\" or "*", except a last part "*" or "**" after a directory. It also refuses a
// tie of no path, which would read as none: a test reads at least its own file.
func NewTie(paths []string) (Tie, error) {
	if err := tiePathsFault(paths); err != nil {
		return Tie{}, err
	}
	return Tie{Paths: slices.Compact(slices.Sorted(slices.Values(paths))), Known: true}, nil
}

func tiePathsFault(paths []string) error {
	if len(paths) == 0 {
		return errors.New("specgraph: a tie holds no path")
	}
	for _, entry := range paths {
		if !isTieEntry(entry) {
			return fmt.Errorf("specgraph: tie entry %s is not a repository path, <dir>/* or <dir>/**", quoted(entry))
		}
	}
	return nil
}

// CommitTies is the tie of each check at each commit, by commit and then by check id, since a tie
// is a fact of a commit (R18: "At each commit, Dispatch derives four ties"). A check that the map
// of a commit does not hold has a tie that is not known at that commit, and so has each check at a
// commit that it does not hold.
type CommitTies map[string]map[string]Tie

func (ties CommitTies) fault() error {
	for _, commit := range slices.Sorted(maps.Keys(ties)) {
		switch {
		case !hasWord(commit):
			return fmt.Errorf("commit %s: a commit of no letter and no digit names no commit", quoted(commit))
		case ties[commit] == nil:
			return fmt.Errorf("commit %s: it sets no map of the ties there, and a commit where no tie is known has an empty map or no key", quoted(commit))
		}
		for _, check := range slices.Sorted(maps.Keys(ties[commit])) {
			tie, fault := ties[commit][check], error(nil)
			switch {
			case !hasWord(check):
				fault = errors.New("a check of no letter and no digit names no check")
			case tie.Known:
				fault = tiePathsFault(tie.Paths)
			case len(tie.Paths) > 0:
				fault = errors.New("a tie that is not known holds no path, and a tie that holds one is known")
			}
			if fault != nil {
				return fmt.Errorf("commit %s: check %s: %w", quoted(commit), quoted(check), fault)
			}
		}
	}
	return nil
}

const commitTiesForm = `{"<commit>":{"<check id>":["<path or pattern>", …]}}`

func ReadCommitTies(r io.Reader) (CommitTies, error) {
	var paths map[string]map[string][]string
	if err := decodeJSONFrom(r, &paths, commitTiesForm); err != nil {
		return nil, err
	}
	ties := make(CommitTies, len(paths))
	for commit, byCheck := range paths {
		ties[commit] = make(map[string]Tie, len(byCheck))
		for check, entries := range byCheck {
			ties[commit][check] = Tie{Paths: slices.Compact(slices.Sorted(slices.Values(entries))), Known: true}
		}
	}
	if err := ties.fault(); err != nil {
		return nil, err
	}
	return ties, nil
}

func isRepoPath(path string) bool {
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func isTieEntry(entry string) bool {
	if i := strings.LastIndexByte(entry, '/'); i >= 0 && (entry[i+1:] == "*" || entry[i+1:] == "**") {
		entry = entry[:i]
	}
	return isRepoPath(entry) && !strings.ContainsAny(entry, `*\`)
}

func (t Tie) Covers(path string) bool {
	if !t.Known {
		return false
	}
	for _, entry := range t.Paths {
		dir, last := entry, ""
		if i := strings.LastIndexByte(entry, '/'); i >= 0 {
			dir, last = entry[:i], entry[i+1:]
		}
		rest, under := strings.CutPrefix(path, dir+"/")
		switch {
		case last == "**" && under && rest != "":
			return true
		case last == "*" && under && rest != "" && !strings.Contains(rest, "/"):
			return true
		case entry == path:
			return true
		}
	}
	return false
}

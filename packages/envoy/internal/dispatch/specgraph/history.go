package specgraph

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"slices"
	"strings"
)

type History interface {
	Changed(from, to string) (paths []string, ok bool, err error)
}

type FixtureHistory struct {
	Commits []FixtureCommit `json:"commits" input:"present: [] is no commit, so no result carries"`
}

type FixtureCommit struct {
	ID     string            `json:"id" input:"nonzero"`
	Parent string            `json:"parent" input:"zero: a commit with no parent; Changed never reads it"`
	Files  map[string]string `json:"files" input:"nonzero"`
}

const historyForm = `{"commits":[{"id":"<commit>","parent":"<commit>","files":{"<repository path>":"<content label>"}}, …]}`

func ReadFixtureHistory(r io.Reader) (FixtureHistory, error) {
	var h FixtureHistory
	if err := decodeJSONFrom(r, &h, historyForm); err != nil {
		return FixtureHistory{}, fmt.Errorf("specgraph: history: %w", err)
	}
	if err := h.check(); err != nil {
		return FixtureHistory{}, err
	}
	return h, nil
}

func (h FixtureHistory) check() error {
	if h.Commits == nil {
		return errors.New("specgraph: history: it sets no commits; a history of no commit sets an empty list")
	}
	seen := map[string]bool{}
	for _, c := range h.Commits {
		switch {
		case c.ID == "":
			return errors.New("specgraph: history: a commit has no id")
		case !hasWord(c.ID):
			return fmt.Errorf("specgraph: history: commit %s: its id has no letter and no digit, so it names no commit", quoted(c.ID))
		case seen[c.ID]:
			return fmt.Errorf("specgraph: history: commit %s is in the history two times", quoted(c.ID))
		}
		if fault := nameFault(namedMember{"parent", "commit", c.Parent}); fault != "" {
			return fmt.Errorf("specgraph: history: commit %s: %s", quoted(c.ID), fault)
		}
		seen[c.ID] = true
	}
	for _, c := range h.Commits {
		switch {
		case c.Files == nil:
			return fmt.Errorf("specgraph: history: commit %s: it sets no files", quoted(c.ID))
		case len(c.Files) == 0:
			return fmt.Errorf("specgraph: history: commit %s: its files hold no path, and the tree of a commit holds at least one file", quoted(c.ID))
		}
		least, found := "", false
		for path, label := range c.Files {
			if (!hasWord(label) || !isRepoPath(path)) && (!found || path < least) {
				least, found = path, true
			}
		}
		switch {
		case !found:
		case !isRepoPath(least):
			return fmt.Errorf(`specgraph: history: commit %s: the path %s is no repository path, whose parts "/" separates and none of which is empty, "." or ".."`, quoted(c.ID), quoted(least))
		default:
			return fmt.Errorf("specgraph: history: commit %s: the content label of %s has no letter and no digit, so it names no content", quoted(c.ID), quoted(least))
		}
	}
	return nil
}

func historyFault(h History) error {
	const none = "an Input with no history sets FixtureHistory{Commits: []FixtureCommit{}}"
	if h == nil {
		return errors.New("specgraph: it sets no History; " + none)
	}
	switch v := reflect.ValueOf(h); v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		if v.IsNil() {
			return fmt.Errorf("specgraph: history: a nil %T is no history; %s", h, none)
		}
	}
	switch h := h.(type) {
	case FixtureHistory:
		return h.check()
	case *FixtureHistory:
		return h.check()
	}
	return nil
}

func (h FixtureHistory) Changed(from, to string) ([]string, bool, error) {
	return h.trees().Changed(from, to)
}

type fixtureTrees map[string]map[string]string

func (h FixtureHistory) trees() fixtureTrees {
	trees := make(fixtureTrees, len(h.Commits))
	for _, c := range h.Commits {
		trees[c.ID] = c.Files
	}
	return trees
}

func (t fixtureTrees) Changed(from, to string) ([]string, bool, error) {
	a, okFrom := t[from]
	b, okTo := t[to]
	if !okFrom || !okTo {
		return nil, false, nil
	}
	return pathsChanged(a, b), true, nil
}

func pathsChanged(a, b map[string]string) []string {
	var changed []string
	for path, label := range a {
		if other, held := b[path]; !held || other != label {
			changed = append(changed, path)
		}
	}
	for path := range b {
		if _, held := a[path]; !held {
			changed = append(changed, path)
		}
	}
	slices.Sort(changed)
	return changed
}

type GitHistory struct {
	Dir string `input:"nonzero"`
}

func (g GitHistory) dirFault() error {
	if g.Dir == "" {
		return errors.New("specgraph: history: a GitHistory sets no Dir, so git would read the clone of the working directory of the process")
	}
	return nil
}

func (g GitHistory) command(args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", g.Dir, "--no-replace-objects"}, args...)...)
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	return cmd
}

func gitReason(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n"); line != "" {
			return quoted(line)
		}
	}
	return quoted(err.Error())
}

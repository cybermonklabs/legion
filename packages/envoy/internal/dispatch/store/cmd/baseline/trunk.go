package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const fetchOfMain = "git fetch origin +refs/heads/main:refs/remotes/origin/main '+refs/tags/" + releaseTags + ":refs/tags/" + releaseTags + "'"

const merge, rebase = "merge", "rebase"

type trunk struct {
	commit, date string
	base         string
	unfinished   string
	dir          string
	files        fs.FS
	set          []pgmigrate.Migration
	newest       pgmigrate.Migration
}

func fetchTrunk(ctx context.Context, repo string) (byHand string, err error) {
	shallow, err := gitLines(ctx, repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return "", err
	}
	byHand = fetchOfMain
	if shallow[0] == "true" {
		byHand = strings.Replace(byHand, "fetch", "fetch --unshallow", 1)
	}
	words := strings.Fields(strings.ReplaceAll(byHand, "'", ""))
	fetch := exec.CommandContext(ctx, words[0], append([]string{"-C", repo}, words[1:]...)...)
	fetch.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if fetch.Run() != nil {
		return byHand, nil
	}
	return "", nil
}

func readTrunk(ctx context.Context, repo string) (*trunk, error) {
	at, err := gitLines(ctx, repo, "log", "-1", "--format=%H%n%cI", mainRef)
	if err != nil {
		return nil, err
	}
	base, err := gitLines(ctx, repo, "merge-base", "HEAD", at[0])
	if err != nil {
		return nil, fmt.Errorf("the checkout and main have no common commit: %w", err)
	}
	main := &trunk{commit: at[0], date: at[1], base: base[0]}
	if err := main.readMerge(ctx, repo); err != nil {
		return nil, err
	}
	if main.dir, err = os.MkdirTemp("", "baseline-main-*"); err != nil {
		return nil, err
	}
	if err := main.read(ctx, repo); err != nil {
		main.remove()
		return nil, fmt.Errorf("the migrations of main: %w", err)
	}
	return main, nil
}

func (m *trunk) readMerge(ctx context.Context, repo string) error {
	files, err := gitLines(ctx, repo, "rev-parse", "--path-format=absolute", "--git-path", "MERGE_HEAD", "--git-path", "rebase-merge", "--git-path", "rebase-apply")
	if err != nil {
		return err
	}
	for _, name := range files[1:] {
		if _, err := os.Stat(name); err == nil {
			m.unfinished = rebase
			return nil
		}
	}
	text, err := os.ReadFile(files[0])
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	m.unfinished = merge
	merged, _, _ := strings.Cut(string(text), "\n")
	ofMain, err := isAncestor(ctx, repo, merged, m.commit)
	if ofMain {
		m.base = merged
	}
	return err
}

func (m *trunk) read(ctx context.Context, repo string) error {
	set, err := archivedSet(ctx, repo, m.commit, filepath.Join(m.dir, "main"))
	if err != nil {
		return err
	}
	if m.files, err = fs.Sub(set, "migrations"); err != nil {
		return err
	}
	if m.set, err = store.LoadMigrations(m.files); err != nil {
		return err
	}
	m.newest, _ = pgmigrate.NewestBaseline(m.set)
	return nil
}

func (m *trunk) remove() { _ = os.RemoveAll(m.dir) }

func holds(set []pgmigrate.Migration, name string) bool {
	return slices.ContainsFunc(set, func(migration pgmigrate.Migration) bool { return migration.Name == name })
}

type fileText struct {
	held bool
	text string
}

func textOf(files fs.FS, name string) fileText {
	text, err := fs.ReadFile(files, name)
	return fileText{held: !errors.Is(err, fs.ErrNotExist), text: string(text)}
}

type checkoutWork struct {
	behind    []string
	own       []string
	ofMain    []string
	baselines []string
}

func (m *trunk) workIn(ctx context.Context, repo, migrations string) (work checkoutWork, err error) {
	set, err := archivedSet(ctx, repo, m.base, filepath.Join(m.dir, "base"))
	if err != nil {
		return work, err
	}
	base, err := fs.Sub(set, "migrations")
	if err != nil {
		return work, err
	}
	checkout := os.DirFS(migrations)
	names := map[string]bool{}
	for _, files := range []fs.FS{checkout, m.files, base} {
		entries, err := fs.ReadDir(files, ".")
		if err != nil {
			return work, err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".sql") {
				names[entry.Name()] = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		here, onMain := textOf(checkout, name), textOf(m.files, name)
		switch {
		case here == onMain:
			continue
		case here == textOf(base, name):
			work.behind = append(work.behind, name)
			continue
		case onMain.held:
			work.ofMain = append(work.ofMain, name)
		case pgmigrate.IsBaselineText(here.text):
			work.baselines = append(work.baselines, name)
		}
		work.own = append(work.own, name)
	}
	return work, nil
}

func (m *trunk) cutIn(migrations, cut string) (headSet, pgmigrate.Migration, error) {
	head, err := directoryHead(migrations)
	if err != nil {
		return head, pgmigrate.Migration{}, fmt.Errorf("the migrations do not load: %w", err)
	}
	newest, _ := pgmigrate.NewestBaseline(head.migrations)
	if newest.Name != cut || m.newest.Version > newest.Version {
		return head, newest, fmt.Errorf("main got another baseline, %s", m.newest.Name)
	}
	return head, newest, nil
}

func (m *trunk) takes(migrations, cut string) bool {
	dir := filepath.Join(m.dir, "with-the-cut")
	text := textOf(os.DirFS(migrations), cut).text
	err := errors.Join(os.CopyFS(dir, m.files), os.WriteFile(filepath.Join(dir, cut), []byte(text), 0o644))
	_, _, unfit := m.cutIn(dir, cut)
	return errors.Join(err, unfit) == nil
}

const (
	storeDir   = "packages/envoy/internal/dispatch/store"
	storeTests = storeDir + "/*_test.go"
)

type editsToCarry struct{ changed, untracked []string }

func (m *trunk) editsIn(ctx context.Context, repo string, ofACut bool) (edits editsToCarry, err error) {
	paths := []string{"--", commandDir, ":(exclude)" + pinsPath}
	if ofACut {
		paths = append(paths, storeTests)
	}
	if edits.changed, err = gitLines(ctx, repo, append([]string{"diff", "--name-only", "--no-renames", m.base}, paths...)...); err != nil {
		return edits, err
	}
	edits.untracked, err = gitLines(ctx, repo, append([]string{"ls-files", "--others", "--exclude-standard"}, paths...)...)
	return edits, err
}

func onABranch(ctx context.Context, repo string) (bool, error) {
	name, err := gitText(ctx, repo, "branch", "--show-current")
	name = strings.TrimSpace(name)
	return name != "" && name != "main", err
}

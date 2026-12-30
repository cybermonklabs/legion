package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const fetchOfMain = "git fetch origin +main:refs/remotes/origin/main '+refs/tags/" + releaseTags + ":refs/tags/" + releaseTags + "'"

type trunk struct {
	commit, date string
	base         string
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
	if main.dir, err = os.MkdirTemp("", "baseline-main-*"); err != nil {
		return nil, err
	}
	if err := main.read(ctx, repo); err != nil {
		main.remove()
		return nil, fmt.Errorf("the migrations of main: %w", err)
	}
	return main, nil
}

func (m *trunk) read(ctx context.Context, repo string) error {
	set, err := archivedSet(ctx, repo, m.commit, m.dir)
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

func (m *trunk) newestThatItLacks(checkout []pgmigrate.Migration) pgmigrate.Migration {
	for _, migration := range slices.Backward(checkout) {
		if migration.Baseline != nil && !holds(m.set, migration.Name) {
			return migration
		}
	}
	return pgmigrate.Migration{}
}

func (m *trunk) filesThatDiffer(migrations string) (names []string, err error) {
	entries, err := fs.ReadDir(m.files, ".")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		want, err := fs.ReadFile(m.files, entry.Name())
		if err != nil {
			return nil, err
		}
		got, err := os.ReadFile(filepath.Join(migrations, entry.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if !bytes.Equal(want, got) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func onABranch(ctx context.Context, repo string) (bool, error) {
	name, err := gitText(ctx, repo, "branch", "--show-current")
	name = strings.TrimSpace(name)
	return name != "" && name != "main", err
}

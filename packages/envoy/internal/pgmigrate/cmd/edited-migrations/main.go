package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var stores = []struct {
	name, dir, former string
	rule              pgmigrate.EditRule
	isNew             bool
}{
	{"dispatch", "packages/envoy/internal/dispatch/store/migrations", "", pgmigrate.StatementRule, false},
	{"broker", "packages/envoy/internal/cipher/store/migrations", "packages/envoy/internal/broker/store/migrations", pgmigrate.ReplacesRule, false},
	{"events", "packages/envoy/internal/dispatch/telemetry/schema", "", pgmigrate.ReplacesRule, true},
}

const forwardNames = "*.up.sql"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("edited-migrations", flag.ContinueOnError)
	flags.SetOutput(stderr)
	stateFile := flags.String("base-state", "", "the state file of the change-base repository that holds the base's migrations")
	tablesState := flags.String("tables-base-state", "", "the state file of the base's table records and cutoff")
	postgres := flags.String("postgres", "", "the PostgreSQL 18 postgres executable")
	contractions := flags.Bool("contractions", false, "print the base, head and added migrations' schema contractions as JSON")
	snapshotRoot := flags.String("schema-snapshot", "", "load this repository root's full schema and print its snapshot as JSON")
	history := flags.String("history-after", "", "check migrations added after this Git commit")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *postgres == "" && os.Getenv("PGBIN") != "" {
		*postgres = filepath.Join(os.Getenv("PGBIN"), "postgres")
	}
	if *snapshotRoot != "" {
		return schemaSnapshot(*snapshotRoot, *postgres, stdout, stderr)
	}
	if *history != "" {
		return checkHistory(*history, *postgres, stdout, stderr)
	}
	if flags.NArg() != 0 || strings.TrimSpace(*stateFile) == "" {
		fmt.Fprintln(stderr, "usage: edited-migrations --base-state <the change-base repository's state file>")
		return 2
	}
	base, err := readChangeBase(*stateFile)
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: %v\n", err)
		return 2
	}
	const root = "."
	log := stdout
	if *contractions {
		log = stderr
	}
	var head []pgmigrate.Migration
	for _, store := range stores {
		if store.name == "dispatch" {
			head, err = loadHead(root, store.dir)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: dispatch: %v\n", err)
				return 2
			}
		}
	}
	added := addedMigrations(base, head)
	if *contractions && len(added) == 0 {
		_ = json.NewEncoder(stdout).Encode(contractstore.Report{Migrations: []contractstore.MigrationChanges{}})
		return 0
	}
	if base == nil {
		for _, store := range stores {
			head, err := loadHead(root, store.dir)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			fmt.Fprintf(log, "edited-migrations: %s: NO BASE: this run has no base (CI_COMPARISON_KIND=none), so none of this tree's %d migrations is compared\n", store.name, len(head))
		}
		fmt.Fprintln(log, "edited-migrations: no base: nothing compared")
		return 0
	}
	failed := false
	if !*contractions {
		for _, store := range stores {
			if store.isNew {
				fresh, err := newIn(root, base, store.dir, store.former, othersDirs(store.name))
				if err != nil {
					fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
					return 2
				}
				if fresh >= 0 {
					fmt.Fprintf(log, "edited-migrations: %s: NEW: the base has no %s, so none of this tree's %d migrations is compared\n", store.name, store.dir, fresh)
					continue
				}
			}
			check, err := checkStore(root, base, store.name, store.dir, store.former, store.rule)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			check.Write(log)
			failed = failed || check.Compared == 0 || len(check.Refusals) > 0
		}
	}
	var owners *ownership
	if !*contractions && (*tablesState != "" || len(added) > 0) {
		owners, err = loadOwnership(root, *tablesState, head)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		numbers, err := runNumbers()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if refused := owners.checkLines(head, added, numbers); len(refused) > 0 {
			for _, text := range refused {
				fmt.Fprintln(stderr, text)
			}
			return 1
		}
	}
	if len(added) > 0 {
		report, refused, err := checkAdded(context.Background(), base, head, added, owners, *postgres, *contractions, stderr)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if *contractions {
			_ = json.NewEncoder(stdout).Encode(report)
			return 0
		}
		for _, text := range refused {
			fmt.Fprintln(stderr, text)
		}
		failed = failed || len(refused) > 0
	}
	if failed {
		fmt.Fprintln(stdout, "edited-migrations: NOT OK")
		return 1
	}
	fmt.Fprintln(stdout, "edited-migrations: ok")
	return 0
}

type changeBase struct {
	files fs.FS
	named []string
}

func readChangeBase(stateFile string) (*changeBase, error) {
	text, err := os.ReadFile(stateFile)
	if err != nil {
		return nil, fmt.Errorf("read the change-base repository's state file: %w", err)
	}
	switch state := strings.TrimSuffix(string(text), "\n"); state {
	case "base":
	case "none":
		return nil, nil
	case "unset":
		return nil, errors.New("no change base: LEGION_BASE_SHA is unset in Bazel's environment, which the change-base repository reads. Run bazel test --repo_env=LEGION_BASE_SHA=<commit> //packages/envoy:edited_migrations")
	default:
		return nil, fmt.Errorf("the change-base repository's state file %s holds %q, not base, none or unset", stateFile, state)
	}
	dir := filepath.Dir(stateFile)
	lines := func(name, separator string) ([]string, error) {
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read the change-base repository's %s: %w", name, err)
		}
		if len(text) == 0 {
			return nil, nil
		}
		return strings.Split(strings.TrimSuffix(string(text), separator), separator), nil
	}
	paths, err := lines("paths", "\n")
	if err != nil {
		return nil, err
	}
	var unread []string
	for _, store := range stores {
		for _, dir := range []string{store.dir, store.former} {
			if dir != "" && !slices.Contains(paths, dir+"/") {
				unread = append(unread, dir+"/")
			}
		}
	}
	if len(unread) > 0 {
		return nil, fmt.Errorf("the change-base repository reads %q at the base and not %s, a store's directory: name it in the paths of MODULE.bazel's envoy_migrations_base", paths, strings.Join(unread, ", "))
	}
	names, err := lines("names", "\n")
	if err != nil {
		return nil, fmt.Errorf("%w: name %s in the names of MODULE.bazel's envoy_migrations_base", err, forwardNames)
	}
	if !slices.Contains(names, forwardNames) {
		return nil, fmt.Errorf("the change-base repository lists the base's files named %q, not %s: name it in the names of MODULE.bazel's envoy_migrations_base", names, forwardNames)
	}
	named, err := lines("named", "\x00")
	if err != nil {
		return nil, err
	}
	return &changeBase{files: os.DirFS(filepath.Join(dir, "files")), named: named}, nil
}

func (b *changeBase) holds(dir string) bool {
	info, err := fs.Stat(b.files, dir)
	return err == nil && info.IsDir()
}

func (b *changeBase) read(dir string) (fstest.MapFS, error) {
	entries, err := fs.ReadDir(b.files, dir)
	if err != nil {
		return nil, fmt.Errorf("list the base's %s: %w", dir, err)
	}
	files := fstest.MapFS{}
	for _, entry := range entries {
		name := path.Join(dir, entry.Name())
		info, err := fs.Stat(b.files, name)
		if err != nil {
			return nil, fmt.Errorf("read the base's %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("read the base's %s: it is a %s, not a file", name, info.Mode().Type())
		}
		if strings.HasSuffix(entry.Name(), ".census.sql") {
			continue
		}
		data, err := fs.ReadFile(b.files, name)
		if err != nil {
			return nil, fmt.Errorf("read the base's %s: %w", name, err)
		}
		files[name] = &fstest.MapFile{Data: data, Mode: 0o644}
	}
	return files, nil
}

func checkStore(root string, base *changeBase, store, dir, former string, rule pgmigrate.EditRule) (*pgmigrate.EditCheck, error) {
	baseDir := dir
	if former != "" && !base.holds(dir) {
		baseDir = former
	}
	files, err := base.read(baseDir)
	if err != nil {
		return nil, err
	}
	baseSet, err := pgmigrate.Load(files, baseDir)
	if err != nil {
		return nil, fmt.Errorf("load the base's %s: %w", baseDir, err)
	}
	head, err := loadHead(root, dir)
	if err != nil {
		return nil, err
	}
	return pgmigrate.CheckEdits(store, rule, baseSet, head), nil
}

func newIn(root string, base *changeBase, dir, former string, others []string) (int, error) {
	for _, held := range []string{dir, former} {
		if held != "" && base.holds(held) {
			return -1, nil
		}
	}
	head, err := loadHead(root, dir)
	if err != nil {
		return 0, err
	}
	names := make(map[string]bool, len(head))
	for _, m := range head {
		names[path.Base(m.Name)] = true
	}
	for _, held := range base.named {
		if names[path.Base(held)] && !slices.Contains(others, path.Dir(held)) {
			return 0, fmt.Errorf("the base holds %s, a migration of this tree's %s at another path; name the directory it moved from as the store's former, so the set is compared from there", held, dir)
		}
	}
	return len(head), nil
}

func othersDirs(name string) []string {
	var dirs []string
	for _, store := range stores {
		if store.name == name {
			continue
		}
		dirs = append(dirs, store.dir)
		if store.former != "" {
			dirs = append(dirs, store.former)
		}
	}
	return dirs
}

func loadHead(root, dir string) ([]pgmigrate.Migration, error) {
	head, err := pgmigrate.Load(os.DirFS(root), dir)
	if err != nil {
		return nil, fmt.Errorf("load this tree's %s: %w", dir, err)
	}
	return head, nil
}

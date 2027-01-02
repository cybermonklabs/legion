package main

import (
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

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type migrationStore struct {
	name, dir, former string
	isNew             bool
	withdrawn         []pgmigrate.Withdrawn
}

var stores = []migrationStore{
	{name: "dispatch", dir: "packages/envoy/internal/dispatch/store/migrations", withdrawn: []pgmigrate.Withdrawn{
		{Version: 20270102062300, Identity: pgmigrate.Identity{Name: "20270102062300_agreements_old_places_cut.up.sql", Checksum: "87307647ed983a93c91ba6566e83d4b0de81c45ec18a8fa5fa8fa6877bd6c50d"}},
		{Version: 20270102062301, Identity: pgmigrate.Identity{Name: "20270102062301_drop_decision_keeps.up.sql", Checksum: "41132c70faaadf732966642b93c1b1fb8006fb936d18f13d73434e5717c85763"}},
		{Version: 20270102062302, Identity: pgmigrate.Identity{Name: "20270102062302_graph_tuples_old_agreements.up.sql", Checksum: "459ed0914f5c6cc207aeb32424e07e12abd02a6eebdb6174fa7f971915fe71cb"}},
	}},
	{name: "broker", dir: "packages/envoy/internal/cipher/store/migrations", former: "packages/envoy/internal/broker/store/migrations", withdrawn: []pgmigrate.Withdrawn{
		{Version: 78, Identity: pgmigrate.Identity{Name: "0078_numbered_oauth_uses.up.sql", Checksum: "03fb540c6917d00a0482f2f9bc50cc0ecf8d7dfa96ebd27f34c7a9ca3dba3dbf"}},
	}},
	{name: "events", dir: "packages/envoy/internal/dispatch/telemetry/schema", isNew: true},
	{name: "login", dir: "packages/envoy/internal/cipher/logindb/migrations", isNew: true},
}

const forwardNames = "*.up.sql"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("edited-migrations", flag.ContinueOnError)
	flags.SetOutput(stderr)
	stateFile := flags.String("base-state", "", "the state file of the change-base repository that holds the base's migrations")
	if err := flags.Parse(args); err != nil {
		return 2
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
	if base == nil {
		for _, store := range stores {
			head, err := loadHead(root, store.dir)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			fmt.Fprintf(stdout, "edited-migrations: %s: NO BASE: this run has no base (CI_COMPARISON_KIND=none), so none of this tree's %d migrations is compared\n", store.name, len(head))
		}
		fmt.Fprintln(stdout, "edited-migrations: no base: nothing compared")
		return 0
	}
	failed, dispatchRefused := false, false
	for _, store := range stores {
		if store.isNew {
			fresh, err := newIn(root, base, store.dir, store.former, othersDirs(store.name))
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			if fresh >= 0 {
				_, _ = fmt.Fprintf(stdout, "edited-migrations: %s: NEW: the base has no %s, so none of this tree's %d migrations is compared\n", store.name, store.dir, fresh)
				continue
			}
		}
		check, err := checkStore(root, base, store, stdout)
		if err != nil {
			fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
			return 2
		}
		check.Write(stdout)
		dispatchRefused = dispatchRefused || store.name == "dispatch" && len(check.Refusals) > 0
		failed = failed || len(check.Refusals) > 0 || check.Compared == 0
	}
	if failed {
		if dispatchRefused {
			fmt.Fprintln(stdout, "edited-migrations: for Dispatch's store, change a statement or a -- pgmigrate: line only where the migration has run on no deployed database, or has failed there, or has not run in production and a later migration restores each database that ran it, which a test shows; otherwise a later migration corrects it. An edit of comments alone needs only its replaces line. See \"Migration guardrails\" in packages/envoy/internal/dispatch/store/README.md")
		}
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
	lines := func(name string, separator string) ([]string, error) {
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

func checkStore(root string, base *changeBase, store migrationStore, stdout io.Writer) (*pgmigrate.EditCheck, error) {
	baseDir := store.dir
	if store.former != "" && !base.holds(store.dir) {
		baseDir = store.former
	}
	files, err := base.read(baseDir)
	if err != nil {
		return nil, err
	}
	head, err := loadHead(root, store.dir)
	if err != nil {
		return nil, err
	}
	renumbered := leaveOutRenumbered(files, head)
	baseSet, err := pgmigrate.Load(files, baseDir)
	if err != nil {
		return nil, fmt.Errorf("load the base's %s: %w", baseDir, err)
	}
	for _, name := range renumbered {
		_, _ = fmt.Fprintf(stdout, "edited-migrations: %s: NOT COMPARED: the base's %s, which shares its version with a file this head keeps; the file that keeps the version must be the one that merged first\n", store.name, name)
	}
	return pgmigrate.CheckEdits(store.name, baseSet, head, store.withdrawn...), nil
}

func leaveOutRenumbered(files fstest.MapFS, head []pgmigrate.Migration) []string {
	title := func(file string) string {
		_, after, _ := strings.Cut(file, "_")
		return after
	}
	ofVersion, inBase := map[string][]string{}, map[string]bool{}
	for name := range files {
		file := path.Base(name)
		inBase[file] = true
		if version, _, ok := strings.Cut(file, "_"); ok && strings.HasSuffix(name, ".up.sql") {
			ofVersion[version] = append(ofVersion[version], name)
		}
	}
	kept, added := make(map[string]bool, len(head)), map[string]bool{}
	for _, migration := range head {
		kept[migration.Name] = true
		if !inBase[migration.Name] {
			added[title(migration.Name)] = true
		}
	}
	var renumbered []string
	for _, names := range ofVersion {
		gone := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return kept[path.Base(name)] })
		if len(names)-len(gone) != 1 || slices.ContainsFunc(gone, func(name string) bool { return !added[title(path.Base(name))] }) {
			continue
		}
		for _, name := range gone {
			delete(files, name)
			delete(files, strings.TrimSuffix(name, ".up.sql")+".down.sql")
			renumbered = append(renumbered, path.Base(name))
		}
	}
	slices.Sort(renumbered)
	return renumbered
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
	for _, migration := range head {
		names[path.Base(migration.Name)] = true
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

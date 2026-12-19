package pgmigratetest

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

	"golang.org/x/mod/modfile"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The source a supersede fixture's builds read, the same in the base's tree and the candidate's.
// Each path is under packages/envoy.
const (
	// SupersedeStoreMigrations is where both trees hold Dispatch's migrations.
	SupersedeStoreMigrations = "internal/dispatch/store/migrations"
	// supersedeStorePackage is the store package whose Open, Migrate and MigrateThrough the
	// migration-only programs call.
	supersedeStorePackage = "internal/dispatch/store"
	// supersedeOldDriverPackage is the package of the old side's migration-only program, and
	// supersedeHeadDriverPackage the head's. No tree holds either: a build's overlay adds its one
	// file (supersedeDriverSource), and it imports the store of the tree it is built in and
	// nothing else of Dispatch.
	supersedeOldDriverPackage  = "cmd/dispatch-supersede-migrate-through"
	supersedeHeadDriverPackage = "cmd/dispatch-supersede-migrate"
)

// supersedeDriverSource is the migration-only program of a tree whose go.mod declares module, as
// its build's overlay adds it: no server, only that tree's own store over DATABASE_URL, so no
// release whose code reads what L makes has to start before L exists. The old side's (head false)
// takes one argument, the version store.Open and Store.MigrateThrough migrate through, the prefix
// an earlier release left. The head's takes none, and runs store.Open and Store.Migrate over every
// migration it embeds; or one, a version, which it migrates through with Store.MigrateThrough as
// the old side's does, with the head's own reader and migrations, for a database the candidate's
// own build migrated. Each prints one line naming what it did and exits 0, or names the failure,
// which the store words without the URL's password, on stderr and exits 1, or 2 for a wrong
// argument.
func supersedeDriverSource(module string, head bool) string {
	source := supersedeOldDriverSource
	if head {
		source = supersedeHeadDriverSource
	}
	return strings.ReplaceAll(source, "{{store}}", strconv.Quote(module+"/"+supersedeStorePackage))
}

const supersedeOldDriverSource = `// Command dispatch-supersede-migrate-through migrates DATABASE_URL through the version its one
// argument names, with the store of the tree it is built in, and starts nothing else
// (pgmigratetest.supersedeDriverSource writes it; a build's overlay adds it).
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"

	{{store}}
)

func main() { os.Exit(run()) }

func run() int {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: dispatch-supersede-migrate-through <version>")
		return 2
	}
	version, err := strconv.Atoi(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "version %q: %v\n", os.Args[1], err)
		return 2
	}
	ctx := context.Background()
	database, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "open the database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	if err := database.MigrateThrough(ctx, version); err != nil {
		fmt.Fprintf(os.Stderr, "migrate through %d: %v\n", version, err)
		return 1
	}
	fmt.Printf("migrated through %d\n", version)
	return 0
}
`

const supersedeHeadDriverSource = `// Command dispatch-supersede-migrate migrates DATABASE_URL with the store of the tree it is built
// in, and starts nothing else (pgmigratetest.supersedeDriverSource writes it; a build's overlay
// adds it). With no argument it applies every migration the store embeds; with one, a version, it
// applies the embedded migrations numbered that version or below alone.
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"

	{{store}}
)

func main() { os.Exit(run()) }

func run() int {
	if len(os.Args) > 2 {
		fmt.Fprintln(os.Stderr, "usage: dispatch-supersede-migrate [<version>]")
		return 2
	}
	through := len(os.Args) == 2
	version := 0
	if through {
		var err error
		if version, err = strconv.Atoi(os.Args[1]); err != nil {
			fmt.Fprintf(os.Stderr, "version %q: %v\n", os.Args[1], err)
			return 2
		}
	}
	ctx := context.Background()
	database, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "open the database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	if through {
		if err := database.MigrateThrough(ctx, version); err != nil {
			fmt.Fprintf(os.Stderr, "migrate through %d: %v\n", version, err)
			return 1
		}
		fmt.Printf("migrated through %d\n", version)
		return 0
	}
	if err := database.Migrate(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "migrate: %v\n", err)
		return 1
	}
	fmt.Println("migrated with every embedded migration")
	return 0
}
`

// SupersedeModulePath is the module path goMod, a go.mod's text, declares: the module a tree's
// driver imports its store from, read from that tree rather than taken as this one's.
func SupersedeModulePath(goMod []byte) (string, error) {
	file, err := modfile.Parse("go.mod", goMod, nil)
	if err != nil {
		return "", fmt.Errorf("parse the go.mod: %w", err)
	}
	if file.Module == nil || file.Module.Mod.Path == "" {
		return "", fmt.Errorf("the go.mod declares no module")
	}
	return file.Module.Mod.Path, nil
}

// checkSupersedeStoreAPI holds a store package, its non-test Go files by name, to what its
// migration-only program calls: the function Open and the method MigrateThrough of Store, and, for
// the head (head true), the method Migrate of Store too. It names each one missing, so a tree too
// old for the fixture is refused before any build, naming the function.
func checkSupersedeStoreAPI(files map[string][]byte, head bool) error {
	want := []string{"store.Open", "Store.MigrateThrough"}
	if head {
		want = append(want, "Store.Migrate")
	}
	found := map[string]bool{}
	fileSet := token.NewFileSet()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileSet, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse the store's %s: %w", name, err)
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if function.Recv == nil {
				found["store."+function.Name.Name] = true
				continue
			}
			receiver := function.Recv.List[0].Type
			if star, ok := receiver.(*ast.StarExpr); ok {
				receiver = star.X
			}
			if ident, ok := receiver.(*ast.Ident); ok {
				found[ident.Name+"."+function.Name.Name] = true
			}
		}
	}
	var missing []string
	for _, name := range want {
		if !found[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the store package %s holds no %s, which the migration-only program calls", supersedeStorePackage, strings.Join(missing, " and no "))
	}
	return nil
}

// SupersedeStoreFiles reads the non-test Go files of the store package of tree, a packages/envoy
// on disk, for checkSupersedeStoreAPI and SupersedeTree.Store.
func SupersedeStoreFiles(tree string) (map[string][]byte, error) {
	dir := filepath.Join(tree, filepath.FromSlash(supersedeStorePackage))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read the store package: %w", err)
	}
	files := map[string][]byte{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		text, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		files[entry.Name()] = text
	}
	return files, nil
}

// SupersedeMigrationFiles reads every file directly in dir of fsys, each by its name, as a
// migrations directory holds them: a directory inside it is refused.
func SupersedeMigrationFiles(fsys fs.FS, dir string) (map[string][]byte, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	files := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			return nil, fmt.Errorf("read %s: %s is a directory, which no migrations directory holds", dir, entry.Name())
		}
		text, err := fs.ReadFile(fsys, path.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", entry.Name(), err)
		}
		files[entry.Name()] = text
	}
	return files, nil
}

// ReadSupersedeTree reads tree, a packages/envoy on disk, as a selection reads one side
// (NewSupersedeFixture): its migrations (SupersedeMigrationFiles), its store package's non-test Go
// files (SupersedeStoreFiles) and the module its go.mod declares (SupersedeModulePath), which it
// sets in source. side names the tree in its errors, as "the candidate". It runs no git, so
// source's Commit and Dirty are the caller's, and it reads no side from a commit, as select reads
// the base.
func ReadSupersedeTree(side, tree string, source SupersedeSource) (SupersedeTree, error) {
	migrations, err := SupersedeMigrationFiles(os.DirFS(tree), SupersedeStoreMigrations)
	if err != nil {
		return SupersedeTree{}, fmt.Errorf("read %s's migrations: %w", side, err)
	}
	store, err := SupersedeStoreFiles(tree)
	if err != nil {
		return SupersedeTree{}, fmt.Errorf("%s: %w", side, err)
	}
	goMod, err := os.ReadFile(filepath.Join(tree, "go.mod"))
	if err != nil {
		return SupersedeTree{}, fmt.Errorf("read %s's go.mod: %w", side, err)
	}
	if source.Module, err = SupersedeModulePath(goMod); err != nil {
		return SupersedeTree{}, fmt.Errorf("%s's go.mod: %w", side, err)
	}
	return SupersedeTree{Source: source, Migrations: migrations, Store: store}, nil
}

// SupersedeMigrationsDigest is the SHA-256, in hex, over each file's name, length and bytes, in
// name order: the identity of a tree's migrations a fixture records, which any edit, addition or
// removal moves.
func SupersedeMigrationsDigest(files map[string][]byte) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(files[name]))
		h.Write(files[name])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SupersedeSharedDifferences names the head's forward files whose versions the base also holds
// but whose whole forward text differs, in name order, even when the files were renamed.
// Only forward text can become applied_checksum and make the base's unchanged reader refuse a
// fresh head database. Companion files still contribute to SupersedeMigrationsDigest.
func SupersedeSharedDifferences(base, head []pgmigrate.Migration) []string {
	byVersion := make(map[int]string, len(base))
	for _, migration := range base {
		byVersion[migration.Version] = migration.Checksum
	}
	var differ []string
	for _, migration := range head {
		if checksum, shared := byVersion[migration.Version]; shared && checksum != migration.Checksum {
			differ = append(differ, migration.Name)
		}
	}
	slices.Sort(differ)
	return differ
}

// ExtractSupersedeSource writes packages/envoy of commit, as git archive answers it in repository,
// under dir, a directory of the caller's own, and answers that packages/envoy: the base's own code,
// its own real migrations and the go.work it holds, if any, unchanged, so it builds as a module of
// its own (supersedeTreeEnv), as the server image builds it. The archive's own commit, from its
// global PAX header, is written to
// dir/COMMIT, outside that source tree, for Build's stamp and record. It names no working directory
// of the caller's: git runs in repository and tar in dir.
func ExtractSupersedeSource(repository, commit, dir string) (string, error) {
	archive := exec.Command("git", "archive", commit, "packages/envoy")
	archive.Dir = repository
	extract := exec.Command("tar", "-x", "-C", dir)
	extract.Dir = dir
	pipe, err := archive.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("read the tree of %s: %w", commit, err)
	}
	defer pipe.Close()
	// The archive's stdout is the pipe tar reads, so its own failure is read from its stderr alone.
	var problems strings.Builder
	archive.Stderr = &problems
	if err := archive.Start(); err != nil {
		return "", fmt.Errorf("read the tree of %s: %w", commit, err)
	}
	// Keep the bytes consumed to read git's commit header: tar still receives the exact archive.
	var prefix bytes.Buffer
	header, err := tar.NewReader(io.TeeReader(pipe, &prefix)).Next()
	if err != nil || header.Typeflag != tar.TypeXGlobalHeader || header.PAXRecords["comment"] == "" {
		_ = pipe.Close()
		_ = archive.Process.Kill()
		_ = archive.Wait()
		return "", fmt.Errorf("the archive of %s holds no commit header (%v): %s", commit, err, problems.String())
	}
	observed := header.PAXRecords["comment"]
	extract.Stdin = io.MultiReader(&prefix, pipe)
	if err := extract.Start(); err != nil {
		_ = pipe.Close()
		_ = archive.Process.Kill()
		_ = archive.Wait()
		return "", fmt.Errorf("extract the tree of %s: %w", commit, err)
	}
	extractErr := extract.Wait()
	_ = pipe.Close()
	archiveErr := archive.Wait()
	if archiveErr != nil {
		return "", fmt.Errorf("read the tree of %s: %w\n%s", commit, archiveErr, problems.String())
	}
	if extractErr != nil {
		return "", fmt.Errorf("extract the tree of %s: %w", commit, extractErr)
	}
	if err := os.WriteFile(filepath.Join(dir, "COMMIT"), []byte(observed+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("record the extracted source's commit: %w", err)
	}
	return filepath.Join(dir, "packages", "envoy"), nil
}

// supersedeSourceCommit reads an extracted archive's recorded COMMIT, or the HEAD of the selected
// checkout itself. An unrecorded archive below another checkout may not borrow that checkout's HEAD.
func supersedeSourceCommit(tree string) (string, error) {
	text, err := os.ReadFile(filepath.Join(tree, "..", "..", "COMMIT"))
	if errors.Is(err, fs.ErrNotExist) {
		root := filepath.Clean(filepath.Join(tree, "..", ".."))
		if _, rootErr := os.Lstat(filepath.Join(root, ".git")); rootErr != nil {
			return "", fmt.Errorf("the source tree %s has neither an extracted COMMIT nor a checkout at %s: %w", tree, root, rootErr)
		}
		head, err := SupersedeGit(tree, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil {
			return "", fmt.Errorf("read the source commit of %s: %w", tree, err)
		}
		text = []byte(head)
	} else if err != nil {
		return "", fmt.Errorf("read the extracted source's COMMIT: %w", err)
	}
	commit := strings.TrimSpace(string(text))
	if commit == "" {
		return "", fmt.Errorf("the source tree %s holds no commit identity", tree)
	}
	return commit, nil
}

// SupersedeGit runs git with args in dir and answers its standard output with the trailing
// newlines trimmed, or an error carrying its standard error. dir must be named: an empty dir is
// refused, so no call runs wherever the process stands
// (docs/testing/a-test-that-starts-jj-or-git-names-a-working-directory.md). It sets no
// environment and no deadline of its own: git inherits the process's environment, its GIT_*
// variables among them, which a test's own setup decides.
func SupersedeGit(dir string, args ...string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("git %s names no directory to run in", strings.Join(args, " "))
	}
	var stderr strings.Builder
	command := exec.Command("git", args...)
	command.Dir, command.Stderr = dir, &stderr
	out, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// ResolveSupersedeBase resolves base, a revision, in the checkout at root, and answers its full
// commit and HEAD's: the commit a candidate at HEAD lands onto, whose code a fixture's old side
// is. It refuses, naming base, a revision that names no commit the checkout holds, HEAD itself,
// whose code is the candidate's, and a commit that is not an ancestor of HEAD. It fetches
// nothing and reads no variable: where the revision comes from, and what its absence means, are
// the caller's.
func ResolveSupersedeBase(root, base string) (commit, head string, err error) {
	commit, err = SupersedeGit(root, "rev-parse", "--verify", "--quiet", base+"^{commit}")
	if err != nil {
		return "", "", fmt.Errorf("the base %s names no commit this checkout holds; fetch it first: %w", base, err)
	}
	if head, err = SupersedeGit(root, "rev-parse", "HEAD"); err != nil {
		return "", "", err
	}
	if commit == head {
		return "", "", fmt.Errorf("the base %s is HEAD itself, whose code is the candidate's: name the commit the candidate lands onto", base)
	}
	if _, err := SupersedeGit(root, "merge-base", "--is-ancestor", commit, head); err != nil {
		return "", "", fmt.Errorf("the base %s (%s) is not an ancestor of HEAD %s, so the candidate does not land onto it: %w", base, commit, head, err)
	}
	return commit, head, nil
}

// supersedeTreeEnv is the environment a build of tree, a packages/envoy, runs go in: environ with
// GOWORK naming tree's own go.work where tree holds one, as a tree from before the workspace moved
// to the repository root does, and GOWORK=off where it holds none, so go builds tree's module
// alone from its go.mod, which carries the workspace's replace lines for a build with no
// workspace. It answers an error unless go then reads tree as its one module, so no inherited
// setting builds another tree in its place.
func supersedeTreeEnv(tree string, environ []string) ([]string, error) {
	env := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool { return strings.HasPrefix(entry, "GOWORK=") })
	work := filepath.Join(tree, "go.work")
	if _, err := os.Stat(work); errors.Is(err, fs.ErrNotExist) {
		work = "off"
	} else if err != nil {
		return nil, fmt.Errorf("look for %s: %w", work, err)
	}
	env = append(env, "GOWORK="+work)
	list := exec.Command("go", "list", "-m", "-f", "{{.Dir}}")
	list.Dir, list.Env = tree, env
	var stderr bytes.Buffer
	list.Stderr = &stderr
	out, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("list the modules a build of %s reads: %w: %s", tree, err, strings.TrimSpace(stderr.String()))
	}
	if modules := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); len(modules) != 1 || filepath.Clean(modules[0]) != filepath.Clean(tree) {
		return nil, fmt.Errorf("a build of %s would read the modules %q, not that tree alone", tree, modules)
	}
	return env, nil
}

// WriteSupersedeOverlay writes fixture additions without an inherited candidate overlay.
// Old-source builds use it unchanged; candidate builds use WriteSupersedeCandidateOverlay.
func WriteSupersedeOverlay(scratch string, add map[string]string) (string, error) {
	return writeSupersedeOverlay(scratch, add, "")
}

// WriteSupersedeCandidateOverlay composes ENVOY_TEST_GO_OVERLAY with the fixture's additions.
// A fixture file must be absent on disk and in the inherited overlay, so a candidate control
// cannot replace the fixture's migrations or generated driver.
func WriteSupersedeCandidateOverlay(scratch string, add map[string]string) (string, error) {
	return writeSupersedeOverlay(scratch, add, os.Getenv("ENVOY_TEST_GO_OVERLAY"))
}

func writeSupersedeOverlay(scratch string, add map[string]string, prior string) (string, error) {
	overlay := struct{ Replace map[string]string }{Replace: make(map[string]string, len(add))}
	if prior != "" {
		text, err := os.ReadFile(prior)
		if err == nil {
			err = json.Unmarshal(text, &overlay)
		}
		if err != nil {
			return "", fmt.Errorf("read ENVOY_TEST_GO_OVERLAY %s: %w", prior, err)
		}
		if overlay.Replace == nil {
			overlay.Replace = make(map[string]string, len(add))
		}
	}
	for i, target := range slices.Sorted(maps.Keys(add)) {
		if !filepath.IsAbs(target) {
			return "", fmt.Errorf("the overlay's path %s is not absolute", target)
		}
		if _, replaced := overlay.Replace[target]; replaced {
			return "", fmt.Errorf("ENVOY_TEST_GO_OVERLAY replaces the fixture's %s", target)
		}
		if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("the overlay would replace %s, which exists on disk (%v): it may only add files", target, err)
		}
		file := filepath.Join(scratch, strconv.Itoa(i)+"_"+filepath.Base(target))
		if err := os.WriteFile(file, []byte(add[target]), 0o644); err != nil {
			return "", fmt.Errorf("write the overlay's %s: %w", filepath.Base(target), err)
		}
		overlay.Replace[target] = file
	}
	// The overlay holds only a map of strings, so Marshal cannot fail.
	text, _ := json.Marshal(overlay)
	file := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(file, text, 0o644); err != nil {
		return "", fmt.Errorf("write the overlay: %w", err)
	}
	return file, nil
}

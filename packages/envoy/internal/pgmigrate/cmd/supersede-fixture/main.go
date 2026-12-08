// Command supersede-fixture selects, builds, prepares and checks the supersede fixture that CI's
// two-build suites run the release holding a superseded migration L on: one database prepared in
// a history that skips L, the old releases and the head booted on it, and one verdict. It is the
// head's own program, built from the candidate's checkout, and it holds no SQL, order or case of
// its own: each step is pgmigratetest's (SupersedeFixture, PrepareSupersedeWitness, Observe,
// Finalize), which the Go suites call directly.
//
//	go build -o supersede-fixture ./internal/pgmigrate/cmd/supersede-fixture
//	supersede-fixture select   --base <commit> [--supersedes-version <N>] --out <manifest.json>
//	supersede-fixture stage    --manifest <manifest.json> --variant <variant> --into <migrations dir>
//	supersede-fixture build    --manifest <manifest.json> --out <dir> [--variant <variant>] [--assets <ordinary build dir>]
//	supersede-fixture verify   --manifest <manifest.json> --variant <variant> --dir <variant dir>
//	supersede-fixture prepare  --manifest <manifest.json> --history <before-l|from-empty> --builds <dir> --witness <witness.json>
//	supersede-fixture probe    --manifest <manifest.json> --witness <witness.json> --release <landed|plain|head> --url <base URL>
//	supersede-fixture finalize --manifest <manifest.json> --witness <witness.json>
//
// select runs in a checkout of the candidate, from any directory in it, before anything is staged
// or built. It reads the base's migrations, store and go.mod with git, the candidate's from disk,
// and writes the manifest (pgmigratetest.SupersedeFixture's JSON) to a new file, and to stdout. No
// --supersedes-version selects the synthetic pair; a given one, 0 among them, selects that real N
// alone, from internal/pgmigrate/pgmigratetest/supersede_cases/<N>.json, and a refusal never falls
// back to the synthetic pair. The base must be an ancestor of HEAD and not HEAD.
//
// stage writes the synthetic files a variant holds into a migrations directory the caller names,
// such as CI's own checkout's internal/dispatch/store/migrations before the Go test binary and the
// browser server compile (variant head): it creates each file it holds that is absent, accepts
// one already there with the same text, and refuses, writing nothing, one there with other text,
// a synthetic file the variant does not hold, and a real migration at or above the fixture's
// versions. It deletes nothing. A real pair stages nothing.
//
// build makes each variant the pair builds (pgmigratetest.SupersedeFixture.BuiltVariants), or the
// one --variant names, each in <dir>/<variant>, which must be absent or empty or hold that
// variant's complete build. A complete base build is reused; head-driver always runs go build
// again so dirty candidate source is current. old-driver and head-driver each hold supersede-migrate;
// landed and plain hold envoy-dispatch stamped with the source's own commit, beside the web app,
// dispatch.js, pmdoc/ and text/ copied from --assets, the
// ordinary build of the base (packages/envoy/scripts/build-dispatch-build.sh --commit <base> --out
// <dir>), whose COMMIT must name the base, and its own source-derived COMMIT. A real pair's landed
// is that ordinary build itself, copied whole. Each variant's directory ends with its record,
// SUPERSEDE_FIXTURE.json, written
// last: a directory without one, as an ordinary build's, is no fixture build. The base's code is
// taken with git archive into a directory of this run's own under TMPDIR and removed after.
// verify holds one variant's directory to its record and to the manifest.
//
// prepare, probe and finalize work on the empty database SUPERSEDE_FIXTURE_DATABASE_URL names,
// which is never read from a flag or printed: no error names its password. prepare prepares it in
// the history with the migration-only programs of --builds (<dir>/old-driver and
// <dir>/head-driver, each verified first), so no application starts before N is installed, checks
// it and writes the witness to a new file. probe observes one release booted on that database at
// --url: its /healthz commit, for landed each of the case's probes, then the rows again; a request
// carries SUPERSEDE_FIXTURE_TOKEN, where it is set, as a bearer token, which is never printed.
// The caller boots the releases in the history's order, probing each while it serves: over
// before-l the release holding L first, over from-empty the head first, and the head again last.
// finalize, which the caller must run once the last release has booted, is the verdict.
// Browser preparation passes --loopback-only, which applies the server's native pgx-parsed
// database fence, including every fallback host, before any connection or migration-only program.
// Other isolated test callers may still prepare a remote database without that flag.
//
// Every machine-read answer is one JSON value on stdout: the manifest, the staging, the build
// records, the record, the witness; every log line goes to stderr. It exits 0 when the step is
// done and every check of the witness passed; 3 when prepare or probe recorded a check that failed,
// which is evidence: the caller boots the next release and runs finalize, which then fails; 1 when
// a selection, a staging, a build or a verification is refused, the database cannot be prepared,
// or finalize finds a failed check; and 2 for a wrong command line.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/gitfs"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/programfile"
)

// The environment the database steps read.
const (
	// databaseVariable names the database prepare, probe and finalize work on.
	databaseVariable = "SUPERSEDE_FIXTURE_DATABASE_URL"
	// tokenVariable names the bearer token probe's requests carry, where it is set.
	tokenVariable = "SUPERSEDE_FIXTURE_TOKEN"
)

// The paths under the repository's root the command reads.
const (
	envoyDir = "packages/envoy"
	casesDir = "internal/pgmigrate/pgmigratetest/supersede_cases"
)

// The exit codes.
const (
	exitDone     = 0
	exitFailed   = 1
	exitUsage    = 2
	exitEvidence = 3
)

// usageError is a wrong command line.
type usageError struct{ error }

// evidenceError is a step done whose witness holds a failed check.
type evidenceError struct{ error }

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	commands := map[string]func([]string, io.Writer, io.Writer) error{
		"select": selectFixture, "stage": stage, "build": build, "verify": verify,
		"prepare": prepare, "probe": probe, "finalize": finalize,
	}
	if len(args) == 0 || commands[args[0]] == nil {
		fmt.Fprintln(stderr, "usage: supersede-fixture select|stage|build|verify|prepare|probe|finalize [flags] (go doc ./internal/pgmigrate/cmd/supersede-fixture)")
		return exitUsage
	}
	err := commands[args[0]](args[1:], stdout, stderr)
	var usage usageError
	var evidence evidenceError
	switch {
	case err == nil:
		return exitDone
	case errors.As(err, &usage):
		if usage.error != nil {
			fmt.Fprintf(stderr, "supersede-fixture %s: %v\n", args[0], usage.error)
		}
		return exitUsage
	case errors.As(err, &evidence):
		fmt.Fprintf(stderr, "supersede-fixture %s: %v\n", args[0], evidence.error)
		return exitEvidence
	default:
		fmt.Fprintf(stderr, "supersede-fixture %s: %v\n", args[0], err)
		return exitFailed
	}
}

// absolute makes each path given, one set to something, absolute against the working directory
// the command was started in, before any child runs in a directory of its own.
func absolute(paths ...*string) error {
	for _, path := range paths {
		if *path == "" {
			continue
		}
		resolved, err := filepath.Abs(*path)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", *path, err)
		}
		*path = resolved
	}
	return nil
}

// parse parses args into flags, each named in required set to something.
func parse(flags *flag.FlagSet, args []string, stderr io.Writer, required ...string) error {
	flags.SetOutput(stderr)
	if err := flags.Parse(args); err != nil {
		return usageError{}
	}
	if flags.NArg() != 0 {
		return usageError{fmt.Errorf("it takes no argument but its flags, and was given %q", flags.Args())}
	}
	for _, name := range required {
		if strings.TrimSpace(flags.Lookup(name).Value.String()) == "" {
			return usageError{fmt.Errorf("--%s is required", name)}
		}
	}
	return nil
}

func selectFixture(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("select", flag.ContinueOnError)
	base := flags.String("base", "", "the commit the candidate lands onto, whose code is the old side")
	out := flags.String("out", "", "the new file the manifest is written to")
	var version *int
	flags.Func("supersedes-version", "the version of the candidate's real superseding migration N; omit it for the synthetic pair", func(value string) error {
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("%q is no migration version: omit the flag to select the synthetic pair", value)
		}
		version = &n
		return nil
	})
	if err := parse(flags, args, stderr, "base", "out"); err != nil {
		return err
	}
	root, err := git("", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("find the candidate's checkout: %w", err)
	}
	commit, err := git(root, "rev-parse", "--verify", "--quiet", *base+"^{commit}")
	if err != nil {
		return fmt.Errorf("the base %s names no commit this checkout holds; fetch it first: %w", *base, err)
	}
	head, err := git(root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if commit == head {
		return fmt.Errorf("the base %s is HEAD itself, whose code is the candidate's: name the commit the candidate lands onto", *base)
	}
	if _, err := git(root, "merge-base", "--is-ancestor", commit, head); err != nil {
		return fmt.Errorf("the base %s (%s) is not an ancestor of HEAD %s, so the candidate does not land onto it: %w", *base, commit, head, err)
	}
	baseTree, err := gitTree(root, commit)
	if err != nil {
		return err
	}
	candidateTree, err := diskTree(root, head)
	if err != nil {
		return err
	}
	fixture, err := pgmigratetest.NewSupersedeFixture(baseTree, candidateTree, version, os.DirFS(filepath.Join(root, envoyDir, casesDir)))
	if err != nil {
		return err
	}
	text, err := fixture.Encode()
	if err != nil {
		return err
	}
	if err := writeNew(*out, text); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "supersede-fixture select: the %s pair %s superseding %s, before version %d, base %s, candidate %s (dirty %t), case %s sha256:%s, fixture %s\n",
		fixture.Pair, fixture.Superseding.Name, fixture.Landed.Name, fixture.BeforeVersion, fixture.Base.Commit, fixture.Candidate.Commit, fixture.Candidate.Dirty,
		fixture.CaseFile.Source, fixture.CaseFile.Checksum, fixture.ID)
	_, err = stdout.Write(text)
	return err
}

// gitTree is the base's side as commit holds it: its migrations, its store's non-test Go files and
// its go.mod's module, read with git.
func gitTree(root, commit string) (pgmigratetest.SupersedeTree, error) {
	dir := envoyDir + "/" + pgmigratetest.SupersedeStoreMigrations
	files, err := gitfs.Read(root, commit, dir)
	if err != nil {
		return pgmigratetest.SupersedeTree{}, fmt.Errorf("read the base's migrations: %w", err)
	}
	migrations := map[string][]byte{}
	for name, file := range files {
		migrations[filepath.Base(name)] = file.Data
	}
	store := map[string][]byte{}
	storeDir := envoyDir + "/internal/dispatch/store"
	listing, err := git(root, "ls-tree", "-z", commit+":"+storeDir)
	if err != nil {
		return pgmigratetest.SupersedeTree{}, fmt.Errorf("list the base's store package: %w", err)
	}
	for _, entry := range strings.Split(strings.TrimRight(listing, "\x00"), "\x00") {
		meta, name, _ := strings.Cut(entry, "\t")
		if !strings.Contains(meta, " blob ") || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		text, err := git(root, "cat-file", "blob", commit+":"+storeDir+"/"+name)
		if err != nil {
			return pgmigratetest.SupersedeTree{}, fmt.Errorf("read the base's store %s: %w", name, err)
		}
		store[name] = []byte(text)
	}
	goMod, err := git(root, "cat-file", "blob", commit+":"+envoyDir+"/go.mod")
	if err != nil {
		return pgmigratetest.SupersedeTree{}, fmt.Errorf("read the base's go.mod: %w", err)
	}
	module, err := pgmigratetest.SupersedeModulePath([]byte(goMod))
	if err != nil {
		return pgmigratetest.SupersedeTree{}, fmt.Errorf("the base's go.mod: %w", err)
	}
	return pgmigratetest.SupersedeTree{Source: pgmigratetest.SupersedeSource{Commit: commit, Module: module}, Migrations: migrations, Store: store}, nil
}

// diskTree is the candidate's side as the checkout holds it on disk at HEAD, head.
func diskTree(root, head string) (pgmigratetest.SupersedeTree, error) {
	tree := filepath.Join(root, envoyDir)
	migrations, err := pgmigratetest.SupersedeMigrationFiles(os.DirFS(tree), pgmigratetest.SupersedeStoreMigrations)
	if err != nil {
		return pgmigratetest.SupersedeTree{}, fmt.Errorf("read the candidate's migrations: %w", err)
	}
	store, err := pgmigratetest.SupersedeStoreFiles(tree)
	if err != nil {
		return pgmigratetest.SupersedeTree{}, fmt.Errorf("the candidate: %w", err)
	}
	goMod, err := os.ReadFile(filepath.Join(tree, "go.mod"))
	if err != nil {
		return pgmigratetest.SupersedeTree{}, fmt.Errorf("read the candidate's go.mod: %w", err)
	}
	module, err := pgmigratetest.SupersedeModulePath(goMod)
	if err != nil {
		return pgmigratetest.SupersedeTree{}, fmt.Errorf("the candidate's go.mod: %w", err)
	}
	status, err := git(root, "status", "--porcelain", "--", envoyDir)
	if err != nil {
		return pgmigratetest.SupersedeTree{}, err
	}
	return pgmigratetest.SupersedeTree{
		Source:     pgmigratetest.SupersedeSource{Commit: head, Module: module, Dirty: status != ""},
		Migrations: migrations, Store: store,
	}, nil
}

func stage(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("stage", flag.ContinueOnError)
	manifest := flags.String("manifest", "", "the fixture's manifest")
	variant := flags.String("variant", "", "the variant whose synthetic files are staged: head, head-driver, landed, old-driver or plain")
	into := flags.String("into", "", "the migrations directory the files are written into")
	if err := parse(flags, args, stderr, "manifest", "variant", "into"); err != nil {
		return err
	}
	f, err := readFixture(*manifest)
	if err != nil {
		return err
	}
	if f.Pair != pgmigratetest.SupersedeSynthetic {
		return fmt.Errorf("a real pair stages no file: its migrations are the trees' own")
	}
	held, err := f.Files(*variant)
	if err != nil {
		return err
	}
	present, err := pgmigratetest.SupersedeMigrationFiles(os.DirFS(*into), ".")
	if err != nil {
		return fmt.Errorf("read the directory to stage into: %w", err)
	}
	type staged struct {
		Name     string `json:"name"`
		Checksum string `json:"checksum"`
		State    string `json:"state"`
	}
	var answer []staged
	result := fstest.MapFS{}
	for name, text := range present {
		result["migrations/"+name] = &fstest.MapFile{Data: text}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Synthetic)) {
		text, there := present[name]
		want, holds := held[name]
		switch {
		case !holds && there:
			return fmt.Errorf("%s holds the synthetic file %s, which the %s variant does not hold: stage into a directory of the variant's own", *into, name, *variant)
		case !holds:
		case there && string(text) != want:
			return fmt.Errorf("%s holds %s with other text than the fixture's: it writes over no file", *into, name)
		case there:
			answer = append(answer, staged{name, pgmigrate.Checksum(text), "present"})
		default:
			answer = append(answer, staged{name, pgmigrate.Checksum([]byte(want)), "written"})
			result["migrations/"+name] = &fstest.MapFile{Data: []byte(want)}
		}
	}
	set, err := pgmigrate.Load(result, "migrations")
	if err != nil {
		return fmt.Errorf("the migrations of %s with the %s variant's files would be refused: %w", *into, *variant, err)
	}
	for _, migration := range set {
		if _, synthetic := f.Synthetic[migration.Name]; !synthetic && migration.Version >= f.BeforeVersion {
			return fmt.Errorf("%s holds the real migration %s, at or above the fixture's first version %d: select the fixture again over this tree", *into, migration.Name, f.BeforeVersion)
		}
	}
	for _, file := range answer {
		if file.State != "written" {
			continue
		}
		if err := writeNew(filepath.Join(*into, file.Name), []byte(held[file.Name])); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "supersede-fixture stage: wrote %s (sha256:%s) into %s\n", file.Name, file.Checksum, *into)
	}
	return writeJSON(stdout, map[string]any{"fixture": f.ID, "variant": *variant, "into": *into, "files": answer})
}

func build(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("build", flag.ContinueOnError)
	manifest := flags.String("manifest", "", "the fixture's manifest")
	out := flags.String("out", "", "the directory each variant is built in, as <out>/<variant>")
	only := flags.String("variant", "", "the one variant to build; every variant of the pair where omitted")
	assets := flags.String("assets", "", "the base's ordinary build (build-dispatch-build.sh --commit <base>), which landed and plain copy their web app, dispatch.js, pmdoc and text from")
	if err := parse(flags, args, stderr, "manifest", "out"); err != nil {
		return err
	}
	// go build runs in the tree it builds, so each path it writes to or reads is the caller's
	// made absolute first.
	if err := absolute(out, assets); err != nil {
		return err
	}
	f, err := readFixture(*manifest)
	if err != nil {
		return err
	}
	variants := f.BuiltVariants()
	if *only != "" {
		if !slices.Contains(variants, *only) {
			return usageError{fmt.Errorf("the %s fixture builds no variant %q: it builds %s", f.Pair, *only, strings.Join(variants, ", "))}
		}
		variants = []string{*only}
	}
	root, err := git("", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("find the candidate's checkout: %w", err)
	}
	scratch, err := os.MkdirTemp("", "supersede-fixture-build-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(scratch); err != nil {
			fmt.Fprintf(stderr, "supersede-fixture build: remove %s: %v\n", scratch, err)
		}
	}()
	var baseTree string
	var records []pgmigratetest.SupersedeBuildRecord
	for _, variant := range variants {
		dir := filepath.Join(*out, variant)
		rebuild := false
		if record, err := f.VerifyBuild(dir, variant); err == nil {
			if variant != pgmigratetest.SupersedeHeadDriver {
				fmt.Fprintf(stderr, "supersede-fixture build: %s already holds the %s build %s; it stays as it is\n", dir, variant, record.Identity)
				records = append(records, record)
				continue
			}
			// A candidate commit does not identify dirty Go source. Let Go's own dependency
			// cache decide what must compile again, and publish a complete record only after it.
			if err := os.Remove(filepath.Join(dir, pgmigratetest.SupersedeBuildRecordName)); err != nil {
				return err
			}
			rebuild = true
		}
		if entries, err := os.ReadDir(dir); !rebuild && err == nil && len(entries) > 0 {
			return fmt.Errorf("%s is not empty and holds no complete %s build of this fixture: remove it, or give an empty directory", dir, variant)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		started := time.Now()
		server := variant == pgmigratetest.SupersedeLanded || variant == pgmigratetest.SupersedePlain
		var commit string
		if server {
			commit, err = copyAssets(f, *assets, dir, f.Pair == pgmigratetest.SupersedeReal)
			if err != nil {
				return fmt.Errorf("the %s build: %w", variant, err)
			}
		}
		if !(server && f.Pair == pgmigratetest.SupersedeReal) {
			tree := filepath.Join(root, envoyDir)
			if variant != pgmigratetest.SupersedeHeadDriver {
				if baseTree == "" {
					extract := filepath.Join(scratch, "base")
					if err := os.Mkdir(extract, 0o755); err != nil {
						return err
					}
					if baseTree, err = pgmigratetest.ExtractSupersedeSource(root, f.Base.Commit, extract); err != nil {
						return err
					}
					fmt.Fprintf(stderr, "supersede-fixture build: the base's code: git archive %s packages/envoy, extracted unchanged into %s in %s\n", f.Base.Commit, baseTree, time.Since(started).Round(time.Millisecond))
				}
				tree = baseTree
			}
			own := filepath.Join(scratch, variant)
			if err := os.Mkdir(own, 0o755); err != nil {
				return err
			}
			plan, err := f.Build(variant, tree, own)
			if err != nil {
				return err
			}
			commit = plan.Commit
			command := exec.Command("go", append(append([]string{"build", "-o", filepath.Join(dir, plan.Binary)}, plan.Flags...), plan.Target)...)
			command.Dir, command.Env, command.Stdout, command.Stderr = plan.Dir, plan.Env, stderr, stderr
			fmt.Fprintf(stderr, "supersede-fixture build: %s: go build %s in %s\n", variant, plan.Target, plan.Dir)
			if err := command.Run(); err != nil {
				return fmt.Errorf("the %s build: go build %s in %s: %w", variant, plan.Target, plan.Dir, err)
			}
		}
		if server {
			if err := writeNew(filepath.Join(dir, "COMMIT"), []byte(commit+"\n")); err != nil {
				return err
			}
		}
		record, err := f.NewBuildRecord(variant, commit, started)
		if err != nil {
			return err
		}
		if err := pgmigratetest.WriteSupersedeBuildRecord(dir, record); err != nil {
			return err
		}
		if record, err = f.VerifyBuild(dir, variant); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "supersede-fixture build: build time: %s (%s of %s, holding %v) took %.1fs into %s\n",
			variant, record.Identity, record.Commit, record.Holds, record.Seconds, dir)
		records = append(records, record)
	}
	return writeJSON(stdout, records)
}

// assetParts are what landed and plain copy of the base's ordinary build, each a file or a
// directory a two-build suite reads beside the server.
var assetParts = []string{"web", "dispatch.js", "pmdoc", "text"}

// copyAssets copies assetParts of assets, the base's ordinary build, into dir, and, where whole,
// its envoy-dispatch too, a real pair's landed being that build itself. It answers that ordinary
// build's own commit for the copied binary's record.
func copyAssets(f pgmigratetest.SupersedeFixture, assets, dir string, whole bool) (string, error) {
	if assets == "" {
		return "", usageError{fmt.Errorf("--assets is required: the server variants take the web app, dispatch.js, pmdoc and text of the base's ordinary build")}
	}
	commit, err := os.ReadFile(filepath.Join(assets, "COMMIT"))
	if err != nil {
		return "", fmt.Errorf("%s is no complete ordinary build: read its COMMIT: %w", assets, err)
	}
	observed := strings.TrimSpace(string(commit))
	if observed != f.Base.Commit {
		return "", fmt.Errorf("%s is the ordinary build of %s, not of the base %s", assets, observed, f.Base.Commit)
	}
	parts := assetParts
	if whole {
		parts = append(slices.Clone(parts), "envoy-dispatch")
	}
	// The ordinary build holds every part a server variant must (pgmigratetest.SupersedeServerParts);
	// VerifyBuild holds the variant's own directory to them once it is built.
	for _, required := range pgmigratetest.SupersedeServerParts {
		if _, err := os.Stat(filepath.Join(assets, strings.TrimSuffix(required, "/"))); err != nil {
			return "", fmt.Errorf("%s is no complete ordinary build: %w", assets, err)
		}
	}
	for _, part := range parts {
		from := filepath.Join(assets, part)
		err := filepath.WalkDir(from, func(at string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(assets, at)
			if err != nil {
				return err
			}
			to := filepath.Join(dir, relative)
			info, err := entry.Info()
			if err != nil {
				return err
			}
			switch {
			case entry.IsDir():
				return os.Mkdir(to, 0o755)
			case !info.Mode().IsRegular():
				return fmt.Errorf("%s is no regular file, which an ordinary build's parts are", at)
			}
			file, err := os.Open(at)
			if err != nil {
				return err
			}
			defer file.Close()
			return programfile.Write(to, os.O_EXCL, info.Mode().Perm(), file)
		})
		if err != nil {
			return "", fmt.Errorf("copy %s of the ordinary build: %w", part, err)
		}
	}
	return observed, nil
}

func verify(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	manifest := flags.String("manifest", "", "the fixture's manifest")
	variant := flags.String("variant", "", "the variant the directory holds")
	dir := flags.String("dir", "", "the variant's directory")
	if err := parse(flags, args, stderr, "manifest", "variant", "dir"); err != nil {
		return err
	}
	f, err := readFixture(*manifest)
	if err != nil {
		return err
	}
	record, err := f.VerifyBuild(*dir, *variant)
	if err != nil {
		return err
	}
	return writeJSON(stdout, record)
}

func prepare(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("prepare", flag.ContinueOnError)
	manifest := flags.String("manifest", "", "the fixture's manifest")
	history := flags.String("history", "", "before-l or from-empty")
	builds := flags.String("builds", "", "the directory build wrote the variants into, holding old-driver and head-driver")
	witnessPath := flags.String("witness", "", "the new file the witness is written to")
	loopbackOnly := flags.Bool("loopback-only", false, "require the browser's native loopback database fence before preparation")
	if err := parse(flags, args, stderr, "manifest", "history", "builds", "witness"); err != nil {
		return err
	}
	// Each migration-only program runs in its own directory, so its path is the caller's made
	// absolute first.
	if err := absolute(builds); err != nil {
		return err
	}
	f, err := readFixture(*manifest)
	if err != nil {
		return err
	}
	if _, err := f.History(*history); err != nil {
		return err
	}
	if _, err := os.Lstat(*witnessPath); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the witness %s exists already (%v): give a new path, one for each database", *witnessPath, err)
	}
	driver := func(variant string) (string, error) {
		dir := filepath.Join(*builds, variant)
		if _, err := f.VerifyBuild(dir, variant); err != nil {
			return "", err
		}
		return filepath.Join(dir, "supersede-migrate"), nil
	}
	head, err := driver(pgmigratetest.SupersedeHeadDriver)
	if err != nil {
		return err
	}
	var old string
	if *history == pgmigratetest.SupersedeBeforeL && f.BeforeVersion > 0 {
		if old, err = driver(pgmigratetest.SupersedeOldDriver); err != nil {
			return err
		}
	}
	ctx := context.Background()
	url, conn, err := connect(ctx, *loopbackOnly)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	steps := pgmigratetest.SupersedeSteps{
		Through: func(ctx context.Context, version int) error {
			return runDriver(ctx, stderr, "the base "+f.Base.Commit+"'s migration-only program", old, url, strconv.Itoa(version))
		},
		Head: func(ctx context.Context) error {
			return runDriver(ctx, stderr, "the candidate "+f.Candidate.Commit+"'s migration-only program", head, url)
		},
		Exec: func(ctx context.Context, statement string) error {
			_, err := conn.Exec(ctx, statement)
			return err
		},
	}
	w, err := pgmigratetest.PrepareSupersedeWitness(ctx, f, *history, steps, conn)
	if err != nil {
		return err
	}
	text, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	if err := writeNew(*witnessPath, append(text, '\n')); err != nil {
		return err
	}
	return answerWitness(stdout, stderr, "prepare", f, w)
}

func probe(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("probe", flag.ContinueOnError)
	manifest := flags.String("manifest", "", "the fixture's manifest")
	witnessPath := flags.String("witness", "", "the witness prepare wrote, which probe adds its observation to")
	release := flags.String("release", "", "landed, plain or head: the release serving at --url")
	address := flags.String("url", "", "the base URL of the release serving on the database")
	if err := parse(flags, args, stderr, "manifest", "witness", "release", "url"); err != nil {
		return err
	}
	f, w, err := readWitness(*manifest, *witnessPath)
	if err != nil {
		return err
	}
	ctx := context.Background()
	_, conn, err := connect(ctx, false)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	header := http.Header{}
	if token := os.Getenv(tokenVariable); token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	if err := w.Observe(ctx, f, conn, *release, client, *address, header); err != nil {
		return err
	}
	if err := rewrite(*witnessPath, w); err != nil {
		return err
	}
	return answerWitness(stdout, stderr, "probe", f, w)
}

func finalize(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("finalize", flag.ContinueOnError)
	manifest := flags.String("manifest", "", "the fixture's manifest")
	witnessPath := flags.String("witness", "", "the witness prepare wrote and probe added to")
	if err := parse(flags, args, stderr, "manifest", "witness"); err != nil {
		return err
	}
	f, w, err := readWitness(*manifest, *witnessPath)
	if err != nil {
		return err
	}
	ctx := context.Background()
	_, conn, err := connect(ctx, false)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	verdict := w.Finalize(ctx, f, conn)
	if err := rewrite(*witnessPath, w); err != nil {
		return err
	}
	if err := writeJSON(stdout, w); err != nil {
		return err
	}
	if verdict != nil {
		return verdict
	}
	fmt.Fprintf(stderr, "supersede-fixture finalize: the %s pair %s, history %s: every one of %d checks passed over %d observed releases\n",
		f.Pair, f.Superseding.Name, w.History, len(w.Checks), len(w.Observations))
	return nil
}

// answerWitness writes w to stdout and each failed check to stderr, and answers evidenceError
// where any check failed.
func answerWitness(stdout, stderr io.Writer, step string, f pgmigratetest.SupersedeFixture, w *pgmigratetest.SupersedeWitness) error {
	if err := writeJSON(stdout, w); err != nil {
		return err
	}
	failures := w.Failures()
	for _, failure := range failures {
		fmt.Fprintf(stderr, "supersede-fixture %s: %s %s: %s: %s: FAILED: %s\n", step, f.Pair, w.History, failure.Step, failure.Check, failure.Detail)
	}
	if len(failures) > 0 {
		return evidenceError{fmt.Errorf("the witness of %s's %s history holds %d failed checks: boot the next release, then finalize, which fails", f.Superseding.Name, w.History, len(failures))}
	}
	fmt.Fprintf(stderr, "supersede-fixture %s: %s %s: every one of %d checks passed\n", step, f.Pair, w.History, len(w.Checks))
	return nil
}

// connect opens one connection to the database databaseVariable names, answering its URL for the
// migration-only programs. Browser preparation checks the native loopback fence before connecting
// and uses that same checked configuration. No error names the URL's password (pgdsn).
func connect(ctx context.Context, loopbackOnly bool) (string, *pgx.Conn, error) {
	url := os.Getenv(databaseVariable)
	if url == "" {
		return "", nil, fmt.Errorf("%s names no database: set it to the empty database the fixture is prepared in", databaseVariable)
	}
	var config *pgx.ConnConfig
	var err error
	if loopbackOnly {
		config, err = pgdsn.LoopbackConfig(databaseVariable, url)
		if err != nil {
			return "", nil, fmt.Errorf("browser preparation requires a loopback database: %w", err)
		}
	} else {
		if err := pgdsn.Refusal(databaseVariable, url); err != nil {
			return "", nil, err
		}
		config, err = pgx.ParseConfig(url)
		if err != nil {
			return "", nil, pgdsn.ConnectError(databaseVariable, url, err)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return "", nil, pgdsn.ConnectError(databaseVariable, url, err)
	}
	return url, conn, nil
}

// runDriver runs a migration-only program over url, with arguments, its environment DATABASE_URL
// alone, and logs the line it printed.
func runDriver(ctx context.Context, stderr io.Writer, what, binary, url string, arguments ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, binary, arguments...)
	command.Dir, command.Env = filepath.Dir(binary), []string{"DATABASE_URL=" + url}
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	started := time.Now()
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s %v: %w: %s", what, arguments, err, strings.TrimSpace(output.String()))
	}
	fmt.Fprintf(stderr, "supersede-fixture prepare: %s %v: %s (%s)\n", what, arguments, strings.TrimSpace(output.String()), time.Since(started).Round(time.Millisecond))
	return nil
}

func readFixture(path string) (pgmigratetest.SupersedeFixture, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return pgmigratetest.SupersedeFixture{}, fmt.Errorf("read the manifest: %w", err)
	}
	return pgmigratetest.ReadSupersedeFixture(text)
}

func readWitness(manifest, path string) (pgmigratetest.SupersedeFixture, *pgmigratetest.SupersedeWitness, error) {
	f, err := readFixture(manifest)
	if err != nil {
		return pgmigratetest.SupersedeFixture{}, nil, err
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return pgmigratetest.SupersedeFixture{}, nil, fmt.Errorf("read the witness: %w", err)
	}
	w, err := pgmigratetest.ReadSupersedeWitness(text)
	return f, w, err
}

// rewrite writes w over the witness at path, through a file of its own renamed into place.
func rewrite(path string, w *pgmigratetest.SupersedeWitness) error {
	text, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	part := path + ".part"
	if err := os.WriteFile(part, append(text, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(part, path)
}

// writeNew writes text to path, a file that must not exist yet.
func writeNew(path string, text []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if _, err := file.Write(text); err != nil {
		_ = file.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	return file.Close()
}

func writeJSON(w io.Writer, value any) error {
	text, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.Write(append(text, '\n'))
	return err
}

// git runs git with args in dir (the working directory where empty) and answers its trimmed
// standard output, or an error carrying its standard error.
func git(dir string, args ...string) (string, error) {
	var stderr bytes.Buffer
	command := exec.Command("git", args...)
	command.Dir = dir
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}

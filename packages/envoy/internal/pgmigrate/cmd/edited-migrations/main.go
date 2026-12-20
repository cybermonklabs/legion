// Command edited-migrations is the check before merge that a change edits no migration a database
// may already have run in a way such a database refuses: for each store, Dispatch's, the broker's
// and Legion's event store in ClickHouse, it compares every forward migration file the base commit
// holds with this tree's file
// of the same version (pgmigrate.CheckEdits). A head file that differs from the base's must begin
// its replaces lines with the base's, in the base's order, then one naming the base file itself,
// each line the same file name and checksum: its first line is then the base's first identity
// (the base file itself, where the base declares none), and it accepts every identity and text
// the base's file is or names. A base file whose version the head has no file for is refused.
//
// Each store is compared under its own rule (pgmigrate.EditRule). Dispatch's takes the statement
// rule, which also refuses, before it reads those replaces lines, a head file that changes a
// statement of the base's file, token for token as Postgres reads it, or one of its -- pgmigrate:
// directive lines, compared whole and byte for byte, or the line it stands on, whatever replaces
// lines it holds: a database that applied the base's text keeps what that text made, while a
// fresh database applies this tree's, so such a change is written as a new migration. An edit of
// a comment or of the space between tokens that leaves every directive line as it is, on the same
// line, passes with its replaces lines. The broker's and the event store's take the replaces rule,
// which refuses what the replaces lines above refuse and nothing more: the statement rule reads
// Postgres's tokens, and the event store's files are ClickHouse's SQL.
//
// It also holds each change to the order rule (pgmigrate.CheckOrder): a migration a change adds
// must sort above every migration landed before it, or a database that ran the landed one applies
// the added one after it while a fresh database applies it first, and the two apply the set in two
// orders. The refusal names the newest landed migration, the added one, and the git mv that gives
// each migration the change adds a fresh version, keeping their order.
//
// Where the run's commits land one by one, which the test leg marks with MIGRATIONS_LAND=entries
// (.github/scripts/ci-leg.sh says on which runs), the order rule judges each first-parent entry of
// base..HEAD on its own, against the base and every entry below it, which is the order they land
// in: two pull requests that each sort above the base's newest but land out of order against each
// other pass alone and are refused there. With MIGRATIONS_LAND=whole or unset (a pull request's
// merge commit, a branch dispatch, a person's run) the run is one change, the working tree against
// the base; any other value exits 2, so a misspelt mode cannot read as one change. The order rule
// reads file names alone, so it fetches no blob of a commit.
//
//	go build -o edited-migrations ./internal/pgmigrate/cmd/edited-migrations && ./edited-migrations --base <commit>
//	CI_COMPARISON_KIND=none ./edited-migrations
//
// The base is the commit edited-migrations-base.sh picks: the first parent of a pull request's
// test merge, the merge base with main for a merge group or a branch dispatch, or the bypass
// run's migration-base. The command reads the base's files with git, so CI fetches that commit.
// It exits 0 when every store compared at least one file, refused none and the order rule refused
// none, 1 when a file or an order was refused or a store compared nothing, and 2 when the check
// could not be taken. A store marked new may
// be missing from a base that comes from before it existed: the command says so and compares
// nothing for it, and the order rule still judges what the change adds to it. Built and run, as
// above, it keeps those codes; `go run` reports every failure as exit 1.
//
// With the no-base fact CI_COMPARISON_KIND=none no migration can be compared
// and none is invented: it loads this tree's set of each store, as a comparison does, prints that
// the store has no base to compare with and exits 0, or 2 where a set does not load. Each refusal
// of the fact exits 2, and so does a blank --base without the fact, as ever.
package main

import (
	"bytes"
	"cmp"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/gitfs"
)

// store is one migration set the check compares, a directory of the repository, with the rule its
// landed migrations are held to (pgmigrate.EditRule). former is the directory the set had before
// it moved, which a base commit from before the move holds it under; "" for a store that never
// moved. isNew marks a store a base from before it existed lacks: the event store's, whose
// migrations ClickHouse runs, and whose history no fill writes again, so an edit of a file it
// applied is refused here before a deployment refuses it.
type store struct {
	name, dir, former string
	rule              pgmigrate.EditRule
	isNew             bool
}

// stores are the migration sets the check compares. The bypass check's workflow
// (.github/workflows/main-bypass-check.yaml) lists the same directories for part 22 of its rules C
// and D, and its harness's git stub matches that list: a store added here goes in both, or a
// squash that adds a migration to it counts as tested.
var stores = []store{
	{"dispatch", "packages/envoy/internal/dispatch/store/migrations", "", pgmigrate.StatementRule, false},
	{"broker", "packages/envoy/internal/cipher/store/migrations", "packages/envoy/internal/broker/store/migrations", pgmigrate.ReplacesRule, false},
	{"events", "packages/envoy/internal/dispatch/telemetry/schema", "", pgmigrate.ReplacesRule, true},
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("edited-migrations", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "the commit the change is merged onto")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	comparison, comparisonSet := os.LookupEnv("CI_COMPARISON_KIND")
	baseGiven := false
	flags.Visit(func(f *flag.Flag) { baseGiven = baseGiven || f.Name == "base" })
	switch {
	case comparisonSet && comparison != "none":
		fmt.Fprintf(stderr, "edited-migrations: CI_COMPARISON_KIND is %q: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND\n", comparison)
		return 2
	case comparisonSet && baseGiven:
		fmt.Fprintf(stderr, "edited-migrations: --base %q names a base, and CI_COMPARISON_KIND=none says this run has none\n", *base)
		return 2
	case flags.NArg() != 0 || (!comparisonSet && strings.TrimSpace(*base) == ""):
		fmt.Fprintln(stderr, "usage: edited-migrations --base <commit>, or CI_COMPARISON_KIND=none edited-migrations")
		return 2
	}
	// The switch refused every value of a set CI_COMPARISON_KIND but none.
	noBase := comparisonSet
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: find the repository: %v\n", err)
		return 2
	}
	repository := strings.TrimSpace(string(root))
	land := os.Getenv("MIGRATIONS_LAND")
	if land != "" && land != "whole" && land != "entries" {
		fmt.Fprintf(stderr, "edited-migrations: MIGRATIONS_LAND is %q: a run whose commits land one by one passes entries, and any other run whole or nothing\n", land)
		return 2
	}
	if noBase {
		for _, store := range stores {
			head, err := loadHead(repository, store.dir)
			if err != nil {
				fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
				return 2
			}
			fmt.Fprintf(stdout, "edited-migrations: %s: NO BASE: this run has no base (CI_COMPARISON_KIND=none), so none of this tree's %d migrations is compared\n", store.name, len(head))
		}
		fmt.Fprintln(stdout, "edited-migrations: no base: nothing compared")
		return 0
	}
	steps, err := orderSteps(repository, *base, land == "entries")
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: %v\n", err)
		return 2
	}
	fresh := time.Now()
	failed := false
	for _, s := range stores {
		refused, err := checkEditsOf(repository, *base, s, stdout)
		if err != nil {
			fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", s.name, err)
			return 2
		}
		failed = failed || refused
		orders, err := checkOrder(repository, *base, s, steps, fresh)
		if err != nil {
			fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", s.name, err)
			return 2
		}
		for _, order := range orders {
			order.Write(stdout)
			failed = failed || order.Failed()
		}
	}
	if failed {
		fmt.Fprintln(stdout, "edited-migrations: NOT OK")
		return 1
	}
	fmt.Fprintln(stdout, "edited-migrations: ok")
	return 0
}

// checkEditsOf holds the store's landed migrations to its edit rule (checkStore) and writes the
// check to stdout, or, for a store marked new that the base lacks, says so and compares nothing.
// It answers whether the check failed: a file refused, or nothing compared.
func checkEditsOf(repository, base string, s store, stdout io.Writer) (bool, error) {
	head, err := loadHead(repository, s.dir)
	if err != nil {
		return false, err
	}
	if s.isNew {
		added, err := newIn(repository, base, s.dir, s.former, othersDirs(s.name), head)
		if err != nil {
			return false, err
		}
		if added >= 0 {
			_, _ = fmt.Fprintf(stdout, "edited-migrations: %s: NEW: the base has no %s, so none of this tree's %d migrations is compared\n", s.name, s.dir, added)
			return false, nil
		}
	}
	check, err := checkStore(repository, base, s.name, s.dir, s.former, s.rule, head)
	if err != nil {
		return false, err
	}
	check.Write(stdout)
	return check.Compared == 0 || len(check.Refusals) > 0, nil
}

// orderStep is one change the order rule judges: its revision ("" for the working tree), its
// parents beyond the first where it merges several members in one commit, and its name in the
// check's lines.
type orderStep struct {
	after   string
	members []string
	change  string
}

// orderSteps lists the changes the order rule judges. Unless the run checks a merged range
// (split), that is one change, the working tree against base: a pull request's merge commit, or a
// branch whose own commits need not land one by one, since a branch can add a migration in one
// commit and rename it in the next, or merge a main that landed one. A run that splits lists the
// entries of base..HEAD along the first parent, oldest first, the last with the working tree's
// edits: each entry landed, or lands, as a change of its own, in that order. An entry with more
// than two parents, a train's octopus merge, also names its members, the parents after the first,
// since the train lands each of them on its own. A merged range with no entry, where HEAD is base,
// is the one change too. The entries, their parents and their subjects come from rev-list, which
// no log.showSignature setting writes a signature's lines into.
func orderSteps(repository, base string, split bool) ([]orderStep, error) {
	whole := []orderStep{{change: "this change"}}
	if !split {
		return whole, nil
	}
	out, err := git("-C", repository, "rev-list", "--first-parent", "--reverse", "--no-commit-header", "--format=%H%x1f%P%x1f%s", "--end-of-options", base+"..HEAD")
	if err != nil {
		return nil, fmt.Errorf("list the entries of %s..HEAD: %w", base, err)
	}
	if len(out) == 0 {
		return whole, nil
	}
	entries := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	steps := make([]orderStep, 0, len(entries))
	for i, entry := range entries {
		fields := strings.SplitN(entry, "\x1f", 3)
		if len(fields) != 3 {
			return nil, fmt.Errorf("list the entries of %s..HEAD: rev-list answered %q", base, entry)
		}
		step := orderStep{after: fields[0], change: "entry " + fields[0] + " (" + strings.TrimSpace(fields[2]) + ")"}
		if parents := strings.Fields(fields[1]); len(parents) > 2 {
			step.members = parents[1:]
		}
		if i == len(entries)-1 {
			step.after = ""
		}
		steps = append(steps, step)
	}
	return steps, nil
}

// checkOrder holds each of steps to the order rule (pgmigrate.CheckOrder) for the store s, against
// every migration the base and the steps below it hold: one a step below deletes stays landed,
// since a database that ran it before that step has still run it, and a train's merge of main
// lands nothing main had not landed at the base. A step that merges several members in one commit
// is also held to adding migrations from one member at most (OrderCheck.HoldMembers). A refused
// step lands again only after the rest of the range, so its rename offers versions above every
// version of the range it does not add itself, and above those an earlier refusal of the run
// offered: authors who each run their rename never meet on one version, nor on one a later entry
// lands. Each set is read from file names alone: a commit's from its tree (listed), the working
// tree's from its directory.
func checkOrder(repository, base string, s store, steps []orderStep, fresh time.Time) ([]*pgmigrate.OrderCheck, error) {
	landed, err := listed(repository, base, s.dir, s.former)
	if err != nil {
		return nil, err
	}
	sets := make([][]pgmigrate.Listed, len(steps))
	inRange := make(map[int]bool)
	for _, migration := range landed {
		inRange[migration.Version] = true
	}
	for i, step := range steps {
		if step.after == "" {
			sets[i], err = listedInTree(repository, s.dir)
		} else {
			sets[i], err = listed(repository, step.after, s.dir, s.former)
		}
		if err != nil {
			return nil, err
		}
		for _, migration := range sets[i] {
			inRange[migration.Version] = true
		}
	}
	checks := make([]*pgmigrate.OrderCheck, 0, len(steps))
	offered := 0
	for i, step := range steps {
		set := sets[i]
		held := make(map[int]bool, len(landed))
		for _, migration := range landed {
			held[migration.Version] = true
		}
		adds := make(map[int]bool)
		for _, migration := range set {
			if !held[migration.Version] {
				adds[migration.Version] = true
			}
		}
		above := offered
		for version := range inRange {
			if !adds[version] && version > above {
				above = version
			}
		}
		check := pgmigrate.CheckOrder(s.name, step.change, s.dir, landed, set, fresh, above)
		offered = max(offered, check.Offered)
		if len(step.members) > 0 {
			members := make([][]pgmigrate.Listed, len(step.members))
			for i, member := range step.members {
				if members[i], err = listed(repository, member, s.dir, s.former); err != nil {
					return nil, err
				}
			}
			check.HoldMembers(step.members, members)
		}
		checks = append(checks, check)
		// landed first, so the stable sort and the compaction keep the file that landed a version
		// first.
		landed = slices.Concat(landed, set)
		slices.SortStableFunc(landed, func(a, b pgmigrate.Listed) int { return cmp.Compare(a.Version, b.Version) })
		landed = slices.CompactFunc(landed, func(a, b pgmigrate.Listed) bool { return a.Version == b.Version })
	}
	return checks, nil
}

// setAt is the directory rev holds the store's set under, dir or, where rev holds only that,
// former, with the names it holds there (gitfs.Names); "" and no name where rev holds neither, as
// a commit from before the store existed. A tree rev cannot read is an error, never a set it holds
// nowhere.
func setAt(repository, rev, dir, former string) (string, []string, error) {
	for _, held := range []string{dir, former} {
		if held == "" {
			continue
		}
		names, ok, err := gitfs.Names(repository, rev, held)
		if err != nil {
			return "", nil, err
		}
		if ok {
			return held, names, nil
		}
	}
	return "", nil, nil
}

// listed is the forward migrations of the store's set as rev holds it (setAt), read from the names
// git lists (pgmigrate.Named): the order rule reads versions alone, so no file's text is fetched.
func listed(repository, rev, dir, former string) ([]pgmigrate.Listed, error) {
	_, names, err := setAt(repository, rev, dir, former)
	if err != nil {
		return nil, err
	}
	set, err := pgmigrate.Named(names)
	if err != nil {
		return nil, fmt.Errorf("read the migrations of %s at %s: %w", dir, rev, err)
	}
	return set, nil
}

// listedInTree is the forward migrations of dir as the working tree holds it, read from its names
// as listed reads a commit's.
func listedInTree(repository, dir string) ([]pgmigrate.Listed, error) {
	entries, err := os.ReadDir(filepath.Join(repository, filepath.FromSlash(dir)))
	if err != nil {
		return nil, fmt.Errorf("list this tree's %s: %w", dir, err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	set, err := pgmigrate.Named(names)
	if err != nil {
		return nil, fmt.Errorf("read this tree's migrations of %s: %w", dir, err)
	}
	return set, nil
}

// checkStore loads the base's set of dir, every file of dir as the base commit holds it
// (gitfs.Read), with pgmigrate.Load, and compares it with head, this tree's set (loadHead), under
// the store's rule. A base that has no dir but has former, the store's directory before it moved,
// holds the set there. Historical census companions are left out before Load reads the base,
// since they are no longer valid migration files.
func checkStore(repository, base, store, dir, former string, rule pgmigrate.EditRule, head []pgmigrate.Migration) (*pgmigrate.EditCheck, error) {
	baseDir, _, err := setAt(repository, base, dir, former)
	if err != nil {
		return nil, err
	}
	if baseDir == "" {
		// Read names the missing directory in its refusal.
		baseDir = dir
	}
	files, err := gitfs.Read(repository, base, baseDir)
	if err != nil {
		return nil, err
	}
	for name := range files {
		if strings.HasSuffix(name, ".census.sql") {
			delete(files, name)
		}
	}
	// Load names each migration by its file name alone, so the set read under former is the one a
	// base that holds it under dir gives.
	baseSet, err := pgmigrate.Load(files, baseDir)
	if err != nil {
		return nil, fmt.Errorf("load the base's %s: %w", baseDir, err)
	}
	return pgmigrate.CheckEdits(store, rule, baseSet, head), nil
}

// newIn answers how many migrations head, this tree's set of dir, holds when the base holds no
// part of that set: no dir, no former, and none of the set's file names at any path outside
// others, the directories of the other stores, whose files are their own sets. It answers -1 when
// the base holds dir or former, which checkStore compares, and an error naming the path where the
// base holds a file of the set under another directory: a moved set is compared from where it
// was, which its store's former names, so a move that left former out is refused rather than
// passed as new.
func newIn(repository, base, dir, former string, others []string, head []pgmigrate.Migration) (int, error) {
	held, _, err := setAt(repository, base, dir, former)
	if err != nil {
		return 0, err
	}
	if held != "" {
		return -1, nil
	}
	names := make(map[string]bool, len(head))
	for _, migration := range head {
		names[path.Base(migration.Name)] = true
	}
	listing, err := git("-C", repository, "ls-tree", "-r", "-z", "--name-only", base)
	if err != nil {
		return 0, fmt.Errorf("list the base %s: %w", base, err)
	}
	for _, held := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		if names[path.Base(held)] && !slices.Contains(others, path.Dir(held)) {
			return 0, fmt.Errorf("the base holds %s, a migration of this tree's %s at another path; name the directory it moved from as the store's former, so the set is compared from there", held, dir)
		}
	}
	return len(head), nil
}

// othersDirs are the directories, and the former directories, of every store but name.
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

// loadHead loads this tree's set of dir, as the repository's working tree holds it, with
// pgmigrate.Load.
func loadHead(repository, dir string) ([]pgmigrate.Migration, error) {
	head, err := pgmigrate.Load(os.DirFS(repository), dir)
	if err != nil {
		return nil, fmt.Errorf("load this tree's %s: %w", dir, err)
	}
	return head, nil
}

// git runs git with args and answers its standard output, or an error carrying its standard error.
func git(args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

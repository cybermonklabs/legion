package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// errNothingCompared is the proof's failure over a set that holds no baseline.
var errNothingCompared = errors.New("the set holds no baseline, so nothing was compared")

// headSet is the set a proof holds its baselines to, as its runner reads it, and the migration of
// a store over it.
type headSet struct {
	migrations []pgmigrate.Migration
	migrate    func(ctx context.Context, opened *store.Store) error
}

// embeddedHead is this binary's embedded set, as Migrate applies it, and Migrate.
func embeddedHead() (headSet, error) {
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		return headSet{}, fmt.Errorf("the embedded set: %w", err)
	}
	return headSet{migrations: migrations, migrate: func(ctx context.Context, opened *store.Store) error { return opened.Migrate(ctx) }}, nil
}

// runProve is `baseline prove` over args, holding head's baselines to their pinned commits: the
// history of each, then the upgrade from the newest one's release. It exits 0 where every check
// holds, 1 on a finding or a set that holds no baseline, and 2 where it has no answer.
func runProve(args []string, stdout, stderr io.Writer, head func() (headSet, error)) int {
	flags := flag.NewFlagSet("baseline prove", flag.ContinueOnError)
	server := flags.String("database-url", "", "the URL of the Postgres server to make the proof's databases on (required)")
	repo := flags.String("repo", "", "a checkout of this repository whose main holds each commit the baselines pin (required)")
	if !parseFlags(flags, args, stderr) {
		return exitNoAnswer
	}
	switch {
	case flags.NArg() > 0:
		// The arguments are not printed: a URL given without its flag would be one of them.
		_, _ = fmt.Fprintf(stderr, "prove: it takes no argument but its flags, and was given %d\n", flags.NArg())
		return exitNoAnswer
	case *server == "" || *repo == "":
		_, _ = fmt.Fprintf(stderr, "prove: %s and --repo are required\n", urlFlag)
		return exitNoAnswer
	}
	if _, err := serverOf(*server); err != nil {
		_, _ = fmt.Fprintf(stderr, "prove: no answer: %v\n", err)
		return exitNoAnswer
	}
	set, err := head()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "prove: no answer: %v\n", err)
		return exitNoAnswer
	}
	scratch, err := os.MkdirTemp("", "baseline-prove-*")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "prove: no answer: %v\n", err)
		return exitNoAnswer
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	ctx := context.Background()
	p := &proof{log: stdout, server: *server, repo: *repo, head: set, scratch: scratch}
	baselines, err := p.baselines(ctx)
	if errors.Is(err, errNothingCompared) {
		_, _ = fmt.Fprintf(stdout, "prove: FAILED: %v\n", err)
		return exitFinding
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "prove: no answer: %v\n", err)
		return exitNoAnswer
	}
	var findings []finding
	for _, baseline := range baselines {
		found, err := p.history(ctx, baseline)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "prove: no answer: the history of %s: %v\n", baseline.Name, err)
			return exitNoAnswer
		}
		findings = append(findings, found...)
	}
	found, err := p.upgrade(ctx, baselines[len(baselines)-1])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "prove: no answer: the upgrade: %v\n", err)
		return exitNoAnswer
	}
	if findings = append(findings, found...); len(findings) > 0 {
		_, _ = fmt.Fprintln(stdout, "prove: FAILED")
		return exitFinding
	}
	_, _ = fmt.Fprintln(stdout, "prove: every check holds")
	return exitDone
}

// proof proves the baselines of head on the server, from the commits of the checkout repo the
// baselines pin, in scratch, a directory it may fill, logging to log.
type proof struct {
	log     io.Writer
	server  string
	repo    string
	head    headSet
	scratch string
	sources map[string]sourceBuild
}

// baselines is each baseline of the head's set, in version order, once main holds each one's
// source commit and the newest one's release: the inputs of every check. It fails with
// errNothingCompared where the set holds none.
func (p *proof) baselines(ctx context.Context) ([]pgmigrate.Migration, error) {
	var baselines []pgmigrate.Migration
	for _, m := range p.head.migrations {
		if m.Baseline != nil {
			baselines = append(baselines, m)
		}
	}
	if len(baselines) == 0 {
		return nil, errNothingCompared
	}
	for _, baseline := range baselines {
		if err := onMain(ctx, p.repo, baseline.Baseline.From); err != nil {
			return nil, fmt.Errorf("the source commit of %s: %w", baseline.Name, err)
		}
	}
	newest := baselines[len(baselines)-1]
	if err := onMain(ctx, p.repo, newest.Baseline.Release); err != nil {
		return nil, fmt.Errorf("the release of %s: %w", newest.Name, err)
	}
	return baselines, nil
}

type sourceBuild struct {
	driver  string
	applied map[int]string
}

func (p *proof) sourceBuild(ctx context.Context, commit string) (sourceBuild, error) {
	if built, ok := p.sources[commit]; ok {
		return built, nil
	}
	began := time.Now()
	driver, err := buildSourceDriver(ctx, p.repo, commit, filepath.Join(p.scratch, "source-driver-"+commit))
	if err != nil {
		return sourceBuild{}, err
	}
	applied, err := driverAppliedTexts(ctx, driver)
	if err != nil {
		return sourceBuild{}, err
	}
	if p.sources == nil {
		p.sources = map[string]sourceBuild{}
	}
	built := sourceBuild{driver: driver, applied: applied}
	p.sources[commit] = built
	_, _ = fmt.Fprintf(p.log, "prove: built the source driver of %s and read %d applied texts in %s\n", commit, len(applied), time.Since(began).Round(time.Millisecond))
	return built, nil
}

func applySourceTexts(set []pgmigrate.Migration, applied map[int]string) error {
	if len(applied) != len(set) {
		return fmt.Errorf("the source runner reports %d applied texts for %d migration files", len(applied), len(set))
	}
	for _, m := range set {
		if _, ok := applied[m.Version]; !ok {
			return fmt.Errorf("the source runner reports no applied text for version %d (%s)", m.Version, m.Name)
		}
	}
	return pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{Versions: applied})
}

func (p *proof) sourceSet(ctx context.Context, commit, dir string) (fs.FS, []pgmigrate.Migration, error) {
	files, err := archivedSet(ctx, p.repo, commit, dir)
	if err != nil {
		return nil, nil, err
	}
	set, err := pgmigrate.Load(files, "migrations")
	if err != nil {
		return nil, nil, fmt.Errorf("the set of %s: %w", commit, err)
	}
	built, err := p.sourceBuild(ctx, commit)
	if err != nil {
		return nil, nil, err
	}
	if err := applySourceTexts(set, built.applied); err != nil {
		return nil, nil, fmt.Errorf("the set of %s: %w", commit, err)
	}
	return files, set, nil
}

// build builds the driver of commit in dir, logging how long it took.
func (p *proof) build(ctx context.Context, commit, dir string) (string, error) {
	began := time.Now()
	driver, err := buildDriver(ctx, p.repo, commit, dir)
	if err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(p.log, "prove: built the driver of %s in %s\n", commit, time.Since(began).Round(time.Millisecond))
	return driver, nil
}

// database makes an empty database, whose drop the returned function makes.
func (p *proof) database(ctx context.Context) (scratchDatabase, func(), error) {
	database, err := createDatabase(ctx, p.server, "baseline_prove")
	if err != nil {
		return scratchDatabase{}, nil, err
	}
	return database, func() {
		if err := database.drop(ctx, p.server); err != nil {
			_, _ = fmt.Fprintf(p.log, "prove: %v\n", err)
		}
	}, nil
}

// drive migrates database with the driver at driver, logging how long it took under label.
func (p *proof) drive(ctx context.Context, driver string, database scratchDatabase, label string) error {
	began := time.Now()
	if err := runDriver(ctx, driver, database.url); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	_, _ = fmt.Fprintf(p.log, "prove: %s migrated in %s\n", label, time.Since(began).Round(time.Millisecond))
	return nil
}

// migrate opens a store on database and migrates it with migrate, logging how long it took under
// label, and answers the migration's error; a store it cannot open is an error of its own.
func (p *proof) migrate(ctx context.Context, database scratchDatabase, label string, migrate func(context.Context, *store.Store) error) (migrated, err error) {
	opened, err := store.Open(ctx, database.url)
	if err != nil {
		return nil, fmt.Errorf("%s: open a store: %w", label, err)
	}
	defer opened.Pool.Close()
	began := time.Now()
	if migrated = migrate(ctx, opened); migrated != nil {
		_, _ = fmt.Fprintf(p.log, "prove: %s FAILED to migrate after %s: %v\n", label, time.Since(began).Round(time.Millisecond), migrated)
		return migrated, nil
	}
	_, _ = fmt.Fprintf(p.log, "prove: %s migrated in %s\n", label, time.Since(began).Round(time.Millisecond))
	return nil, nil
}

// history is the history half of baseline: A1 and A2, empty databases its source commit's runner
// migrated, against B, an empty database this binary's runner migrated over that commit's files
// and the baseline with the source driver's explicit texts (store.Store.MigrateSetWithAppliedTexts),
// compared by compareHistory. Its error is a proof it could not make; its findings, a proof that
// fails.
func (p *proof) history(ctx context.Context, baseline pgmigrate.Migration) ([]finding, error) {
	from := baseline.Baseline.From
	_, _ = fmt.Fprintf(p.log, "prove: the history of %s, cut from %s\n", baseline.Name, from)
	dir := filepath.Join(p.scratch, "history-"+strconv.Itoa(baseline.Version))
	files, source, err := p.sourceSet(ctx, from, filepath.Join(dir, "source"))
	if err != nil {
		return nil, err
	}
	built := p.sources[from]
	driver := built.driver
	var urls [2]string
	for i, label := range []string{"A1", "A2"} {
		database, drop, err := p.database(ctx)
		if err != nil {
			return nil, err
		}
		defer drop()
		if err := p.drive(ctx, driver, database, label+", by the runner of "+from); err != nil {
			return nil, err
		}
		urls[i] = database.url
	}
	if err := os.WriteFile(filepath.Join(dir, "source", "migrations", baseline.Name), []byte(baseline.SQL), 0o644); err != nil {
		return nil, fmt.Errorf("add %s to the set of %s: %w", baseline.Name, from, err)
	}
	b, drop, err := p.database(ctx)
	if err != nil {
		return nil, err
	}
	defer drop()
	bMigrated, err := p.migrate(ctx, b, "B, by this binary's runner over the set of "+from+" and "+baseline.Name, func(ctx context.Context, opened *store.Store) error {
		return opened.MigrateSetWithAppliedTexts(ctx, files, built.applied)
	})
	if err != nil {
		return nil, err
	}
	findings := compareHistory(ctx, p.log, urls[0], urls[1], b.url, bMigrated, source, baseline)
	p.report("the history of "+baseline.Name, historyChecks, findings)
	return findings, nil
}

// upgrade is the upgrade half of newest, the newest baseline: C, an empty database its release's
// runner migrated, whose version table it reads then (C0), then this binary's migration of C,
// against two empty databases this binary migrated, compared by compareUpgrade.
func (p *proof) upgrade(ctx context.Context, newest pgmigrate.Migration) ([]finding, error) {
	release := newest.Baseline.Release
	_, _ = fmt.Fprintf(p.log, "prove: the upgrade from %s, the release of %s\n", release, newest.Name)
	dir := filepath.Join(p.scratch, "upgrade")
	_, source, err := p.sourceSet(ctx, newest.Baseline.From, filepath.Join(dir, "source"))
	if err != nil {
		return nil, err
	}
	driver, err := p.build(ctx, release, filepath.Join(dir, "driver"))
	if err != nil {
		return nil, err
	}
	c, drop, err := p.database(ctx)
	if err != nil {
		return nil, err
	}
	defer drop()
	if err := p.drive(ctx, driver, c, "C, by the runner of "+release); err != nil {
		return nil, err
	}
	c0, err := readVersionRows(ctx, c.url, nil)
	if err != nil {
		return nil, fmt.Errorf("read C0, C's schema_migrations: %w", err)
	}
	_, _ = fmt.Fprintf(p.log, "prove: C0 records %d versions\n", len(c0.versions))
	cMigrated, err := p.migrate(ctx, c, "C, by this binary's runner", p.head.migrate)
	if err != nil {
		return nil, err
	}
	var fresh [2]string
	for i, label := range []string{"the first fresh database", "the second fresh database"} {
		database, drop, err := p.database(ctx)
		if err != nil {
			return nil, err
		}
		defer drop()
		migrated, err := p.migrate(ctx, database, label+", by this binary's runner", p.head.migrate)
		if err != nil {
			return nil, err
		}
		if migrated != nil {
			findings := []finding{{"migration", fmt.Sprintf("this binary's migration of an empty database failed: %v", migrated)}}
			p.report("the upgrade from "+release, upgradeChecks, findings)
			return findings, nil
		}
		fresh[i] = database.url
	}
	findings := compareUpgrade(ctx, p.log, c.url, c0, cMigrated, fresh[0], fresh[1], source, newest, p.head.migrations)
	p.report("the upgrade from "+release, upgradeChecks, findings)
	return findings, nil
}

// The checks of each half, in the order its verdicts print.
var (
	historyChecks = []string{"coverage", "migration", "varying", "kind", "assertion", "rows", "schema", "extensions", "indexes", "sequences", "versions"}
	upgradeChecks = []string{"coverage", "plan", "migration", "versions", "varying", "kind", "assertion", "rows", "schema", "extensions", "indexes", "sequences", "pending"}
)

// report prints the verdict of each of checks over findings, the checks of the half named half:
// ok, or each of its findings. A failed migration, or columns that vary in more than cells, stops
// the comparison, so each check after it did not run.
func (p *proof) report(half string, checks []string, findings []finding) {
	var stopped bool
	for _, check := range checks {
		if stopped {
			_, _ = fmt.Fprintf(p.log, "prove: %s: %s: not run, since an earlier check failed\n", half, check)
			continue
		}
		var failed bool
		for _, f := range findings {
			if f.check == check {
				failed = true
				_, _ = fmt.Fprintf(p.log, "prove: %s: %s: FAILED: %s\n", half, check, f.text)
			}
		}
		if !failed {
			_, _ = fmt.Fprintf(p.log, "prove: %s: %s: ok\n", half, check)
		}
		stopped = failed && (check == "migration" || check == "varying")
	}
}

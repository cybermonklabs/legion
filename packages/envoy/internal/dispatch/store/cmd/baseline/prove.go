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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var errNothingCompared = errors.New("the set holds no baseline, so nothing was compared")

type headSet struct {
	migrations []pgmigrate.Migration
	migrate    func(ctx context.Context, opened *store.Store) error
}

func embeddedHead() (headSet, error) {
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		return headSet{}, fmt.Errorf("the embedded set: %w", err)
	}
	return headSet{migrations: migrations, migrate: func(ctx context.Context, opened *store.Store) error { return opened.Migrate(ctx) }}, nil
}

func runProve(ctx context.Context, args []string, stdout, stderr io.Writer, head func() (headSet, error)) int {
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
	if _, err := testdb.ServerOf(urlFlag, *server); err != nil {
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
	p := &proof{log: stdout, server: *server, repo: *repo, head: set, lists: shipped, scratch: scratch}
	baselines, err := p.baselines(ctx)
	if errors.Is(err, errNothingCompared) {
		_, _ = fmt.Fprintf(stdout, "prove: FAILED: %v\n", err)
		return exitFinding
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "prove: no answer: %v\n", err)
		return exitNoAnswer
	}
	findings, err := p.prove(ctx, baselines)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "prove: no answer: %v\n", err)
		return exitNoAnswer
	}
	if len(findings) > 0 {
		_, _ = fmt.Fprintln(stdout, "prove: FAILED")
		return exitFinding
	}
	_, _ = fmt.Fprintln(stdout, "prove: every check holds")
	return exitDone
}

type proof struct {
	log     io.Writer
	server  string
	repo    string
	head    headSet
	lists   declarations
	scratch string
	sources *sourceBuilds
	drivers string
}

func (p *proof) prove(ctx context.Context, baselines []pgmigrate.Migration) ([]finding, error) {
	var findings []finding
	for _, baseline := range baselines {
		found, err := p.history(ctx, baseline)
		if err != nil {
			return nil, fmt.Errorf("the history of %s: %w", baseline.Name, err)
		}
		findings = append(findings, found...)
	}
	found, err := p.upgrade(ctx, baselines[len(baselines)-1])
	if err != nil {
		return nil, fmt.Errorf("the upgrade: %w", err)
	}
	return append(findings, found...), nil
}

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
	remedy := fetchAgain
	if p.drivers != "" {
		remedy = fmt.Sprintf("this proof has only the commits that %s names, so run %s from the root of the checkout, which writes that file", pinsPath, calibration.CutCommand)
	}
	for _, baseline := range baselines {
		if err := onMain(ctx, p.repo, baseline.Baseline.From, remedy); err != nil {
			return nil, fmt.Errorf("the source commit of %s: %w", baseline.Name, err)
		}
	}
	newest := baselines[len(baselines)-1]
	if err := onMain(ctx, p.repo, newest.Baseline.Release, remedy); err != nil {
		return nil, fmt.Errorf("the release of %s: %w", newest.Name, err)
	}
	return baselines, nil
}

func (p *proof) releaseDriver(ctx context.Context, commit, dir string) (string, error) {
	if p.drivers != "" {
		return filepath.Join(p.drivers, "release-driver-"+commit), nil
	}
	began := time.Now()
	driver, err := buildDriver(ctx, p.repo, commit, dir)
	if err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(p.log, "prove: built the driver of %s in %s\n", commit, time.Since(began).Round(time.Millisecond))
	return driver, nil
}

func (p *proof) builds() *sourceBuilds {
	if p.sources == nil {
		p.sources = &sourceBuilds{dir: p.scratch}
	}
	return p.sources
}

func (p *proof) readSourceSet(ctx context.Context, commit, dir string) (fs.FS, []pgmigrate.Migration, sourceBuild, error) {
	began := time.Now()
	files, set, built, err := sourceSet(ctx, p.repo, commit, dir, p.builds(), p.drivers, nil)
	if err != nil {
		return nil, nil, sourceBuild{}, err
	}
	_, _ = fmt.Fprintf(p.log, "prove: read the set of %s and the %d texts its runner applied in %s\n", commit, len(built.applied), time.Since(began).Round(time.Millisecond))
	return files, set, built, nil
}

func (p *proof) database(ctx context.Context) (testdb.Scratch, func(), error) {
	database, err := testdb.CreateScratch(ctx, p.server, "template1", "baseline_prove")
	if err != nil {
		return testdb.Scratch{}, nil, err
	}
	return database, func() { dropScratch(ctx, p.log, p.server, database) }, nil
}

const databaseStays = "baseline: a database of this run is still on the server"

func dropScratch(ctx context.Context, log io.Writer, server string, database testdb.Scratch) {
	if err := database.Drop(ctx, server); err != nil {
		_, _ = fmt.Fprintf(log, "%s: %v\n", databaseStays, err)
	}
}

func (p *proof) drive(ctx context.Context, driver string, database testdb.Scratch, label string) error {
	began := time.Now()
	if err := runDriver(ctx, driver, database.URL()); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	_, _ = fmt.Fprintf(p.log, "prove: %s migrated in %s\n", label, time.Since(began).Round(time.Millisecond))
	return nil
}

func (p *proof) migrate(ctx context.Context, database testdb.Scratch, label string, migrate func(context.Context, *store.Store) error) (migrated, err error) {
	opened, err := store.Open(ctx, database.URL())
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

func (p *proof) history(ctx context.Context, baseline pgmigrate.Migration) ([]finding, error) {
	from := baseline.Baseline.From
	_, _ = fmt.Fprintf(p.log, "prove: the history of %s, cut from %s\n", baseline.Name, from)
	dir := filepath.Join(p.scratch, "history-"+strconv.Itoa(baseline.Version))
	files, source, built, err := p.readSourceSet(ctx, from, filepath.Join(dir, "source"))
	if err != nil {
		return nil, err
	}
	driver, grantees := built.driver, openedGrantees(baseline, p.lists.guards)
	var urls [2]string
	for i, label := range []string{"A1", "A2"} {
		database, drop, err := p.database(ctx)
		if err != nil {
			return nil, err
		}
		defer drop()
		if label == "A2" {
			if err := openNewObjects(ctx, database.URL(), grantees); err != nil {
				return nil, fmt.Errorf("%s: %w", label, err)
			}
		}
		if err := p.drive(ctx, driver, database, label+", by the runner of "+from); err != nil {
			return nil, err
		}
		urls[i] = database.URL()
	}
	if err := os.WriteFile(filepath.Join(dir, "source", "migrations", baseline.Name), []byte(baseline.SQL), 0o644); err != nil {
		return nil, fmt.Errorf("add %s to the set of %s: %w", baseline.Name, from, err)
	}
	overBaseline := func(ctx context.Context, opened *store.Store) error {
		return migrateSet(ctx, opened, files, built.applied)
	}
	b, drop, err := p.database(ctx)
	if err != nil {
		return nil, err
	}
	defer drop()
	migrated, err := p.migrate(ctx, b, "B, by this binary's runner over the set of "+from+" and "+baseline.Name, overBaseline)
	if err != nil {
		return nil, err
	}
	b2, drop, err := p.database(ctx)
	if err != nil {
		return nil, err
	}
	defer drop()
	if migrated == nil {
		if err := openNewObjects(ctx, b2.URL(), grantees); err != nil {
			return nil, fmt.Errorf("B2: %w", err)
		}
		again, err := p.migrate(ctx, b2, "B2, as B, with new tables and sequences open to "+strings.Join(grantees, ", ")+", over "+baseline.Name, overBaseline)
		if err != nil {
			return nil, err
		}
		if again != nil {
			migrated = fmt.Errorf("with new tables and sequences open to %s: %w", strings.Join(grantees, ", "), again)
		}
	}
	o, err := compareHistory(ctx, p.log, urls[0], urls[1], b.URL(), b2.URL(), migrated, source, baseline, p.lists)
	p.report("the history of "+baseline.Name, historyChecks, o, err)
	return o.findings, err
}

func readC0(ctx context.Context, databaseURL string) (c0 versionRows, recorded map[int]bool, err error) {
	if c0, err = readVersionRows(ctx, databaseURL, nil); err == nil {
		recorded, err = c0.recorded()
	}
	if err != nil {
		return c0, nil, fmt.Errorf("read C0, C's schema_migrations: %w", err)
	}
	return c0, recorded, nil
}

func (p *proof) upgrade(ctx context.Context, newest pgmigrate.Migration) ([]finding, error) {
	release := newest.Baseline.Release
	_, _ = fmt.Fprintf(p.log, "prove: the upgrade from %s, the release of %s\n", release, newest.Name)
	dir := filepath.Join(p.scratch, "upgrade")
	driver, err := p.releaseDriver(ctx, release, filepath.Join(dir, "driver"))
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
	c0, recorded, err := readC0(ctx, c.URL())
	if err != nil {
		return nil, err
	}
	if len(pgmigrate.MissingCovers(p.head.migrations, recorded)) > 0 {
		from := newest.Baseline.From
		_, _, built, err := p.readSourceSet(ctx, from, filepath.Join(dir, "source"))
		if err != nil {
			return nil, err
		}
		if err := p.drive(ctx, built.driver, c, "C, by the runner of "+from+", because this set lacks a file that the release did not run"); err != nil {
			return nil, err
		}
		if c0, _, err = readC0(ctx, c.URL()); err != nil {
			return nil, err
		}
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
			var o outcome
			_ = o.check("migration", func() ([]finding, error) {
				return migrationFailed(migrated, "this binary's migration of an empty database failed")
			})
			p.report("the upgrade from "+release, upgradeChecks, o, nil)
			return o.findings, nil
		}
		fresh[i] = database.URL()
	}
	o, err := compareUpgrade(ctx, p.log, c.URL(), c0, cMigrated, fresh[0], fresh[1], p.head.migrations)
	p.report("the upgrade from "+release, upgradeChecks, o, err)
	return o.findings, err
}

var (
	historyChecks = []string{"coverage", "migration", "varying", "kind", "assertion", "rows", "schema", "extensions", "indexes", "sequences", "settings", "version rights", "rights", "versions"}
	upgradeChecks = []string{"plan", "migration", "versions", "varying", "kind", "assertion", "rows", "schema", "extensions", "indexes", "sequences", "settings", "version rights", "pending"}
)

func (p *proof) report(half string, checks []string, o outcome, err error) {
	unanswered := err != nil
	for _, check := range checks {
		switch {
		case slices.Contains(o.ran, check):
			var failed bool
			for _, f := range o.findings {
				if f.check == check {
					failed = true
					_, _ = fmt.Fprintf(p.log, "prove: %s: %s: FAILED: %s\n", half, check, f.text)
				}
			}
			if !failed {
				_, _ = fmt.Fprintf(p.log, "prove: %s: %s: ok\n", half, check)
			}
		case unanswered:
			unanswered = false
			_, _ = fmt.Fprintf(p.log, "prove: %s: %s: no answer: %v\n", half, check, err)
		default:
			_, _ = fmt.Fprintf(p.log, "prove: %s: %s: not run\n", half, check)
		}
	}
}

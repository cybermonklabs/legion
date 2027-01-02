package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type nextCut struct {
	stdout, stderr io.Writer
	template       string
	now            func() time.Time
	lookPath       func(program string) (string, error)

	repo        string
	server      string
	recorded    []string
	calibrate   bool
	calibration string
	logins      []string
	noWait      bool
	rowsAgain   bool
}

func runNext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return (&nextCut{stdout: stdout, stderr: stderr, template: "template0", now: time.Now, lookPath: exec.LookPath}).run(ctx, args)
}

func (c *nextCut) run(ctx context.Context, args []string) int {
	flags := flag.NewFlagSet("baseline cut", flag.ContinueOnError)
	flags.StringVar(&c.server, "database-url", "", "the URL of the Postgres server to replay the migrations on")
	flags.Func("recorded", "`<name>=<file>`: the rows of schema_migrations of the deployed database that you call <name>; give it once for each", func(value string) error {
		c.recorded = append(c.recorded, value)
		return nil
	})
	flags.BoolVar(&c.calibrate, "calibrate", false, "print how to calibrate the newest baseline again, with no new cut")
	flags.Func("calibration", "the `<directory>` that holds the three records of a calibration of the checkout's newest baseline", c.directory(&c.calibration, needsRecords))
	flags.Func("repo", "the checkout to make the cut in, in place of the one that holds the working directory", c.directory(&c.repo, needsRepo))
	if !parseFlags(flags, args, c.stderr) {
		return exitNoAnswer
	}
	if flags.NArg() > 0 {
		return c.refuse(fmt.Errorf("it takes no argument but its flags, and was given %d", flags.NArg()))
	}
	if c.calibrate && c.calibration != "" {
		return c.refuse(errors.New("--calibrate prints how to make the records of a calibration, and --calibration takes them. Give one of them"))
	}
	calibrates := c.calibrate || c.calibration != ""
	if len(c.logins) > 0 {
		if calibrates {
			return c.needsOnly(c.sameRun(), c.logins...)
		}
		return c.cut(ctx, nil, c.logins)
	}
	if c.repo == "" {
		top, err := gitLines(ctx, ".", "rev-parse", "--show-toplevel")
		if err != nil {
			return c.refuse(fmt.Errorf("the working directory is in no checkout of the repository: %w", err))
		}
		c.repo = top[0]
	}
	c.printf("cut: this run first fetches main and its release tags from origin. Where the clone holds only a part of the history, that can take some minutes\n")
	byHand, err := fetchTrunk(ctx, c.repo)
	if err != nil {
		return c.refuse(err)
	}
	if byHand != "" {
		if calibrates {
			return c.needsOnly(c.sameRun(), needsOrigin(byHand))
		}
		return c.cut(ctx, nil, []string{needsOrigin(byHand) + goesOnWithoutTheRest})
	}
	main, err := readTrunk(ctx, c.repo)
	if err != nil {
		return c.refuse(err)
	}
	defer main.remove()
	c.printf("cut: main is at %s of %s\n", main.commit, main.date)
	work, err := main.workIn(ctx, c.repo, c.path(migrationsPath))
	if err != nil {
		return c.refuse(fmt.Errorf("the migrations of the checkout: %w", err))
	}
	switch {
	case len(work.baselines) > 0 && main.unfinished == rebase:
		return c.needsOnly(c.sameRun(), needsWhole(main))
	case len(work.baselines) > 0:
		return c.goOnIfWhole(ctx, main, work)
	case calibrates:
		return c.calibrateAlone(ctx, main, work)
	case len(work.own) > 0 && main.unfinished != rebase:
		return c.startAgain(ctx, main, startOver{files: work.own})
	}
	var needs []string
	switch {
	case main.unfinished != "":
		needs = append(needs, needsWhole(main))
	case len(work.behind) > 0:
		needs = append(needs, needsMergeOfMain(work.behind, main))
	}
	return c.cut(ctx, main, needs)
}

func (c *nextCut) goOnIfWhole(ctx context.Context, main *trunk, work checkoutWork) int {
	over := startOver{files: work.own, cuts: work.baselines}
	if len(work.baselines) > 1 {
		over.why = "the checkout holds more than one baseline that main lacks"
		return c.startAgain(ctx, main, over)
	}
	migrations, own := c.path(migrationsPath), work.baselines[0]
	head, newest, err := main.cutIn(migrations, own)
	if err == nil && len(work.ofMain) == 0 {
		return c.goOn(ctx, main, head, newest)
	}
	others := slices.DeleteFunc(slices.Clone(work.own), func(name string) bool { return name == own })
	over.why = "the branch changed or deleted a migration of main"
	if err != nil {
		over.why = err.Error()
	} else {
		others = work.ofMain
	}
	if main.takes(migrations, own) {
		over.files, over.correctable = others, true
	}
	return c.startAgain(ctx, main, over)
}

func (c *nextCut) calibrateAlone(ctx context.Context, main *trunk, work checkoutWork) int {
	if main.unfinished != "" {
		return c.needsOnly(c.sameRun(), needsWhole(main))
	}
	migrations := c.path(migrationsPath)
	if slices.Contains(work.ofMain, main.newest.Name) {
		return c.needsOnly(c.sameRun(), needsWholeSet(fmt.Errorf("the branch changed or deleted %s/%s, the newest baseline of main", migrationsPath, main.newest.Name)))
	}
	head, err := directoryHead(migrations)
	if err != nil {
		return c.needsOnly(c.sameRun(), needsWholeSet(fmt.Errorf("the migrations of the checkout do not load: %w", err)))
	}
	if !holds(head.migrations, main.newest.Name) {
		return c.needsOnly(calibration.CutCommand+" --calibrate", needsNewestBaseline(main))
	}
	c.sayUnusedInput()
	alone := progress{base: main.base}
	if c.calibration == "" {
		return c.askForCalibration(ctx, main, head.migrations, alone, changesInCovered{})
	}
	record, code := c.takeCalibration(ctx, main, head.migrations, alone, changesInCovered{})
	if code == exitDone {
		c.printf("%s", calibratedAlone(record))
	}
	return code
}

func stopped(err error) error {
	return fmt.Errorf("%w\nNo file of the checkout changed. Correct the cause. Then run this command again", err)
}

func (c *nextCut) refuse(err error) int {
	_, _ = fmt.Fprintf(c.stderr, "cut: this run stopped: %v\n", err)
	return exitNoAnswer
}

func (c *nextCut) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(c.stdout, format, args...)
}

func loadMigrations(fsys fs.FS) ([]pgmigrate.Migration, error) {
	set, err := pgmigrate.LoadBuilt(fsys, ".")
	if err != nil {
		return nil, err
	}
	if err := pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{FirstText: true}); err != nil {
		return nil, err
	}
	return set, nil
}

func directoryHead(dir string) (headSet, error) {
	files := os.DirFS(dir)
	migrations, err := loadMigrations(files)
	if err != nil {
		return headSet{}, err
	}
	return headSet{migrations: migrations, migrate: func(ctx context.Context, opened *store.Store) error {
		_, err := opened.MigrateLoaded(ctx, func() ([]pgmigrate.Migration, error) { return loadMigrations(files) }, pgmigrate.Through(math.MaxInt))
		return err
	}}, nil
}

func (c *nextCut) cut(ctx context.Context, main *trunk, needs []string) int {
	scratch, err := os.MkdirTemp("", "baseline-next-*")
	if err != nil {
		return c.refuse(err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(scratch)
		}
	}()
	var set []pgmigrate.Migration
	if main != nil {
		set = main.set
	}
	databases, inputs := c.inputs(ctx, set)
	if needs = append(needs, inputs...); len(needs) > 0 {
		return c.needs(main, needs)
	}

	if _, err := directoryHead(c.path(migrationsPath)); err != nil {
		return c.refuse(stopped(fmt.Errorf("the migrations of the checkout do not load: %w", err)))
	}
	lost, err := lostMigrations(ctx, c.repo, main)
	if err != nil {
		return c.refuse(err)
	}
	if err := refuseLost(lost, main.newest.Name, databases); err != nil {
		return c.refuse(stopped(err))
	}
	c.rowsAgain = rowsDecide(lost)
	whole, commits, err := wholeSet(ctx, c.repo, set, filepath.Join(main.dir, "whole"))
	if err != nil {
		return c.refuse(stopped(fmt.Errorf("the migrations that the newest baseline of main covers: %w", err)))
	}
	commits = append(commits, main.commit)
	slices.Reverse(commits)
	chosen, err := chooseSource(ctx, c.repo, main.commit, whole, databases)
	for _, row := range chosen.refused {
		c.printf("cut: %s\n", row)
	}
	for i, database := range databases {
		for _, other := range databases[:i] {
			if slices.Equal(other.rows, database.rows) {
				c.printf("cut: %s and %s hold the same rows. That is right if both run the same release. If they do not, read the table of each one again\n", other.name, database.name)
			}
		}
	}
	var none noCut
	if errors.As(err, &none) {
		c.printf("cut: no cut is possible now, and no file changed: %s\n", none.why)
		return exitFinding
	}
	if err != nil {
		return c.refuse(stopped(err))
	}
	tag, release, err := releaseAt(ctx, c.repo, chosen.commit)
	if err != nil {
		return c.refuse(stopped(fmt.Errorf("the history of the source commit %s holds no release tag (%s) of origin, and the proof upgrades from a release: %w", chosen.commit, releaseTags, err)))
	}
	c.printf("cut: the databases that you named: %s\n", namesOf(databases))
	c.printf("cut: the source: %s, the newest commit of main that each of them ran in full\n", chosen.commit)
	c.printf("cut: the release from which the proof upgrades: %s, %s\n", release, tag)
	c.printf("cut: the new baseline covers %d files, through version %d\n", chosen.files, chosen.cut)
	already := len(main.newest.Baseline.Covers)
	c.printf("cut: it adds %d files to the %d that the newest baseline of main covers\n", chosen.files-already, already)
	c.printf("cut: %d files of main stay outside the new baseline, because they came to main after the source commit\n", chosen.filesOfMain-chosen.files)
	c.printf("cut: the replays and the proof start now. In a Legion pod, they take 5 to 12 minutes. No file of the checkout changes before the proof holds\n")

	version := c.version(set)
	text, err := cutBaseline(ctx, c.stdout, cutInputs{server: c.server, repo: c.repo, from: chosen.commit, release: release, cut: chosen.cut, version: version, lists: shipped, noWait: c.noWait})
	if asks := (undecided{}); errors.As(err, &asks) {
		return c.refuse(fmt.Errorf("%w\n%s", err, howToDecide(asks.advice, commits)))
	}
	if err != nil {
		return c.refuse(stopped(err))
	}
	proving := filepath.Join(scratch, "migrations")
	if err := os.CopyFS(proving, os.DirFS(filepath.Join(c.repo, filepath.FromSlash(migrationsPath)))); err != nil {
		return c.refuse(stopped(err))
	}
	name := baselineName(version)
	if err := writeNewFile(filepath.Join(proving, name), text); err != nil {
		return c.refuse(stopped(err))
	}
	proved, err := directoryHead(proving)
	if err != nil {
		return c.refuse(stopped(fmt.Errorf("the checkout's migrations with the new baseline: %w", err)))
	}
	newest, _ := pgmigrate.NewestBaseline(proved.migrations)
	if newest.Name != name {
		return c.refuse(stopped(fmt.Errorf("the checkout got the baseline %s during the replays, and the proof is of the newest one", newest.Name)))
	}
	p := &proof{log: verdicts{c.stdout}, server: c.server, repo: c.repo, head: proved, lists: shipped, scratch: filepath.Join(scratch, "proof")}
	findings, err := p.prove(ctx, []pgmigrate.Migration{newest})
	if err != nil {
		return c.refuse(stopped(fmt.Errorf("the proof of the new baseline stopped: %w", err)))
	}
	if len(findings) > 0 {
		keep = true
		c.printf("%s", failedProof(filepath.Join(proving, name), commits))
		return exitFinding
	}
	pins, err := pinsText(ctx, c.repo, proved.migrations)
	if err != nil {
		return c.refuse(stopped(err))
	}
	if err := writeNewFile(c.path(migrationsPath+"/"+name), text); err != nil {
		return c.refuse(stopped(err))
	}
	if err := os.WriteFile(c.path(pinsPath), pins, 0o644); err != nil {
		return c.refuse(fmt.Errorf("the proof holds, and the checkout has the new baseline %s/%s, but not the pins of its history: %w\nCorrect the cause. Then run this command again. It goes on with this cut and writes the pins", migrationsPath, name, err))
	}
	c.printf("cut: the proof holds. Wrote these files:\n  %s\n  %s\n", migrationsPath+"/"+name, pinsPath)
	done, err := c.progress(ctx, main, newest)
	if err != nil {
		return c.refuse(err)
	}
	covered, err := c.changesInCovered(ctx, main, newest)
	if err != nil {
		return c.refuse(err)
	}
	return c.askForCalibration(ctx, main, proved.migrations, done, covered)
}

type verdicts struct{ out io.Writer }

func (v verdicts) Write(entry []byte) (int, error) {
	if bytes.HasPrefix(entry, []byte("prove: ")) || bytes.HasPrefix(entry, []byte(databaseStays)) {
		return v.out.Write(entry)
	}
	return len(entry), nil
}

func (c *nextCut) path(name string) string {
	return filepath.Join(c.repo, filepath.FromSlash(name))
}

func (c *nextCut) version(set []pgmigrate.Migration) int {
	const form = "20060102150405"
	now := c.now().UTC()
	if highest, _ := time.Parse(form, strconv.Itoa(set[len(set)-1].Version)); !now.Truncate(time.Second).After(highest) {
		now = highest.Add(time.Second)
	}
	version, err := strconv.Atoi(now.Format(form))
	if err != nil {
		panic(err)
	}
	return version
}

func (c *nextCut) directory(given *string, need string) func(value string) error {
	return func(value string) error {
		if *given = value; loginForm.MatchString(value) {
			*given = "<directory>"
			c.logins = append(c.logins, need)
		}
		return nil
	}
}

func (c *nextCut) databases() ([]deployed, string) {
	if len(c.recorded) == 0 {
		return nil, needsRecorded("")
	}
	var databases []deployed
	var problems []string
	names, files := map[string]bool{}, map[string]fs.FileInfo{}
	for i, value := range c.recorded {
		name, file, _ := strings.Cut(value, "=")
		switch {
		case loginForm.MatchString(value):
			problems = append(problems, fmt.Sprintf("--recorded number %d%s", i+1, holdsLogin))
			continue
		case name == "" || file == "":
			problems = append(problems, fmt.Sprintf("--recorded number %d is not <name>=<file>", i+1))
			continue
		case names[name]:
			problems = append(problems, fmt.Sprintf("two --recorded flags have the name %s", name))
			continue
		}
		names[name] = true
		text, err := os.ReadFile(file)
		info, _ := os.Stat(file)
		for other, of := range files {
			if os.SameFile(of, info) {
				problems = append(problems, fmt.Sprintf("%s and %s name one file. Each database has an answer of its own", other, name))
			}
		}
		files[name] = info
		if err != nil {
			problems = append(problems, fmt.Sprintf("the file of %s cannot be read: %v", name, errors.Unwrap(err)))
			continue
		}
		rows, err := readRecordedCopy(string(text))
		if err == nil && len(rows) == 0 {
			err = errors.New("it holds no row")
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("the file of %s is not the answer of the query: %v", name, err))
			continue
		}
		databases = append(databases, deployed{name: name, rows: rows})
	}
	if len(problems) > 0 {
		return nil, needsRecorded(strings.Join(problems, "\n   "))
	}
	return databases, ""
}

func namesOf(databases []deployed) string {
	var names strings.Builder
	for _, database := range databases {
		_, _ = fmt.Fprintf(&names, ", %s (%d rows)", database.name, len(database.rows))
	}
	return strings.TrimPrefix(names.String(), ", ")
}

type serverFacts struct {
	major                         int
	encoding, collation, provider string
	superuser                     bool
}

func (f serverFacts) problems(template string) []string {
	var problems []string
	if f.major != 18 {
		problems = append(problems, fmt.Sprintf("the server is PostgreSQL %d, not 18", f.major))
	}
	if f.encoding != "UTF8" || f.provider != "c" || strings.ToLower(strings.ReplaceAll(f.collation, "-", "")) != "en_us.utf8" {
		problems = append(problems, fmt.Sprintf("its %s has the encoding %s and the collation %s of the provider %q, not UTF8 and en_US.utf8 of libc, and the bytes of a baseline depend on them", template, f.encoding, f.collation, f.provider))
	}
	if !f.superuser {
		problems = append(problems, "its login is not a superuser")
	}
	return problems
}

func (c *nextCut) inputs(ctx context.Context, set []pgmigrate.Migration) (databases []deployed, needs []string) {
	if need := c.serverNeed(ctx, set); need != "" {
		needs = append(needs, need)
	}
	databases, need := c.databases()
	if need != "" {
		needs = append(needs, need)
	}
	if problems := c.programProblems(ctx); len(problems) > 0 {
		needs = append(needs, needsPrograms(problems))
	}
	return databases, needs
}

func (c *nextCut) serverNeed(ctx context.Context, set []pgmigrate.Migration) string {
	if c.server == "" {
		return needsServer("")
	}
	if _, err := testdb.ServerOf(urlFlag, c.server); err != nil {
		return needsServer(err.Error())
	}
	conn, err := testdb.Connect(ctx, urlFlag, c.server)
	if err != nil {
		return needsServer(err.Error())
	}
	defer func() { _ = conn.Close(ctx) }()
	var facts serverFacts
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int / 10000, pg_encoding_to_char(d.encoding), d.datcollate, d.datlocprovider::text,
		(select r.rolsuper from pg_roles r where r.rolname = current_user) from pg_database d where d.datname = $1`, c.template).Scan(&facts.major, &facts.encoding, &facts.collation, &facts.provider, &facts.superuser); err != nil {
		return needsServer(fmt.Sprintf("read what the server is: %v", err))
	}
	if problems := append(facts.problems(c.template), c.extensionProblems(ctx, extensionsOf(set))...); len(problems) > 0 {
		return needsServer(strings.Join(problems, "\n   "))
	}
	return ""
}

var clientVersion = regexp.MustCompile(`^\w+ \(PostgreSQL\) (\d+)`)

func (c *nextCut) programProblems(ctx context.Context) []string {
	var problems []string
	for _, program := range []string{"pg_dump", "pg_restore", "psql"} {
		file, err := c.lookPath(program)
		if err != nil {
			problems = append(problems, program+" is not on PATH")
			continue
		}
		answer, err := exec.CommandContext(ctx, file, "--version").CombinedOutput()
		line, _, _ := strings.Cut(string(answer), "\n")
		version := clientVersion.FindStringSubmatch(line)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s gives no version. It printed %q and ended with: %v", program, line, err))
		case version == nil:
			problems = append(problems, fmt.Sprintf("%s gives no version. It printed %q", program, line))
		case version[1] != "18":
			problems = append(problems, fmt.Sprintf("%s is %q, not of PostgreSQL 18", program, line))
		}
	}
	return problems
}

func (c *nextCut) extensionProblems(ctx context.Context, extensions []string) []string {
	database, err := testdb.CreateScratch(ctx, c.server, c.template, "baseline_extensions")
	if err != nil {
		return []string{err.Error()}
	}
	defer dropScratch(ctx, c.stderr, c.server, database)
	conn, err := testdb.Connect(ctx, urlFlag, database.URL())
	if err != nil {
		return []string{err.Error()}
	}
	defer func() { _ = conn.Close(ctx) }()
	var problems []string
	for _, extension := range extensions {
		if _, err := conn.Exec(ctx, "create extension if not exists "+extension); err != nil {
			problems = append(problems, fmt.Sprintf("this login cannot create the extension %s, which the migrations create: %v", extension, err))
		}
	}
	return problems
}

func extensionsOf(set []pgmigrate.Migration) []string {
	var extensions []string
	for _, migration := range set {
		tokens := tokensOf(migration.SQL)
		for i := range len(tokens) - 2 {
			if !strings.EqualFold(tokens[i], "create") || !strings.EqualFold(tokens[i+1], "extension") {
				continue
			}
			name := i + 2
			if strings.EqualFold(tokens[name], "if") {
				name += 3
			}
			if !slices.Contains(extensions, tokens[name]) {
				extensions = append(extensions, tokens[name])
			}
		}
	}
	return extensions
}

func (c *nextCut) sayUnusedInput() {
	if c.server != "" || len(c.recorded) > 0 {
		c.printf("cut: this step does not use %s or --recorded\n", urlFlag)
	}
}

func (c *nextCut) goOn(ctx context.Context, main *trunk, head headSet, newest pgmigrate.Migration) int {
	c.printf("cut: the checkout holds the baseline %s, which main does not hold, so this run goes on with that cut\n", newest.Name)
	lost, err := lostMigrations(ctx, c.repo, main)
	if err != nil {
		return c.refuse(err)
	}
	var databases []deployed
	needsRows := ""
	if c.rowsAgain = rowsDecide(lost); !c.rowsAgain {
		c.sayUnusedInput()
	} else if databases, needsRows = c.databases(); needsRows != "" {
		c.recorded = nil
	}
	pins, err := pinsText(ctx, c.repo, head.migrations)
	if err != nil {
		return c.startAgain(ctx, main, startOver{files: []string{newest.Name}, cuts: []string{newest.Name}, why: fmt.Sprintf("the pins of its history cannot be made: %v", err)})
	}
	done, err := c.progress(ctx, main, newest)
	if err != nil {
		return c.refuse(err)
	}
	writePins := func() error {
		if held, _ := os.ReadFile(c.path(pinsPath)); bytes.Equal(held, pins) {
			return nil
		}
		c.printf("cut: the file %s does not hold the pins of the baselines of this checkout, so this run writes it again\n", pinsPath)
		return os.WriteFile(c.path(pinsPath), pins, 0o644)
	}
	if main.unfinished == merge {
		if err := writePins(); err != nil {
			return c.refuse(err)
		}
		c.printf("%s", mergeSteps(done.conflict, c.sameRun()))
		if c.calibration != "" {
			return c.refuse(errors.New("a merge is not complete, so it did not take the records of --calibration. Keep them"))
		}
		return exitDone
	}
	if !holds(head.migrations, main.newest.Name) {
		var needs []string
		if !done.branch {
			needs = append(needs, needsBranch)
		}
		if !done.baseline || !done.command || !done.record {
			needs = append(needs, needsCommit(newest, done))
		}
		return c.needsOnly(c.sameRun(), append(needs, needsLowerBaseline(newest.Name, main))...)
	}
	if needsRows != "" {
		return c.needsOnly(c.sameRun(), needsRows)
	}
	if err := refuseLost(lost, main.newest.Name, databases); err != nil {
		return c.refuse(stopped(err))
	}
	covered, err := c.changesInCovered(ctx, main, newest)
	if err != nil {
		return c.refuse(err)
	}
	shards, err := storeShards(c.path(storeBuildPath))
	if err != nil {
		return c.refuse(err)
	}
	if c.calibration != "" {
		if _, code := c.takeCalibration(ctx, main, head.migrations, done, covered); code != exitDone {
			return code
		}
	}
	if err := writePins(); err != nil {
		return c.refuse(err)
	}
	if done, err = c.progress(ctx, main, newest); err != nil {
		return c.refuse(err)
	}
	record, unread := recordIn(c.path(calibration.Path))
	if unread != nil {
		c.printf("cut: %s cannot be read, so it counts as no calibration: %v\n", calibration.Path, unread)
		commits, err := c.commitsThatRecord(ctx, main, func(record calibration.Record) bool { return record.Baseline == newest.Name })
		if err != nil {
			return c.refuse(err)
		}
		if len(commits) > 0 {
			c.printf("cut: a commit of this branch holds a calibration of this baseline. Take it back, and run this command again:\n     git checkout %s -- %s\n   Make a new calibration only if you cannot.\n", commits[0], calibration.Path)
		}
	}
	if c.calibrate || record.Baseline != newest.Name {
		return c.askForCalibration(ctx, main, head.migrations, done, covered)
	}
	since, machine, err := c.machineChanges(ctx, main, record)
	if err != nil {
		return c.refuse(err)
	}
	c.printf("%s", lastSteps(newest, record, done, main, covered, since, machine, shards, c.command()))
	return exitDone
}

type progress struct {
	goesOn   bool
	base     string
	branch   bool
	baseline bool
	command  bool
	record   bool
	conflict bool
	entries  []string
	choices  bool
	older    *calibration.Record
}

func (c *nextCut) progress(ctx context.Context, main *trunk, newest pgmigrate.Migration) (done progress, err error) {
	done.goesOn, done.base = true, main.base
	committed := func(paths ...string) (bool, error) {
		changed, err := gitText(ctx, c.repo, append([]string{"status", "--porcelain", "--untracked-files=all", "--"}, paths...)...)
		return changed == "", err
	}
	ofTheBranch := func(filter string, paths ...string) ([]string, error) {
		return gitLines(ctx, c.repo, append([]string{"diff", "--name-only", "--no-renames", "--diff-filter=" + filter, main.base, "HEAD", "--"}, paths...)...)
	}
	if done.branch, err = onABranch(ctx, c.repo); err != nil {
		return done, err
	}
	if done.baseline, err = committed(migrationsPath + "/" + newest.Name); err != nil {
		return done, err
	}
	if done.command, err = committed(commandDir); err != nil {
		return done, err
	}
	if done.record, err = committed(calibration.Path); err != nil {
		return done, err
	}
	conflict, err := gitText(ctx, c.repo, "ls-files", "--unmerged", "--", calibration.Path)
	if err != nil {
		return done, err
	}
	done.conflict = conflict != ""
	entries, err := ofTheBranch("A", entriesPath)
	if err != nil {
		return done, err
	}
	for _, entry := range entries {
		text, err := gitText(ctx, c.repo, "show", "HEAD:"+entry)
		if err != nil {
			return done, err
		}
		commit, err := gitText(ctx, c.repo, "log", "-1", "--diff-filter=A", "--format=%B", main.base+"..HEAD", "--", entry)
		if err != nil {
			return done, err
		}
		if strings.Contains(commit, entryOf+newest.Name) || strings.Contains(text, newerBaseline) {
			done.entries = append(done.entries, entry)
		}
	}
	choices, err := ofTheBranch("AM", choicesPath)
	if err != nil {
		return done, err
	}
	done.choices = len(choices) > 0
	text, _ := gitText(ctx, c.repo, "show", main.commit+":"+calibration.Path)
	if older, err := calibration.Read([]byte(text)); err == nil {
		done.older = &older
	}
	return done, nil
}

var shardsOfTheStore = regexp.MustCompile(`(?m)^\s*shards = (\d+),`)

func storeShards(build string) (int, error) {
	text, err := os.ReadFile(build)
	if err != nil {
		return 0, err
	}
	found := shardsOfTheStore.FindAllSubmatch(text, -1)
	if len(found) != 1 {
		return 0, fmt.Errorf("%s gives a count of shards %d times, not one time, so the tests of the store have no list", storeBuildPath, len(found))
	}
	return strconv.Atoi(string(found[0][1]))
}

func (c *nextCut) askForCalibration(ctx context.Context, main *trunk, set []pgmigrate.Migration, done progress, covered changesInCovered) int {
	steps, err := c.calibrationSteps(ctx, main, set, done, covered)
	if err != nil {
		return c.refuse(err)
	}
	c.printf("%s", steps)
	return exitDone
}

func (c *nextCut) takeCalibration(ctx context.Context, main *trunk, set []pgmigrate.Migration, done progress, covered changesInCovered) (calibration.Record, int) {
	newest, _ := pgmigrate.NewestBaseline(set)
	record, err := c.calibrationIn(newest.Name)
	if err != nil {
		steps, unread := c.calibrationSteps(ctx, main, set, done, covered)
		_, _ = fmt.Fprintf(c.stderr, "cut: no calibration, and no file changed: %v\n%s", errors.Join(err, unread), steps)
		return record, exitNoAnswer
	}
	if err := os.WriteFile(c.path(calibration.Path), record.Text(), 0o644); err != nil {
		return record, c.refuse(err)
	}
	c.printf("cut: wrote %s, from %s\n", calibration.Path, record.Job)
	return record, exitDone
}

func (c *nextCut) calibrationIn(baseline string) (calibration.Record, error) {
	entries, err := os.ReadDir(c.calibration)
	if err != nil {
		return calibration.Record{}, fmt.Errorf("--calibration: %w", err)
	}
	var records []calibration.Record
	jobs := map[string]bool{}
	for _, entry := range entries {
		record, err := recordIn(filepath.Join(c.calibration, entry.Name(), filepath.Base(calibration.Path)))
		if err != nil {
			return calibration.Record{}, fmt.Errorf("the record in %s: %w", entry.Name(), err)
		}
		switch {
		case record.Baseline != baseline:
			return calibration.Record{}, fmt.Errorf("the record in %s measured the baseline %s, and the newest baseline of the checkout is %s", entry.Name(), record.Baseline, baseline)
		case !record.Race:
			return calibration.Record{}, fmt.Errorf("the record in %s measured a binary without the race detector, which takes less time than the store's tests do", entry.Name())
		case len(records) > 0 && record.Commit != records[0].Commit:
			return calibration.Record{}, fmt.Errorf("the records measured two commits, %s and %s: give the directory of one run", records[0].Commit, record.Commit)
		}
		records = append(records, record)
		jobs[record.Job] = true
	}
	if len(records) != 3 || len(jobs) != 3 {
		return calibration.Record{}, fmt.Errorf("--calibration holds %d records of %d jobs, and a calibration is 3 records of 3 jobs: give the directory that `gh run download` filled", len(records), len(jobs))
	}
	for _, record := range records {
		c.printf("cut: the %d s figure is %d blocks in %s on %s (%s), at a load average of %s\n", calibration.Limit, record.Figure(calibration.Limit), record.Job, record.Runner, record.Processor, record.Load)
	}
	return slices.MinFunc(records, func(a, b calibration.Record) int {
		return int(a.Figure(calibration.Limit) - b.Figure(calibration.Limit))
	}), nil
}

func recordIn(file string) (calibration.Record, error) {
	text, err := os.ReadFile(file)
	if err != nil {
		return calibration.Record{}, err
	}
	return calibration.Read(text)
}

func (c *nextCut) commitsThatRecord(ctx context.Context, main *trunk, wanted func(calibration.Record) bool) ([]string, error) {
	commits, err := gitLines(ctx, c.repo, "log", "--first-parent", "--format=%H", main.base+"..HEAD", "--", calibration.Path)
	return slices.DeleteFunc(commits, func(commit string) bool {
		text, _ := gitText(ctx, c.repo, "show", commit+":"+calibration.Path)
		record, _ := calibration.Read([]byte(text))
		return !wanted(record)
	}), err
}

type changesInCovered struct {
	statements []string
	comments   int
}

func (c *nextCut) changesInCovered(ctx context.Context, main *trunk, baseline pgmigrate.Migration) (changes changesInCovered, err error) {
	covered, err := archivedSet(ctx, c.repo, baseline.Baseline.From, filepath.Join(main.dir, "covered"))
	if err != nil {
		return changes, err
	}
	held, err := fs.Glob(covered, "migrations/*.up.sql")
	if err != nil {
		return changes, err
	}
	names := map[int]string{}
	for _, name := range held {
		if version, ok := versionOf(path.Base(name)); ok {
			names[version] = path.Base(name)
		}
	}
	for _, file := range baseline.Baseline.Covers {
		if !holdsVersion(main.set, file.Version) {
			continue
		}
		name := cmp.Or(names[file.Version], file.Identity.Name)
		older, err := fs.ReadFile(covered, "migrations/"+name)
		if err != nil {
			return changes, fmt.Errorf("a file that the baseline %s covers: %w", baseline.Name, err)
		}
		newer := textOf(main.files, name).text
		switch {
		case string(older) == newer:
		case slices.Equal(tokensOf(string(older)), tokensOf(newer)):
			changes.comments++
		default:
			changes.statements = append(changes.statements, migrationsPath+"/"+name)
		}
	}
	return changes, nil
}

func (c *nextCut) machineChanges(ctx context.Context, main *trunk, record calibration.Record) (since string, files []string, err error) {
	calibrated, err := gitLines(ctx, c.repo, "rev-parse", "HEAD")
	if err != nil {
		return "", nil, err
	}
	recorded, err := c.commitsThatRecord(ctx, main, func(held calibration.Record) bool { return held == record })
	if err != nil {
		return "", nil, err
	}
	calibrated = append(calibrated, recorded...)
	since = calibrated[len(calibrated)-1]
	written, err := gitLines(ctx, c.repo, "log", "-1", "--format=%aI", since)
	if err != nil {
		return "", nil, err
	}
	then, err := gitLines(ctx, c.repo, "rev-list", "-1", "--first-parent", "--before="+written[0], main.commit)
	if err != nil {
		return "", nil, err
	}
	bases, err := gitLines(ctx, c.repo, append([]string{"merge-base", "--octopus", since, main.commit}, then...)...)
	if err != nil {
		return "", nil, err
	}
	files, err = gitLines(ctx, c.repo, append([]string{"diff", "--name-only", bases[0], main.commit, "--"}, machinePaths...)...)
	return bases[0], files, err
}

func tokensOf(sql string) []string {
	scanned, err := pgquery.Scan(sql)
	if err != nil {
		return []string{sql}
	}
	var tokens []string
	for _, token := range scanned.GetTokens() {
		if kind := token.GetToken(); kind != pg_query.Token_SQL_COMMENT && kind != pg_query.Token_C_COMMENT {
			tokens = append(tokens, sql[token.GetStart():token.GetEnd()])
		}
	}
	return tokens
}

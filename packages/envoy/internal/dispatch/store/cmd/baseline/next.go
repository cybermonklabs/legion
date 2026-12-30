package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type nextCut struct {
	stdout, stderr io.Writer
	template       string
	now            func() time.Time

	repo        string
	server      string
	recorded    []string
	calibrate   bool
	calibration string
}

func runNext(args []string, stdout, stderr io.Writer) int {
	return (&nextCut{stdout: stdout, stderr: stderr, template: "template0", now: time.Now}).run(args)
}

func (c *nextCut) run(args []string) int {
	flags := flag.NewFlagSet("baseline cut", flag.ContinueOnError)
	flags.StringVar(&c.server, "database-url", "", "the URL of the Postgres server to replay the migrations on")
	flags.Func("recorded", "`<name>=<file>`: the rows of schema_migrations of the deployed database that you call <name>; give it once for each", func(value string) error {
		c.recorded = append(c.recorded, value)
		return nil
	})
	flags.BoolVar(&c.calibrate, "calibrate", false, "print how to calibrate the newest baseline again, with no new cut")
	flags.StringVar(&c.calibration, "calibration", "", "the `<directory>` that holds the three records of a calibration of the checkout's newest baseline")
	flags.StringVar(&c.repo, "repo", "", "the checkout to make the cut in, in place of the one that holds the working directory")
	if !parseFlags(flags, args, c.stderr) {
		return exitNoAnswer
	}
	if flags.NArg() > 0 {
		return c.refuse(fmt.Errorf("it takes no argument but its flags, and was given %d", flags.NArg()))
	}
	ctx := context.Background()
	if c.repo == "" {
		top, err := gitLines(ctx, ".", "rev-parse", "--show-toplevel")
		if err != nil {
			return c.refuse(fmt.Errorf("the working directory is in no checkout of the repository: %w", err))
		}
		c.repo = top[0]
	}
	shallow, err := gitLines(ctx, c.repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return c.refuse(err)
	}
	main, history := "", ""
	if found, err := gitLines(ctx, c.repo, "rev-parse", "--verify", "--quiet", mainRef+"^{commit}"); err == nil {
		main = found[0]
	}
	if isShallow := shallow[0] == "true"; isShallow || main == "" {
		history = needsHistory(isShallow, main == "")
	}
	head, err := directoryHead(filepath.Join(c.repo, filepath.FromSlash(migrationsPath)))
	if err != nil {
		return c.refuse(fmt.Errorf("the checkout's migrations: %w", err))
	}
	newest, _ := pgmigrate.NewestBaseline(head.migrations)
	goesOn := false
	if newest.Baseline != nil && main != "" {
		held, err := gitLines(ctx, c.repo, "ls-tree", "--name-only", main, "--", migrationsPath+"/"+newest.Name)
		if err != nil {
			return c.refuse(err)
		}
		goesOn = len(held) == 0
	}
	if history != "" && (goesOn || c.calibrate || c.calibration != "") {
		return c.needsOnly(history)
	}
	if goesOn {
		return c.goOn(ctx, main, newest)
	}
	if c.calibration != "" {
		record, code := c.takeCalibration(newest, progress{})
		if code == exitDone {
			c.printf("%s", calibratedAlone(record))
		}
		return code
	}
	if c.calibrate {
		c.printf("%s", c.calibrationSteps(newest, progress{}))
		return exitDone
	}
	return c.cut(ctx, main, history, head)
}

func (c *nextCut) refuse(err error) int {
	_, _ = fmt.Fprintf(c.stderr, "cut: no baseline: %v\n", err)
	return exitNoAnswer
}

func (c *nextCut) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(c.stdout, format, args...)
}

func directoryHead(dir string) (headSet, error) {
	files := os.DirFS(dir)
	migrations, err := store.LoadMigrations(files)
	if err != nil {
		return headSet{}, err
	}
	return headSet{migrations: migrations, migrate: func(ctx context.Context, opened *store.Store) error {
		_, err := opened.MigrateVersions(ctx, files, nil)
		return err
	}}, nil
}

func (c *nextCut) cut(ctx context.Context, main, history string, head headSet) int {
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
	var needs []string
	set := head.migrations
	if history != "" {
		needs = append(needs, history)
	} else if _, _, err := releaseAt(ctx, c.repo, main); err != nil {
		needs = append(needs, needsTags)
	}
	if main != "" {
		var stale []string
		if stale, set, err = c.behindMain(ctx, main, filepath.Join(scratch, "main")); err != nil {
			return c.refuse(err)
		}
		if len(stale) > 0 {
			needs = append(needs, needsCheckoutOfMain(stale))
		}
	}
	if need := c.serverNeed(ctx, set); need != "" {
		needs = append(needs, need)
	}
	databases, need := c.databases()
	if need != "" {
		needs = append(needs, need)
	}
	if len(needs) > 0 {
		return c.needs(needs)
	}

	chosen, err := chooseSource(ctx, c.repo, main, set, databases)
	var none noCut
	if errors.As(err, &none) {
		c.printf("cut: no cut is possible now, and no file changed: %s\n", none.why)
		return exitFinding
	}
	if err != nil {
		return c.refuse(err)
	}
	tag, release, err := releaseAt(ctx, c.repo, chosen.commit)
	if err != nil {
		return c.refuse(fmt.Errorf("the history of the source commit %s holds no release: %w", chosen.commit, err))
	}
	c.printf("cut: the databases that you named: %s\n", namesOf(databases))
	c.printf("cut: the source: %s, the newest commit of main that each of them ran in full\n", chosen.commit)
	c.printf("cut: the release from which the proof upgrades: %s, %s\n", release, tag)
	c.printf("cut: the new baseline covers %d files, through version %d\n", chosen.files, chosen.cut)
	if newest, ok := pgmigrate.NewestBaseline(set); ok {
		c.printf("cut: it adds %d files to the %d that the newest baseline of main covers\n", chosen.files-len(newest.Baseline.Covers), len(newest.Baseline.Covers))
	}
	c.printf("cut: %d files of main stay outside the new baseline, because they came to main after the source commit\n", chosen.filesOfMain-chosen.files)
	for _, row := range chosen.refused {
		c.printf("cut: the new baseline does not count this row as a file that ran: %s\n", row)
	}
	c.printf("cut: the replays and the proof start now. In a Legion pod, they take 4 to 11 minutes. No file of the checkout changes before the proof holds\n")

	version := c.version(head.migrations)
	text, err := cutBaseline(ctx, c.stdout, cutInputs{server: c.server, repo: c.repo, from: chosen.commit, release: release, cut: chosen.cut, version: version, guards: guards})
	if err != nil {
		return c.refuse(fmt.Errorf("%w\n%s", err, howToDecide))
	}
	proving := filepath.Join(scratch, "migrations")
	if err := os.CopyFS(proving, os.DirFS(filepath.Join(c.repo, filepath.FromSlash(migrationsPath)))); err != nil {
		return c.refuse(err)
	}
	name := baselineName(version)
	if err := writeNewFile(filepath.Join(proving, name), text); err != nil {
		return c.refuse(err)
	}
	proved, err := directoryHead(proving)
	if err != nil {
		return c.refuse(fmt.Errorf("the checkout's migrations with the new baseline: %w", err))
	}
	newest, _ := pgmigrate.NewestBaseline(proved.migrations)
	proofLog := &verdicts{out: c.stdout}
	p := &proof{log: proofLog, server: c.server, repo: c.repo, head: proved, scratch: filepath.Join(scratch, "proof")}
	findings, err := p.prove(ctx, []pgmigrate.Migration{newest})
	if err != nil || len(findings) > 0 {
		c.printf("%s", proofLog.details.String())
	}
	if err != nil {
		return c.refuse(fmt.Errorf("the proof of the new baseline stopped, and no file of the checkout changed: %w", err))
	}
	if len(findings) > 0 {
		keep = true
		c.printf("%s", failedProof(filepath.Join(proving, name)))
		return exitFinding
	}
	pins, err := pinsText(ctx, c.repo, proved.migrations)
	if err != nil {
		return c.refuse(err)
	}
	if err := os.WriteFile(c.path(pinsPath), pins, 0o644); err != nil {
		return c.refuse(err)
	}
	if err := writeNewFile(c.path(migrationsPath+"/"+name), text); err != nil {
		return c.refuse(err)
	}
	c.printf("cut: the proof holds. Wrote these files:\n  %s\n  %s\n", migrationsPath+"/"+name, pinsPath)
	done, err := c.progress(ctx, main, newest)
	if err != nil {
		return c.refuse(err)
	}
	done.databases = namesOf(databases)
	c.printf("%s", c.calibrationSteps(newest, done))
	return exitDone
}

type verdicts struct {
	out     io.Writer
	details bytes.Buffer
}

func (v *verdicts) Write(entry []byte) (int, error) {
	if bytes.HasPrefix(entry, []byte("prove: ")) {
		return v.out.Write(entry)
	}
	return v.details.Write(entry)
}

func (c *nextCut) path(name string) string {
	return filepath.Join(c.repo, filepath.FromSlash(name))
}

func (c *nextCut) version(set []pgmigrate.Migration) int {
	const form = "20060102150405"
	now := c.now().UTC()
	if highest, err := time.Parse(form, strconv.Itoa(set[len(set)-1].Version)); err == nil && !now.Truncate(time.Second).After(highest) {
		now = highest.Add(time.Second)
	}
	version, err := strconv.Atoi(now.Format(form))
	if err != nil {
		panic(err)
	}
	return version
}

func (c *nextCut) behindMain(ctx context.Context, main, dir string) (stale []string, set []pgmigrate.Migration, err error) {
	files, err := archivedSet(ctx, c.repo, main, dir)
	if err != nil {
		return nil, nil, err
	}
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		want, err := fs.ReadFile(files, "migrations/"+entry.Name())
		if err != nil {
			return nil, nil, err
		}
		got, err := os.ReadFile(c.path(migrationsPath + "/" + entry.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		if err != nil || !bytes.Equal(want, got) {
			stale = append(stale, entry.Name())
		}
	}
	set, err = store.LoadMigrations(os.DirFS(filepath.Join(dir, "migrations")))
	if err != nil {
		return nil, nil, fmt.Errorf("the migrations of main: %w", err)
	}
	return stale, set, nil
}

func (c *nextCut) databases() ([]deployed, string) {
	if len(c.recorded) == 0 {
		return nil, needsRecorded("")
	}
	var databases []deployed
	var problems []string
	names := map[string]bool{}
	for i, value := range c.recorded {
		name, file, ok := strings.Cut(value, "=")
		switch {
		case !ok || name == "" || file == "":
			problems = append(problems, fmt.Sprintf("--recorded number %d is not <name>=<file>", i+1))
			continue
		case names[name]:
			problems = append(problems, fmt.Sprintf("two --recorded flags have the name %s", name))
			continue
		}
		names[name] = true
		text, err := os.ReadFile(file)
		if err != nil {
			var cause *fs.PathError
			if errors.As(err, &cause) {
				err = cause.Err
			}
			problems = append(problems, fmt.Sprintf("the file of %s cannot be read: %v", name, err))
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
}

func (f serverFacts) problems(template string) []string {
	var problems []string
	if f.major != 18 {
		problems = append(problems, fmt.Sprintf("the server is PostgreSQL %d, not 18", f.major))
	}
	if f.encoding != "UTF8" || f.provider != "c" || strings.ToLower(strings.ReplaceAll(f.collation, "-", "")) != "en_us.utf8" {
		problems = append(problems, fmt.Sprintf("its %s has the encoding %s and the collation %s of the provider %q, not UTF8 and en_US.utf8 of libc, and the bytes of a baseline depend on them", template, f.encoding, f.collation, f.provider))
	}
	return problems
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
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int / 10000, pg_encoding_to_char(d.encoding), d.datcollate, d.datlocprovider::text
		from pg_database d where d.datname = $1`, c.template).Scan(&facts.major, &facts.encoding, &facts.collation, &facts.provider); err != nil {
		return needsServer(fmt.Sprintf("read what the server is: %v", err))
	}
	if problems := append(facts.problems(c.template), c.extensionProblems(ctx, extensionsOf(set))...); len(problems) > 0 {
		return needsServer(strings.Join(problems, "\n   "))
	}
	return ""
}

func (c *nextCut) extensionProblems(ctx context.Context, extensions []string) []string {
	database, err := testdb.CreateScratch(ctx, c.server, c.template, "baseline_extensions")
	if err != nil {
		return []string{err.Error()}
	}
	defer func() { _ = database.Drop(ctx, c.server) }()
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
		if !strings.Contains(strings.ToLower(migration.SQL), "extension") {
			continue
		}
		tokens := tokensOf(migration.SQL)
		for i := range tokens {
			if i+2 >= len(tokens) || !strings.EqualFold(tokens[i], "create") || !strings.EqualFold(tokens[i+1], "extension") {
				continue
			}
			name := i + 2
			if strings.EqualFold(tokens[name], "if") {
				name += 3
			}
			if name < len(tokens) && !slices.Contains(extensions, tokens[name]) {
				extensions = append(extensions, tokens[name])
			}
		}
	}
	return extensions
}

func (c *nextCut) goOn(ctx context.Context, main string, newest pgmigrate.Migration) int {
	c.printf("cut: the checkout holds the baseline %s, which main does not hold, so this run goes on with that cut\n", newest.Name)
	if c.server != "" || len(c.recorded) > 0 {
		c.printf("cut: this step does not use %s or --recorded\n", urlFlag)
	}
	done, err := c.progress(ctx, main, newest)
	if err != nil {
		return c.refuse(err)
	}
	if c.calibration != "" {
		if _, code := c.takeCalibration(newest, done); code != exitDone {
			return code
		}
		if done, err = c.progress(ctx, main, newest); err != nil {
			return c.refuse(err)
		}
	}
	text, err := os.ReadFile(c.path(calibration.Path))
	if err != nil {
		return c.refuse(err)
	}
	record, err := calibration.Read(text)
	if err != nil {
		return c.refuse(fmt.Errorf("%s: %w", calibration.Path, err))
	}
	if c.calibrate || record.Baseline != newest.Name {
		c.printf("%s", c.calibrationSteps(newest, done))
		return exitDone
	}
	statements, comments, err := coveredFilesChanged(ctx, c.repo, main, newest)
	if err != nil {
		return c.refuse(err)
	}
	shards, err := storeShards(c.path(storeBuildPath))
	if err != nil {
		return c.refuse(err)
	}
	compared, err := gitLines(ctx, c.repo, "log", "-1", "--abbrev=12", "--format=%h of %cI", main)
	if err != nil {
		return c.refuse(err)
	}
	c.printf("%s", lastSteps(newest, record, done, compared[0], statements, comments, shards))
	return exitDone
}

type progress struct {
	goesOn    bool
	branch    bool
	cut       bool
	record    bool
	entry     string
	choices   bool
	databases string
	older     *calibration.Record
}

func (c *nextCut) progress(ctx context.Context, main string, newest pgmigrate.Migration) (progress, error) {
	done := progress{goesOn: true}
	committed := func(paths ...string) (bool, error) {
		changed, err := gitText(ctx, c.repo, append([]string{"status", "--porcelain", "--untracked-files=all", "--"}, paths...)...)
		return changed == "", err
	}
	ofTheBranch := func(filter string, paths ...string) ([]string, error) {
		return gitLines(ctx, c.repo, append([]string{"diff", "--name-only", "--no-renames", "--diff-filter=" + filter, main + "...HEAD", "--"}, paths...)...)
	}
	branch, err := gitText(ctx, c.repo, "branch", "--show-current")
	if err != nil {
		return done, err
	}
	branch = strings.TrimSpace(branch)
	done.branch = branch != "" && branch != "main"
	if done.cut, err = committed(migrationsPath+"/"+newest.Name, pinsPath); err != nil {
		return done, err
	}
	if done.record, err = committed(calibration.Path); err != nil {
		return done, err
	}
	entries, err := ofTheBranch("A", entriesPath)
	if err != nil {
		return done, err
	}
	for _, entry := range entries {
		text, err := gitText(ctx, c.repo, "show", "HEAD:"+entry)
		if err != nil {
			return done, err
		}
		if strings.Contains(text, "baseline") {
			done.entry = entry
		}
	}
	choices, err := ofTheBranch("AM", choicesPath)
	if err != nil {
		return done, err
	}
	done.choices = len(choices) > 0
	if text, err := gitText(ctx, c.repo, "show", main+":"+calibration.Path); err == nil {
		if older, err := calibration.Read([]byte(text)); err == nil {
			done.older = &older
		}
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

func (c *nextCut) takeCalibration(newest pgmigrate.Migration, done progress) (calibration.Record, int) {
	record, err := c.calibrationIn(newest.Name)
	if err != nil {
		_, _ = fmt.Fprintf(c.stderr, "cut: no calibration, and no file changed: %v\n%s", err, c.calibrationSteps(newest, done))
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
	class, err := runnerClass(c.path(workflowPath))
	if err != nil {
		return calibration.Record{}, err
	}
	var records []calibration.Record
	jobs := map[string]bool{}
	for _, entry := range entries {
		text, err := os.ReadFile(filepath.Join(c.calibration, entry.Name(), filepath.Base(calibration.Path)))
		if err != nil {
			continue
		}
		record, err := calibration.Read(text)
		if err != nil {
			return calibration.Record{}, fmt.Errorf("the record in %s: %w", entry.Name(), err)
		}
		switch {
		case record.Baseline != baseline:
			return calibration.Record{}, fmt.Errorf("the record in %s measured the baseline %s, and the newest baseline of the checkout is %s", entry.Name(), record.Baseline, baseline)
		case !record.Race:
			return calibration.Record{}, fmt.Errorf("the record in %s measured a binary without the race detector, which takes less time than the store's tests do", entry.Name())
		case record.Runner != class:
			return calibration.Record{}, fmt.Errorf("the record in %s measured a runner of the class %s, and %s names %s", entry.Name(), record.Runner, workflowPath, class)
		case len(records) > 0 && record.Commit != records[0].Commit:
			return calibration.Record{}, fmt.Errorf("the records measured two commits, %s and %s: give the directory of one run", records[0].Commit, record.Commit)
		}
		records = append(records, record)
		jobs[record.Job] = true
	}
	if len(records) != 3 || len(jobs) != 3 {
		return calibration.Record{}, fmt.Errorf("--calibration holds %d records of %d jobs, and a calibration is 3 records of 3 jobs: give the directory that `gh run download` filled", len(records), len(jobs))
	}
	return slices.MinFunc(records, func(a, b calibration.Record) int { return int(a.Figure(20) - b.Figure(20)) }), nil
}

func runnerClass(workflow string) (string, error) {
	text, err := os.ReadFile(workflow)
	if err != nil {
		return "", err
	}
	var read struct {
		Jobs struct {
			Calibrate struct {
				Strategy struct {
					Matrix struct {
						Runner []string `yaml:"runner"`
					} `yaml:"matrix"`
				} `yaml:"strategy"`
			} `yaml:"calibrate"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(text, &read); err != nil {
		return "", fmt.Errorf("%s: %w", workflowPath, err)
	}
	classes := read.Jobs.Calibrate.Strategy.Matrix.Runner
	if len(classes) != 1 {
		return "", fmt.Errorf("the job calibrate of %s names %d runner classes, and a calibration is of one", workflowPath, len(classes))
	}
	return classes[0], nil
}

func coveredFilesChanged(ctx context.Context, repo, main string, baseline pgmigrate.Migration) (statements []string, comments int, err error) {
	scratch, err := os.MkdirTemp("", "baseline-covered-*")
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	covered, err := archivedSet(ctx, repo, baseline.Baseline.From, filepath.Join(scratch, "source"))
	if err != nil {
		return nil, 0, err
	}
	now, err := archivedSet(ctx, repo, main, filepath.Join(scratch, "main"))
	if err != nil {
		return nil, 0, err
	}
	for _, c := range baseline.Baseline.Covers {
		older, err := fs.ReadFile(covered, "migrations/"+c.Identity.Name)
		if err != nil {
			return nil, 0, err
		}
		newer, err := fs.ReadFile(now, "migrations/"+c.Identity.Name)
		switch {
		case err == nil && bytes.Equal(older, newer):
		case err == nil && slices.Equal(tokensOf(string(older)), tokensOf(string(newer))):
			comments++
		case err == nil || errors.Is(err, fs.ErrNotExist):
			statements = append(statements, migrationsPath+"/"+c.Identity.Name)
		default:
			return nil, 0, err
		}
	}
	return statements, comments, nil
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

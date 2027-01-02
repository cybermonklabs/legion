package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed request-roles.sql
var requestRolesSQL string

const restoreManifestFile = "manifest.json"

const restoreFormat = 1

const buildMaxAge = 24 * time.Hour

var restoreMaskedColumns = []string{
	"agent_read_tokens.token_hash",
	"agent_tokens.token_hash",
	"github_connections.access_token",
	"github_connections.refresh_token",
	"people.refresh_token",
}

var restoreTableMaskedColumns = map[string][]string{
	"passkey_links":      {"passkey_links.token_sha256"},
	"push_subscriptions": {"push_deliveries.endpoint", "push_subscriptions.auth", "push_subscriptions.endpoint", "push_subscriptions.p256dh"},
}

var restoreSections = []string{"pre-data", "data", "post-data"}

const restoreSourceSchema = "loadtest_restore"

type dumpManifest struct {
	Format        *int           `json:"format"`
	SnapshotTime  string         `json:"snapshot_time"`
	StartedAt     string         `json:"started_at"`
	FinishedAt    string         `json:"finished_at"`
	Source        dumpSource     `json:"source"`
	Release       dumpRelease    `json:"release"`
	MaskedColumns []string       `json:"masked_columns"`
	Parts         []dumpPart     `json:"parts"`
	Load          []dumpLoadStep `json:"load"`
	snapshot      time.Time
	started       time.Time
	parts         map[string]bool
}

type dumpSource struct {
	Instance      string    `json:"instance"`
	Database      string    `json:"database"`
	ServerVersion string    `json:"server_version"`
	Seed          bool      `json:"seed,omitempty"`
	Copy          *dumpCopy `json:"copy,omitempty"`
}

type dumpCopy struct {
	CopyID string `json:"copy_id"`
	copyScrubIdentity
	ImageMigrated     bool   `json:"image_migrated"`
	WriteDisplayTrees bool   `json:"write_display_trees"`
	FileSearch        string `json:"file_search"`
	ScrubFinishedAt   string `json:"scrub_finished_at"`
	TitleCheckedAt    string `json:"title_checked_at"`
}

func (c dumpCopy) fields() [][2]string {
	return [][2]string{
		{"copy_id", c.CopyID}, {"rules", c.Rules}, {"seed", c.Seed}, {"private_projects", c.PrivateProjects},
		{"image_migrated", strconv.FormatBool(c.ImageMigrated)}, {"write_display_trees", strconv.FormatBool(c.WriteDisplayTrees)},
		{"file_search", c.FileSearch}, {"scrub_finished_at", c.ScrubFinishedAt}, {"title_checked_at", c.TitleCheckedAt},
	}
}

func (c dumpCopy) checkTimes(dumpStarted time.Time) error {
	if _, err := time.Parse(time.RFC3339Nano, c.ScrubFinishedAt); err != nil {
		return fmt.Errorf("source.copy's scrub_finished_at %q is not an RFC 3339 time: %w", c.ScrubFinishedAt, err)
	}
	checked, err := time.Parse(time.RFC3339Nano, c.TitleCheckedAt)
	if err != nil {
		return fmt.Errorf("source.copy's title_checked_at %q is not an RFC 3339 time: %w", c.TitleCheckedAt, err)
	}
	if checked.After(dumpStarted) {
		return fmt.Errorf("source.copy's title_checked_at %s is after the dump's start (%s), so the dump can hold production's titles: write it again with loadgen dump -of-copy", c.TitleCheckedAt, dumpStarted.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

func (c dumpCopy) emptyFields() []string {
	var empty []string
	for _, field := range c.fields() {
		if strings.TrimSpace(field[1]) == "" {
			empty = append(empty, field[0])
		}
	}
	return empty
}

// readDumpCopy reads the one copy that q's database holds, with the id of its progress. A value that
// its records lack is empty.
func readDumpCopy(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (string, dumpCopy, error) {
	var copied bool
	if err := q.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&copied); err != nil {
		return "", dumpCopy{}, fmt.Errorf("look up public.loadtest_copy_progress: %w", err)
	}
	var ids []string
	if copied {
		if err := q.QueryRow(ctx, `select coalesce(array_agg(distinct copy_id order by copy_id), '{}') from public.loadtest_copy_progress`).Scan(&ids); err != nil {
			return "", dumpCopy{}, fmt.Errorf("read the copies that the database holds: %w", err)
		}
	}
	switch len(ids) {
	case 0:
		return "", dumpCopy{}, errors.New("no copy began in this database, so it holds production's private text: scrub it with loadgen copy -scrub-only, then dump it again")
	case 1:
	default:
		return "", dumpCopy{}, fmt.Errorf("the database holds the progress of %d copies (%s), and a dump takes one: restore the dump of production afresh, scrub it once with loadgen copy -scrub-only, and dump that database", len(ids), strings.Join(ids, ", "))
	}
	var census, rules []byte
	var held dumpCopy
	if err := q.QueryRow(ctx, `with steps as (
			select step, record, to_char(done_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as ended
			from public.loadtest_copy_progress where table_name = '' and replica = 0
		)
		select (select record from steps where step = $1), (select record from steps where step = $2),
			coalesce((select ended from steps where step = $3), ''), coalesce((select ended from steps where step = $4), '')`,
		copyStepCensus, copyStepScrubRules, copyStepScrubStatistics, copyStepTitleCheck).Scan(&census, &rules, &held.ScrubFinishedAt, &held.TitleCheckedAt); err != nil {
		return "", dumpCopy{}, fmt.Errorf("read the records of copy %s: %w", ids[0], err)
	}
	var rec copyRecord
	for _, record := range []struct {
		step string
		raw  []byte
		into any
	}{{copyStepCensus, census, &rec}, {copyStepScrubRules, rules, &held.copyScrubIdentity}} {
		if record.raw == nil {
			continue
		}
		if err := json.Unmarshal(record.raw, record.into); err != nil {
			return "", dumpCopy{}, fmt.Errorf("decode the record %s of copy %s: %w", record.step, ids[0], err)
		}
	}
	held.CopyID, held.ImageMigrated, held.WriteDisplayTrees, held.FileSearch = rec.CopyID, rec.ImageMigrated, rec.WriteDisplayTrees, rec.FileSearch
	return ids[0], held, nil
}

func (s dumpSource) copyKind() string {
	if s.Seed {
		return copySourceSeed
	}
	return copySourceDump
}

type dumpRelease struct {
	Image         string `json:"image"`
	LastMigration string `json:"last_migration"`
}

type dumpPart struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Bytes  *int64 `json:"bytes"`
}

type dumpLoadStep struct {
	Part    string   `json:"part"`
	Section string   `json:"section,omitempty"`
	Table   string   `json:"table,omitempty"`
	Columns []string `json:"columns,omitempty"`
}

var (
	restoreSHA256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	restoreIdentPattern  = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
)

func readDumpManifest(dir, wantSHA256 string) (*dumpManifest, []byte, error) {
	raw, err := os.ReadFile(filepath.Join(dir, restoreManifestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("%s holds no %s: the writer writes it last, so this is an unfinished dump", dir, restoreManifestFile)
	}
	if err != nil {
		return nil, nil, err
	}
	if held := sha256Hex(raw); wantSHA256 != "" && held != wantSHA256 {
		return nil, nil, fmt.Errorf("%s in %s has SHA-256 %s, and -dump-manifest-sha256 names %s, so this is not the dump that was asked for: nothing was loaded; give the directory of the dump whose %s has that hash", restoreManifestFile, dir, held, wantSHA256, restoreManifestFile)
	}
	var m dumpManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, nil, fmt.Errorf("%s does not decode as a dump manifest: %w", restoreManifestFile, err)
	}
	if m.Format == nil {
		return nil, nil, fmt.Errorf("%s lacks format", restoreManifestFile)
	}
	if *m.Format != restoreFormat {
		return nil, nil, fmt.Errorf("%s has format %d; this restore reads format %d alone", restoreManifestFile, *m.Format, restoreFormat)
	}
	for _, f := range []struct{ name, value string }{
		{"snapshot_time", m.SnapshotTime}, {"started_at", m.StartedAt}, {"finished_at", m.FinishedAt},
		{"source.instance", m.Source.Instance}, {"source.database", m.Source.Database},
		{"source.server_version", m.Source.ServerVersion},
		{"release.image", m.Release.Image}, {"release.last_migration", m.Release.LastMigration},
	} {
		if strings.TrimSpace(f.value) == "" {
			return nil, nil, fmt.Errorf("%s lacks %s, or holds it empty", restoreManifestFile, f.name)
		}
	}
	for _, f := range []struct{ name, value string }{{"snapshot_time", m.SnapshotTime}, {"started_at", m.StartedAt}, {"finished_at", m.FinishedAt}} {
		at, err := time.Parse(time.RFC3339Nano, f.value)
		if err != nil {
			return nil, nil, fmt.Errorf("%s's %s %q is not an RFC 3339 time: %w", restoreManifestFile, f.name, f.value, err)
		}
		switch f.name {
		case "snapshot_time":
			m.snapshot = at.UTC()
		case "started_at":
			m.started = at.UTC()
		}
	}
	if m.Source.Seed && m.Source.Copy != nil {
		return nil, nil, fmt.Errorf("%s says that its source is a seed (source.seed) and a scrubbed copy (source.copy), and a dump is of one of them: write the dump again with loadgen dump", restoreManifestFile)
	}
	if m.Source.Copy != nil {
		if empty := m.Source.Copy.emptyFields(); len(empty) > 0 {
			return nil, nil, fmt.Errorf("%s's source.copy lacks %s, or holds it empty: write the dump again with loadgen dump -of-copy", restoreManifestFile, strings.Join(empty, ", "))
		}
		if err := m.Source.Copy.checkTimes(m.started); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", restoreManifestFile, err)
		}
	}
	for _, list := range []struct {
		name string
		n    int
	}{{"masked_columns", len(m.MaskedColumns)}, {"parts", len(m.Parts)}, {"load", len(m.Load)}} {
		if list.n == 0 {
			return nil, nil, fmt.Errorf("%s lacks %s, or holds it empty", restoreManifestFile, list.name)
		}
	}
	m.parts = map[string]bool{}
	for i, p := range m.Parts {
		switch {
		case p.Name == "":
			return nil, nil, fmt.Errorf("%s: parts[%d] lacks name", restoreManifestFile, i)
		case p.SHA256 == "":
			return nil, nil, fmt.Errorf("%s: part %s lacks sha256", restoreManifestFile, p.Name)
		case p.Bytes == nil:
			return nil, nil, fmt.Errorf("%s: part %s lacks bytes", restoreManifestFile, p.Name)
		case !restoreSHA256Pattern.MatchString(p.SHA256):
			return nil, nil, fmt.Errorf("%s: part %s's sha256 %q is not 64 lower-case hex digits", restoreManifestFile, p.Name, p.SHA256)
		case *p.Bytes < 0:
			return nil, nil, fmt.Errorf("%s: part %s has %d bytes", restoreManifestFile, p.Name, *p.Bytes)
		case !filepath.IsLocal(filepath.FromSlash(p.Name)) || p.Name == restoreManifestFile:
			return nil, nil, fmt.Errorf("%s: part %q is no file of the dump's prefix", restoreManifestFile, p.Name)
		case m.parts[p.Name]:
			return nil, nil, fmt.Errorf("%s lists part %s twice", restoreManifestFile, p.Name)
		}
		m.parts[p.Name] = true
	}
	loaded := map[string]bool{}
	for i, step := range m.Load {
		if err := step.check(m.parts); err != nil {
			return nil, nil, fmt.Errorf("%s: load[%d]: %w", restoreManifestFile, i, err)
		}
		loaded[step.Part] = true
	}
	for _, p := range m.Parts {
		if !loaded[p.Name] {
			return nil, nil, fmt.Errorf("%s: no load step loads part %s", restoreManifestFile, p.Name)
		}
	}
	return &m, raw, nil
}

func (s dumpLoadStep) check(parts map[string]bool) error {
	if s.Part == "" {
		return errors.New("lacks part")
	}
	if !parts[s.Part] {
		return fmt.Errorf("names part %s, which parts does not list", s.Part)
	}
	switch {
	case s.Section != "":
		if !slices.Contains(restoreSections, s.Section) {
			return fmt.Errorf("names section %q of %s; a section is one of %s", s.Section, s.Part, strings.Join(restoreSections, ", "))
		}
	case strings.HasSuffix(s.Part, ".sql"):
	case strings.HasSuffix(s.Part, ".copy"):
		if !restoreIdentPattern.MatchString(s.Table) {
			return fmt.Errorf("the .copy part %s names table %q, not a table name", s.Part, s.Table)
		}
		if len(s.Columns) == 0 {
			return fmt.Errorf("the .copy part %s names no columns", s.Part)
		}
		for _, c := range s.Columns {
			if !restoreIdentPattern.MatchString(c) {
				return fmt.Errorf("the .copy part %s names column %q, not a column name", s.Part, c)
			}
		}
	default:
		return fmt.Errorf("part %s names no section and is no .sql or .copy part", s.Part)
	}
	if s.Section == "" && !strings.HasSuffix(s.Part, ".copy") && (s.Table != "" || len(s.Columns) > 0) {
		return fmt.Errorf("names a table or columns for %s, which is no .copy part", s.Part)
	}
	return nil
}

func (m *dumpManifest) holdsTable(table string) bool {
	return slices.ContainsFunc(m.Load, func(s dumpLoadStep) bool {
		return strings.HasSuffix(s.Part, ".copy") && s.Table == table
	})
}

func (m *dumpManifest) checkMaskedColumns() error {
	want := slices.Clone(restoreMaskedColumns)
	for table, columns := range restoreTableMaskedColumns {
		if m.holdsTable(table) {
			want = append(want, columns...)
		}
	}
	want = slices.DeleteFunc(want, func(column string) bool { return slices.Contains(m.MaskedColumns, column) })
	if len(want) > 0 {
		slices.Sort(want)
		return fmt.Errorf("%s does not name %s among its masked columns, so the dump may hold real values there", restoreManifestFile, strings.Join(want, ", "))
	}
	return nil
}

// checkCopyRules refuses before the load what loadgen copy would refuse after it (requireScrubIdentity).
func (m *dumpManifest) checkCopyRules() error {
	if m.Source.Copy == nil {
		return nil
	}
	rules, err := copyScrubRules()
	if err != nil {
		return fmt.Errorf("digest the scrub's rules: %w", err)
	}
	if m.Source.Copy.Rules != rules {
		return fmt.Errorf("the copy %s that this dump holds was scrubbed by the rules %s, and this program's rules are %s, so its loadgen copy would not go on with it: nothing was loaded; restore the dump with a build that has those rules, or scrub a restore of production's dump with this build (loadgen copy -scrub-only) and dump that copy",
			m.Source.Copy.CopyID, m.Source.Copy.Rules, rules)
	}
	return nil
}

func sumDumpPart(dir, name string) (string, int64, error) {
	f, err := os.Open(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return "", 0, fmt.Errorf("part %s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, fmt.Errorf("part %s: %w", name, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func verifyDumpParts(dir string, m *dumpManifest) error {
	for _, p := range m.Parts {
		sum, n, err := sumDumpPart(dir, p.Name)
		if err != nil {
			return err
		}
		if n != *p.Bytes {
			return fmt.Errorf("part %s holds %d bytes; the manifest says %d", p.Name, n, *p.Bytes)
		}
		if sum != p.SHA256 {
			return fmt.Errorf("part %s has SHA-256 %s; the manifest says %s", p.Name, sum, p.SHA256)
		}
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name != restoreManifestFile && !m.parts[name] {
			return fmt.Errorf("the dump's prefix holds %s, which the manifest does not list", name)
		}
		return nil
	})
}

type restoreTarget struct {
	database  string
	env       []string
	outputDir string
	stdin     io.Reader
	stdout    io.Writer // nil keeps what a program prints with its errors
}

func newRestoreTarget(dsn string) (restoreTarget, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return restoreTarget{}, fmt.Errorf("the target DSN does not parse: %w", err)
	}
	env := []string{
		"PGHOST=" + cfg.Host, "PGPORT=" + strconv.Itoa(int(cfg.Port)), "PGUSER=" + cfg.User,
		"PGPASSWORD=" + cfg.Password, "PGDATABASE=" + cfg.Database, "PGSSLMODE=" + dsnSSLMode(dsn),
		"PGAPPNAME=loadgen restore",
	}
	return restoreTarget{database: cfg.Database, env: env}, nil
}

var keywordSSLMode = regexp.MustCompile(`(?:^|\s)sslmode\s*=\s*'?([a-z-]+)`)

func dsnSSLMode(dsn string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		if u, err := url.Parse(dsn); err == nil && u.Query().Get("sslmode") != "" {
			return u.Query().Get("sslmode")
		}
		return "prefer"
	}
	if m := keywordSSLMode.FindStringSubmatch(dsn); m != nil {
		return m[1]
	}
	return "prefer"
}

// restorePGOptions are the settings of each session of pg_restore. No build of an index may ask for
// parallel workers, since a server that has none to give refuses the build of a bm25 index. Each build
// sorts in maintenance_work_mem, and a vector graph that outgrows it is built one row at a time, so
// the server's default of 64 MB is too little; -jobs builds run at one time, each with its own.
var restorePGOptions = "-c max_parallel_maintenance_workers=0 -c maintenance_work_mem=2GB"

// run runs program on the target. A server's answer quotes the row that it refuses, so the
// program's output goes whole into a file of t.outputDir that only its owner may read, and the log
// gets what restoreFaults takes from it.
func (t restoreTarget) run(ctx context.Context, logger *log.Logger, program string, args ...string) error {
	if program == "pg_restore" {
		// pg_restore names the TOC entry that fails only where it is verbose.
		args = append([]string{"--verbose"}, args...)
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = append(os.Environ(), t.env...)
	if program == "pg_restore" {
		cmd.Env = append(cmd.Env, "PGOPTIONS="+restorePGOptions)
	}
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = t.stdin, &out, &out
	if t.stdout != nil {
		cmd.Stdout = t.stdout
	}
	err := cmd.Run()
	if out.Len() > 0 {
		exit := "exit status 0"
		if err != nil {
			exit = err.Error()
		}
		faults := ""
		if named := restoreFaults(program, args, out.String()); len(named) > 0 {
			faults = ": " + strings.Join(named, "; ")
		}
		logger.Printf("%s: %s, %d lines of output in %s%s", program, exit, bytes.Count(out.Bytes(), []byte("\n")), t.keepOutput(program, out.Bytes()), faults)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", program, strings.Join(args, " "), err)
	}
	return nil
}

// keepOutput returns the name of the file it writes. A restore of hours does not end because its
// output found no room, so the name says why there is no file.
func (t restoreTarget) keepOutput(program string, output []byte) string {
	f, err := os.CreateTemp(t.outputDir, "loadgen-"+program+"-*.log")
	if err != nil {
		return "no file (" + err.Error() + ")"
	}
	_, err = f.Write(output)
	if err = errors.Join(err, f.Close()); err != nil {
		return f.Name() + ", which is not whole (" + err.Error() + ")"
	}
	return f.Name()
}

// restoreKnownFaults are faults whose words are the same whatever the row holds. pg_restore prints
// no SQLSTATE, so only these say in the log why it failed.
var restoreKnownFaults = []string{
	"parallel index build: could not launch any workers",
	"canceling statement due to statement timeout",
	"server closed the connection unexpectedly",
	"No space left on device",
	"out of memory",
}

var (
	restoreFailedEntry = regexp.MustCompile(`(?m)^pg_restore: from TOC entry (\d+);`)
	restoreListEntry   = regexp.MustCompile(`(?m)^(\d+); \d+ \d+ (.*) \S*$`)
)

// restoreFaults names where and why program failed, from output in which a row's text can stand
// anywhere, even as a line that reads as the program's own. So it takes from pg_restore's output only
// the numbers of TOC entries, whose names it reads in the list that pg_restore was given, and from
// psql's output the line and the SQLSTATE of the first error, at which ON_ERROR_STOP ends the script.
func restoreFaults(program string, args []string, output string) []string {
	var faults []string
	switch program {
	case "pg_restore":
		names := map[string]string{}
		for _, arg := range args {
			if list, ok := strings.CutPrefix(arg, "--use-list="); ok {
				entries, _ := os.ReadFile(list)
				for _, entry := range restoreListEntry.FindAllStringSubmatch(string(entries), -1) {
					names[entry[1]] = "at " + entry[2]
				}
			}
		}
		for _, failed := range restoreFailedEntry.FindAllStringSubmatch(output, -1) {
			if name := names[failed[1]]; name != "" && !slices.Contains(faults, name) {
				faults = append(faults, name)
			}
		}
	case "psql":
		script := args[len(args)-1]
		if script == "-" {
			script = "<stdin>"
		}
		if failed := regexp.MustCompile(`(?m)^psql:` + regexp.QuoteMeta(script) + `:(\d+): (?:ERROR|FATAL|PANIC):  ([0-9A-Z]{5}):`).FindStringSubmatch(output); failed != nil {
			faults = append(faults, "at line "+failed[1]+" of the script (SQLSTATE "+failed[2]+")")
		}
	}
	for _, fault := range restoreKnownFaults {
		if strings.Contains(output, fault) {
			faults = append(faults, fault)
		}
	}
	return faults
}

type restoreOptions struct {
	Dir        string
	Sealed     *sealedDump
	DumpPrefix string
	Start      time.Time
	Jobs       int
	OutputDir  string
	Accept     *acceptedDump

	AcceptPrivate  *acceptedPrivateProjects
	ManifestSHA256 string
}

func restoreDump(ctx context.Context, dsn string, opts restoreOptions, logger *log.Logger) (copySource, error) {
	m, raw, err := readDumpManifest(opts.Dir, opts.ManifestSHA256)
	if err != nil {
		return copySource{}, err
	}
	if err := m.checkMaskedColumns(); err != nil {
		return copySource{}, err
	}
	if err := m.checkCopyRules(); err != nil {
		return copySource{}, err
	}
	if m.Source.Seed && opts.AcceptPrivate != nil {
		return copySource{}, fmt.Errorf("-%s goes with production's data alone, and %s says that the dump's source is a seed (source.seed), whose projects are made up: leave the flag out", acceptPrivateFlag, restoreManifestFile)
	}
	logger.Printf("the dump's snapshot is at %s; the restore, which starts the copy's build, starts at %s",
		m.snapshot.Format(time.RFC3339Nano), opts.Start.UTC().Format(time.RFC3339Nano))
	source := copySource{SnapshotTime: m.snapshot, BuildStartedAt: opts.Start.UTC()}
	if err := source.checkFresh(opts.Accept); err != nil {
		return copySource{}, err
	}
	if a := source.AcceptedDump; a != nil {
		logger.Printf("accepted the dump by -%s, %.2f hours old at the build's start: %s", acceptDumpFlag, a.AgeHours, a.Reason)
	}
	if opts.Sealed != nil {
		err = opts.Sealed.verify(ctx, m, logger)
	} else {
		err = verifyDumpParts(opts.Dir, m)
	}
	if err != nil {
		return copySource{}, err
	}
	target, err := newRestoreTarget(dsn)
	if err != nil {
		return copySource{}, err
	}
	target.outputDir = opts.OutputDir
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return copySource{}, fmt.Errorf("connect to the target: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var tables int
	if err := conn.QueryRow(ctx, `select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p')`).Scan(&tables); err != nil {
		return copySource{}, fmt.Errorf("read the target's tables: %w", err)
	}
	if tables > 0 {
		return copySource{}, fmt.Errorf("the target database holds %d tables in public; the restore loads an empty database", tables)
	}
	listDir, err := os.MkdirTemp("", "loadgen-restore-toc-")
	if err != nil {
		return copySource{}, err
	}
	defer func() { _ = os.RemoveAll(listDir) }()
	tocs, err := readDumpTOCs(ctx, opts.Dir, m, listDir)
	if err != nil {
		return copySource{}, err
	}
	var extensions []string
	for _, toc := range tocs {
		extensions = append(extensions, toc.extensions...)
	}
	slices.Sort(extensions)
	extensions = slices.Compact(extensions)
	missing, err := missingExtensions(ctx, conn, extensions)
	if err != nil {
		return copySource{}, err
	}
	if len(missing) > 0 {
		return copySource{}, fmt.Errorf("the target's server offers no extension %s, which the dump creates", strings.Join(missing, ", "))
	}
	if err := makeRequestRoles(ctx, conn); err != nil {
		return copySource{}, err
	}
	for _, part := range sortedKeys(tocs) {
		if len(tocs[part].extensions) == 0 {
			continue
		}
		path := filepath.Join(opts.Dir, filepath.FromSlash(part))
		if err := target.run(ctx, logger, "pg_restore", "--use-list="+tocs[part].extensionList, "--no-owner", "--no-privileges",
			"--exit-on-error", "--dbname="+target.database, path); err != nil {
			return copySource{}, fmt.Errorf("create the extensions of %s: %w", part, err)
		}
	}
	logger.Printf("created the dump's extensions: %s", strings.Join(extensions, ", "))
	for i, step := range m.Load {
		path := filepath.Join(opts.Dir, filepath.FromSlash(step.Part))
		started := time.Now()
		switch {
		case opts.Sealed != nil:
			err = opts.Sealed.load(ctx, conn, target, logger, step, tocs[step.Part].restList, opts.Jobs)
		case step.Section == "data":
			err = target.restoreRows(ctx, conn.Config(), logger, tocs[step.Part].restList, opts.Jobs, path)
		case step.Section != "":
			err = target.restoreSection(ctx, logger, step.Section, tocs[step.Part].restList, opts.Jobs, path)
		case strings.HasSuffix(step.Part, ".sql"):
			err = target.runScript(ctx, logger, path)
		default:
			err = copyPartInto(ctx, conn, path, step)
		}
		if err != nil {
			return copySource{}, fmt.Errorf("load step %d (%s%s): %w", i, step.Part, sectionSuffix(step.Section), err)
		}
		logger.Printf("loaded step %d: %s%s in %s", i, step.Part, sectionSuffix(step.Section), time.Since(started).Round(time.Millisecond))
	}
	if err := emptyRestoredUnwritten(ctx, conn, logger); err != nil {
		return copySource{}, err
	}
	if _, err := conn.Exec(ctx, `analyze`); err != nil {
		return copySource{}, fmt.Errorf("analyze the restored database: %w", err)
	}
	restored := time.Now().UTC()
	src := copySource{
		Kind: m.Source.copyKind(), SnapshotTime: m.snapshot, BuildStartedAt: opts.Start.UTC(), DumpPrefix: opts.DumpPrefix,
		ManifestSHA256: sha256Hex(raw), ReleaseLastMigration: m.Release.LastMigration, RestoredAt: &restored,
		AcceptedDump: source.AcceptedDump,
	}
	if m.Source.Copy != nil {
		src, err = recordScrubbedDump(ctx, conn, src, scrubbedDump{
			DumpPrefix: opts.DumpPrefix, ManifestSHA256: src.ManifestSHA256, DumpedAt: m.started, of: *m.Source.Copy,
		})
	} else {
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := writeRestoreSource(ctx, tx, src); err != nil {
				return err
			}
			return writeRestoreProjects(ctx, tx, m.snapshot)
		})
	}
	if err != nil {
		return copySource{}, err
	}
	if opts.AcceptPrivate != nil {
		if err := opts.AcceptPrivate.requireHeld(ctx, conn); err != nil {
			return copySource{}, err
		}
		src.AcceptedPrivateProjects = opts.AcceptPrivate
		if err := writeRestoreSource(ctx, conn, src); err != nil {
			return copySource{}, err
		}
	}
	return src, nil
}

type scrubbedDump struct {
	DumpPrefix          string    `json:"dump_prefix"`
	ManifestSHA256      string    `json:"manifest_sha256"`
	DumpedAt            time.Time `json:"dumped_at"`
	FirstBuildStartedAt time.Time `json:"first_build_started_at"`
	of                  dumpCopy
}

// recordScrubbedDump gives the source record that the dump of a scrubbed copy carried the times and the
// exception of own, this restore: the judge counts the age of the copy's data to build_started_at, and
// the first restore's start would hide the time that the dump waited. The census gets the same record,
// because copy.json takes its source from there and loadgen copy does not renew it. It keeps its own
// accepted projects, since loadgen copy holds the list of each later run to them.
func recordScrubbedDump(ctx context.Context, conn *pgx.Conn, own copySource, dump scrubbedDump) (copySource, error) {
	src, recorded, err := readRestoreSource(ctx, conn)
	const again = "this database is no copy to go on with: drop it, and restore a dump that loadgen dump -of-copy wrote"
	switch {
	case err != nil:
		return copySource{}, err
	case !recorded:
		return copySource{}, fmt.Errorf("%s says that its source is a scrubbed copy, and the dump carried no source record (%s.source); %s", restoreManifestFile, restoreSourceSchema, again)
	case src.Kind != copySourceDump:
		return copySource{}, fmt.Errorf("%s says that its source is a scrubbed copy, and the source record that the dump carried is of kind %q, not %s; %s", restoreManifestFile, src.Kind, copySourceDump, again)
	case !src.SnapshotTime.Equal(own.SnapshotTime):
		return copySource{}, fmt.Errorf("%s's snapshot_time is %s, and the source record that the dump carried has the snapshot at %s; %s",
			restoreManifestFile, own.SnapshotTime.Format(time.RFC3339Nano), src.SnapshotTime.UTC().Format(time.RFC3339Nano), again)
	}
	_, held, err := readDumpCopy(ctx, conn)
	if err != nil {
		return copySource{}, fmt.Errorf("compare %s's source.copy with the records that the dump carried: %w; %s", restoreManifestFile, err, again)
	}
	var others []string
	carried := held.fields()
	for i, named := range dump.of.fields() {
		if named != carried[i] {
			others = append(others, fmt.Sprintf("%s %q, and the records say %q", named[0], named[1], carried[i][1]))
		}
	}
	if len(others) > 0 {
		return copySource{}, fmt.Errorf("%s's source.copy differs from the records that the dump carried: it says %s; %s", restoreManifestFile, strings.Join(others, "; "), again)
	}
	dump.FirstBuildStartedAt = src.BuildStartedAt
	if src.ScrubbedDump != nil {
		dump.FirstBuildStartedAt = src.ScrubbedDump.FirstBuildStartedAt
	}
	src.BuildStartedAt, src.RestoredAt, src.AcceptedDump, src.ScrubbedDump = own.BuildStartedAt, own.RestoredAt, own.AcceptedDump, &dump
	record, err := json.Marshal(src)
	if err != nil {
		return copySource{}, err
	}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := writeRestoreSource(ctx, tx, src); err != nil {
			return err
		}
		census, err := tx.Exec(ctx, `update public.loadtest_copy_progress set record = jsonb_set(record, '{source}', ($1::jsonb - 'accepted_private_projects') ||
				jsonb_strip_nulls(jsonb_build_object('accepted_private_projects', record #> '{source,accepted_private_projects}')))
			where copy_id = $2 and step = $3 and table_name = '' and replica = 0`, record, dump.of.CopyID, copyStepCensus)
		if err != nil {
			return fmt.Errorf("renew the source in the census of copy %s: %w", dump.of.CopyID, err)
		}
		if n := census.RowsAffected(); n != 1 {
			return fmt.Errorf("public.loadtest_copy_progress holds %d censuses under the id %s, not one, so copy.json would name the first restore's start as the start of this build; %s", n, dump.of.CopyID, again)
		}
		return writeRestoreProjects(ctx, tx, src.SnapshotTime)
	}); err != nil {
		return copySource{}, err
	}
	return src, nil
}

func (t restoreTarget) restoreSection(ctx context.Context, logger *log.Logger, section, list string, jobs int, archive ...string) error {
	args := []string{"--section=" + section, "--use-list=" + list, "--no-owner", "--no-privileges", "--exit-on-error"}
	if jobs > 1 {
		args = append(args, "--jobs="+strconv.Itoa(jobs))
	}
	args = append(args, "--dbname="+t.database)
	return t.run(ctx, logger, "pg_restore", append(args, archive...)...)
}

func (t restoreTarget) runScript(ctx context.Context, logger *log.Logger, script string) error {
	return t.run(ctx, logger, "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-v", "VERBOSITY=verbose", "-f", script)
}

func sectionSuffix(section string) string {
	if section == "" {
		return ""
	}
	return " --section=" + section
}

var (
	tocExtension        = regexp.MustCompile(`^\d+; \d+ \d+ EXTENSION - (\S+)`)
	tocExtensionComment = regexp.MustCompile(`^\d+; \d+ \d+ COMMENT - EXTENSION \S+`)
)

type dumpTOC struct {
	extensionList, restList string
	extensions              []string
}

func readDumpTOCs(ctx context.Context, dir string, m *dumpManifest, listDir string) (map[string]dumpTOC, error) {
	tocs := map[string]dumpTOC{}
	for _, step := range m.Load {
		if _, read := tocs[step.Part]; read || step.Section == "" {
			continue
		}
		toc, err := readDumpTOC(ctx, filepath.Join(dir, filepath.FromSlash(step.Part)), filepath.Join(listDir, strconv.Itoa(len(tocs))))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", step.Part, err)
		}
		tocs[step.Part] = toc
	}
	return tocs, nil
}

func readDumpTOC(ctx context.Context, path, base string) (dumpTOC, error) {
	out, err := exec.CommandContext(ctx, "pg_restore", "--list", path).Output()
	if err != nil {
		return dumpTOC{}, fmt.Errorf("pg_restore --list: %w", err)
	}
	var toc dumpTOC
	var extensionLines, restLines []string
	for line := range strings.Lines(string(out)) {
		switch {
		case tocExtension.MatchString(line):
			extensionLines = append(extensionLines, line)
			toc.extensions = append(toc.extensions, tocExtension.FindStringSubmatch(line)[1])
		case tocExtensionComment.MatchString(line):
		default:
			restLines = append(restLines, line)
		}
	}
	toc.extensionList, toc.restList = base+"-extensions.list", base+"-rest.list"
	if err := os.WriteFile(toc.extensionList, []byte(strings.Join(extensionLines, "")), 0o600); err != nil {
		return dumpTOC{}, err
	}
	if err := os.WriteFile(toc.restList, []byte(strings.Join(restLines, "")), 0o600); err != nil {
		return dumpTOC{}, err
	}
	return toc, nil
}

func missingExtensions(ctx context.Context, conn *pgx.Conn, names []string) ([]string, error) {
	rows, err := conn.Query(ctx, `select n from unnest($1::text[]) n
		where not exists (select from pg_available_extensions a where a.name = n) order by n`, names)
	if err != nil {
		return nil, fmt.Errorf("read the target's available extensions: %w", err)
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the target's available extensions: %w", err)
	}
	return missing, nil
}

// makeRequestRoles makes the roles of Dispatch's migrations (request-roles.sql), where the server
// lacks them. Roles belong to the whole server, so a second restore into it finds them made. Every
// restore calls it, a dump without a policy too, because the migrations that run after the restore
// name the roles. It needs a login that may create roles, as those migrations do.
func makeRequestRoles(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, requestRolesSQL); err != nil {
		return fmt.Errorf("make the roles of Dispatch's migrations: %w", err)
	}
	return nil
}

func copyPartInto(ctx context.Context, conn *pgx.Conn, path string, step dumpLoadStep) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return copyRowsInto(ctx, conn, f, step)
}

func copyRowsInto(ctx context.Context, conn *pgx.Conn, rows io.Reader, step dumpLoadStep) error {
	cols := make([]string, len(step.Columns))
	for i, c := range step.Columns {
		cols[i] = pgx.Identifier{c}.Sanitize()
	}
	sql := fmt.Sprintf("copy %s (%s) from stdin", pgx.Identifier{"public", step.Table}.Sanitize(), strings.Join(cols, ", "))
	if _, err := conn.PgConn().CopyFrom(ctx, rows, sql); err != nil {
		return withoutRowText(err)
	}
	return nil
}

func writeRestoreSource(ctx context.Context, conn copyExecer, src copySource) error {
	record, err := json.Marshal(src)
	if err != nil {
		return err
	}
	for _, stmt := range []string{
		`create schema if not exists ` + restoreSourceSchema,
		`create table if not exists ` + restoreSourceSchema + `.source (
			singleton boolean primary key default true check (singleton), record jsonb not null)`,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("record the source: %w", err)
		}
	}
	if _, err := conn.Exec(ctx, `insert into `+restoreSourceSchema+`.source (record) values ($1)
		on conflict (singleton) do update set record = excluded.record`, record); err != nil {
		return fmt.Errorf("record the source: %w", err)
	}
	return nil
}

const (
	restoreProjectsColumnSQL = `alter table ` + restoreSourceSchema + `.source add column if not exists projects jsonb`
	restoreProjectsTime      = ` at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`
	restoreProjectsSQL       = `update ` + restoreSourceSchema + `.source set projects = (
		select jsonb_build_object(
			'read_at', to_char($1::timestamptz` + restoreProjectsTime + `,
			'public_projects', coalesce(jsonb_agg(p.key order by p.key collate "C"), '[]'),
			'count', count(*),
			'created_at', coalesce(jsonb_object_agg(p.key, to_char(p.created_at` + restoreProjectsTime + `), '{}'))
		from public.projects p)
		where projects is null`
)

func writeRestoreProjects(ctx context.Context, conn copyExecer, snapshot time.Time) error {
	if _, err := conn.Exec(ctx, restoreProjectsColumnSQL); err != nil {
		return fmt.Errorf("keep the restored projects: %w", withoutRowText(err))
	}
	if _, err := conn.Exec(ctx, restoreProjectsSQL, snapshot); err != nil {
		return fmt.Errorf("keep the restored projects: %w", withoutRowText(err))
	}
	return nil
}

func readRestoreSource(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (copySource, bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, `select to_regclass($1) is not null`, restoreSourceSchema+".source").Scan(&exists); err != nil {
		return copySource{}, false, fmt.Errorf("read the restore's source record: %w", err)
	}
	if !exists {
		return copySource{}, false, nil
	}
	var raw []byte
	err := q.QueryRow(ctx, `select record from `+restoreSourceSchema+`.source`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return copySource{}, false, nil
	}
	if err != nil {
		return copySource{}, false, fmt.Errorf("read the restore's source record: %w", err)
	}
	var src copySource
	if err := json.Unmarshal(raw, &src); err != nil {
		return copySource{}, false, fmt.Errorf("decode the restore's source record: %w", err)
	}
	return src, true, nil
}

func readDSNFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read -dsn-file: %w", err)
	}
	dsn := strings.TrimSpace(string(raw))
	if dsn == "" {
		return "", fmt.Errorf("-dsn-file %s is empty", path)
	}
	return dsn, nil
}

// restoredLine names a scrubbed copy's modes as the flags that loadgen copy goes on with it by, since a
// run in another mode is refused.
func restoredLine(src copySource) (string, error) {
	record, err := json.Marshal(src)
	if err != nil {
		return "", err
	}
	restored := "the " + src.Kind
	if src.ScrubbedDump != nil {
		of := src.ScrubbedDump.of
		modes := "-file-search " + of.FileSearch
		if of.ImageMigrated {
			modes += " -image-migrated"
		}
		if of.WriteDisplayTrees {
			modes += " -write-display-trees"
		}
		restored = fmt.Sprintf("the dump of the scrubbed copy %s, made with image_migrated %t: go on with it by loadgen copy -copy-id %s -multiple N %s", of.CopyID, of.ImageMigrated, of.CopyID, modes)
	}
	return fmt.Sprintf("restored %s; the copy's source: %s", restored, record), nil
}

func runRestore(args []string) error {
	flags := newCommandFlagSet("restore", "(-dump <dir> [-dump-manifest-sha256 <hex>] | -dump-bucket <bucket> (-dump-key-secret <version> | -dump-key-file <file>) -dump-manifest-sha256 <hex>) -dump-prefix <prefix> [-accept-dump <snapshot time> -accept-dump-reason <text>] [-accept-private-projects <file> -accept-private-reason <text>] -dsn-file <file> [-jobs <n>] | -seed-manifest <replay manifest> -seed-issue <key> -seed-dir <dir> -dsn-file <file> [-seed-wait <d>] [-jobs <n>]",
		`Restores a dump of production's dispatch database into an empty database, and records the dump
as the copy's source (copy.json's source), with the restore's start as the start of the copy's
build (its build_started_at). The dump is one prefix of the dump's bucket, mounted or copied: its
manifest.json and every part it lists. A dump that loadgen dump wrote of a seeded database is
restored in the same way; its manifest says that its source is a seed (source.seed), so the copy's
source is recorded as a seed, not as a dump of production.

A dump that loadgen dump -of-copy wrote of a scrubbed copy (source.copy) carries the source that the
copy's own restore recorded, and the scrub's progress, so that loadgen copy finds the scrub done and
only multiplies. The restore keeps that record's snapshot and dump of production. The start of the
build, the time of the restore and the exception for the dump's age become its own, there and in the
copy's census, from which copy.json takes its source; scrubbed_dump names this dump and the start of
the first restore. Before it loads anything, it refuses such a dump whose source.copy lacks a value,
whose title check ended after the dump began, or whose scrub had other rules than this program's,
which loadgen copy would refuse too. Once the dump is loaded, it refuses one that carries no source
record, a record with another snapshot than the manifest's, or a copy that differs from source.copy.
Its last log line names the copy's id and modes, which loadgen copy must be given again.

With -dump, -dump-manifest-sha256 has it take only the dump whose manifest.json has that SHA-256,
and refuse another before it reads what the manifest says.

Before it loads anything, it refuses a manifest that lacks a field, has another format or does not
name each column of the masking decision as masked, while more masked columns are taken; a part
whose SHA-256 or size differs, naming it;
a dump whose snapshot is more than 24 hours before the restore's own start, printing both times,
unless -accept-dump names that snapshot;
and an extension the dump creates that the target's server does not offer, naming it. It then
makes the roles of Dispatch's migrations that the target's server lacks, creates the dump's
extensions from its custom-format parts, leaving out their comments, and loads the parts in the
manifest's load order: pg_restore --section for a custom-format part, psql -v ON_ERROR_STOP=1 for a
.sql part, and COPY ... FROM STDIN for a .copy part. The rows of a table that holds more than one
job's share of the archive's bytes go to the server over 6 connections of its own; the archive must be
of version 1.16 (PostgreSQL 17 and 18). What pg_restore or psql prints can quote a row,
so it goes into a file beside -dsn-file that only its owner may read; the log names the file, the
number of its lines and what failed.

Beside the record, in the column projects of loadtest_restore.source, it keeps the key and
created_at of every project that the loaded dump holds, private ones too, in the form of loadgen
copy's -public-projects, with the dump's snapshot as read_at. It writes them once, with the record:
loadgen copy shifts the times in projects and leaves this column as it is, so a copy of the database
keeps these keys. The dump of a scrubbed copy leaves this list out, since the scrub renamed the private
projects, so the restore of that dump keeps the projects of the scrubbed copy.

With -accept-private-projects it refuses a bad file or reason before it loads anything and, once the
dump is loaded, a key that the database does not hold, and records in the source how many projects
the file lists and the reason. It lets no project through: loadgen copy takes the same list and lets
its projects pass.

With -dump-bucket it restores a sealed dump: the same objects, encrypted with a customer-supplied
key. It reads them with that key as the pod's own account and copies no part that holds rows to a
file. The key comes from a version of a Secret Manager secret, or from a file that only its owner may
use. It refuses as above, and also a manifest.json whose SHA-256 is not -dump-manifest-sha256; a
custom-format part that ends early, is not of archive version 1.16 (PostgreSQL 17 and 18), is
compressed by neither gzip nor zstd, or holds large objects or statistics; and a table with no block
of rows, with two, or with one that is cut short, naming the table. It then gives pg_restore each
table's rows on standard input, -jobs tables at a time, the largest first, and streams each .sql and
.copy part. It asks for each range of 8 MiB at most six times, going on at the byte where a transfer
broke, and for the generation that it checked, so an object that changes meanwhile ends the restore.

With -seed-manifest it restores a replay manifest's seed in place of a dump: the custom-format
dump the manifest names by seed.dump_sha256, whose parts are file artifacts of -seed-issue, which
the issue pod fetches and its carrier (cluster.sh seed-carry) copies into -seed-dir, each under
its part name, writing ready there last. It writes waiting into -seed-dir, waits at most
-seed-wait, looking every 10 s, for ready, and ends with an error naming the wait where none
comes; then, before it loads anything, it refuses a part whose size or SHA-256 differs from the
manifest's and joined parts whose SHA-256 is not seed.dump_sha256, removing each part from
-seed-dir once it is joined. It then loads the dump as a dump's custom-format part, and records
the seed as the copy's source: kind seed, its dump's SHA-256 (seed_dump_sha256), the manifest's
file name (seed_manifest) and SHA-256, the issue (seed_issue), the end of the manifest's replay
window as its snapshot, and the restore's start as the copy's build's start. It keeps no projects.`)
	dir := flags.String("dump", "", "the directory that holds the dump's manifest.json and parts (required but with -dump-bucket or -seed-manifest)")
	prefix := flags.String("dump-prefix", "", "the bucket prefix the directory holds, dumps/<snapshot time>/, or a sealed dump's prefix in -dump-bucket, recorded as the source's dump_prefix (required with -dump and -dump-bucket)")
	seedManifestPath := flags.String("seed-manifest", "", "a schema 1 replay manifest whose seed is restored in place of a dump, recorded by its file name")
	seedIssue := flags.String("seed-issue", "", "the issue whose file artifacts the seed's parts are, recorded as the source's seed_issue (required with -seed-manifest)")
	seedDir := flags.String("seed-dir", "", "the directory the seed's parts are carried into, which must hold them and the joined dump (required with -seed-manifest)")
	seedWait := flags.Duration("seed-wait", time.Hour, "the most the restore waits for the carrier's ready in -seed-dir")
	dsnFile := flags.String("dsn-file", "", "file holding the target database's DSN; the database must hold no table in public (required)")
	jobs := flags.Int("jobs", 4, "pg_restore's parallel jobs for each custom-format section")
	acceptDumpFlags(flags)
	acceptPrivateFlags(flags)
	sealed := sealedFlags(flags)
	if err := parseCommandFlags(flags, args); err != nil {
		return err
	}
	dumped := *dir != "" || sealed.Bucket != ""
	hashGiven := false
	flags.Visit(func(f *flag.Flag) { hashGiven = hashGiven || f.Name == "dump-manifest-sha256" })
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected arguments, which are not printed: %d", flags.NArg())
	case dumped == (*seedManifestPath != "") || (*dir != "" && sealed.Bucket != ""):
		return errors.New("one of -dump (a masked dump's directory), -dump-bucket (a sealed dump's bucket) and -seed-manifest (a replay manifest's seed) is required, never two")
	case hashGiven && *seedManifestPath != "":
		return errors.New("-dump-manifest-sha256 goes with -dump or -dump-bucket: a seed's parts are checked by the hash in its replay manifest")
	case hashGiven && *dir != "" && !restoreSHA256Pattern.MatchString(sealed.ManifestSHA256):
		return errors.New("-dump-manifest-sha256 with -dump takes the SHA-256 of the dump's manifest.json, 64 lower-case hex digits (value not printed); leave the flag out to take any manifest")
	case *dir != "" && *prefix == "":
		return errors.New("-dump-prefix is required: the bucket prefix the directory holds")
	case *seedManifestPath != "" && *prefix != "":
		return errors.New("-dump-prefix goes with -dump: a seed's parts are carried into -seed-dir")
	case *seedManifestPath != "" && (*seedIssue == "" || *seedDir == ""):
		return errors.New("-seed-issue and -seed-dir are required with -seed-manifest: the issue whose file artifacts the seed's parts are, and the directory they are carried into")
	case *seedManifestPath == "" && (*seedIssue != "" || *seedDir != ""):
		return errors.New("-seed-issue and -seed-dir go with -seed-manifest")
	case *seedWait <= 0:
		return fmt.Errorf("-seed-wait must be above 0, not %s", *seedWait)
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file holding the target database's DSN")
	case *jobs < 1:
		return fmt.Errorf("-jobs must be at least 1, not %d", *jobs)
	}
	var manifestSHA256 string
	if *dir != "" {
		manifestSHA256, sealed.ManifestSHA256 = sealed.ManifestSHA256, ""
	}
	if err := sealed.check(*prefix); err != nil {
		return err
	}
	accept, err := acceptedDumpOf(flags)
	switch {
	case err != nil:
		return err
	case accept != nil && !dumped:
		return errors.New("-accept-dump goes with -dump or -dump-bucket: a seed is taken at any age")
	}
	acceptPrivate, err := acceptedPrivateOf(flags)
	switch {
	case err != nil:
		return err
	case acceptPrivate != nil && !dumped:
		return fmt.Errorf("-%s goes with -dump or -dump-bucket: a seed's projects are made up", acceptPrivateFlag)
	}
	start := time.Now().UTC()
	dsn, err := readDSNFile(*dsnFile)
	if err != nil {
		return err
	}
	ctx := context.Background()
	logger := newLogger("restore")
	var src copySource
	if *seedManifestPath != "" {
		if src, err = restoreSeed(ctx, dsn, restoreSeedOptions{Manifest: *seedManifestPath, Issue: *seedIssue, Dir: *seedDir, Wait: *seedWait,
			Poll: 10 * time.Second, Start: start, Jobs: *jobs, OutputDir: filepath.Dir(*dsnFile)}, logger); err != nil {
			return err
		}
	} else if src, err = sealed.restore(ctx, dsn, restoreOptions{Dir: *dir, DumpPrefix: *prefix, Start: start, Jobs: *jobs, OutputDir: filepath.Dir(*dsnFile), Accept: accept, AcceptPrivate: acceptPrivate, ManifestSHA256: manifestSHA256}, logger); err != nil {
		return err
	}
	line, err := restoredLine(src)
	if err != nil {
		return err
	}
	logger.Print(line)
	return nil
}

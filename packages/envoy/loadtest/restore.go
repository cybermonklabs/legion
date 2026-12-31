package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	parts         map[string]bool
}

type dumpSource struct {
	Instance      string `json:"instance"`
	Database      string `json:"database"`
	ServerVersion string `json:"server_version"`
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

func readDumpManifest(dir string) (*dumpManifest, []byte, error) {
	raw, err := os.ReadFile(filepath.Join(dir, restoreManifestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("%s holds no %s: the writer writes it last, so this is an unfinished dump", dir, restoreManifestFile)
	}
	if err != nil {
		return nil, nil, err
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
		if f.name == "snapshot_time" {
			m.snapshot = at.UTC()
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

func verifyDumpParts(dir string, m *dumpManifest) error {
	for _, p := range m.Parts {
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(p.Name)))
		if err != nil {
			return fmt.Errorf("part %s: %w", p.Name, err)
		}
		h := sha256.New()
		n, err := io.Copy(h, f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("part %s: %w", p.Name, err)
		}
		if n != *p.Bytes {
			return fmt.Errorf("part %s holds %d bytes; the manifest says %d", p.Name, n, *p.Bytes)
		}
		if sum := hex.EncodeToString(h.Sum(nil)); sum != p.SHA256 {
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

var restorePGOptions = "-c max_parallel_maintenance_workers=0"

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

	AcceptPrivate *acceptedPrivateProjects
}

func restoreDump(ctx context.Context, dsn string, opts restoreOptions, logger *log.Logger) (copySource, error) {
	m, raw, err := readDumpManifest(opts.Dir)
	if err != nil {
		return copySource{}, err
	}
	if err := m.checkMaskedColumns(); err != nil {
		return copySource{}, err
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
	if _, err := conn.Exec(ctx, `analyze`); err != nil {
		return copySource{}, fmt.Errorf("analyze the restored database: %w", err)
	}
	sum := sha256.Sum256(raw)
	restored := time.Now().UTC()
	src := copySource{
		Kind: copySourceDump, SnapshotTime: m.snapshot, BuildStartedAt: opts.Start.UTC(), DumpPrefix: opts.DumpPrefix,
		ManifestSHA256: hex.EncodeToString(sum[:]), ReleaseLastMigration: m.Release.LastMigration, RestoredAt: &restored,
		AcceptedDump: source.AcceptedDump,
	}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := writeRestoreSource(ctx, tx, src); err != nil {
			return err
		}
		return writeRestoreProjects(ctx, tx, m.snapshot)
	}); err != nil {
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

func runRestore(args []string) error {
	flags := newCommandFlagSet("restore", "(-dump <dir> | -dump-bucket <bucket> (-dump-key-secret <version> | -dump-key-file <file>) -dump-manifest-sha256 <hex>) -dump-prefix <prefix> [-accept-dump <snapshot time> -accept-dump-reason <text>] [-accept-private-projects <file> -accept-private-reason <text>] -dsn-file <file> [-jobs <n>] | -seed-manifest <replay manifest> -seed-issue <key> -seed-dir <dir> -dsn-file <file> [-seed-wait <d>] [-jobs <n>]",
		`Restores a dump of production's dispatch database into an empty database, and records the dump
as the copy's source (copy.json's source), with the restore's start as the start of the copy's
build (its build_started_at). The dump is one prefix of the dump's bucket, mounted or copied: its
manifest.json and every part it lists.

Before it loads anything, it refuses a manifest that lacks a field, has another format or does not
name each column of the masking decision as masked, while more masked columns are taken; a part
whose SHA-256 or size differs, naming it;
a dump whose snapshot is more than 24 hours before the restore's own start, printing both times,
unless -accept-dump names that snapshot;
and an extension the dump creates that the target's server does not offer, naming it. It then
makes the roles of Dispatch's migrations that the target's server lacks, creates the dump's
extensions from its custom-format parts, leaving out their comments, and loads the parts in the
manifest's load order: pg_restore --section for a custom-format part, psql -v ON_ERROR_STOP=1 for a
.sql part, and COPY ... FROM STDIN for a .copy part. What pg_restore or psql prints can quote a row,
so it goes into a file beside -dsn-file that only its owner may read; the log names the file, the
number of its lines and what failed.

Beside the record, in the column projects of loadtest_restore.source, it keeps the key and
created_at of every project that the loaded dump holds, private ones too, in the form of loadgen
copy's -public-projects, with the dump's snapshot as read_at. It writes them once, with the record:
loadgen copy shifts the times in projects and leaves this column as it is, so a copy of the database
keeps these keys.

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
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected arguments, which are not printed: %d", flags.NArg())
	case dumped == (*seedManifestPath != "") || (*dir != "" && sealed.Bucket != ""):
		return errors.New("one of -dump (a masked dump's directory), -dump-bucket (a sealed dump's bucket) and -seed-manifest (a replay manifest's seed) is required, never two")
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
	raw, err := os.ReadFile(*dsnFile)
	if err != nil {
		return fmt.Errorf("read -dsn-file: %w", err)
	}
	dsn := strings.TrimSpace(string(raw))
	if dsn == "" {
		return fmt.Errorf("-dsn-file %s is empty", *dsnFile)
	}
	ctx := context.Background()
	logger := newLogger("restore")
	var src copySource
	if *seedManifestPath != "" {
		if src, err = restoreSeed(ctx, dsn, restoreSeedOptions{Manifest: *seedManifestPath, Issue: *seedIssue, Dir: *seedDir, Wait: *seedWait,
			Poll: 10 * time.Second, Start: start, Jobs: *jobs, OutputDir: filepath.Dir(*dsnFile)}, logger); err != nil {
			return err
		}
	} else if src, err = sealed.restore(ctx, dsn, restoreOptions{Dir: *dir, DumpPrefix: *prefix, Start: start, Jobs: *jobs, OutputDir: filepath.Dir(*dsnFile), Accept: accept, AcceptPrivate: acceptPrivate}, logger); err != nil {
		return err
	}
	record, err := json.Marshal(src)
	if err != nil {
		return err
	}
	logger.Printf("restored the %s; the copy's source: %s", src.Kind, record)
	return nil
}

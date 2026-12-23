package main

import (
	"bytes"
	"context"
	"crypto/sha256"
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

// The restore loads a dump of production's dispatch database, as its writer left it under one
// prefix of the dump's bucket (manifest.json and its parts), into an empty database, and records
// the dump as the copy's source, with the restore's start as the start of the copy's build. It
// refuses before it loads anything: a manifest that lacks a field, has another format or names
// other masked columns than the masking decision's; a part whose SHA-256 or size differs; a dump
// whose snapshot is more than buildMaxAge before the restore's start; and an extension the dump
// creates that the target's server does not offer.
//
// The dump's extensions load first, from its custom-format parts' own entries, so the masked
// tables' structure and every later part can use their types whatever the target's template1
// holds. An extension's comment is left out: only the extension's owner may set it, and where the
// target's template1 already holds the extension, the restore's login need not own it.

// restoreManifestFile is the manifest's name under the dump's prefix, which the writer writes last.
const restoreManifestFile = "manifest.json"

// restoreFormat is the one manifest format the restore reads.
const restoreFormat = 1

// buildMaxAge is the oldest a source's snapshot may be when the copy's build starts.
const buildMaxAge = 24 * time.Hour

// restoreMaskedColumns are the credential columns the masking decision masks in every dump, sorted.
var restoreMaskedColumns = []string{
	"agent_read_tokens.token_hash",
	"agent_tokens.token_hash",
	"github_connections.access_token",
	"github_connections.refresh_token",
	"people.refresh_token",
}

// restoreTableMaskedColumns are, by masked table, the masked columns a dump holds once a migration
// creates the table, which it names exactly when it holds that table's rows: push_deliveries is
// dumped as structure with no rows, so its endpoint comes with push_subscriptions'.
var restoreTableMaskedColumns = map[string][]string{
	"passkey_links":      {"passkey_links.token_sha256"},
	"push_subscriptions": {"push_deliveries.endpoint", "push_subscriptions.auth", "push_subscriptions.endpoint", "push_subscriptions.p256dh"},
}

// restoreSections are the pg_restore sections a load step may name.
var restoreSections = []string{"pre-data", "data", "post-data"}

// restoreSourceSchema holds the restore's record of the dump in the database it loaded, outside
// public, so the copy, in another pod, reads where its source came from in the database itself.
const restoreSourceSchema = "loadtest_restore"

// dumpManifest is manifest.json. The numbers are pointers so a field the manifest lacks is told
// from a 0.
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

// dumpLoadStep is one step of the manifest's load order: a pg_restore section of a custom-format
// part, a .sql part for psql, or a .copy part's rows into table's columns.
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

// readDumpManifest reads dir's manifest.json and refuses one that lacks a field or holds one
// empty, has another format, names a part twice or outside the prefix, or holds a load step that
// names no listed part, an unknown section or a .copy part without its table and columns, or
// that leaves a part unloaded. It returns the manifest and the bytes it read.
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

// check refuses a load step that names no listed part or that the restore has no way to load.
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

// holdsTable is whether the dump holds a masked table's rows: a .copy load step names it.
func (m *dumpManifest) holdsTable(table string) bool {
	return slices.ContainsFunc(m.Load, func(s dumpLoadStep) bool {
		return strings.HasSuffix(s.Part, ".copy") && s.Table == table
	})
}

// checkMaskedColumns refuses masked columns other than the masking decision's set:
// restoreMaskedColumns, and each table's restoreTableMaskedColumns exactly when the dump holds
// that table.
func (m *dumpManifest) checkMaskedColumns() error {
	want := slices.Clone(restoreMaskedColumns)
	for table, columns := range restoreTableMaskedColumns {
		if m.holdsTable(table) {
			want = append(want, columns...)
		}
	}
	slices.Sort(want)
	got := slices.Clone(m.MaskedColumns)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s names masked columns %s; the masking decision masks %s", restoreManifestFile,
			strings.Join(m.MaskedColumns, ", "), strings.Join(want, ", "))
	}
	return nil
}

// checkBuildFresh refuses a copy's build that starts more than buildMaxAge after its source's
// snapshot.
func checkBuildFresh(snapshot, buildStart time.Time) error {
	if age := buildStart.Sub(snapshot); age > buildMaxAge {
		return fmt.Errorf("the source's snapshot (%s) is %s before the copy's build started (%s), more than %s",
			snapshot.UTC().Format(time.RFC3339Nano), age.Round(time.Second), buildStart.UTC().Format(time.RFC3339Nano), buildMaxAge)
	}
	return nil
}

// verifyDumpParts refuses, naming it, a part whose file is missing or whose size or SHA-256
// differs from the manifest's, and a file of the prefix the manifest does not list.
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

// restoreTarget is the database the restore loads, and the libpq settings its psql and pg_restore
// take: its address and login go in the environment, so no password is on a command line.
type restoreTarget struct {
	database string
	env      []string
}

// newRestoreTarget parses dsn (a URL or keyword/value DSN) into the environment of a libpq child.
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

// dsnSSLMode is the sslmode dsn names, or libpq's default, prefer, where it names none.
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

// run runs a libpq program against the target with its output in logger's sink.
func (t restoreTarget) run(ctx context.Context, logger *log.Logger, program string, args ...string) error {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = append(os.Environ(), t.env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if s := strings.TrimSpace(out.String()); s != "" {
		logger.Printf("%s: %s", program, s)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", program, strings.Join(args, " "), err)
	}
	return nil
}

// restoreOptions configures restoreDump. Start is the restore's start, which starts the copy's
// build.
type restoreOptions struct {
	Dir        string
	DumpPrefix string
	Start      time.Time
	Jobs       int
}

// restoreDump checks dir's dump (readDumpManifest, checkMaskedColumns, checkBuildFresh,
// verifyDumpParts), refuses a target that holds a table in public or whose server does not offer
// an extension the dump creates, then creates the dump's extensions, loads the parts in the
// manifest's order into the target and records the source there. Nothing loads before every
// check has passed.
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
	if err := checkBuildFresh(m.snapshot, opts.Start); err != nil {
		return copySource{}, err
	}
	if err := verifyDumpParts(opts.Dir, m); err != nil {
		return copySource{}, err
	}
	target, err := newRestoreTarget(dsn)
	if err != nil {
		return copySource{}, err
	}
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
		case step.Section != "":
			args := []string{"--section=" + step.Section, "--use-list=" + tocs[step.Part].restList, "--no-owner", "--no-privileges", "--exit-on-error"}
			if opts.Jobs > 1 {
				args = append(args, "--jobs="+strconv.Itoa(opts.Jobs))
			}
			err = target.run(ctx, logger, "pg_restore", append(args, "--dbname="+target.database, path)...)
		case strings.HasSuffix(step.Part, ".sql"):
			err = target.run(ctx, logger, "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-f", path)
		default:
			err = copyPartInto(ctx, conn, path, step)
		}
		if err != nil {
			return copySource{}, fmt.Errorf("load step %d (%s%s): %w", i, step.Part, sectionSuffix(step.Section), err)
		}
		logger.Printf("loaded step %d: %s%s in %s", i, step.Part, sectionSuffix(step.Section), time.Since(started).Round(time.Millisecond))
	}
	// pg_restore leaves the planner no statistics, and the copy's census and multiply read every
	// table.
	if _, err := conn.Exec(ctx, `analyze`); err != nil {
		return copySource{}, fmt.Errorf("analyze the restored database: %w", err)
	}
	sum := sha256.Sum256(raw)
	restored := time.Now().UTC()
	src := copySource{
		Kind: copySourceDump, SnapshotTime: m.snapshot, BuildStartedAt: opts.Start.UTC(), DumpPrefix: opts.DumpPrefix,
		ManifestSHA256: hex.EncodeToString(sum[:]), ReleaseLastMigration: m.Release.LastMigration, RestoredAt: &restored,
	}
	if err := writeRestoreSource(ctx, conn, src); err != nil {
		return copySource{}, err
	}
	return src, nil
}

func sectionSuffix(section string) string {
	if section == "" {
		return ""
	}
	return " --section=" + section
}

// tocExtension and tocExtensionComment match a custom-format part's table-of-contents lines
// (pg_restore --list) of an extension and of its comment.
var (
	tocExtension        = regexp.MustCompile(`^\d+; \d+ \d+ EXTENSION - (\S+)`)
	tocExtensionComment = regexp.MustCompile(`^\d+; \d+ \d+ COMMENT - EXTENSION \S+`)
)

// dumpTOC is one custom-format part's table of contents split for the restore: extensionList, a
// pg_restore --use-list file of its extensions alone, restList, one of every other entry but the
// extensions' comments, and the extensions' names.
type dumpTOC struct {
	extensionList, restList string
	extensions              []string
}

// readDumpTOCs reads the table of contents of each custom-format part that the load order
// restores by section, and writes its two lists under listDir.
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

// readDumpTOC reads the table of contents of the custom-format dump at path and writes its two
// lists as base-extensions.list and base-rest.list.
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

// missingExtensions is each of names that the target's server does not offer.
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

// copyPartInto streams a .copy part, COPY text format, into its table's named columns.
func copyPartInto(ctx context.Context, conn *pgx.Conn, path string, step dumpLoadStep) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	cols := make([]string, len(step.Columns))
	for i, c := range step.Columns {
		cols[i] = pgx.Identifier{c}.Sanitize()
	}
	sql := fmt.Sprintf("copy %s (%s) from stdin", pgx.Identifier{"public", step.Table}.Sanitize(), strings.Join(cols, ", "))
	_, err = conn.PgConn().CopyFrom(ctx, f, sql)
	return err
}

// writeRestoreSource records src as the restored database's one source row.
func writeRestoreSource(ctx context.Context, conn *pgx.Conn, src copySource) error {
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

// readRestoreSource is the source the restore recorded in the database q reads, and false where
// no restore loaded it.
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
	flags := newCommandFlagSet("restore", "-dump <dir> -dump-prefix <prefix> -dsn-file <file> [-jobs <n>] | -seed-manifest <replay manifest> -seed-issue <key> -seed-dir <dir> -dsn-file <file> [-seed-wait <d>] [-jobs <n>]",
		`Restores a dump of production's dispatch database into an empty database, and records the dump
as the copy's source (copy.json's source), with the restore's start as the start of the copy's
build (its build_started_at). The dump is one prefix of the dump's bucket, mounted or copied: its
manifest.json and every part it lists.

Before it loads anything, it refuses a manifest that lacks a field, has another format or names
other masked columns than the masking decision's; a part whose SHA-256 or size differs, naming it;
a dump whose snapshot is more than 24 hours before the restore's own start, printing both times;
and an extension the dump creates that the target's server does not offer, naming it. It then
creates the dump's extensions from its custom-format parts, leaving out their comments, and loads
the parts in the manifest's load order: pg_restore --section for a custom-format part, psql -v
ON_ERROR_STOP=1 for a .sql part, and COPY ... FROM STDIN for a .copy part.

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
window as its snapshot, and the restore's start as the copy's build's start.`)
	dir := flags.String("dump", "", "the directory that holds the dump's manifest.json and parts (required but with -seed-manifest)")
	prefix := flags.String("dump-prefix", "", "the bucket prefix the directory holds, dumps/<snapshot time>/, recorded as the source's dump_prefix (required with -dump)")
	seedManifestPath := flags.String("seed-manifest", "", "a schema 1 replay manifest whose seed is restored in place of a dump, recorded by its file name")
	seedIssue := flags.String("seed-issue", "", "the issue whose file artifacts the seed's parts are, recorded as the source's seed_issue (required with -seed-manifest)")
	seedDir := flags.String("seed-dir", "", "the directory the seed's parts are carried into, which must hold them and the joined dump (required with -seed-manifest)")
	seedWait := flags.Duration("seed-wait", time.Hour, "the most the restore waits for the carrier's ready in -seed-dir")
	dsnFile := flags.String("dsn-file", "", "file holding the target database's DSN; the database must hold no table in public (required)")
	jobs := flags.Int("jobs", 4, "pg_restore's parallel jobs for each custom-format section")
	if err := parseCommandFlags(flags, args); err != nil {
		return err
	}
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case (*dir == "") == (*seedManifestPath == ""):
		return errors.New("-dump (a masked dump's directory) or -seed-manifest (a replay manifest's seed) is required, never both")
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
			Poll: 10 * time.Second, Start: start, Jobs: *jobs}, logger); err != nil {
			return err
		}
	} else if src, err = restoreDump(ctx, dsn, restoreOptions{Dir: *dir, DumpPrefix: *prefix, Start: start, Jobs: *jobs}, logger); err != nil {
		return err
	}
	record, err := json.Marshal(src)
	if err != nil {
		return err
	}
	logger.Printf("restored the %s; the copy's source: %s", src.Kind, record)
	return nil
}

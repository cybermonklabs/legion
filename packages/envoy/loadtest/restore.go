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
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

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
	slices.Sort(want)
	got := slices.Clone(m.MaskedColumns)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s names masked columns %s; the masking decision masks %s", restoreManifestFile,
			strings.Join(m.MaskedColumns, ", "), strings.Join(want, ", "))
	}
	return nil
}

func checkBuildFresh(snapshot, buildStart time.Time) error {
	if age := buildStart.Sub(snapshot); age > buildMaxAge {
		return fmt.Errorf("the source's snapshot (%s) is %s before the copy's build started (%s), more than %s",
			snapshot.UTC().Format(time.RFC3339Nano), age.Round(time.Second), buildStart.UTC().Format(time.RFC3339Nano), buildMaxAge)
	}
	return nil
}

func checkDumpParts(dir string, m *dumpManifest) (int64, error) {
	var total int64
	for _, p := range m.Parts {
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(p.Name)))
		if err != nil {
			return total, fmt.Errorf("part %s: %w", p.Name, err)
		}
		h := sha256.New()
		n, err := io.Copy(h, f)
		_ = f.Close()
		if err != nil {
			return total, fmt.Errorf("part %s: %w", p.Name, err)
		}
		if n != *p.Bytes {
			return total, fmt.Errorf("part %s holds %d bytes; the manifest says %d", p.Name, n, *p.Bytes)
		}
		if sum := hex.EncodeToString(h.Sum(nil)); sum != p.SHA256 {
			return total, fmt.Errorf("part %s has SHA-256 %s; the manifest says %s", p.Name, sum, p.SHA256)
		}
		total += n
	}
	return total, nil
}

func checkDumpPrefix(dir string, m *dumpManifest) error {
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

func stageFreeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("read the free space of %s: %w", dir, err)
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

type dumpPartReader interface {
	io.ReaderAt
	io.Closer
}

func openDumpPartFile(name string) (dumpPartReader, error) {
	return os.Open(name)
}

func stageDumpParts(ctx context.Context, from, to string, m *dumpManifest, readers int, open func(string) (dumpPartReader, error), logger *log.Logger) (int64, error) {
	var need int64
	for _, p := range m.Parts {
		need += *p.Bytes
	}
	free, err := stageFreeBytes(to)
	if err != nil {
		return 0, err
	}
	if need > free {
		return 0, fmt.Errorf("the dump's parts hold %d bytes (the manifest's sizes), more than the %d bytes free in %s, so no part was copied", need, free, to)
	}
	var copied int64
	for _, p := range m.Parts {
		started := time.Now()
		n, err := stageDumpPart(ctx, filepath.Join(from, filepath.FromSlash(p.Name)), filepath.Join(to, filepath.FromSlash(p.Name)), readers, open)
		if err != nil {
			return copied, fmt.Errorf("stage part %s: %w", p.Name, err)
		}
		copied += n
		logger.Printf("staged part %s: %d bytes in %s", p.Name, n, time.Since(started).Round(time.Millisecond))
	}
	return copied, nil
}

func stageDumpPart(ctx context.Context, src, dst string, readers int, open func(string) (dumpPartReader, error)) (int64, error) {
	info, err := os.Stat(src)
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return 0, err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	if err := out.Truncate(size); err != nil {
		_ = out.Close()
		return 0, err
	}
	span := max((size+int64(readers)-1)/int64(readers), 1)
	errs := make(chan error, readers)
	var wg sync.WaitGroup
	for off := int64(0); off < size; off += span {
		wg.Add(1)
		go func(off, end int64) {
			defer wg.Done()
			errs <- copyDumpRange(ctx, src, open, out, off, end)
		}(off, min(off+span, size))
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			_ = out.Close()
			return 0, err
		}
	}
	return size, out.Close()
}

func copyDumpRange(ctx context.Context, src string, open func(string) (dumpPartReader, error), out io.WriterAt, off, end int64) error {
	in, err := open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	buf := make([]byte, min(end-off, 4<<20))
	for at := off; at < end; {
		if err := ctx.Err(); err != nil {
			return err
		}
		want := min(int64(len(buf)), end-at)
		n, err := in.ReadAt(buf[:want], at)
		if n > 0 {
			if _, werr := out.WriteAt(buf[:n], at); werr != nil {
				return werr
			}
			at += int64(n)
		}
		if err != nil && (!errors.Is(err, io.EOF) || int64(n) != want) {
			return fmt.Errorf("read bytes %d to %d: %w", at, end, err)
		}
	}
	return nil
}

type restoreTarget struct {
	database string
	env      []string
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

func (t restoreTarget) run(ctx context.Context, logger *log.Logger, program string, args ...string) error {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = append(os.Environ(), t.env...)
	if program == "pg_restore" {
		cmd.Env = append(cmd.Env, "PGOPTIONS="+restorePGOptions)
	}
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

type restoreOptions struct {
	Dir          string
	DumpPrefix   string
	Start        time.Time
	Jobs         int
	Stage        string
	StageReaders int
}

const (
	restoreStageCopy     = "stage-copy"
	restoreStageChecksum = "checksum"
	restoreStageOffsets  = "offsets"
	restoreStageLoad     = "load"
)

type restoreStage struct {
	Name      string    `json:"name"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Bytes     int64     `json:"bytes"`
}

type restoreRecord struct {
	copySource
	DumpServerVersion string         `json:"dump_server_version"`
	CopyServerVersion string         `json:"copy_server_version"`
	Stages            []restoreStage `json:"stages"`
}

func timeRestoreStage(stages *[]restoreStage, logger *log.Logger, name, what string, run func() (int64, error)) error {
	started := time.Now().UTC()
	n, err := run()
	if err != nil {
		return err
	}
	ended := time.Now().UTC()
	*stages = append(*stages, restoreStage{Name: name, StartedAt: started, EndedAt: ended, Bytes: n})
	logger.Printf("%s: %s, %d bytes, from %s to %s (%s)", name, what, n, started.Format(time.RFC3339), ended.Format(time.RFC3339), ended.Sub(started).Round(time.Millisecond))
	return nil
}

func restoreDump(ctx context.Context, dsn string, opts restoreOptions, logger *log.Logger) (restoreRecord, error) {
	m, raw, err := readDumpManifest(opts.Dir)
	if err != nil {
		return restoreRecord{}, err
	}
	if err := m.checkMaskedColumns(); err != nil {
		return restoreRecord{}, err
	}
	logger.Printf("the dump's snapshot is at %s; the restore, which starts the copy's build, starts at %s",
		m.snapshot.Format(time.RFC3339Nano), opts.Start.UTC().Format(time.RFC3339Nano))
	if err := checkBuildFresh(m.snapshot, opts.Start); err != nil {
		return restoreRecord{}, err
	}
	if err := checkDumpPrefix(opts.Dir, m); err != nil {
		return restoreRecord{}, err
	}
	var stages []restoreStage
	partsDir := opts.Dir
	if opts.Stage != "" {
		if err := timeRestoreStage(&stages, logger, restoreStageCopy, "copied the dump's parts from "+opts.Dir+" into "+opts.Stage, func() (int64, error) {
			return stageDumpParts(ctx, opts.Dir, opts.Stage, m, opts.StageReaders, openDumpPartFile, logger)
		}); err != nil {
			return restoreRecord{}, err
		}
		partsDir = opts.Stage
	}
	if err := timeRestoreStage(&stages, logger, restoreStageChecksum, "checked each part's size and SHA-256 in "+partsDir, func() (int64, error) {
		return checkDumpParts(partsDir, m)
	}); err != nil {
		return restoreRecord{}, err
	}
	partBytes := stages[len(stages)-1].Bytes
	if opts.Stage != "" {
		if err := timeRestoreStage(&stages, logger, restoreStageOffsets, "wrote each table's data offset into the TOC of each custom-format part in "+partsDir, func() (int64, error) {
			return fillDumpPartOffsets(partsDir, m, logger)
		}); err != nil {
			return restoreRecord{}, err
		}
	}
	target, err := newRestoreTarget(dsn)
	if err != nil {
		return restoreRecord{}, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return restoreRecord{}, fmt.Errorf("connect to the target: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var tables int
	if err := conn.QueryRow(ctx, `select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p')`).Scan(&tables); err != nil {
		return restoreRecord{}, fmt.Errorf("read the target's tables: %w", err)
	}
	if tables > 0 {
		return restoreRecord{}, fmt.Errorf("the target database holds %d tables in public; the restore loads an empty database", tables)
	}
	listDir, err := os.MkdirTemp("", "loadgen-restore-toc-")
	if err != nil {
		return restoreRecord{}, err
	}
	defer func() { _ = os.RemoveAll(listDir) }()
	tocs, err := readDumpTOCs(ctx, partsDir, m, listDir)
	if err != nil {
		return restoreRecord{}, err
	}
	dumpVersion, err := dumpServerVersion(tocs)
	if err != nil {
		return restoreRecord{}, err
	}
	var copyVersion string
	if err := conn.QueryRow(ctx, `show server_version`).Scan(&copyVersion); err != nil {
		return restoreRecord{}, fmt.Errorf("read the target's server_version: %w", err)
	}
	if err := checkCopyServerVersion(dumpVersion, copyVersion); err != nil {
		return restoreRecord{}, err
	}
	logger.Printf("the dump is of PostgreSQL %s and the copy runs %s", dumpVersion, copyVersion)
	var extensions []string
	for _, toc := range tocs {
		extensions = append(extensions, toc.extensions...)
	}
	slices.Sort(extensions)
	extensions = slices.Compact(extensions)
	missing, err := missingExtensions(ctx, conn, extensions)
	if err != nil {
		return restoreRecord{}, err
	}
	if len(missing) > 0 {
		return restoreRecord{}, fmt.Errorf("the target's server offers no extension %s, which the dump creates", strings.Join(missing, ", "))
	}
	if err := timeRestoreStage(&stages, logger, restoreStageLoad, "created the dump's extensions, loaded its steps and analyzed the database", func() (int64, error) {
		for _, part := range sortedKeys(tocs) {
			if len(tocs[part].extensions) == 0 {
				continue
			}
			path := filepath.Join(partsDir, filepath.FromSlash(part))
			if err := target.run(ctx, logger, "pg_restore", "--use-list="+tocs[part].extensionList, "--no-owner", "--no-privileges",
				"--exit-on-error", "--dbname="+target.database, path); err != nil {
				return 0, fmt.Errorf("create the extensions of %s: %w", part, err)
			}
		}
		logger.Printf("created the dump's extensions: %s", strings.Join(extensions, ", "))
		for i, step := range m.Load {
			path := filepath.Join(partsDir, filepath.FromSlash(step.Part))
			started := time.Now()
			var err error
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
				return 0, fmt.Errorf("load step %d (%s%s): %w", i, step.Part, sectionSuffix(step.Section), err)
			}
			logger.Printf("loaded step %d: %s%s in %s", i, step.Part, sectionSuffix(step.Section), time.Since(started).Round(time.Millisecond))
		}
		if _, err := conn.Exec(ctx, `analyze`); err != nil {
			return 0, fmt.Errorf("analyze the restored database: %w", err)
		}
		return partBytes, nil
	}); err != nil {
		return restoreRecord{}, err
	}
	sum := sha256.Sum256(raw)
	restored := time.Now().UTC()
	rec := restoreRecord{
		copySource: copySource{
			Kind: copySourceDump, SnapshotTime: m.snapshot, BuildStartedAt: opts.Start.UTC(), DumpPrefix: opts.DumpPrefix,
			ManifestSHA256: hex.EncodeToString(sum[:]), ReleaseLastMigration: m.Release.LastMigration, RestoredAt: &restored,
		},
		DumpServerVersion: dumpVersion, CopyServerVersion: copyVersion, Stages: stages,
	}
	if err := writeRestoreSource(ctx, conn, rec); err != nil {
		return restoreRecord{}, err
	}
	return rec, nil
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
	tocDumpedFrom       = regexp.MustCompile(`(?m)^;[ \t]+Dumped from database version: (\S.*?)[ \t]*$`)
)

type dumpTOC struct {
	extensionList, restList string
	extensions              []string
	serverVersion           string
}

func tocServerVersion(list string) string {
	if m := tocDumpedFrom.FindStringSubmatch(list); m != nil {
		return m[1]
	}
	return ""
}

func dumpServerVersion(tocs map[string]dumpTOC) (string, error) {
	var version, from string
	for _, part := range sortedKeys(tocs) {
		v := tocs[part].serverVersion
		switch {
		case v == "":
			return "", fmt.Errorf("the TOC of part %s names no PostgreSQL version it was dumped from (pg_restore --list prints no \"Dumped from database version\"): a run counts only on the source's version", part)
		case version != "" && v != version:
			return "", fmt.Errorf("parts %s and %s of the dump were dumped from two PostgreSQL versions, %s and %s", from, part, version, v)
		}
		version, from = v, part
	}
	if version == "" {
		return "", errors.New("the dump holds no custom-format part, so no TOC names the PostgreSQL version it was dumped from: a run counts only on the source's version")
	}
	return version, nil
}

func checkCopyServerVersion(dumped, copied string) error {
	if d, c := majorMinor(dumped), majorMinor(copied); d != c {
		return fmt.Errorf("the dump is of PostgreSQL %s and the copy runs %s: a run counts only on the source's version; bring the copy up on an image of %s", d, c, d)
	}
	return nil
}

func majorMinor(serverVersion string) string {
	release, _, _ := strings.Cut(serverVersion, " ")
	return release
}

func readDumpTOCs(ctx context.Context, dir string, m *dumpManifest, listDir string) (map[string]dumpTOC, error) {
	tocs := map[string]dumpTOC{}
	for _, step := range m.Load {
		if _, read := tocs[step.Part]; read || step.Section == "" {
			continue
		}
		out, err := exec.CommandContext(ctx, "pg_restore", "--list", filepath.Join(dir, filepath.FromSlash(step.Part))).Output()
		if err != nil {
			return nil, fmt.Errorf("pg_restore --list %s: %w", step.Part, err)
		}
		list := string(out)
		toc := dumpTOC{serverVersion: tocServerVersion(list)}
		var extensionLines, restLines []string
		for line := range strings.Lines(list) {
			switch {
			case tocExtension.MatchString(line):
				extensionLines = append(extensionLines, line)
				toc.extensions = append(toc.extensions, tocExtension.FindStringSubmatch(line)[1])
			case tocExtensionComment.MatchString(line):
			default:
				restLines = append(restLines, line)
			}
		}
		base := filepath.Join(listDir, strconv.Itoa(len(tocs)))
		toc.extensionList, toc.restList = base+"-extensions.list", base+"-rest.list"
		if err := os.WriteFile(toc.extensionList, []byte(strings.Join(extensionLines, "")), 0o600); err != nil {
			return nil, err
		}
		if err := os.WriteFile(toc.restList, []byte(strings.Join(restLines, "")), 0o600); err != nil {
			return nil, err
		}
		tocs[step.Part] = toc
	}
	return tocs, nil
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

func writeRestoreSource(ctx context.Context, conn *pgx.Conn, src restoreRecord) error {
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

func readRestoreSource(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (restoreRecord, bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, `select to_regclass($1) is not null`, restoreSourceSchema+".source").Scan(&exists); err != nil {
		return restoreRecord{}, false, fmt.Errorf("read the restore's source record: %w", err)
	}
	if !exists {
		return restoreRecord{}, false, nil
	}
	var raw []byte
	err := q.QueryRow(ctx, `select record from `+restoreSourceSchema+`.source`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return restoreRecord{}, false, nil
	}
	if err != nil {
		return restoreRecord{}, false, fmt.Errorf("read the restore's source record: %w", err)
	}
	var rec restoreRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return restoreRecord{}, false, fmt.Errorf("decode the restore's source record: %w", err)
	}
	return rec, true, nil
}

func runRestore(args []string) error {
	flags := newCommandFlagSet("restore", "-dump <dir> -dump-prefix <prefix> -dsn-file <file> [-jobs <n>] [-stage <dir> [-stage-readers <n>]]",
		`Restores a dump of production's dispatch database into an empty database, and records the dump
as the copy's source (copy.json's source), with the restore's start as the start of the copy's
build (its build_started_at). The record, loadtest_restore.source, also holds the PostgreSQL
version the dump's TOC names (dump_server_version) and the target's server_version
(copy_server_version). The dump is one prefix of the dump's bucket, mounted or copied: its
manifest.json and every part it lists.

Before it loads anything, it refuses a manifest that lacks a field, has another format or names
other masked columns than the masking decision's; a part whose SHA-256 or size differs, naming it;
a dump whose snapshot is more than 24 hours before the restore's own start, printing both times;
a dump whose custom-format parts' TOCs name no PostgreSQL version, or another major.minor than the
target's server runs, naming both, since a run counts only on the source's version; and an
extension the dump creates that the target's server does not offer, naming it. It then
creates the dump's extensions from its custom-format parts, leaving out their comments, and loads
the parts in the manifest's load order: pg_restore --section for a custom-format part, psql -v
ON_ERROR_STOP=1 for a .sql part, and COPY ... FROM STDIN for a .copy part.

With -stage DIR it first copies each part from the dump's directory into DIR, each part in
-stage-readers byte ranges at once, each range read with ReadAt through its own open of the part,
so that a FUSE mount such as gcsfuse reads each range as one sequential stream, and written at
its offsets, refusing before it copies anything parts whose total, as the manifest gives it, is
above DIR's free space, naming both; it then checks each staged part's size and SHA-256, writes
into each staged custom-format part's TOC the data offsets that pg_dump leaves unset when it
writes to a stream, so that pg_restore --jobs finds each table's data without reading the part
from its start, and loads the staged parts. The record's stages give each stage, stage-copy,
checksum, offsets and load, with its start, end and bytes, and the log names each as it ends.`)
	dir := flags.String("dump", "", "the directory that holds the dump's manifest.json and parts (required)")
	prefix := flags.String("dump-prefix", "", "the bucket prefix the directory holds, dumps/<snapshot time>/, recorded as the source's dump_prefix (required)")
	dsnFile := flags.String("dsn-file", "", "file holding the target database's DSN; the database must hold no table in public (required)")
	jobs := flags.Int("jobs", 4, "pg_restore's parallel jobs for each custom-format section")
	stage := flags.String("stage", "", "a directory on a disk of its own the parts are copied into, checked and loaded from (default: none, they are read where -dump holds them)")
	readers := flags.Int("stage-readers", 24, "the byte ranges each part is copied in at once into -stage")
	if err := parseCommandFlags(flags, args); err != nil {
		return err
	}
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case *dir == "":
		return errors.New("-dump is required: the directory that holds the dump's manifest.json and parts")
	case *prefix == "":
		return errors.New("-dump-prefix is required: the bucket prefix the directory holds")
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file holding the target database's DSN")
	case *jobs < 1:
		return fmt.Errorf("-jobs must be at least 1, not %d", *jobs)
	case *readers < 1:
		return fmt.Errorf("-stage-readers must be at least 1, not %d", *readers)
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
	logger := newLogger("restore")
	src, err := restoreDump(context.Background(), dsn, restoreOptions{Dir: *dir, DumpPrefix: *prefix, Start: start, Jobs: *jobs, Stage: *stage, StageReaders: *readers}, logger)
	if err != nil {
		return err
	}
	record, err := json.Marshal(src)
	if err != nil {
		return err
	}
	logger.Printf("restored the dump; the copy's source: %s", record)
	return nil
}

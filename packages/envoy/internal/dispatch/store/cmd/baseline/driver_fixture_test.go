package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func writeFixtureModule(repo string, firstText bool) error {
	return writeFixtureModuleNamed(repo, firstText, true)
}

func writeFixtureModuleNamed(repo string, firstText, exportEmbedded bool) error {
	dir := filepath.Join(repo, "packages", "envoy")
	storeDir := filepath.Join(dir, "internal", "dispatch", "store")
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(fixtureModule), 0o644); err != nil {
		return err
	}
	body := strings.Replace(fixtureStore, "RECORD_FIRST_TEXT", strconv.FormatBool(firstText), 1)
	if !exportEmbedded {
		body = strings.ReplaceAll(body, "EmbeddedMigrations", "loadMigrations")
	}
	return os.WriteFile(filepath.Join(storeDir, "store.go"), []byte(body), 0o644)
}

const fixtureModule = "module github.com/sjawhar/envoy\n\ngo 1.27.3\n"

const fixtureStore = `package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

//go:embed migrations/*.up.sql
var files embed.FS

const recordFirstText = RECORD_FIRST_TEXT

type Migration struct {
	Version int
	Name, SQL, Checksum, RecordedName, RecordedChecksum, Applied string
}

func (m Migration) AppliedChecksum() string { return m.Applied }

func EmbeddedMigrations() ([]Migration, error) {
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil { return nil, err }
	var migrations []Migration
	for _, entry := range entries {
		name := entry.Name()
		version, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil { return nil, err }
		text, err := fs.ReadFile(files, "migrations/" + name)
		if err != nil { return nil, err }
		sum := sha256.Sum256(text)
		checksum := hex.EncodeToString(sum[:])
		m := Migration{Version: version, Name: name, SQL: string(text), Checksum: checksum,
			RecordedName: name, RecordedChecksum: checksum, Applied: checksum}
		for line := range strings.Lines(m.SQL) {
			if strings.HasPrefix(line, "-- replaces: ") {
				parts := strings.Fields(line)
				m.RecordedName = parts[2]
				m.RecordedChecksum = strings.TrimPrefix(parts[3], "sha256:")
				if recordFirstText { m.Applied = m.RecordedChecksum }
				break
			}
		}
		migrations = append(migrations, m)
	}
	slices.SortFunc(migrations, func(a, b Migration) int {
		if a.Version < b.Version { return -1 }
		if a.Version > b.Version { return 1 }
		return 0
	})
	return migrations, nil
}

type Store struct { databaseURL string }

func psql(ctx context.Context, databaseURL string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "psql", args...)
	command.Args = append(command.Args, "--dbname=" + databaseURL)
	return command
}

func Open(ctx context.Context, databaseURL string) (*Store, error) {
	command := psql(ctx, databaseURL, "--no-psqlrc", "--quiet", "-c", "select 1")
	if output, err := command.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("reach the fixture database: %w: %s", err, output)
	}
	return &Store{databaseURL: databaseURL}, nil
}

func isBaseline(m Migration) bool { return strings.HasPrefix(m.SQL, "-- pgmigrate:baseline") }

func fromTheBaseline(migrations []Migration) (run, covered []Migration) {
	held, named, newest := map[int]bool{}, map[int]bool{}, -1
	for i, m := range migrations {
		held[m.Version] = true
		if isBaseline(m) { newest = i }
	}
	if newest < 0 { return migrations, nil }
	lacks := false
	for line := range strings.Lines(migrations[newest].SQL) {
		if !strings.HasPrefix(line, "-- pgmigrate:covers ") { continue }
		parts := strings.Fields(line)
		version, err := strconv.Atoi(strings.SplitN(parts[2], "_", 2)[0])
		if err != nil { panic(err) }
		named[version] = true
		lacks = lacks || !held[version]
		covered = append(covered, Migration{Version: version, RecordedName: parts[2],
			RecordedChecksum: strings.TrimPrefix(parts[3], "sha256:"), Applied: strings.TrimPrefix(parts[5], "sha256:")})
	}
	if !lacks { return migrations, nil }
	run = []Migration{migrations[newest]}
	for i, m := range migrations {
		if i != newest && !named[m.Version] { run = append(run, m) }
	}
	return run, covered
}

func (s *Store) Migrate(ctx context.Context) error {
	migrations, err := EmbeddedMigrations()
	if err != nil { return err }
	migrations, covered := fromTheBaseline(migrations)
	versions, err := psql(ctx, s.databaseURL, "--no-psqlrc", "--quiet", "--tuples-only", "--no-align", "-v", "ON_ERROR_STOP=1",
		"-c", "create table if not exists schema_migrations (version bigint primary key, applied_at timestamptz not null default now(), name text, checksum text, applied_checksum text)",
		"-c", "select version from public.schema_migrations").Output()
	if err != nil { return fmt.Errorf("read the recorded versions: %w", err) }
	recorded := strings.Fields(string(versions))
	for _, m := range migrations {
		if slices.Contains(recorded, strconv.Itoa(m.Version)) { continue }
		var sql strings.Builder
		records := []Migration{m}
		if !isBaseline(m) {
			sql.WriteString(m.SQL)
		} else if covered != nil && m.Version == migrations[0].Version {
			sql.WriteString(m.SQL)
			records = append(covered, m)
		}
		for _, r := range records {
			fmt.Fprintf(&sql, "\ninsert into public.schema_migrations (version, name, checksum, applied_checksum) values (%d, '%s', '%s', '%s');\n", r.Version, r.RecordedName, r.RecordedChecksum, r.Applied)
		}
		command := psql(ctx, s.databaseURL, "--no-psqlrc", "--quiet", "--single-transaction", "-v", "ON_ERROR_STOP=1")
		command.Stdin = strings.NewReader(sql.String())
		if output, err := command.CombinedOutput(); err != nil {
			return fmt.Errorf("migrate fixture file %s: %w: %s", m.Name, err, output)
		}
	}
	return nil
}
`

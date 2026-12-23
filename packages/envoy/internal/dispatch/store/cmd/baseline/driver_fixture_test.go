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

// The fixture's metadata and migration modes share the same loader and recording rule, so an
// archive built from an older commit reports and writes that commit's values.
const fixtureStore = `package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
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

// psql is psql with args on the database databaseURL names: the URL without its password as
// --dbname and the password in PGPASSWORD, so no argument holds it. It refuses a password in the
// URL's query, which no test server's URL holds.
func psql(ctx context.Context, databaseURL string, args ...string) (*exec.Cmd, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil { return nil, errors.New("the fixture's database URL does not parse") }
	if parsed.Query().Has("password") { return nil, errors.New("the fixture takes no password in its database URL's query") }
	command := exec.CommandContext(ctx, "psql", args...)
	if password, given := parsed.User.Password(); given {
		command.Env = append(os.Environ(), "PGPASSWORD=" + password)
		parsed.User = url.User(parsed.User.Username())
	}
	command.Args = append(command.Args, "--dbname=" + parsed.String())
	return command, nil
}

func Open(ctx context.Context, databaseURL string) (*Store, error) {
	command, err := psql(ctx, databaseURL, "--no-psqlrc", "--quiet", "-c", "select 1")
	if err != nil { return nil, err }
	if output, err := command.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("reach the fixture database: %w: %s", err, output)
	}
	return &Store{databaseURL: databaseURL}, nil
}

func (s *Store) Migrate(ctx context.Context) error {
	migrations, err := EmbeddedMigrations()
	if err != nil { return err }
	for _, m := range migrations {
		var sql strings.Builder
		sql.WriteString("create table if not exists schema_migrations (version bigint primary key, applied_at timestamptz not null default now(), name text, checksum text, applied_checksum text);\n")
		sql.WriteString(m.SQL)
		fmt.Fprintf(&sql, "\ninsert into schema_migrations (version, name, checksum, applied_checksum) values (%d, '%s', '%s', '%s');\n", m.Version, m.RecordedName, m.RecordedChecksum, m.Applied)
		command, err := psql(ctx, s.databaseURL, "--no-psqlrc", "--quiet", "--single-transaction", "-v", "ON_ERROR_STOP=1")
		if err != nil { return err }
		command.Stdin = strings.NewReader(sql.String())
		if output, err := command.CombinedOutput(); err != nil {
			return fmt.Errorf("migrate fixture file %s: %w: %s", m.Name, err, output)
		}
	}
	return nil
}
`

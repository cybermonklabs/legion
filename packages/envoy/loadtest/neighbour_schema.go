package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/gitfs"
)

type neighbourSchemaSource struct {
	dir          string
	versionTable string
}

var neighbourSchemaSources = map[string]neighbourSchemaSource{
	neighbourSchemaBroker:   {dir: "packages/envoy/internal/cipher/store/migrations", versionTable: "broker_schema_migrations"},
	neighbourSchemaDaemon:   {dir: "packages/daemon/internal/store/migrations", versionTable: "schema_version"},
	neighbourSchemaDispatch: {dir: "packages/envoy/internal/dispatch/store/migrations", versionTable: "schema_migrations"},
}

type neighbourSchemaFile struct {
	Sets      []neighbourSchemaSet `json:"sets"`
	Databases map[string]string    `json:"databases"`
	Gaps      map[string]string    `json:"gaps,omitempty"`
}

type neighbourSchemaSet struct {
	Name         string               `json:"name"`
	Dir          string               `json:"dir,omitempty"`
	Commit       string               `json:"commit,omitempty"`
	Catalog      string               `json:"catalog,omitempty"`
	VersionTable string               `json:"version_table,omitempty"`
	Migrations   []neighbourMigration `json:"migrations"`
}

type neighbourMigration struct {
	Version          int    `json:"version"`
	Name             string `json:"name"`
	Checksum         string `json:"checksum"`
	NonTransactional bool   `json:"non_transactional,omitempty"`
	SQL              string `json:"sql"`
}

func (f neighbourSchemaFile) set(name string) (neighbourSchemaSet, bool) {
	for _, s := range f.Sets {
		if s.Name == name {
			return s, true
		}
	}
	return neighbourSchemaSet{}, false
}

type repeatedPairs map[string]string

func (p repeatedPairs) String() string { return "" }

func (p repeatedPairs) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" || val == "" {
		return fmt.Errorf("%q is not NAME=VALUE", v)
	}
	if _, dup := p[k]; dup {
		return fmt.Errorf("%s is named twice", k)
	}
	p[k] = val
	return nil
}

func runNeighbourSchema(args []string) error {
	fs := newCommandFlagSet("neighbour-schema", "-profile <file> -schema-at <commit> -out <file> [flags]",
		`Reads, in the issue pod from the repository -repo with git (no checkout of it), the migrations
of each schema the profile's databases take, at the release each service ran in the replayed hour,
and writes them, gzipped JSON, for loadgen neighbour-seed to apply in order to each test-owned
database:
  broker      the broker's database: `+neighbourSchemaSources[neighbourSchemaBroker].dir+`
  daemon      every legion* database: `+neighbourSchemaSources[neighbourSchemaDaemon].dir+`
  dispatch    the replay's database's siblings (dispatch_stg): `+neighbourSchemaSources[neighbourSchemaDispatch].dir+`
  catalog     any other database (ledger): the DDL of -catalog DATABASE=FILE, the controller's
              read of its catalog (pg_class, pg_attribute, pg_index, pg_get_indexdef), applied as
              one migration.
Each set is read at -schema-at, or at -release SET=COMMIT where given; -release DATABASE=COMMIT
reads one database's set at its own commit, as a set named SET@COMMIT, where that database's
service ran another release than the set's (the daemons of different projects). Migrations are read as
Envoy's runners read them (pgmigrate: <version>_<name>.up.sql in version order, a
-- pgmigrate:non-transactional first line run outside a transaction), every comment blanked. A
database whose schema is a catalog with no -catalog file is named, and the seed makes no database
for it.`)
	profilePath := fs.String("profile", "", "the profile loadgen neighbour-profile wrote, whose databases are read (required)")
	repo := fs.String("repo", ".", "the repository the migrations are read from with git")
	at := fs.String("schema-at", "", "the commit every set is read at unless -release names its own (required unless -release names each set)")
	releases := repeatedPairs{}
	fs.Var(releases, "release", "SET=COMMIT: the commit one set (broker, daemon, dispatch) is read at, or DATABASE=COMMIT: the commit one database of the profile reads its set at, repeated")
	catalogs := repeatedPairs{}
	fs.Var(catalogs, "catalog", "DATABASE=FILE: the DDL a database whose schema no repository holds takes, from its catalog, repeated")
	out := fs.String("out", "", "where the schemas are written, gzipped JSON (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *out == "":
		return errors.New("-out is required: where the schemas are written")
	}
	p, _, err := readNeighbourProfile(*profilePath)
	if err != nil {
		return err
	}
	f, err := readNeighbourSchemas(p, *repo, *at, releases, catalogs)
	if err != nil {
		return err
	}
	if err := writeNeighbourSchemaFile(*out, f); err != nil {
		return err
	}
	logger := newLogger("neighbour-schema")
	for _, s := range f.Sets {
		logger.Printf("%s: %d migrations from %s%s at %s", s.Name, len(s.Migrations), s.Dir, s.Catalog, s.Commit)
	}
	for db, why := range f.Gaps {
		logger.Printf("%s: no schema: %s", db, why)
	}
	logger.Printf("wrote %s", *out)
	return nil
}

func readNeighbourSchemas(p neighbourProfile, repo, at string, releases, catalogs map[string]string) (neighbourSchemaFile, error) {
	f := neighbourSchemaFile{Databases: map[string]string{}, Gaps: map[string]string{}}
	for db := range catalogs {
		if !slices.ContainsFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == db }) {
			return f, fmt.Errorf("-catalog names %s, which the profile does not hold", db)
		}
	}
	for key := range releases {
		if _, ok := neighbourSchemaSources[key]; ok {
			continue
		}
		if !slices.ContainsFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == key && d.Schema != neighbourSchemaCatalog }) {
			return f, fmt.Errorf("-release names %s, which is none of broker, daemon, dispatch and no database of the profile that takes one of them", key)
		}
	}
	for _, d := range p.Databases {
		name := d.Schema
		if name == neighbourSchemaCatalog {
			file, ok := catalogs[d.Name]
			if !ok {
				f.Gaps[d.Name] = "its schema is in no repository and no -catalog file gives it"
				continue
			}
			name = neighbourSchemaCatalog + ":" + d.Name
			if _, ok := f.set(name); !ok {
				text, err := os.ReadFile(file)
				if err != nil {
					return f, fmt.Errorf("-catalog %s: %w", d.Name, err)
				}
				f.Sets = append(f.Sets, neighbourSchemaSet{Name: name, Catalog: file, Migrations: []neighbourMigration{{
					Version: 1, Name: path.Base(file), Checksum: pgmigrate.Checksum(text), SQL: pgmigrate.WithoutComments(string(text))}}})
			}
		} else {
			commit, key := "", name
			if _, isSet := neighbourSchemaSources[d.Name]; !isSet {
				commit = releases[d.Name]
			}
			if commit != "" {
				key = name + "@" + commit
			} else if commit = releases[name]; commit == "" {
				commit = at
			}
			if commit == "" {
				return f, fmt.Errorf("%s takes the %s schema: -schema-at or -release %s=COMMIT is required", d.Name, name, name)
			}
			if _, ok := f.set(key); !ok {
				set, err := readNeighbourMigrationSet(repo, name, commit)
				if err != nil {
					return f, err
				}
				set.Name = key
				f.Sets = append(f.Sets, set)
			}
			name = key
		}
		f.Databases[d.Name] = name
	}
	return f, nil
}

func readNeighbourMigrationSet(repo, name, commit string) (neighbourSchemaSet, error) {
	src := neighbourSchemaSources[name]
	files, err := gitfs.Read(repo, commit, src.dir)
	if err != nil {
		return neighbourSchemaSet{}, fmt.Errorf("read the %s migrations: %w", name, err)
	}
	sql := fstest.MapFS{}
	for file, data := range files {
		if strings.HasSuffix(file, ".up.sql") || strings.HasSuffix(file, ".down.sql") {
			sql[file] = data
		}
	}
	migrations, err := pgmigrate.LoadBuilt(sql, src.dir)
	if err != nil {
		return neighbourSchemaSet{}, fmt.Errorf("load the %s migrations at %s: %w", name, commit, err)
	}
	set := neighbourSchemaSet{Name: name, Dir: src.dir, Commit: commit, VersionTable: src.versionTable}
	for _, m := range migrations {
		set.Migrations = append(set.Migrations, neighbourMigration{Version: m.Version, Name: m.Name, Checksum: m.Checksum,
			NonTransactional: m.NonTransactional, SQL: compactSQL(pgmigrate.WithoutComments(m.SQL))})
	}
	return set, nil
}

func compactSQL(text string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimRight(line, " \t\r"); line != "" {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func writeNeighbourSchemaFile(path string, f neighbourSchemaFile) error {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(f); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func readNeighbourSchemaFile(path string) (neighbourSchemaFile, error) {
	var f neighbourSchemaFile
	if path == "" {
		return f, errors.New("-schema is required: the schemas loadgen neighbour-schema wrote")
	}
	file, err := os.Open(path)
	if err != nil {
		return f, fmt.Errorf("-schema: %w", err)
	}
	defer file.Close()
	zr, err := gzip.NewReader(file)
	if err != nil {
		return f, fmt.Errorf("-schema %s is not gzip, as loadgen neighbour-schema writes it: %w", path, err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		return f, fmt.Errorf("-schema %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("-schema %s does not decode: %w", path, err)
	}
	return f, nil
}

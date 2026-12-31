package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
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

	AcceptedShort []string `json:"accepted_short,omitempty"`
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
	fs := newCommandFlagSet("neighbour-schema", "-profile <file> -schema-at <commit> [-catalog-snapshots <dir>] -out <file> [flags]",
		`Reads, in the issue pod from the repository -repo with git (no checkout of it), the migrations
of each schema the profile's databases take, at the release each service ran in the replayed hour,
and writes them, gzipped JSON, for loadgen neighbour-seed to apply in order to each test-owned
database:
  broker      the broker's database: `+neighbourSchemaSources[neighbourSchemaBroker].dir+`
  daemon      every legion* database: `+neighbourSchemaSources[neighbourSchemaDaemon].dir+`
  dispatch    the replay's database's siblings (dispatch_stg): `+neighbourSchemaSources[neighbourSchemaDispatch].dir+`
  catalog     any other database (ledger): the DDL the newer snapshot of the catalog snapshot pair
              in -catalog-snapshots (chosen as neighbour-profile chooses it) gives for it, as one
              migration: its schemas other than public; its tables and materialized views, each with
              its columns' names, types and not-null, a materialized view a plain table of its
              columns since the snapshot holds no view's definition, and a partitioned table's
              partition key; each partition after its
              parent, with its bound; each constraint, keys and unique constraints before foreign
              keys, one whose table already holds a constraint of its name (a partition its
              parent's, a column its not-null) not added again; and each index but one a constraint
              of its table makes. A column type the database does not know fails the apply,
              naming the type.
A database the newer snapshot names as not readable takes a set of no migration, which
neighbour-seed makes as an empty database, held where the profile holds it. The exception is a
repository-backed database sized from a dry run's seed sizes (size_source seed): it takes its
repository's migrations and neighbour-seed fills it to those sizes, without clearing its hold.
Each set is read at -schema-at, or at -release SET=COMMIT where given; -release DATABASE=COMMIT
reads one database's set at its own commit, as a set named SET@COMMIT, where that database's
service ran another release than the set's (the daemons of different projects). Migrations are read as
Envoy's runners read them (pgmigrate: <version>_<name>.up.sql in version order, a
-- pgmigrate:non-transactional first line run outside a transaction), every comment blanked. A
database whose schema is a catalog and that no -catalog-snapshots gives, or that the newer
snapshot does not hold, is named, and the seed makes no database for it.`)
	profilePath := fs.String("profile", "", "the profile loadgen neighbour-profile wrote, whose databases are read (required)")
	repo := fs.String("repo", ".", "the repository the migrations are read from with git")
	factsFile := fs.String("facts", "", "a file of loadgen campaign-facts that holds the migrations, read in place of -repo")
	at, releases, accepted := neighbourSchemaFlags(fs)
	snapshotsDir := fs.String("catalog-snapshots", "", "the directory of catalog snapshots, one .json file a CronJob run, whose pair's newer snapshot gives the DDL of each database whose schema no repository holds")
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
	var pair *catalogSnapshotPair
	if *snapshotsDir != "" {
		if pair, err = chooseCatalogPair(*snapshotsDir, time.Now()); err != nil {
			return err
		}
	}
	read := func(name, commit string) (neighbourSchemaSet, error) {
		return readNeighbourMigrationSet(*repo, name, commit)
	}
	if *factsFile != "" {
		facts, err := readCampaignFacts(*factsFile)
		if err != nil {
			return fmt.Errorf("-facts: %w", err)
		}
		read = facts.neighbourSet
	}
	f, err := readNeighbourSchemas(p, read, *at, releases, pair)
	if err != nil {
		return err
	}
	f.AcceptedShort = *accepted
	if err := writeNeighbourSchemaFile(*out, f); err != nil {
		return err
	}
	logger := newLogger("neighbour-schema")
	if pair != nil {
		logger.Printf("catalog snapshot pair: %s", pair.reason())
	}
	for _, s := range f.Sets {
		from := s.Dir + " at " + s.Commit
		if s.Catalog != "" {
			from = "the catalog snapshot of sha256 " + s.Catalog
		}
		logger.Printf("%s: %d migrations from %s", s.Name, len(s.Migrations), from)
	}
	for db, why := range f.Gaps {
		logger.Printf("%s: no schema: %s", db, why)
	}
	logger.Printf("wrote %s", *out)
	return nil
}

func neighbourSchemaFlags(fs *flag.FlagSet) (at *string, releases repeatedPairs, accepted *repeatedValues) {
	at = fs.String("schema-at", "", "the commit every set is read at unless -release names its own (required unless -release names each set)")
	releases, accepted = repeatedPairs{}, &repeatedValues{}
	fs.Var(releases, "release", "SET=COMMIT: the commit one set (broker, daemon, dispatch) is read at, or DATABASE=COMMIT: the commit one database of the profile reads its set at, repeated")
	fs.Var(accepted, "accept-short", "SCHEMA.TABLE: a table that neighbour-seed may leave short of its measured size in any database, repeated; it ends at any other")
	return at, releases, accepted
}

func readNeighbourSchemas(p neighbourProfile, read func(name, commit string) (neighbourSchemaSet, error), at string, releases map[string]string, pair *catalogSnapshotPair) (neighbourSchemaFile, error) {
	f := neighbourSchemaFile{Databases: map[string]string{}, Gaps: map[string]string{}}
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
		var snapshot catalogSnapshotDatabase
		var inSnapshot bool
		if pair != nil {
			snapshot, inSnapshot = pair.newer.snapshot.database(d.Name)
		}
		if name == neighbourSchemaCatalog || (inSnapshot && snapshot.State == catalogStateNotReadable && d.SizeSource != neighbourSizeSeed) {
			if pair == nil {
				f.Gaps[d.Name] = "its schema is in no repository and no -catalog-snapshots gives it"
				continue
			}
			if !inSnapshot {
				f.Gaps[d.Name] = fmt.Sprintf("its schema is in no repository and the newer catalog snapshot %s does not hold it", pair.newer.name())
				continue
			}
			name = neighbourSchemaCatalog + ":" + d.Name
			set := neighbourSchemaSet{Name: name, Catalog: pair.newer.sha256}
			if snapshot.State == catalogStateRead {
				text, err := catalogSnapshotDDL(snapshot)
				if err != nil {
					return f, fmt.Errorf("the newer catalog snapshot %s: %w", pair.newer.name(), err)
				}
				set.Migrations = []neighbourMigration{{Version: 1, Name: pair.newer.name(), Checksum: pgmigrate.Checksum([]byte(text)), SQL: text}}
			}
			f.Sets = append(f.Sets, set)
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
				set, err := read(name, commit)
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
	files, err := readGitFiles(repo, commit, src.dir)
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

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// neighbourSeedFileName is the record loadgen neighbour-seed writes.
const neighbourSeedFileName = "neighbour-seed.json"

// neighbourSeedRecord is what the seed made: each database, its schema and its relations' sizes
// beside the measured ones.
type neighbourSeedRecord struct {
	At            time.Time               `json:"at"`
	ProfileSHA256 string                  `json:"profile_sha256"`
	Databases     []neighbourSeedDatabase `json:"databases"`
}

// neighbourSeedDatabase is one test-owned database as the seed left it. Bytes is the database's
// size, its catalog included; MeasuredBytes the sum of the sizes its production database's
// relations were measured at. NoLoad are relations the sizes hold that its schema lacks, which
// take no load. Gaps are the profile's and the seed's named gaps.
type neighbourSeedDatabase struct {
	Name          string                 `json:"name"`
	TestDatabase  string                 `json:"test_database,omitempty"`
	Schema        string                 `json:"schema"`
	Commit        string                 `json:"commit,omitempty"`
	Migrations    int                    `json:"migrations"`
	MeasuredBytes int64                  `json:"measured_bytes"`
	Bytes         int64                  `json:"bytes"`
	Tables        []neighbourFillReport  `json:"tables,omitempty"`
	Indexes       []neighbourIndexReport `json:"indexes,omitempty"`
	NoLoad        []string               `json:"no_load,omitempty"`
	Gaps          []string               `json:"gaps,omitempty"`
}

type neighbourSeedOptions struct {
	dsn           string
	profile       neighbourProfile
	profileSHA256 string
	schema        neighbourSchemaFile
	only          []string
	replace       bool
	batchRows     int64
	// guard refuses the server before anything is written; the command's is the Cloud SQL
	// guard's name and address checks (neighbourSeedGuard).
	guard  func(ctx context.Context, conn *pgx.Conn) error
	logger *log.Logger
}

func runNeighbourSeed(args []string) error {
	fs := newCommandFlagSet("neighbour-seed", "-dsn-file <file> -profile <file> -schema <file> -instance <name> -prod-address <ip> -instance-prefix <prefix> -out <file> [flags]",
		`Makes, on the run's Cloud SQL instance and never production, one test-owned database for each
database of the profile, `+neighbourDatabasePrefix+`<database>, and in it:
  - its schema: the migrations loadgen neighbour-schema read for it, applied in order as its
    service's runner applies them, each in a transaction of its own but those marked
    non-transactional, each recorded in its runner's version table;
  - synthetic rows: each table filled until its pg_table_size reaches the size the profile
    measured for it, and each table the sizes do not hold given `+fmt.Sprint(neighbourLeastRows)+` rows where a statement
    of the database reads it or a filled table's key needs it, and none otherwise; each value
    made from its column's type and constraints (keys unique, each foreign key naming a row that
    exists, a check's list of values or floor kept, a check the fill cannot read met by leaving
    its columns null or at their default), the distinct values of a column that is no key the
    profile's distinct_ratio of its rows; triggers off while it fills;
  - each index the sizes hold that came out under 90% of its measured pg_relation_size rebuilt at
    a lower fillfactor; then analyzed.
A database whose schema neighbour-schema could not read is not made, and is named. Nothing of any
production database's rows is read or copied. It refuses before writing anything a server whose
DSN host is not an IP address or is -prod-address, whose inet_server_addr() is not the DSN host,
whose instance is outside -instance-prefix, or that holds any production database the profile
names; and a test-owned database that already exists, without -replace. It writes what it made,
beside each measured size, to -out (`+neighbourSeedFileName+`). Run it once on the prepared copy,
before its freeze, and alone on the calibration's instance.`)
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN, of any database of it (required)")
	profilePath := fs.String("profile", "", "the profile loadgen neighbour-profile wrote (required)")
	schemaPath := fs.String("schema", "", "the schemas loadgen neighbour-schema wrote (required)")
	instance := fs.String("instance", "", "the run's Cloud SQL instance (required)")
	prodAddress := fs.String("prod-address", "", "production's Cloud SQL IP address, which the DSN host must not be (required)")
	instancePrefix := fs.String("instance-prefix", "", "the prefix every scratch instance's name carries (required)")
	only := fs.String("databases", "", "comma-separated databases of the profile to seed (default: every one)")
	replace := fs.Bool("replace", false, "drop a test-owned database that already exists and make it again")
	batch := fs.Int64("batch-rows", neighbourMaxBatchRows, "the most rows one insert statement of the fill writes")
	out := fs.String("out", "", "where the seed's record is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *out == "":
		return errors.New("-out is required: where the seed's record is written")
	case *batch < 1:
		return fmt.Errorf("-batch-rows must be at least 1, not %d", *batch)
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	profile, sum, err := readNeighbourProfile(*profilePath)
	if err != nil {
		return err
	}
	schema, err := readNeighbourSchemaFile(*schemaPath)
	if err != nil {
		return err
	}
	target := cloudSQLCopyTarget{DSN: dsn, Instance: strings.TrimSpace(*instance), ProdAddress: strings.TrimSpace(*prodAddress), InstancePrefix: strings.TrimSpace(*instancePrefix)}
	host, err := target.hostAddr()
	if err != nil {
		return err
	}
	record, err := seedNeighbours(context.Background(), neighbourSeedOptions{dsn: dsn, profile: profile, profileSHA256: sum, schema: schema,
		only: splitList(*only), replace: *replace, batchRows: *batch, guard: neighbourSeedGuard(host, profile), logger: newLogger("neighbour-seed")})
	if err != nil {
		return err
	}
	return writeIndentedJSON(*out, record)
}

// neighbourSeedGuard refuses a server whose address is not host, the DSN's, which the Cloud SQL
// guard's name and address checks passed, and a server that holds any production database the
// profile names: a scratch instance whose copy cleaned it holds none of them, and production holds
// every one.
func neighbourSeedGuard(host netip.Addr, profile neighbourProfile) func(ctx context.Context, conn *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		var addr *string
		if err := conn.QueryRow(ctx, "select host(inet_server_addr())").Scan(&addr); err != nil {
			return fmt.Errorf("read inet_server_addr(): %w", err)
		}
		if addr == nil {
			return errors.New("refusing the seed: inet_server_addr() is empty, so the connection is no TCP connection to the instance")
		}
		if got, err := netip.ParseAddr(*addr); err != nil || got != host {
			return fmt.Errorf("refusing the seed: inet_server_addr() %s is not the DSN host %s", *addr, host)
		}
		rows, err := conn.Query(ctx, "select datname from pg_database")
		if err != nil {
			return fmt.Errorf("list pg_database: %w", err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("list pg_database: %w", err)
		}
		for _, d := range profile.Databases {
			if slices.Contains(names, d.Name) {
				return fmt.Errorf("refusing the seed: the server holds %s, one of production's own databases, so it is production or a copy whose cleanup did not run", d.Name)
			}
		}
		return nil
	}
}

// neighbourCreateDatabase is the statement that makes a test-owned database, a copy of
// template1's files rather than a write of every page to the log.
func neighbourCreateDatabase(name string) string {
	return "create database " + pgx.Identifier{name}.Sanitize() + " strategy file_copy"
}

// seedNeighbours makes, migrates and fills each chosen database of the profile.
func seedNeighbours(ctx context.Context, opt neighbourSeedOptions) (neighbourSeedRecord, error) {
	record := neighbourSeedRecord{At: time.Now().UTC(), ProfileSHA256: opt.profileSHA256}
	dbs, err := neighbourChosenDatabases(opt.profile, opt.only)
	if err != nil {
		return record, err
	}
	admin, err := pgx.Connect(ctx, opt.dsn)
	if err != nil {
		return record, fmt.Errorf("connect to the instance: %w", err)
	}
	defer admin.Close(context.Background())
	if err := opt.guard(ctx, admin); err != nil {
		return record, err
	}
	for _, d := range dbs {
		seeded, err := seedNeighbourDatabase(ctx, opt, admin, d)
		if err != nil {
			return record, fmt.Errorf("%s: %w", neighbourTestDatabase(d.Name), err)
		}
		record.Databases = append(record.Databases, seeded)
	}
	return record, nil
}

// seedNeighbourDatabase makes one database, applies its schema and fills it.
func seedNeighbourDatabase(ctx context.Context, opt neighbourSeedOptions, admin *pgx.Conn, d neighbourDatabase) (neighbourSeedDatabase, error) {
	out := neighbourSeedDatabase{Name: d.Name, Schema: d.Schema, Gaps: slices.Clone(d.Gaps)}
	for _, r := range d.Relations {
		out.MeasuredBytes += r.Bytes
	}
	setName, ok := opt.schema.Databases[d.Name]
	if !ok {
		why := opt.schema.Gaps[d.Name]
		if why == "" {
			why = "the schema file names no schema for it"
		}
		out.Gaps = append(out.Gaps, "not made: "+why)
		return out, nil
	}
	set, ok := opt.schema.set(setName)
	if !ok {
		return out, fmt.Errorf("the schema file names schema %s for it and holds no such schema", setName)
	}
	out.Schema, out.Commit = set.Name, set.Commit
	name := neighbourTestDatabase(d.Name)
	out.TestDatabase = name
	var exists bool
	if err := admin.QueryRow(ctx, "select exists (select 1 from pg_database where datname = $1)", name).Scan(&exists); err != nil {
		return out, err
	}
	if exists && !opt.replace {
		return out, fmt.Errorf("the database already exists; -replace drops it and makes it again")
	}
	if exists {
		if _, err := admin.Exec(ctx, "drop database "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
			return out, err
		}
	}
	if _, err := admin.Exec(ctx, neighbourCreateDatabase(name)); err != nil {
		return out, err
	}
	// Cloud SQL runs no JIT, so a test server's database runs without it too.
	if _, err := admin.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" set jit = off"); err != nil {
		return out, err
	}
	dsn, err := neighbourDSN(opt.dsn, name)
	if err != nil {
		return out, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return out, err
	}
	defer conn.Close(context.Background())
	started := time.Now()
	if err := applyNeighbourSchema(ctx, conn, set); err != nil {
		return out, err
	}
	out.Migrations = len(set.Migrations)
	opt.logger.Printf("%s: %d migrations of %s applied in %s", name, len(set.Migrations), set.Name, time.Since(started).Round(time.Millisecond))
	var texts []string
	for _, s := range d.Statements {
		texts = append(texts, s.Text)
	}
	fill := &neighbourFill{conn: conn, db: d, statements: texts, batchRows: opt.batchRows, logger: opt.logger, versionTable: set.VersionTable}
	out.Tables, out.Indexes, out.NoLoad, err = fill.run(ctx)
	if err != nil {
		return out, err
	}
	for _, t := range out.Tables {
		if t.Unfilled != "" {
			out.Gaps = append(out.Gaps, fmt.Sprintf("%s left empty: %s", t.Table, t.Unfilled))
		}
	}
	if err := conn.QueryRow(ctx, "select pg_database_size(current_database())").Scan(&out.Bytes); err != nil {
		return out, err
	}
	opt.logger.Printf("%s: %d bytes against the measured %d", name, out.Bytes, out.MeasuredBytes)
	return out, nil
}

// applyNeighbourSchema applies set's migrations in order: each in a transaction of its own with
// its version recorded in the same transaction, as the daemon's and Dispatch's runners do, but one
// marked non-transactional, which runs alone and is recorded after it.
func applyNeighbourSchema(ctx context.Context, conn *pgx.Conn, set neighbourSchemaSet) error {
	if set.VersionTable != "" && set.VersionTable != neighbourSchemaSources[neighbourSchemaDaemon].versionTable {
		if _, err := conn.Exec(ctx, "create table "+pgx.Identifier{set.VersionTable}.Sanitize()+
			" (version bigint primary key, applied_at timestamptz not null default now(), "+pgmigrate.IdentityColumns+")"); err != nil {
			return fmt.Errorf("make %s: %w", set.VersionTable, err)
		}
	}
	for _, m := range set.Migrations {
		apply := func(exec func(string, ...any) error) error {
			if err := exec(m.SQL); err != nil {
				return fmt.Errorf("apply migration %s of %s: %w", m.Name, set.Name, err)
			}
			switch {
			case set.VersionTable == "":
				return nil
			case set.VersionTable == neighbourSchemaSources[neighbourSchemaDaemon].versionTable:
				if m.Version > math.MaxInt32 {
					if err := exec(`do $$ begin
						if (select data_type from information_schema.columns where table_schema = current_schema()
							and table_name = 'schema_version' and column_name = 'version') = 'integer' then
							alter table schema_version alter column version type bigint;
						end if; end $$`); err != nil {
						return fmt.Errorf("widen schema_version for %s: %w", m.Name, err)
					}
				}
				return exec("insert into schema_version (version) values ($1::bigint)", m.Version)
			}
			return exec("insert into "+pgx.Identifier{set.VersionTable}.Sanitize()+" (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $3)",
				m.Version, m.Name, m.Checksum)
		}
		if m.NonTransactional {
			if err := apply(func(sql string, args ...any) error { _, err := conn.Exec(ctx, sql, args...); return err }); err != nil {
				return err
			}
			continue
		}
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			return apply(func(sql string, args ...any) error { _, err := tx.Exec(ctx, sql, args...); return err })
		}); err != nil {
			return err
		}
	}
	return nil
}

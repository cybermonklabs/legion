package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// neighbourSeedFileName is the record loadgen neighbour-seed writes.
const neighbourSeedFileName = "neighbour-seed.json"

// neighbourAccountsTable is the harness's own table in each group's database, after pgbench's
// accounts: an indexed key, a value the scripts read and a fixed-width filler, so its bytes grow
// with its rows alone.
const neighbourAccountsTable = "neighbour_accounts"

// neighbourAccountsDDL makes the table.
const neighbourAccountsDDL = `create table neighbour_accounts (
	aid bigint primary key,
	bid integer not null,
	abalance integer not null,
	filler character(84) not null
)`

// neighbourSeedFloorRows is the fewest rows a group's table takes, so the read script's scattered
// lookups land on distinct rows however small the group's size.
const neighbourSeedFloorRows = 100000

// neighbourSeedRecord is what the seed made: each group's database, its table's rows and its size
// beside the group's.
type neighbourSeedRecord struct {
	At     time.Time            `json:"at"`
	Groups []neighbourSeedGroup `json:"groups"`
}

// neighbourSeedGroup is one group's test-owned database as the seed left it. The fill stops when
// TableBytes and IndexBytes together reach TargetBytes; SeededBytes is the whole database's size,
// its catalog included, which is the figure neighbour.json sets beside the target.
type neighbourSeedGroup struct {
	Name         string `json:"name"`
	TestDatabase string `json:"test_database"`
	TargetBytes  int64  `json:"target_bytes"`
	Rows         int64  `json:"rows"`
	TableBytes   int64  `json:"table_bytes"`
	IndexBytes   int64  `json:"index_bytes"`
	SeededBytes  int64  `json:"seeded_bytes"`
}

// neighbourSeedOptions are one seed's inputs.
type neighbourSeedOptions struct {
	dsn       string
	profile   neighbourProfile
	only      []string
	replace   bool
	batchRows int64
	// guard refuses the server before anything is written; the command's is the Cloud SQL
	// guard's name and address checks (neighbourSeedGuard).
	guard  func(ctx context.Context, conn *pgx.Conn) error
	logger *log.Logger
}

func runNeighbourSeed(args []string) error {
	fs := newCommandFlagSet("neighbour-seed", "-dsn-file <file> -profile <file> -instance <name> -prod-address <ip> -instance-prefix <prefix> -out <file> [flags]",
		`Makes, on the run's Cloud SQL instance and never production, one test-owned database for each group of
the profile, `+neighbourDatabasePrefix+`broker and `+neighbourDatabasePrefix+`daemons, each holding the harness's own
table `+neighbourAccountsTable+` (after pgbench's accounts: aid bigint primary key, bid, abalance and an 84-byte
filler), filled with synthetic rows until the table and its index reach the group's size in the
profile, and at least `+fmt.Sprint(neighbourSeedFloorRows)+` rows; then vacuumed and analyzed. Nothing of any production
database's rows, schema or statements is read or copied. It refuses before writing anything a
server whose DSN host is not an IP address or is -prod-address, whose inet_server_addr() is not the
DSN host, whose instance is outside -instance-prefix, or that holds any production database the
profile names; and a test-owned database that already exists, without -replace. It writes the
record of what it made to -out (`+neighbourSeedFileName+`). Run it once on the prepared copy, before its freeze.`)
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN, of any database of it (required)")
	profilePath := fs.String("profile", "", "the profile loadgen neighbour-profile wrote (required)")
	instance := fs.String("instance", "", "the run's Cloud SQL instance (required)")
	prodAddress := fs.String("prod-address", "", "production's Cloud SQL IP address, which the DSN host must not be (required)")
	instancePrefix := fs.String("instance-prefix", "", "the prefix every scratch instance's name carries (required)")
	only := fs.String("groups", "", "comma-separated groups of the profile to seed, broker and daemons (default: both)")
	replace := fs.Bool("replace", false, "drop a test-owned database that already exists and make it again")
	batch := fs.Int64("batch-rows", 1000000, "rows each insert statement writes")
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
	profile, err := readNeighbourProfile(*profilePath)
	if err != nil {
		return err
	}
	target := cloudSQLCopyTarget{DSN: dsn, Instance: strings.TrimSpace(*instance), ProdAddress: strings.TrimSpace(*prodAddress), InstancePrefix: strings.TrimSpace(*instancePrefix)}
	host, err := target.hostAddr()
	if err != nil {
		return err
	}
	record, err := seedNeighbours(context.Background(), neighbourSeedOptions{dsn: dsn, profile: profile, only: splitList(*only), replace: *replace,
		batchRows: *batch, guard: neighbourSeedGuard(host, profile), logger: newLogger("neighbour-seed")})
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
		for _, g := range profile.Groups {
			for _, m := range g.Databases {
				if slices.Contains(names, m.Name) {
					return fmt.Errorf("refusing the seed: the server holds %s, one of production's own databases, so it is production or a copy whose cleanup did not run", m.Name)
				}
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

// seedNeighbours makes and fills each group's test-owned database.
func seedNeighbours(ctx context.Context, opt neighbourSeedOptions) (neighbourSeedRecord, error) {
	record := neighbourSeedRecord{At: time.Now().UTC()}
	groups, err := neighbourChosenGroups(opt.profile, opt.only)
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
	for _, g := range groups {
		seeded, err := seedNeighbourGroup(ctx, opt, admin, g)
		if err != nil {
			return record, fmt.Errorf("%s: %w", neighbourTestDatabase(g.Name), err)
		}
		record.Groups = append(record.Groups, seeded)
	}
	return record, nil
}

// seedNeighbourGroup makes one group's database and fills its table to the group's size.
func seedNeighbourGroup(ctx context.Context, opt neighbourSeedOptions, admin *pgx.Conn, g neighbourGroup) (neighbourSeedGroup, error) {
	name := neighbourTestDatabase(g.Name)
	out := neighbourSeedGroup{Name: g.Name, TestDatabase: name, TargetBytes: g.Bytes}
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
	if _, err := conn.Exec(ctx, neighbourAccountsDDL); err != nil {
		return out, err
	}
	size := func() (int64, error) {
		var b int64
		err := conn.QueryRow(ctx, "select pg_total_relation_size('neighbour_accounts')").Scan(&b)
		return b, err
	}
	insert := func(n int64) error {
		_, err := conn.Exec(ctx, `insert into neighbour_accounts (aid, bid, abalance, filler)
			select g, (g - 1) / 100000 + 1, 0, '' from generate_series($1::int8, $2::int8) as g`, out.Rows+1, out.Rows+n)
		if err == nil {
			out.Rows += n
		}
		return err
	}
	// The first batch measures the bytes a row and its index entry take; each later batch is the
	// rows left at that measure, never more than -batch-rows, until the size is reached.
	if err := insert(min(neighbourSeedFloorRows, opt.batchRows)); err != nil {
		return out, err
	}
	for {
		have, err := size()
		if err != nil {
			return out, err
		}
		if have >= g.Bytes && out.Rows >= neighbourSeedFloorRows {
			break
		}
		perRow := max(1, have/out.Rows)
		next := min(opt.batchRows, max(1, (g.Bytes-have)/perRow+1))
		if out.Rows < neighbourSeedFloorRows {
			next = min(opt.batchRows, neighbourSeedFloorRows-out.Rows)
		}
		if err := insert(next); err != nil {
			return out, err
		}
		opt.logger.Printf("%s: %d rows, %d of %d bytes", name, out.Rows, have, g.Bytes)
	}
	if _, err := conn.Exec(ctx, "vacuum (analyze) neighbour_accounts"); err != nil {
		return out, err
	}
	if err := conn.QueryRow(ctx, "select pg_table_size('neighbour_accounts'), pg_indexes_size('neighbour_accounts'), pg_database_size(current_database())").
		Scan(&out.TableBytes, &out.IndexBytes, &out.SeededBytes); err != nil {
		return out, err
	}
	opt.logger.Printf("%s: %d rows, %d bytes of table and index against the group's %d", name, out.Rows, out.TableBytes+out.IndexBytes, g.Bytes)
	return out, nil
}

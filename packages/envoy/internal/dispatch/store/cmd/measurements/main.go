// Command measurements reads Dispatch store behavior on a dedicated PostgreSQL server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

const (
	carriesVersionSize = "carries-version-size"
	sessionTitlesScale = "session-titles-scale"
	databaseURLFlag    = "--database-url"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("store measurements", flag.ContinueOnError)
	flags.SetOutput(stderr)
	measurement := flags.String("measurement", "", "the reading to take: carries-version-size or session-titles-scale (required)")
	databaseURL := flags.String("database-url", "", "URL of a dedicated PostgreSQL server for temporary databases and checkpoints (required; database name ignored)")
	newest := flags.String("newest-event-id", "", "production's newest event ID, read through GET /api/v1/events/log (required for session-titles-scale)")
	sessions := flags.String("sessions", "110000 11000", "space-separated session counts for session-titles-scale")
	load := flags.String("load", "", "event count for the session-titles-scale negative control (default: load the required floor)")
	node := flags.String("node", "unknown", "node name to print in the session-titles-scale reading")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var scale scaleInputs
	switch {
	case flags.NArg() != 0:
		fmt.Fprintln(stderr, "store measurements: pass inputs as flags, not positional arguments")
		return 2
	case *databaseURL == "":
		fmt.Fprintln(stderr, "store measurements: --database-url is required; give the URL of a dedicated PostgreSQL server where the command may create and drop databases and checkpoint")
		return 2
	case *measurement == sessionTitlesScale:
		var err error
		scale, err = parseScaleInputs(*newest, *sessions, *load)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", sessionTitlesScale, err)
			return 2
		}
		scale.node = *node
	case *measurement != carriesVersionSize:
		fmt.Fprintln(stderr, "store measurements: --measurement must be carries-version-size or session-titles-scale")
		return 2
	}
	server, err := parseServer(*databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", *measurement, err)
		return 2
	}

	timeout := 30 * time.Minute
	if *measurement == sessionTitlesScale {
		timeout = 3 * time.Hour
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if *measurement == sessionTitlesScale {
		err = measureSessionTitles(ctx, stdout, server, scale)
	} else {
		err = withDatabase(ctx, server, "dispatch_carries_version_size", func(database *store.Store) error {
			return measureCarriesVersionSize(ctx, stdout, database)
		})
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", *measurement, err)
		return 1
	}
	return 0
}

func parseServer(raw string) (url.URL, error) {
	if err := pgdsn.Refusal(databaseURLFlag, raw); err != nil {
		return url.URL{}, err
	}
	server, err := url.Parse(raw)
	if err != nil || (server.Scheme != "postgres" && server.Scheme != "postgresql") {
		return url.URL{}, fmt.Errorf("%s must be a postgres:// or postgresql:// URL", databaseURLFlag)
	}
	return *server, nil
}

func connectAdmin(ctx context.Context, server url.URL) (*pgx.Conn, error) {
	adminURL := testdb.DatabaseURL(server, "postgres")
	connectCtx, cancel := context.WithTimeout(ctx, testdb.NoDeadlineConnectTimeout)
	defer cancel()
	conn, err := pgx.Connect(connectCtx, adminURL)
	if err != nil {
		return nil, pgdsn.ConnectError(databaseURLFlag, adminURL, err)
	}
	return conn, nil
}

// withDatabase gives the measurement a fresh database with JIT off, as on production. Close its
// pool before dropping it, and drop on both a successful reading and a measurement error.
func withDatabase(ctx context.Context, server url.URL, prefix string, measure func(*store.Store) error) (err error) {
	name, err := testdb.NewDatabaseName(prefix)
	if err != nil {
		return err
	}
	conn, err := connectAdmin(ctx, server)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" strategy file_copy"); err != nil {
		_ = conn.Close(ctx)
		return fmt.Errorf("create database %s: %w", name, err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), testdb.NoDeadlineConnectTimeout)
		defer cancel()
		if dropErr := dropDatabase(cleanupCtx, server, name); dropErr != nil {
			err = errors.Join(err, fmt.Errorf("drop database %s: %w; drop it by hand", name, dropErr))
		}
	}()
	_, err = conn.Exec(ctx, testdb.WithoutJIT(name))
	_ = conn.Close(ctx)
	if err != nil {
		return fmt.Errorf("turn JIT off for database %s: %w", name, err)
	}
	database, err := store.Open(ctx, testdb.DatabaseURL(server, name))
	if err != nil {
		return fmt.Errorf("open database %s: %w", name, err)
	}
	defer database.Pool.Close()
	return measure(database)
}

func dropDatabase(ctx context.Context, server url.URL, name string) error {
	conn, err := connectAdmin(ctx, server)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	return testdb.Drop(ctx, conn, name)
}

// migrateFixture applies all the embedded migrations through a given version except omit. The
// setup uses its own migration set so it does not warm MigrateThrough's cache before timing it.
func migrateFixture(ctx context.Context, database *store.Store, through int, omit []int) error {
	set, err := fs.Sub(store.Migrations(), "migrations")
	if err != nil {
		return err
	}
	entries, err := fs.ReadDir(set, ".")
	if err != nil {
		return err
	}
	versions := make([]int, 0, len(entries))
	omitted := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		digits, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return fmt.Errorf("read migration version in %s: %w", entry.Name(), err)
		}
		if version <= through {
			if slices.Contains(omit, version) {
				omitted++
			} else {
				versions = append(versions, version)
			}
		}
	}
	if omitted != len(omit) {
		return fmt.Errorf("the shipped set through %d holds %d of the %d migrations to omit: %v", through, omitted, len(omit), omit)
	}
	return database.MigrateVersions(ctx, set, versions)
}

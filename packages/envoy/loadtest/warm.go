package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
)

const (
	warmMigrateSessions = 32
	warmMigrateSettings = `set default_transaction_read_only = on; set statement_timeout = 0; set jit = off;
		set max_parallel_workers_per_gather = 0; set enable_hashjoin = off; set enable_mergejoin = off`
	warmListSettings = `set default_transaction_read_only = on; set statement_timeout = 0; set jit = off; set synchronize_seqscans = off;
		set max_parallel_workers_per_gather = 8; set enable_indexscan = off; set enable_indexonlyscan = off; set enable_bitmapscan = off`
	warmListPasses = 2
)

type warmRead struct {
	name   string
	tables []string
	sql    string
}

type warmed struct {
	Read        string
	Rows, Found int64
	Took        time.Duration
}

var warmMigrateReads = []warmRead{
	warmNodes("issue", "issues", "key"),
	warmNodes("ask", "asks", "id"),
	warmNodes("message", "messages", "id"),
	warmNodes("artifact", "artifacts", "ref_key"),
	{"the statements of removable documents", []string{"artifacts", "graph_nodes", "graph_tuples", "events"}, `
		select count(*), count(said) from (
			select (select coalesce(e.payload->'artifact'->>'id', '')
				from public.graph_tuples t left join public.events e on e.id = t.source_event
				where t.from_kind = n.kind and t.from_id = n.id and t.kind = 'state' and t.to_kind = 'value'
				order by t.seq desc limit 1) as said
			from public.artifacts r join public.graph_nodes n on n.kind = 'artifact' and n.id = r.ref_key and n.state <> 'gone'
			where r.issue_key is not null and not r.is_primary and r.role is null and r.kind = 'doc'
				and mod(abs(hashtext(r.ref_key)::bigint), $1::bigint) = $2::bigint offset 0) read`},
}

func warmNodes(kind, table, key string) warmRead {
	return warmRead{"the nodes of " + table, []string{table, "graph_nodes"}, `
		select count(*), count(*) filter (where n.state <> 'gone')
		from public.` + table + ` r left join public.graph_nodes n on n.kind = '` + kind + `' and n.id = r.` + key + `::text
		where mod(abs(hashtext(r.` + key + `::text)::bigint), $1::bigint) = $2::bigint`}
}

var warmListTables = []string{"artifacts", "artifact_versions", "comments", "check_results", "issues", "block_refs", "document_blocks"}

func warmSession(ctx context.Context, url, settings string) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, settings); err != nil {
		return nil, errors.Join(err, conn.Close(context.Background()))
	}
	return conn, nil
}

func warmForMigrate(ctx context.Context, url string, sessions int, report func(warmed)) error {
	held, err := warmSession(ctx, url, warmMigrateSettings)
	if err != nil {
		return err
	}
	defer func() { _ = held.Close(context.Background()) }()
	for _, read := range warmMigrateReads {
		var all bool
		if err := held.QueryRow(ctx, `select bool_and(to_regclass('public.' || name) is not null) from unnest($1::text[]) name`, read.tables).Scan(&all); err != nil {
			return fmt.Errorf("look for the tables of %s: %w", read.name, err)
		}
		if !all {
			continue
		}
		began := time.Now()
		rows, found := make([]int64, sessions), make([]int64, sessions)
		group, reading := errgroup.WithContext(ctx)
		for part := range sessions {
			group.Go(func() error {
				conn, err := warmSession(reading, url, warmMigrateSettings)
				if err != nil {
					return err
				}
				defer func() { _ = conn.Close(context.Background()) }()
				return conn.QueryRow(reading, read.sql, sessions+1, part).Scan(&rows[part], &found[part])
			})
		}
		if err := group.Wait(); err != nil {
			return fmt.Errorf("read %s: %w", read.name, err)
		}
		done := warmed{Read: read.name, Took: time.Since(began)}
		for part := range sessions {
			done.Rows += rows[part]
			done.Found += found[part]
		}
		report(done)
	}
	return nil
}

func warmForLists(ctx context.Context, url string, report func(warmed)) error {
	conn, err := warmSession(ctx, url, warmListSettings)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, table := range warmListTables {
		began := time.Now()
		done := warmed{Read: table}
		for range warmListPasses {
			if err := conn.QueryRow(ctx, `select count(*) from only public.`+table).Scan(&done.Rows); err != nil {
				return fmt.Errorf("read %s: %w", table, err)
			}
		}
		done.Took = time.Since(began)
		report(done)
	}
	return nil
}

func runWarmMigrate(args []string) error {
	return warmMigrateCommand(context.Background(), args, os.Stdout)
}

func warmMigrateCommand(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("warm-migrate", "-pg-file <file> [-sessions N]",
		"Reads the rows that migrate's object pass looks up one after the other, in several read-only sessions at once,\n"+
			"so that migrate finds their pages in memory. On tables that no cache holds, those lookups reach the time limit\n"+
			"that a build gives each read of the pass. A read whose tables the copy does not have is left out.")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL (required)")
	sessions := fs.Int("sessions", warmMigrateSessions, "how many sessions read at once")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *pgFile == "" || *sessions < 1 || fs.NArg() > 0 {
		return errors.New("-pg-file and a -sessions of at least 1 are required, and no argument")
	}
	url, err := os.ReadFile(*pgFile)
	if err != nil {
		return err
	}
	return warmForMigrate(ctx, strings.TrimSpace(string(url)), *sessions, func(done warmed) {
		_, _ = fmt.Fprintf(stdout, "loadgen warm-migrate: %s: %d rows, %d of them found, in %.1f s\n", done.Read, done.Rows, done.Found, done.Took.Seconds())
	})
}

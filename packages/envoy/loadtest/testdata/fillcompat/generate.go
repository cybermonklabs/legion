package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	out := flag.String("out", "", "fixture output directory")
	commit := flag.String("commit", "", "full target commit")
	seed := flag.String("seed", "", "fixed SQL seed")
	edges := flag.String("edges", "", "fixed SQL edge cases")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	admin, err := pgx.Connect(ctx, os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil {
		return err
	}
	defer admin.Close(context.Background())
	name := fmt.Sprintf("fillcompat_%d", os.Getpid())
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" strategy file_copy"); err != nil {
		return err
	}
	defer admin.Exec(context.Background(), "drop database "+pgx.Identifier{name}.Sanitize()+" with (force)")
	dsn, err := url.Parse(os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil {
		return err
	}
	dsn.Path = "/" + name
	params := dsn.Query()
	params.Set("jit", "off")
	dsn.RawQuery = params.Encode()
	db, err := store.Open(ctx, dsn.String())
	if err != nil {
		return err
	}
	defer db.Pool.Close()
	started := time.Now()
	if err := db.Migrate(ctx); err != nil {
		return fmt.Errorf("target Migrate: %w", err)
	}
	fmt.Printf("%s own Store.Migrate passed in %s\n", *commit, time.Since(started).Round(time.Millisecond))
	if err := os.MkdirAll(*out, 0755); err != nil {
		return err
	}
	catalog, err := captureCatalog(ctx, db, *commit)
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(*out, "catalog.json"), catalog); err != nil {
		return err
	}
	for _, table := range []string{"projects", "issues", "artifacts", "artifact_versions", "comments", "asks", "messages", "events", "priority_tuples", "embeddings", "search_items", "search_items_queue"} {
		var present bool
		if err := db.Pool.QueryRow(ctx, "select to_regclass($1) is not null", "public."+table).Scan(&present); err != nil {
			return err
		}
		if !present {
			fmt.Printf("%s absent table %s; catalog captured, row fixture unavailable\n", *commit, table)
			return nil
		}
	}
	if !workerPresent {
		fmt.Printf("%s absent worker DrainSearchItemsQueue; catalog captured, row fixture unavailable\n", *commit)
		return nil
	}
	dumpDSN := *dsn
	dumpParams := dumpDSN.Query()
	dumpParams.Del("jit")
	dumpDSN.RawQuery = dumpParams.Encode()
	cmd := exec.CommandContext(ctx, "pg_dump", "--no-owner", "--no-privileges", "--no-comments", "--column-inserts", "--format=plain", dumpDSN.String())
	cmd.Stderr = os.Stderr
	raw, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("pg_dump: %w", err)
	}
	raw = regexp.MustCompile(`(?m)^\\(?:un)?restrict .*\n`).ReplaceAll(raw, nil)
	raw = regexp.MustCompile(`(?m)^-- Dumped (?:from|by).*\n`).ReplaceAll(raw, nil)
	raw = canonicalDump(raw)
	body, err := os.ReadFile(*seed)
	if err != nil {
		return err
	}
	raw = append(raw, []byte("\nset search_path = public;\n")...)
	raw = append(raw, body...)
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	if _, err := gz.Write(raw); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if compressed.Len() > 400000 {
		return fmt.Errorf("fixture is %d bytes, above 400000", compressed.Len())
	}
	if err := os.WriteFile(filepath.Join(*out, "database.sql.gz"), compressed.Bytes(), 0644); err != nil {
		return err
	}
	if _, err := db.Pool.Exec(ctx, string(body), pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	if err := drainWorker(ctx, db); err != nil {
		return fmt.Errorf("target worker: %w", err)
	}
	rows, err := rowsOf(ctx, db, "search_items", "kind, id")
	if err != nil {
		return err
	}
	if len(rows) != 10 {
		return fmt.Errorf("worker wrote %d rows, want 10", len(rows))
	}
	if err := writeJSON(filepath.Join(*out, "search-items.json"), rows); err != nil {
		return err
	}
	for _, table := range []string{"document_search", "priority_members", "issue_resolved", "embeddings", "search_word_counts", "search_word_projects", "search_items_bm25_terms"} {
		var present bool
		if err := db.Pool.QueryRow(ctx, "select to_regclass($1) is not null", "public."+table).Scan(&present); err != nil {
			return err
		}
		if !present {
			fmt.Printf("%s absent table %s\n", *commit, table)
			continue
		}
		rows, err := rowsOf(ctx, db, table, "to_jsonb(t)::text")
		if err != nil {
			return err
		}
		if err := writeJSON(filepath.Join(*out, table+".json"), rows); err != nil {
			return err
		}
		fmt.Printf("%s trigger-kept %s: %d rows\n", *commit, table, len(rows))
	}
	fmt.Printf("%s own worker: all five kinds, 10 whole rows; gzip fixture %d bytes\n", *commit, compressed.Len())
	edgeSQL, err := os.ReadFile(*edges)
	if err != nil {
		return err
	}
	if _, err := db.Pool.Exec(ctx, string(edgeSQL), pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("edge seed: %w", err)
	}
	if err := drainWorker(ctx, db); err != nil {
		return fmt.Errorf("target worker on edge items: %w", err)
	}
	for _, table := range []string{"search_items", "search_word_counts", "search_word_projects", "search_items_bm25_terms"} {
		rows, err := rowsOf(ctx, db, table, "to_jsonb(t)::text")
		if err != nil {
			return err
		}
		if err := writeJSON(filepath.Join(*out, "edge-"+table+".json"), rows); err != nil {
			return err
		}
		fmt.Printf("%s own worker on private, deleted, empty and superseded items: %s, %d whole rows\n", *commit, table, len(rows))
	}
	return nil
}

func writeJSON(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0644)
}

func rowsOf(ctx context.Context, db *store.Store, table, order string) ([]json.RawMessage, error) {
	rows, err := db.Pool.Query(ctx, "select to_jsonb(t) from public."+pgx.Identifier{table}.Sanitize()+" t order by "+order)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(raw))
	}
	return out, rows.Err()
}

func captureCatalog(ctx context.Context, db *store.Store, commit string) (map[string]any, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local search_path = pg_catalog, public"); err != nil {
		return nil, err
	}
	catalog := map[string]any{"server_commit": commit}
	queries := map[string]string{
		"migrations":  `select coalesce(jsonb_agg(jsonb_build_object('version',version,'name',name,'checksum',checksum,'applied_checksum',applied_checksum) order by version),'[]') from public.schema_migrations`,
		"tables":      `select coalesce(jsonb_object_agg(c.relname,jsonb_build_object('kind',c.relkind::text,'parent',coalesce((select p.relname from pg_inherits i join pg_class p on p.oid=i.inhparent where i.inhrelid=c.oid limit 1),''))),'{}') from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and c.relkind in ('r','p')`,
		"columns":     `select coalesce(jsonb_object_agg(c.relname||'.'||a.attname,jsonb_strip_nulls(jsonb_build_object('type',format_type(a.atttypid,a.atttypmod),'generated',a.attgenerated::text,'identity',nullif(a.attidentity::text,''),'not_null',a.attnotnull,'default',coalesce(pg_get_expr(d.adbin,d.adrelid,false),'')))),'{}') from pg_attribute a join pg_class c on c.oid=a.attrelid join pg_namespace n on n.oid=c.relnamespace left join pg_attrdef d on d.adrelid=a.attrelid and d.adnum=a.attnum where n.nspname='public' and c.relkind in ('r','p') and a.attnum>0 and not a.attisdropped`,
		"triggers":    `select coalesce(jsonb_object_agg(c.relname||'.'||t.tgname,jsonb_build_object('enabled',t.tgenabled::text,'definition',pg_get_triggerdef(t.oid,false),'function',p.proname||'('||pg_get_function_identity_arguments(p.oid)||')')),'{}') from pg_trigger t join pg_class c on c.oid=t.tgrelid join pg_namespace n on n.oid=c.relnamespace join pg_proc p on p.oid=t.tgfoid where n.nspname='public' and not t.tgisinternal`,
		"indexes":     `select coalesce(jsonb_object_agg(c.relname,jsonb_build_object('table',t.relname,'definition',pg_get_indexdef(c.oid),'valid',i.indisvalid)),'{}') from pg_index i join pg_class c on c.oid=i.indexrelid join pg_class t on t.oid=i.indrelid join pg_namespace n on n.oid=t.relnamespace where n.nspname='public'`,
		"functions":   `select coalesce(jsonb_object_agg(p.proname||'('||pg_get_function_identity_arguments(p.oid)||')',jsonb_build_object('definition',pg_get_functiondef(p.oid))),'{}') from pg_proc p join pg_namespace n on n.oid=p.pronamespace where n.nspname='public' and p.prokind in ('f','p') and not exists(select from pg_depend d where d.classid='pg_proc'::regclass and d.objid=p.oid and d.deptype='e')`,
		"constraints": `select coalesce(jsonb_object_agg(c.relname||'.'||k.conname,jsonb_build_object('definition',pg_get_constraintdef(k.oid,false))),'{}') from pg_constraint k join pg_class c on c.oid=k.conrelid join pg_namespace n on n.oid=c.relnamespace where n.nspname='public'`,
	}
	for key, query := range queries {
		var raw []byte
		if err := tx.QueryRow(ctx, query).Scan(&raw); err != nil {
			return nil, fmt.Errorf("catalog %s: %w", key, err)
		}
		var value any
		decoder := json.NewDecoder(strings.NewReader(strings.ReplaceAll(string(raw), "\\r\\n", "\\n")))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		catalog[key] = value
	}
	return catalog, nil
}

func canonicalDump(raw []byte) []byte {
	stamp := regexp.MustCompile(`'\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)?(?:[+-]\d\d(?::\d\d)?)?'`)
	insert := regexp.MustCompile(`^(INSERT INTO [^(]+\()([^)]*)(\) VALUES \()(.*)(\);)$`)
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		parts := insert.FindStringSubmatch(line)
		if parts == nil {
			continue
		}
		columns := strings.Split(parts[2], ", ")
		values := splitSQLValues(parts[4])
		for at, column := range columns {
			if at >= len(values) {
				break
			}
			if column == "migration_xid" && values[at] != "NULL" {
				values[at] = "'1'"
			} else {
				values[at] = stamp.ReplaceAllString(values[at], "'2026-12-01 00:00:00+00'")
			}
		}
		lines[i] = parts[1] + parts[2] + parts[3] + strings.Join(values, ", ") + parts[5]
	}
	return []byte(strings.Join(lines, "\n"))
}

func splitSQLValues(text string) []string {
	var values []string
	start, quoted, depth := 0, false, 0
	for at := 0; at < len(text); at++ {
		switch text[at] {
		case '\'':
			if quoted && at+1 < len(text) && text[at+1] == '\'' {
				at++
			} else {
				quoted = !quoted
			}
		case '(':
			if !quoted {
				depth++
			}
		case ')':
			if !quoted {
				depth--
			}
		case ',':
			if !quoted && depth == 0 {
				values = append(values, strings.TrimSpace(text[start:at]))
				start = at + 1
			}
		}
	}
	return append(values, strings.TrimSpace(text[start:]))
}

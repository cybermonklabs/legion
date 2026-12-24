package store

import (
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Tester probe, never merged: the embedded set's template restored from its Bazel action's dump
// must hold what a database migrated and seeded the slow way holds, index validity and the small
// tables' rows included, which a comparison of schema dumps and row counts cannot see.
func TestTesterR21RestoredDigestEqualsTheSlowWay(t *testing.T) {
	if os.Getenv(embeddedSeededTemplate) == "" {
		t.Skip("no seeded template dump: the tester's probe part gives one")
	}
	ctx := context.Background()
	template := seededEmbeddedTemplate(t)
	restored := openTemplateCopy(t, adminDatabaseURL(t), template.name)
	slow := openEmptyTestStore(t)
	made, _, err := migrateRecordingKeys(ctx, slow, migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedStore(ctx, slow, t.Logf); err != nil {
		t.Fatal(err)
	}
	t.Logf("made keys: restored %d, slow way %d", len(template.made), len(made))
	if os.Getenv("TESTER_R21_CONTROL") == "1" {
		if _, err := restored.Pool.Exec(ctx, "drop index if exists public.issues_rank_order"); err != nil {
			t.Fatalf("control: %v", err)
		}
	}
	dr, ds := testerR21Digest(t, ctx, restored), testerR21Digest(t, ctx, slow)
	t.Logf("digest lines: restored %d, slow way %d", len(dr), len(ds))
	counts := map[string]int{}
	for _, l := range dr {
		counts[l]++
	}
	for _, l := range ds {
		counts[l]--
	}
	var onlyR, onlyS []string
	for _, l := range slices.Sorted(maps.Keys(counts)) {
		for n := counts[l]; n > 0; n-- {
			onlyR = append(onlyR, l)
		}
		for n := counts[l]; n < 0; n++ {
			onlyS = append(onlyS, l)
		}
	}
	invalid := 0
	for _, l := range ds {
		if len(l) > 4 && l[:4] == "idx " && slices.Contains([]string{"valid=false"}, lastField(l, "valid=")) {
			invalid++
		}
	}
	t.Logf("indexes not valid the slow way: %d", invalid)
	if len(onlyR)+len(onlyS) > 0 {
		t.Errorf("the databases differ: %d lines only in the restored template, %d only the slow way", len(onlyR), len(onlyS))
		for i, l := range onlyR {
			if i == 300 {
				break
			}
			t.Logf("only restored: %s", l)
		}
		for i, l := range onlyS {
			if i == 300 {
				break
			}
			t.Logf("only slow way: %s", l)
		}
	}
}

func lastField(line, prefix string) string {
	for i := len(line) - len(prefix); i >= 0; i-- {
		if line[i:i+len(prefix)] == prefix {
			end := i + len(prefix)
			for end < len(line) && line[end] != ' ' {
				end++
			}
			return line[i:end]
		}
	}
	return ""
}

func testerR21Digest(t *testing.T, ctx context.Context, s *Store) []string {
	t.Helper()
	const outside = `not in ('pg_catalog', 'information_schema', 'pg_toast') and %s not like 'pg_temp%%' and %s not like 'pg_toast_temp%%'`
	queries := map[string]string{
		"rel": `select n.nspname || '.' || c.relname || ' ' || c.relkind::text || ' ' || c.relpersistence::text from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname ` + fmt.Sprintf(outside, "n.nspname", "n.nspname"),
		"col": `select table_schema || '.' || table_name || '.' || column_name || ' ' || data_type || ' ' || coalesce(column_default, '') || ' ' || is_nullable || ' ' || coalesce(generation_expression, '') from information_schema.columns where table_schema ` + fmt.Sprintf(outside, "table_schema", "table_schema"),
		"idx": `select n.nspname || '.' || ci.relname || ' ' || pg_get_indexdef(i.indexrelid) || ' valid=' || i.indisvalid || ' ready=' || i.indisready from pg_index i join pg_class ci on ci.oid = i.indexrelid join pg_namespace n on n.oid = ci.relnamespace where n.nspname ` + fmt.Sprintf(outside, "n.nspname", "n.nspname"),
		"con": `select c.conrelid::regclass::text || ' ' || c.conname || ' ' || pg_get_constraintdef(c.oid) || ' deferrable=' || c.condeferrable || ' validated=' || c.convalidated from pg_constraint c join pg_namespace n on n.oid = c.connamespace where n.nspname ` + fmt.Sprintf(outside, "n.nspname", "n.nspname"),
		"fn":  `select p.oid::regprocedure::text || ' ' || md5(pg_get_functiondef(p.oid)) from pg_proc p join pg_namespace n on n.oid = p.pronamespace where p.prokind in ('f', 'p') and n.nspname ` + fmt.Sprintf(outside, "n.nspname", "n.nspname"),
		"trg": `select t.tgrelid::regclass::text || ' ' || t.tgname || ' ' || pg_get_triggerdef(t.oid) || ' ' || t.tgenabled::text from pg_trigger t where not t.tgisinternal`,
		"vw":  `select c.oid::regclass::text || ' ' || md5(pg_get_viewdef(c.oid)) from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.relkind in ('v', 'm') and n.nspname ` + fmt.Sprintf(outside, "n.nspname", "n.nspname"),
		"ext": `select extname || ' ' || extversion from pg_extension`,
		"seq": `select schemaname || '.' || sequencename || ' ' || coalesce(last_value::text, 'null') from pg_sequences where schemaname ` + fmt.Sprintf(outside, "schemaname", "schemaname"),
	}
	var lines []string
	for kind, q := range queries {
		rows, err := s.Pool.Query(ctx, q)
		if err != nil {
			t.Fatalf("digest %s: %v", kind, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("digest %s: %v", kind, err)
		}
		for _, l := range got {
			lines = append(lines, kind+" "+l)
		}
	}
	rows, err := s.Pool.Query(ctx, `select c.oid::regclass::text from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.relkind in ('r', 'p') and n.nspname `+fmt.Sprintf(outside, "n.nspname", "n.nspname"))
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		var count int64
		if err := s.Pool.QueryRow(ctx, "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		lines = append(lines, fmt.Sprintf("count %s %d", table, count))
		if count == 0 || count > 500 {
			continue
		}
		rows, err := s.Pool.Query(ctx, `select coalesce((select jsonb_object_agg(k, v) from jsonb_each(to_jsonb(x)) as e(k, v) where k not like '%_at' and k not like '%_since' and k <> 'migration_xid')::text, '') from `+table+` as x`)
		if err != nil {
			t.Fatalf("rows of %s: %v", table, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("rows of %s: %v", table, err)
		}
		for _, l := range got {
			lines = append(lines, "row "+table+" "+testerR21Normalize(l))
		}
	}
	slices.Sort(lines)
	return lines
}

// The values each run writes for itself: ids from gen_random_uuid(), times from now(), and the
// order serial ids take.
var (
	testerR21UUID   = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	testerR21Time   = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(\+00:00|Z)`)
	testerR21Serial = regexp.MustCompile(`"id": \d+`)
)

func testerR21Normalize(row string) string {
	return testerR21Serial.ReplaceAllString(testerR21Time.ReplaceAllString(testerR21UUID.ReplaceAllString(row, "U"), "TS"), `"id": N`)
}

package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//go:embed copy-schema-*.json
var copySchemaFiles embed.FS

type copySchemaTable struct {
	Kind string `json:"kind"`
	Parent string `json:"parent"`
}

type copySchemaColumn struct {
	Type string `json:"type"`
	Generated string `json:"generated"`
	NotNull bool `json:"not_null"`
	Default string `json:"default"`
}

type copySchemaTrigger struct {
	Enabled string `json:"enabled"`
	Definition string `json:"definition"`
	Function string `json:"function"`
}

type copySchemaFunction struct {
	Definition string `json:"definition"`
}

type copySchemaDefinition struct {
	Definition string `json:"definition"`
}

type copySchemaMigration struct {
	Version int64 `json:"version"`
	Name string `json:"name"`
	Checksum string `json:"checksum"`
	AppliedChecksum string `json:"applied_checksum"`
}

type copySchemaContract struct {
	ServerCommit string `json:"server_commit"`
	Migrations []copySchemaMigration `json:"migrations"`
	Tables map[string]copySchemaTable `json:"tables"`
	Columns map[string]copySchemaColumn `json:"columns"`
	Triggers map[string]copySchemaTrigger `json:"triggers"`
	Functions map[string]copySchemaFunction `json:"functions"`
	Constraints map[string]copySchemaDefinition `json:"constraints"`
}

func compareCopySchema(want, got copySchemaContract) []string {
	var failures []string
	compareSchemaMap("table", want.Tables, got.Tables, &failures)
	compareSchemaMap("column", want.Columns, got.Columns, &failures)
	compareSchemaMap("trigger", want.Triggers, got.Triggers, &failures)
	compareSchemaMap("function", want.Functions, got.Functions, &failures)
	compareSchemaMap("constraint", want.Constraints, got.Constraints, &failures)
	return failures
}

func compareSchemaMap[T comparable](kind string, want, got map[string]T, failures *[]string) {
	for _, name := range slices.Sorted(maps.Keys(want)) {
		value, present := got[name]
		switch {
		case !present:
			*failures = append(*failures, kind+" "+name+" is missing")
		case value != want[name]:
			*failures = append(*failures, kind+" "+name+" differs from the supported server schema")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, present := want[name]; !present {
			*failures = append(*failures, kind+" "+name+" has no supported schema contract")
		}
	}
}

func normalizeCopySchemaPartitions(want copySchemaContract, got *copySchemaContract) []string {
	var failures []string
	for _, table := range slices.Sorted(maps.Keys(got.Tables)) {
		part := got.Tables[table]
		if _, static := want.Tables[table]; static || part.Parent == "" {
			continue
		}
		if _, supported := want.Tables[part.Parent]; !supported {
			failures = append(failures, "table "+table+" has unsupported partition parent "+part.Parent)
			continue
		}
		prefix := table + "."
		parentPrefix := part.Parent + "."
		for key, column := range want.Columns {
			if !strings.HasPrefix(key, parentPrefix) {
				continue
			}
			name := prefix + strings.TrimPrefix(key, parentPrefix)
			if actual, present := got.Columns[name]; !present || actual != column {
				failures = append(failures, "column "+name+" differs from its supported partition parent")
			}
		}
		for key := range got.Columns {
			if strings.HasPrefix(key, prefix) {
				if _, inherited := want.Columns[parentPrefix+strings.TrimPrefix(key, prefix)]; !inherited {
					failures = append(failures, "column "+key+" is not present on its supported partition parent")
				}
				delete(got.Columns, key)
			}
		}
		for key, trigger := range got.Triggers {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			parent, present := want.Triggers[parentPrefix+strings.TrimPrefix(key, prefix)]
			definition := strings.ReplaceAll(trigger.Definition, " ON public."+table+" ", " ON public."+part.Parent+" ")
			if !present || trigger.Enabled != parent.Enabled || trigger.Function != parent.Function || definition != parent.Definition {
				failures = append(failures, "trigger "+key+" differs from its supported partition parent")
			}
			delete(got.Triggers, key)
		}
		for key, constraint := range got.Constraints {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			matched := strings.HasPrefix(constraint.Definition, "CHECK ((project_key = ")
			for parentKey, parent := range want.Constraints {
				if strings.HasPrefix(parentKey, parentPrefix) && constraint == parent {
					matched = true
					break
				}
			}
			if !matched {
				failures = append(failures, "constraint "+key+" differs from its supported partition parent")
			}
			delete(got.Constraints, key)
		}
		delete(got.Tables, table)
	}
	slices.Sort(failures)
	return failures
}

func readCopySchema(ctx context.Context, pool *store.Pool) (copySchemaContract, error) {
	var schema copySchemaContract
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local search_path = pg_catalog, public`); err != nil {
			return err
		}
		var raw []byte
		if err := tx.QueryRow(ctx, copySchemaCatalogSQL).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal(raw, &schema)
	})
	if err != nil {
		return schema, fmt.Errorf("read the image-migrated schema: %w", err)
	}
	return schema, nil
}

const copySchemaCatalogSQL = `select jsonb_build_object(
 'migrations', (select jsonb_agg(jsonb_build_object('version', version, 'name', coalesce(name, ''),
   'checksum', coalesce(checksum, ''), 'applied_checksum', coalesce(applied_checksum, '')) order by version)
   from public.schema_migrations),
 'tables', (select coalesce(jsonb_object_agg(c.relname, jsonb_build_object('kind', c.relkind::text,
   'parent', coalesce((select p.relname from pg_inherits i join pg_class p on p.oid = i.inhparent where i.inhrelid = c.oid limit 1), ''))), '{}')
   from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')),
 'columns', (select coalesce(jsonb_object_agg(c.relname || '.' || a.attname,
   jsonb_build_object('type', format_type(a.atttypid, a.atttypmod), 'generated', a.attgenerated::text,
     'not_null', a.attnotnull, 'default', coalesce(pg_get_expr(d.adbin, d.adrelid, false), ''))), '{}')
   from pg_attribute a join pg_class c on c.oid = a.attrelid
   left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
   where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped),
 'triggers', (select coalesce(jsonb_object_agg(c.relname || '.' || t.tgname,
   jsonb_build_object('enabled', t.tgenabled::text, 'definition', pg_get_triggerdef(t.oid, false),
     'function', p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')')), '{}')
   from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
   where c.relnamespace = 'public'::regnamespace and not t.tgisinternal),
 'functions', (select coalesce(jsonb_object_agg(p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')',
   jsonb_build_object('definition', pg_get_functiondef(p.oid))), '{}') from pg_proc p
   where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
     and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')),
 'constraints', (select coalesce(jsonb_object_agg(c.relname || '.' || x.conname,
   jsonb_build_object('definition', pg_get_constraintdef(x.oid, false))), '{}')
   from pg_constraint x join pg_class c on c.oid = x.conrelid where c.relnamespace = 'public'::regnamespace))`

func checkImageMigratedCopySchema(ctx context.Context, pool *store.Pool, afterCopyFills []string) error {
	unruled, err := copyTablesWithNoRule(ctx, pool)
	if err != nil {
		return err
	}
	if len(unruled) > 0 {
		return fmt.Errorf("image-migrated schema refused before writing: no copy rule names %s", strings.Join(unruled, ", "))
	}
	got, err := readCopySchema(ctx, pool)
	if err != nil {
		return err
	}
	entries, err := copySchemaFiles.ReadDir(".")
	if err != nil {
		return err
	}
	var want *copySchemaContract
	for _, entry := range entries {
		raw, err := copySchemaFiles.ReadFile(entry.Name())
		if err != nil {
			return err
		}
		var contract copySchemaContract
		if err := json.Unmarshal(raw, &contract); err != nil {
			return fmt.Errorf("decode schema contract %s: %w", entry.Name(), err)
		}
		if len(contract.Migrations) == 0 || len(got.Migrations) == 0 {
			continue
		}
		a, b := contract.Migrations[len(contract.Migrations)-1], got.Migrations[len(got.Migrations)-1]
		if a.Version == b.Version && a.Name == b.Name && a.Checksum == b.Checksum {
			want = &contract
			break
		}
	}
	if want == nil {
		return errors.New("image-migrated schema refused before writing: its latest migration has no verified copy schema contract")
	}
	stripCopyOwnedSchema(&got)
	stripCopyOwnedSchema(want)
	failures := normalizeCopySchemaPartitions(*want, &got)
	failures = append(failures, compareCopySchema(*want, got)...)
	if !slices.Contains(afterCopyFills, "search_items") {
		failures = append(failures, "search_items: this server has no fill and prepare was given none (-after-copy-fill search_items)")
	}
	if len(failures) > 0 {
		return fmt.Errorf("image-migrated schema refused before writing (%s):\n%s", want.ServerCommit, strings.Join(failures, "\n"))
	}
	return nil
}

func stripCopyOwnedSchema(schema *copySchemaContract) {
	for name := range schema.Tables {
		if slices.Contains(copyOwnTables, name) {
			delete(schema.Tables, name)
		}
	}
	for key := range schema.Columns {
		table, _, _ := strings.Cut(key, ".")
		if slices.Contains(copyOwnTables, table) {
			delete(schema.Columns, key)
		}
	}
	for key := range schema.Constraints {
		table, _, _ := strings.Cut(key, ".")
		if slices.Contains(copyOwnTables, table) {
			delete(schema.Constraints, key)
		}
	}
	for _, name := range []string{"events.loadtest_event_commits", "events.loadtest_result_commits", "doc_updates.loadtest_doc_update_commits"} {
		delete(schema.Triggers, name)
	}
	for _, name := range []string{"loadtest_record_event_commit()", "loadtest_record_result_commit()", "loadtest_record_doc_update_commit()"} {
		delete(schema.Functions, name)
	}
}

func requireCopySearchFill(ctx context.Context, pool *store.Pool, copyID string) error {
	var done bool
	if err := pool.QueryRow(ctx, `select exists (select from public.loadtest_copy_progress
		where copy_id = $1 and step = 'search-fill' and table_name = '' and replica = 0)`, copyID).Scan(&done); err != nil {
		return fmt.Errorf("read the image-migrated copy's search fill success: %w", err)
	}
	if !done {
		return errors.New("the image-migrated copy is not ready: copy-fills has not completed search_items for this copy")
	}
	return nil
}

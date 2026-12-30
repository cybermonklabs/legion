package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestHeldSchemaInventoryReport(t *testing.T) {
	const fixture = "copy-inventory.LLC96S"
	raw, err := os.ReadFile(filepath.Join(fixture, "held-rules.txt"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), "held-rules.go", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string]copyTableRule{}
	literal := func(expr ast.Expr) string {
		value, ok := expr.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			t.Fatalf("not a literal: %T", expr)
		}
		valueText, err := strconv.Unquote(value.Value)
		if err != nil {
			t.Fatal(err)
		}
		return valueText
	}
	for _, declaration := range parsed.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range general.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || value.Names[0].Name != "copyRules" {
				continue
			}
			for _, element := range value.Values[0].(*ast.CompositeLit).Elts {
				entry := element.(*ast.KeyValueExpr)
				var rule copyTableRule
				for _, fieldEntry := range entry.Value.(*ast.CompositeLit).Elts {
					field := fieldEntry.(*ast.KeyValueExpr)
					name := field.Key.(*ast.Ident).Name
					target := reflect.ValueOf(&rule).Elem().FieldByName(name)
					switch name {
					case "Table":
						rule.Table = map[string]copyRuleKind{"copyRuleGlobal": copyRuleGlobal, "copyRuleReplicate": copyRuleReplicate, "copyRuleCache": copyRuleCache, "copyRuleOmit": copyRuleOmit, "copyRuleOwed": copyRuleOwed}[field.Value.(*ast.Ident).Name]
					case "ProjectKeyCol", "IssueKeyCol", "KeptBy":
						if text, ok := field.Value.(*ast.BasicLit); ok {
							target.SetString(literal(text))
						} else {
							target.SetString("present")
						}
					case "KeyCols", "UUIDCols", "IDCols", "ActorCols", "TopicCols", "TargetCols", "EventIDCols", "TextCols", "MetaTextCols", "RepoCols", "VectorCols", "PKCols":
						var names []string
						for _, name := range field.Value.(*ast.CompositeLit).Elts {
							names = append(names, literal(name))
						}
						target.Set(reflect.ValueOf(names))
					case "KeptCols":
						rule.KeptCols = map[string]copyKeptField{}
						for _, kept := range field.Value.(*ast.CompositeLit).Elts {
							rule.KeptCols[literal(kept.(*ast.KeyValueExpr).Key)] = copyKeptField{}
						}
					case "PrivateScrubWhere", "Why":
						target.SetString("true")
					}
				}
				rules[literal(entry.Key)] = rule
			}
		}
	}
	if len(rules) < 300 {
		t.Fatalf("held source supplied only %d rules", len(rules))
	}
	previous := copyRules
	copyRules = rules
	t.Cleanup(func() { copyRules = previous })
	set := fstest.MapFS{}
	err = filepath.WalkDir(filepath.Join(fixture, "production", "migrations"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	migrate := func(dsn string) error {
		ctx := t.Context()
		database, err := store.Open(ctx, dsn)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		readCatalog := func() (map[string]string, error) {
			rows, err := database.Pool.Query(ctx, `
				select 'column ' || c.relname || '.' || a.attname, format_type(a.atttypid, a.atttypmod) || case when a.attgenerated <> '' then ' generated' else '' end
				from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
				where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
				union all
				select 'trigger ' || c.relname || '.' || tr.tgname, pg_get_triggerdef(tr.oid)
				from pg_trigger tr join pg_class c on c.oid = tr.tgrelid
				where c.relnamespace = 'public'::regnamespace and not tr.tgisinternal
				union all
				select 'table ' || c.relname, case when c.relispartition then 'partition of ' || pg_partition_root(c.oid)::text else 'table' end
				from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`)
			if err != nil {
				return nil, err
			}
			out := map[string]string{}
			var key, value string
			_, err = pgx.ForEachRow(rows, []any{&key, &value}, func() error { out[key] = value; return nil })
			return out, err
		}
		cut := fstest.MapFS{}
		var later []string
		for name, file := range set {
			version, _, _ := strings.Cut(filepath.Base(name), "_")
			v, err := strconv.ParseInt(version, 10, 64)
			if err != nil {
				return err
			}
			switch {
			case v <= 20261223225043:
				cut[name] = file
			case strings.HasSuffix(name, ".up.sql"):
				later = append(later, name)
			}
		}
		slices.Sort(later)
		if err := database.MigrateSet(ctx, cut); err != nil {
			return fmt.Errorf("migrate through the dump's newest version: %w", err)
		}
		before, err := readCatalog()
		if err != nil {
			return err
		}
		for _, name := range later {
			cut[name] = set[name]
			if err := database.MigrateSet(ctx, cut); err != nil {
				return fmt.Errorf("migrate %s: %w", name, err)
			}
			after, err := readCatalog()
			if err != nil {
				return err
			}
			for _, key := range slices.Sorted(maps.Keys(after)) {
				if was, held := before[key]; !held {
					fmt.Printf("HELD-B %s | added | %s | %s\n", filepath.Base(name), key, after[key])
				} else if was != after[key] {
					fmt.Printf("HELD-B %s | changed | %s | %s -> %s\n", filepath.Base(name), key, was, after[key])
				}
			}
			for _, key := range slices.Sorted(maps.Keys(before)) {
				if _, held := after[key]; !held {
					fmt.Printf("HELD-B %s | dropped | %s | %s\n", filepath.Base(name), key, before[key])
				}
			}
			before = after
		}
		var versions int
		var newest int64
		if err := database.Pool.QueryRow(ctx, `select count(*), max(version) from schema_migrations`).Scan(&versions, &newest); err != nil {
			return err
		}
		fmt.Printf("HELD-LEDGER %d versions, newest %d, %d after the dump's; %d rules\n", versions, newest, len(later), len(rules))
		failures, err := copyCatalogRuleFailures(ctx, database.Pool, true)
		if err != nil {
			return err
		}
		for _, failure := range failures {
			fmt.Println("HELD-A " + failure)
			table, unruled := strings.CutSuffix(strings.TrimPrefix(failure, `table "`), `" has no copy rule`)
			if !unruled {
				continue
			}
			for _, key := range slices.Sorted(maps.Keys(before)) {
				if strings.HasPrefix(key, "column "+table+".") {
					fmt.Printf("HELD-A-COLUMN %s | %s\n", strings.TrimPrefix(key, "column "), before[key])
				}
			}
		}
		for _, key := range slices.Sorted(maps.Keys(before)) {
			if strings.Contains(key, " workflow_run_launches") {
				fmt.Printf("HELD-LAUNCHES %s | %s\n", key, before[key])
			}
		}
		return nil
	}
	storetest.OpenFrom(t, "held 58.2.1 inventory", migrate)
	t.Fatal("the report above is this test's output")
}

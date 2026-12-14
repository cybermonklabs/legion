package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	pgquery "github.com/wasilibs/go-pgquery"
)

// admitAll are rules that admit every statement and attribute nothing, so that the backstop alone
// judges a file.
type admitAll struct{}

func (admitAll) statement(*pg.RawStmt, string) (map[string]bool, error) { return nil, nil }

func (admitAll) end() error { return nil }

// catalogsBase holds a row of each catalog the backstop reads that belongs to another owner than
// issues': graph's tables and their columns, defaults, constraints, indexes, inheritance,
// partitions, triggers, policies, rules, statistics and comments, graph's function, types and free
// sequence, and platform's schema, extensions, event trigger, publication and the members it adds to
// the extension btree_gin, which an extension's script would hold.
const catalogsBase = `
	create extension if not exists btree_gin;
	create extension if not exists vector;
	create extension if not exists postgres_fdw;
	create schema scratch_ns;
	create table issues (id int);
	create table items (id int primary key, payload text, constraint items_id_check check (id > 0));
	create index items_payload_idx on items (payload);
	create table item_child () inherits (items);
	create table item_parts (id int) partition by range (id);
	create table item_part_1 partition of item_parts for values from (1) to (10);
	create function items_fn() returns trigger language plpgsql as $$ begin return new; end $$;
	create function issues_fn() returns trigger language plpgsql as $$ begin return new; end $$;
	create trigger items_trg after insert on items for each row execute function items_fn();
	create policy items_policy on items using (true);
	create rule items_rule as on update to items do also notify items_changed;
	create statistics items_stats on id, payload from items;
	create type items_kind as enum ('a');
	create type items_range as range (subtype = int4);
	create domain items_domain as int constraint items_domain_check check (value > 0);
	create sequence items_seq;
	comment on table items is 'items';
	create publication items_pub for table items;
	create function items_evt_fn() returns event_trigger language plpgsql as $$ begin null; end $$;
	create event trigger items_evt on ddl_command_end execute function items_evt_fn();
	create server items_server foreign data wrapper postgres_fdw;
	alter extension postgres_fdw add server items_server;
	create foreign table items_remote (id int) server items_server options (table_name 'items');
	create collation items_coll (locale = 'C');
	alter extension btree_gin add collation items_coll;
	create conversion items_conv for 'LATIN1' to 'UTF8' from iso8859_1_to_utf8;
	alter extension btree_gin add conversion items_conv;
	create operator === (leftarg = int4, rightarg = int4, function = int4eq);
	alter extension btree_gin add operator === (int4, int4);
	create operator family items_fam using btree;
	alter extension btree_gin add operator family items_fam using btree;
	create text search configuration items_cfg (copy = simple);
	alter extension btree_gin add text search configuration items_cfg;
	create text search dictionary items_dict (template = simple);
	alter extension btree_gin add text search dictionary items_dict;
	create text search parser items_parser (start = prsd_start, gettoken = prsd_nexttoken, end = prsd_end, lextypes = prsd_lextype);
	alter extension btree_gin add text search parser items_parser;
	create text search template items_tmpl (lexize = dsimple_lexize, init = dsimple_init);
	alter extension btree_gin add text search template items_tmpl;
	create function items_from_sql(internal) returns internal language internal immutable as 'int4recv';
	create function items_to_sql(internal) returns items_kind language internal immutable as 'int4recv';
	create transform for items_kind language plpgsql (from sql with function items_from_sql(internal), to sql with function items_to_sql(internal));
	alter extension btree_gin add transform for items_kind language plpgsql;
	create language items_lang handler plpgsql_call_handler;
	alter extension btree_gin add language items_lang;
`

// catalogsRecords give catalogsBase's tables, function, types and sequence to graph, and issues its
// table and function.
func catalogsRecords(all *tables.Set) *tables.Set {
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "items": "graph", "item_child": "graph",
		"item_parts": "graph", "item_part_1": "graph", "items_remote": "graph"})
	maps.Copy(records.FunctionOwners, map[string]string{"items_fn": "graph", "issues_fn": "issues", "items_evt_fn": "platform",
		"items_from_sql": "platform", "items_to_sql": "platform"})
	maps.Copy(records.TypeOwners, map[string]string{"items_kind": "graph", "items_range": "graph", "items_domain": "graph"})
	records.SequenceOwners["items_seq"] = "graph"
	return records
}

// Each catalog that the backstop reads, other than pg_seclabel, holds a row of another owner's
// object that a statement of issues changes, and the backstop, which alone judges the file here
// (admitAll), refuses it, naming the object and both owners. A schema, an extension and its
// members, an event trigger, a publication's own row and its schemas, and a default privilege are
// platform's, so a catalog whose rows are only those (an access method's, an operator's, a text
// search object's, a cast's, a transform's, a language's, a collation's, a conversion's, a
// foreign-data wrapper's, a server's) is changed under issues by a change that only platform may
// make. A user mapping and a large object are no extension's member and no owner's, so the
// backstop refuses a change to them under every owner. On a server with no loaded security label
// provider, PostgreSQL itself refuses SECURITY LABEL before the post-statement snapshot runs, so
// the pg_seclabel row proves only that PostgreSQL's refusal stops the statement, not a
// catalog-comparison refusal.
func TestTheBackstopRefusesAChangeToEachCatalogsRowOfAnotherOwner(t *testing.T) {
	t.Parallel()
	records := catalogsRecords(loadTestRecords(t))
	base := loadTestMigrations(t, map[string]string{"0001_catalogs.up.sql": catalogsBase})
	const issues = `statement 1 changes what no rule attributes to owner "issues": `
	graph, platform, none := `, owned by "graph"`, `, owned by "platform"`, ", which has no owner"
	rows := []struct {
		catalog, sql string
		words        []string // Words the refusal holds.
	}{
		{"pg_namespace", "alter schema scratch_ns rename to scratch_ns2;", []string{"schema scratch_ns2 (pg_namespace ", platform}},
		{"pg_class", "alter table items set (fillfactor = 80);", []string{"table items (pg_class ", graph}},
		{"pg_attribute", "alter table items rename column payload to body;", []string{"column body of table items (pg_attribute ", graph}},
		{"pg_attrdef", "alter table items alter column payload set default 'x';", []string{"default value for column payload of table items (pg_attrdef ", graph}},
		{"pg_constraint", "alter table items rename constraint items_id_check to items_id_positive;", []string{"constraint items_id_positive on table items (pg_constraint ", graph}},
		{"pg_index", "alter table items cluster on items_pkey;", []string{"index items_pkey (pg_index ", graph}},
		{"pg_inherits", "alter table item_child no inherit items;", []string{"table item_child (pg_inherits ", graph}},
		{"pg_partitioned_table", "create table item_parts_default partition of item_parts default;", []string{"table item_parts (pg_partitioned_table ", graph}},
		{"pg_trigger", "alter table items disable trigger items_trg;", []string{"trigger items_trg on table items (pg_trigger ", graph}},
		{"pg_policy", "alter policy items_policy on items using (false);", []string{"policy items_policy on table items (pg_policy ", graph}},
		{"pg_rewrite", "alter table items disable rule items_rule;", []string{"rule items_rule on table items (pg_rewrite ", graph}},
		{"pg_statistic_ext", "alter statistics items_stats set statistics 100;", []string{"statistics object items_stats (pg_statistic_ext ", graph}},
		{"pg_proc", "alter function items_fn() set search_path = public;", []string{"function items_fn() (pg_proc ", graph}},
		{"pg_type", "alter type items_kind rename to items_kind2;", []string{"type items_kind2 (pg_type ", graph}},
		{"pg_enum", "alter type items_kind add value 'b';", []string{"type items_kind (pg_enum ", graph}},
		// PostgreSQL changes a range's row only by a create and a drop, and a dropped object has no
		// description after the statement: the refusal names its row.
		{"pg_range", "drop type items_range;", []string{"a row of pg_range ", graph}},
		{"pg_sequence", "alter sequence items_seq increment by 2;", []string{"sequence items_seq (pg_sequence ", graph}},
		{"pg_description", "comment on table items is 'changed';", []string{"table items (pg_description ", graph}},
		// PostgreSQL rejects SECURITY LABEL when no label provider is loaded, before the
		// post-statement snapshot runs, so this row does not prove a catalog-comparison refusal.
		{"pg_seclabel", "security label on table items is 'x';", []string{"PostgreSQL refused statement 1: no security label providers have been loaded"}},
		{"pg_extension", "alter extension btree_gin set schema scratch_ns;", []string{"extension btree_gin (pg_extension ", platform}},
		{"pg_event_trigger", "alter event trigger items_evt disable;", []string{"event trigger items_evt (pg_event_trigger ", platform}},
		{"pg_publication", "alter publication items_pub set (publish = 'insert');", []string{"publication items_pub (pg_publication ", platform}},
		{"pg_publication_rel", "alter publication items_pub set table items where (id > 1);", []string{"pg_publication_rel items_pub/", graph}},
		{"pg_publication_namespace", "alter publication items_pub add tables in schema scratch_ns;", []string{"schema scratch_ns in publication items_pub (pg_publication_namespace ", platform}},
		{"pg_default_acl", "alter default privileges in schema scratch_ns grant select on tables to public;", []string{" in schema scratch_ns (pg_default_acl ", platform}},
		{"pg_foreign_table", "alter foreign table items_remote options (set table_name 'other');", []string{"foreign table items_remote (pg_foreign_table ", graph}},
		{"pg_foreign_data_wrapper", "alter foreign data wrapper postgres_fdw rename to scratch_fdw;", []string{"foreign-data wrapper scratch_fdw (pg_foreign_data_wrapper ", platform}},
		{"pg_foreign_server", "alter server items_server options (add host 'localhost');", []string{"server items_server (pg_foreign_server ", platform}},
		{"pg_user_mapping", "create user mapping for public server items_server;", []string{"user mapping for public on server items_server (pg_user_mapping ", none}},
		{"pg_collation", "alter collation items_coll rename to items_coll2;", []string{"collation items_coll2 (pg_collation ", platform}},
		{"pg_conversion", "alter conversion items_conv rename to items_conv2;", []string{"conversion items_conv2 (pg_conversion ", platform}},
		{"pg_operator", "alter operator === (int4, int4) set (restrict = eqsel);", []string{"operator ===(integer,integer) (pg_operator ", platform}},
		{"pg_opclass", "alter operator class vector_l2_ops using ivfflat rename to scratch_ops;", []string{"operator class scratch_ops for access method ivfflat (pg_opclass ", platform}},
		{"pg_opfamily", "alter operator family vector_l2_ops using ivfflat rename to scratch_fam;", []string{"operator family scratch_fam for access method ivfflat (pg_opfamily ", platform}},
		{"pg_ts_config", "alter text search configuration items_cfg rename to items_cfg2;", []string{"text search configuration items_cfg2 (pg_ts_config ", platform}},
		{"pg_ts_dict", "alter text search dictionary items_dict (stopwords = english);", []string{"text search dictionary items_dict (pg_ts_dict ", platform}},
		{"pg_ts_parser", "alter text search parser items_parser rename to items_parser2;", []string{"text search parser items_parser2 (pg_ts_parser ", platform}},
		{"pg_ts_template", "alter text search template items_tmpl rename to items_tmpl2;", []string{"text search template items_tmpl2 (pg_ts_template ", platform}},
		// PostgreSQL has no ALTER CAST and drops no extension's member alone: an extension's script
		// makes a cast of platform's.
		{"pg_cast", "create extension citext;", []string{"cast from citext to text (pg_cast ", platform}},
		{"pg_transform", "create or replace transform for items_kind language plpgsql (from sql with function items_from_sql(internal));", []string{"transform for items_kind language plpgsql (pg_transform ", platform}},
		{"pg_language", "alter language items_lang rename to items_lang2;", []string{"language items_lang2 (pg_language ", platform}},
		// PostgreSQL has no ALTER ACCESS METHOD: an extension's script makes an access method.
		{"pg_am", "create extension bloom;", []string{"access method bloom (pg_am ", platform}},
		{"pg_largeobject_metadata", "select lo_create(4242);", []string{"large object 4242 (pg_largeobject_metadata ", none}},
		{"pg_amop", "alter operator family items_fam using btree add operator 1 < (int4, int4);", []string{"of operator family items_fam for access method btree", "(pg_amop ", platform}},
		{"pg_amproc", "alter operator family items_fam using btree add function 1 (int4, int4) btint4cmp(int4, int4);", []string{"of operator family items_fam for access method btree", "(pg_amproc ", platform}},
		{"pg_ts_config_map", "alter text search configuration items_cfg alter mapping for asciiword with simple, english_stem;", []string{"text search configuration items_cfg (pg_ts_config_map ", platform}},
		// The rules attribute the trigger exception's trigger and a publication of the owner's own
		// table to the file's owner (TestTheBackstopAdmitsWhatARuleAttributes); with no rule, the
		// backstop reads the trigger as the table's and the publication as platform's.
		{"pg_trigger", "create trigger issues_trg after insert on items for each row execute function issues_fn();", []string{"trigger issues_trg on table items (pg_trigger ", graph}},
		{"pg_publication", "create publication issues_pub for table issues;", []string{"publication issues_pub (pg_publication ", platform}},
	}
	covered := map[string]bool{}
	for _, row := range rows {
		covered[row.catalog] = true
	}
	for _, catalog := range definitionCatalogs {
		if !covered[catalog.name] {
			t.Errorf("catalog %s has no row", catalog.name)
		}
	}
	ctx := context.Background()
	template, err := scratch.template(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	refusals := make([]error, len(rows))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, row := range rows {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			refusals[i] = runUnjudged(ctx, template, records, "issues", row.sql)
		}()
	}
	wg.Wait()
	for i, row := range rows {
		t.Run(row.catalog+" "+row.sql, func(t *testing.T) {
			err := refusals[i]
			if err == nil {
				t.Fatalf("the backstop admits %q", row.sql)
			}
			words := row.words
			if !strings.HasPrefix(words[0], "PostgreSQL refused") {
				words = append([]string{issues}, words...)
			}
			for _, word := range words {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("refusal %q does not say %q", err, word)
				}
			}
		})
	}
}

// runUnjudged runs sql as one added file of owner on a run of template whose objects take the marks
// records give them, under rules that admit every statement (admitAll), and answers the file's
// refusal. A run that cannot be taken is a refusal too, naming why.
func runUnjudged(ctx context.Context, template string, records *tables.Set, owner, sql string) (err error) {
	run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
	if err != nil {
		return fmt.Errorf("the run could not be taken: %w", err)
	}
	defer func() {
		if closeErr := run.close(); closeErr != nil {
			err = fmt.Errorf("the run could not be dropped: %w (after %v)", closeErr, err)
		}
	}()
	if err := run.markBase(ctx, records, records); err != nil {
		return fmt.Errorf("the run could not be taken: %w", err)
	}
	text := "-- owner: " + owner + "\n" + sql
	parsed, err := pgquery.Parse(text)
	if err != nil {
		return fmt.Errorf("the file does not parse: %w", err)
	}
	f := addedFile{path: testFile, owner: owner, parsed: parsed}
	f.migration.Name, f.migration.SQL = testFile, text
	// The superuser's session runs what PostgreSQL would refuse the owner's role, so the backstop
	// alone judges the change.
	return run.judgeAs(ctx, f, "", func(*session) fileRules { return admitAll{} })
}

// The rules attribute to the file's owner what the backstop reads as another owner's: the trigger
// exception's trigger on graph's table, which runs issues' function, and a publication of issues'
// own table, whose row is platform's. Each passes, though the backstop refuses each with no rule
// (TestTheBackstopRefusesAChangeToEachCatalogsRowOfAnotherOwner).
func TestTheBackstopAdmitsWhatARuleAttributes(t *testing.T) {
	t.Parallel()
	records := catalogsRecords(loadTestRecords(t))
	base := loadTestMigrations(t, map[string]string{"0001_catalogs.up.sql": catalogsBase})
	checkRows(t, []fileRow{
		{"the trigger exception's trigger", base, records, records,
			"-- owner: issues\ncreate trigger issues_trg after insert on items for each row execute function issues_fn();", ""},
		{"a publication of the owner's own table", base, records, records, "-- owner: issues\ncreate publication issues_pub for table issues;", ""},
	})
}

// Changing search_path does not alter any catalog row's hash, even with pgvector and every
// regproc-bearing catalog populated, and snapshot reads leave the session's effective settings
// unchanged. A real foreign-object mutation in the same environment is still refused.
func TestTheBackstopIgnoresSearchPathChanges(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := loadTestMigrations(t, map[string]string{"0001_vector.up.sql": `
		create extension if not exists vector;
		create schema archive;
		create table issues (id int);
		create table events (id int);`})
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform"})
	checkRows(t, []fileRow{
		{"set local search_path to archive", base, records, records,
			"-- owner: issues\nset local search_path = archive; select 1;", ""},
		{"set local search_path to pg_catalog and pg_temp", base, records, records,
			"-- owner: issues\nset local search_path = pg_catalog, pg_temp; select 1;", ""},
		{"own qualified write after search_path change", base, records, records,
			"-- owner: issues\nset local search_path = archive; insert into public.issues values (1);", ""},
		{"foreign qualified write after search_path change", base, records, records,
			"-- owner: issues\nset local search_path = archive; insert into public.events values (1);",
			`owner "issues" cannot write or alter table "events", owned by "platform"`},
	})
	t.Run("snapshot hashes stay identical and preserve session settings", func(t *testing.T) {
		ctx := context.Background()
		catRecords := catalogsRecords(all)
		catBase := loadTestMigrations(t, map[string]string{"0001_catalogs.up.sql": catalogsBase})
		template, err := scratch.template(ctx, catBase)
		if err != nil {
			t.Fatal(err)
		}
		run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(catRecords.Owners)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := run.close(); err != nil {
				t.Error(err)
			}
		}()
		if err := run.markBase(ctx, catRecords, catRecords); err != nil {
			t.Fatal(err)
		}
		s, err := run.openSession(ctx, false, "issues")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.finish(false) }()
		before, err := s.snapshot()
		if err != nil {
			t.Fatal(err)
		}
		for _, pathSetting := range []string{"scratch_ns", "pg_catalog, pg_temp"} {
			if err := s.exec("set local search_path = " + pathSetting); err != nil {
				t.Fatal(err)
			}
			var settingBefore, settingAfter string
			if err := s.q().QueryRow(ctx, "show search_path").Scan(&settingBefore); err != nil {
				t.Fatal(err)
			}
			after, err := s.snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if err := s.q().QueryRow(ctx, "show search_path").Scan(&settingAfter); err != nil {
				t.Fatal(err)
			}
			if settingAfter != settingBefore {
				t.Errorf("search_path after snapshot = %q, want %q", settingAfter, settingBefore)
			}
			if diff := changes(before, after); len(diff) != 0 {
				t.Errorf("changes under search_path = %s: %+v", pathSetting, diff)
			}
		}
	})
}

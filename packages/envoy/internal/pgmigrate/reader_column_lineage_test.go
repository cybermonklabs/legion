package pgmigrate

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func columnLineageCase(t *testing.T, conn *pgx.Conn, sql string, writes []string, effect bool) {
	t.Helper()
	ctx := context.Background()
	catalog := `select coalesce(string_agg(c.relname::text || ':' || a.attnum::text || ':' || a.attname::text, ',' order by c.relname,a.attnum),''), (select count(*) from sink)
		from pg_catalog.pg_attribute a join pg_catalog.pg_class c on c.oid=a.attrelid
		join pg_catalog.pg_namespace n on n.oid=c.relnamespace
		where n.nspname='public' and c.relkind in ('r','v') and a.attnum>0 and not a.attisdropped`
	var before, after string
	var beforeRows, afterRows int
	if err := conn.QueryRow(ctx, catalog).Scan(&before, &beforeRows); err != nil {
		t.Fatal(err)
	}
	last := repairStatement(t, conn, sql)
	if !slices.Equal(last.RowEffects.Writes, writes) || len(last.Reasons) != 0 {
		t.Errorf("effects=%+v reasons=%v; want writes=%v without fallback", last.RowEffects, last.Reasons, writes)
	}
	reading, err := RelationsRead(ctx, conn, sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(reading.Reasons) != 0 || slices.Contains(reading.Relations, "unrelated") {
		t.Errorf("reading=%+v; want only identified dependencies without fallback", reading)
	}
	for _, name := range writes {
		if !slices.Contains(reading.Relations, name) {
			t.Errorf("reading=%+v omits %s", reading, name)
		}
	}
	if err := conn.QueryRow(ctx, catalog).Scan(&after, &afterRows); err != nil {
		t.Fatal(err)
	}
	if before != after || beforeRows != afterRows {
		t.Fatalf("reader executed SQL: catalog %q -> %q, sink rows %d -> %d", before, after, beforeRows, afterRows)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := tx.QueryRow(ctx, `select count(*) from sink`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if (rows > beforeRows) != effect {
		t.Errorf("PostgreSQL sink rows=%d, before=%d; want effect=%t", rows, beforeRows, effect)
	}
}

func TestReadersKeepRenamedAttributeLineage(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(context.Background(), `
		create table sink(note text); create table unrelated(id integer);
		create function stamp_lineage() returns trigger language plpgsql as $$ begin insert into sink values('trigger'); return new; end $$;
		create table source(id integer,note text); insert into source values(1,'before');
		create trigger stamped after update of note on source for each row execute function stamp_lineage();
		create table generated_source(id integer,note text,n integer generated always as(length(note)) stored);
		insert into generated_source(id,note) values(1,'before');
		create trigger generated_stamp after update of n on generated_source for each row execute function stamp_lineage();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		source    string
		effect    bool
	}{
		{"catalog_body", `alter table source rename note to body; alter table source add column note text; update source set body='x'`, "source", true},
		{"catalog_new_note", `alter table source rename note to body; alter table source add column note text; update source set note='x'`, "source", false},
		{"catalog_original", `alter table source rename note to body; alter table source add column note text; alter table source rename note to replacement; update source set body='x'`, "source", true},
		{"catalog_reused_name", `alter table source rename note to body; alter table source add column note text; alter table source rename note to replacement; update source set replacement='x'`, "source", false},
		{"catalog_second_rename", `alter table source rename note to body; alter table source add column note text; alter table source rename note to replacement; alter table source rename body to final_body; update source set final_body='x'`, "source", true},
		{"local_original", `drop trigger stamped on source; create trigger local_stamp after update of note on source for each row execute function stamp_lineage(); alter table source rename note to body; alter table source add column note text; alter table source rename note to replacement; update source set body='x'`, "source", true},
		{"local_new_attribute", `alter table source rename note to body; alter table source add column note text; create trigger local_stamp after update of note on source for each row execute function stamp_lineage(); alter table source rename note to replacement; update source set replacement='x'`, "source", true},
		{"local_new_opposite", `drop trigger stamped on source; alter table source rename note to body; alter table source add column note text; create trigger local_stamp after update of note on source for each row execute function stamp_lineage(); alter table source rename note to replacement; update source set body='x'`, "source", false},
		{"generated_original", `alter table generated_source rename note to body; alter table generated_source add column note text; alter table generated_source rename note to replacement; update generated_source set body='x'`, "generated_source", true},
		{"generated_new_attribute", `alter table generated_source rename note to body; alter table generated_source add column note text; alter table generated_source rename note to replacement; update generated_source set replacement='x'`, "generated_source", false},
		{"local_generated_original", `alter table source rename note to body; alter table source add column note text; alter table source add column n integer generated always as(length(note)) stored; create trigger local_generated after update of n on source for each row execute function stamp_lineage(); alter table source rename note to replacement; update source set replacement='x'`, "source", true},
		{"local_generated_opposite", `drop trigger stamped on source; alter table source rename note to body; alter table source add column note text; alter table source add column n integer generated always as(length(note)) stored; create trigger local_generated after update of n on source for each row execute function stamp_lineage(); alter table source rename note to replacement; update source set body='x'`, "source", false},
		{"drop_reused_name", `alter table source rename note to body; alter table source add column note text; alter table source drop column note; alter table source add column note text; update source set body='x'`, "source", true},
		{"drop_reused_name_opposite", `alter table source rename note to body; alter table source add column note text; alter table source drop column note; alter table source add column note text; update source set note='x'`, "source", false},
		{"rollback_lineage", `alter table source rename note to body; savepoint s; alter table source add column note text; alter table source rename note to replacement; rollback to s; alter table source add column note text; update source set body='x'`, "source", true},
		{"rollback_lineage_opposite", `alter table source rename note to body; savepoint s; alter table source add column note text; alter table source rename note to replacement; rollback to s; alter table source add column note text; update source set note='x'`, "source", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := []string{tc.source}
			if tc.effect {
				writes = append(writes, "sink")
				slices.Sort(writes)
			}
			columnLineageCase(t, conn, tc.sql, writes, tc.effect)
		})
	}
}

func TestReadersMapLateCatalogViewLineage(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(context.Background(), `
		create table sink(note text); create table unrelated(id integer);
		create function lineage_default() returns integer language plpgsql as $$ begin insert into sink values('default'); return 1; end $$;
		create function lineage_stamp() returns trigger language plpgsql as $$ begin insert into sink values('trigger'); return new; end $$;
		create table source(id integer,note integer default lineage_default(),safe integer); insert into source values(1,1,1);
		create trigger stamped after update of note on source for each row execute function lineage_stamp();
		create view source_view as select id,note as body,safe from source;
		create view defaulted_view as select id,note as body,safe from source;
		alter view defaulted_view alter column body set default 7;
		create view projected_view as select id,safe from source;
	`); err != nil {
		t.Fatal(err)
	}
	prefix := `alter table source rename note to payload; alter table source add column note integer; alter table source rename note to replacement; `
	for _, tc := range []struct {
		name, sql string
		effect    bool
	}{
		{"mapped_update", `update source_view set body=2`, true},
		{"mapped_update_opposite", `update source_view set safe=2`, false},
		{"supplied_original_default", `insert into source_view(id,body,safe) values(2,2,2)`, false},
		{"omitted_original_default", `insert into source_view(id,safe) values(2,2)`, true},
		{"explicit_original_default", `insert into source_view(id,body,safe) values(2,default,2)`, true},
		{"view_default_suppresses_original", `insert into defaulted_view(id,safe) values(2,2)`, false},
		{"explicit_view_default", `insert into defaulted_view(id,body,safe) values(2,default,2)`, false},
		{"unprojected_original_default", `insert into projected_view values(2,2)`, true},
		{"local_new_projection", `create view local_view as select id,replacement as body,safe from source; update local_view set body=2`, false},
		{"local_original_projection", `create view local_view as select id,payload as body,safe from source; update local_view set body=2`, true},
		{"rollback_loaded_projection", `savepoint s; update source_view set safe=2; alter table source rename payload to another; rollback to s; update source_view set body=2`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := []string{"source"}
			if tc.effect {
				writes = []string{"sink", "source"}
			}
			columnLineageCase(t, conn, prefix+tc.sql, writes, tc.effect)
		})
	}
}

func TestReadersBindStoredExpressionsToAttributeLineage(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(context.Background(), `
		create table sink(note text); create table unrelated(id integer);
		create function lineage_pick(text) returns integer language plpgsql immutable as $$ begin return length($1); end $$;
		create function lineage_pick(integer) returns integer language plpgsql immutable as $$ begin return $1; end $$;
		create function view_pick(text) returns integer language plpgsql as $$ begin insert into sink values('text'); return length($1); end $$;
		create function view_pick(integer) returns integer language sql as $$ select $1 $$;
		create table source(note text,n integer generated always as(lineage_pick(note)) stored); insert into source(note) values('before');
		create view expression_view as select view_pick(note) as value from source;
		create view safe_view as select view_pick(1) as value from source;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
		effect    bool
	}{
		{"late_catalog_expression", `alter table source rename note to body; alter table source add column note integer; select * from expression_view`, []string{"sink"}, true},
		{"late_catalog_expression_opposite", `alter table source rename note to body; alter table source add column note integer; select * from safe_view`, nil, false},
		{"local_expression", `alter table source rename note to body; alter table source add column note integer; create view local_view as select view_pick(body) as value from source; alter table source rename note to replacement; select * from local_view`, []string{"sink"}, true},
		{"local_expression_opposite", `alter table source rename note to body; alter table source add column note integer; create view local_view as select view_pick(note) as value from source; alter table source rename note to replacement; select * from local_view`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			columnLineageCase(t, conn, tc.sql, tc.writes, tc.effect)
		})
	}
}

func TestReadersBindCatalogChecksToAttributeLineage(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(context.Background(), `
		create table sink(note text); create table unrelated(id integer);
		create function check_lineage(text) returns boolean language plpgsql as $$
		begin insert into sink values('check'); return true; end $$;
		create function check_lineage(integer) returns boolean language plpgsql as $$
		begin return true; end $$;
		create table source(note text check(check_lineage(note)));
		create table safe_source(note integer check(check_lineage(note)));
		insert into source values('before'); insert into safe_source values(1);
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
		effect    bool
	}{
		{"original_text", `alter table source rename note to body; alter table source add column note integer; update source set note=2`, []string{"sink", "source"}, true},
		{"original_integer", `alter table safe_source rename note to body; alter table safe_source add column note text; update safe_source set note='x'`, []string{"safe_source"}, false},
		{"dropped_text_check", `alter table source drop column note; alter table source add column note integer; update source set note=2`, []string{"source"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			columnLineageCase(t, conn, tc.sql, tc.writes, tc.effect)
		})
	}
}

func TestReadersBindCatalogIndexesToAttributeLineage(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(context.Background(), `
		create table sink(note text); create table unrelated(id integer);
		create function index_effect(text) returns integer language plpgsql as $$
		begin insert into sink values('index'); return length($1); end $$;
		create function index_lineage(text) returns integer language plpgsql immutable as $$
		begin return index_effect($1); end $$;
		create function index_lineage(integer) returns integer language plpgsql immutable as $$
		begin return $1; end $$;
		create table source(note text); create index source_expression on source(index_lineage(note));
		create table safe_source(note integer); create index safe_expression on safe_source(index_lineage(note));
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
		effect    bool
	}{
		{"original_text", `alter table source rename note to body; alter table source add column note integer; insert into source(body,note) values('x',1)`, []string{"sink", "source"}, true},
		{"original_integer", `alter table safe_source rename note to body; alter table safe_source add column note text; insert into safe_source(body,note) values(1,'x')`, []string{"safe_source"}, false},
		{"dropped_expression", `alter table source drop column note; alter table source add column note integer; insert into source values(1)`, []string{"source"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			columnLineageCase(t, conn, tc.sql, tc.writes, tc.effect)
		})
	}
}

func TestReadersBindCatalogPoliciesToAttributeLineage(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	role := pgx.Identifier{conn.Config().Database + "_policy"}.Sanitize()
	if _, err := conn.Exec(ctx, "create role "+role+" nologin nosuperuser nobypassrls"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(ctx, "reset role; drop owned by "+role+"; drop role "+role); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(ctx, `
		create table sink(note text); create table unrelated(id integer);
		create function policy_lineage(text) returns boolean language plpgsql as $$
		begin insert into sink values('policy'); return true; end $$;
		create function policy_lineage(integer) returns boolean language plpgsql as $$
		begin return true; end $$;
		create table source(note text); insert into source values('before');
		create table safe_source(note integer); insert into safe_source values(1);
		alter table source enable row level security; alter table source force row level security;
		alter table safe_source enable row level security; alter table safe_source force row level security;
		create policy selected on source for select using(policy_lineage(note));
		create policy selected on safe_source for select using(policy_lineage(note));
		grant all on all tables in schema public to `+role+`;
		alter table source owner to `+role+`; alter table safe_source owner to `+role+`;
		set role `+role); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
		effect    bool
	}{
		{"original_text", `alter table source rename note to body; alter table source add column note integer; select * from source`, []string{"sink"}, true},
		{"original_integer", `alter table safe_source rename note to body; alter table safe_source add column note text; select * from safe_source`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			columnLineageCase(t, conn, tc.sql, tc.writes, tc.effect)
		})
	}
}

func TestReadersInvalidateDroppedAttributeLineage(t *testing.T) {
	t.Parallel()
	conn := lockReaderCatalog(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `
		create table sink(note text); create table unrelated(id integer);
		create function dropped_stamp() returns trigger language plpgsql as $$ begin insert into sink values('trigger'); return new; end $$;
		create table source(id integer,note text); insert into source values(1,'before');
		create trigger stamped after update of note on source for each row execute function dropped_stamp();
		create view source_view as select id,note from source;
		create view id_view as select id from source;
		create table generated_source(id integer,note text,n integer generated always as(length(note)) stored);
		insert into generated_source(id,note) values(1,'before');
		create trigger generated_stamp after update of n on generated_source for each row execute function dropped_stamp();
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		source    string
		effect    bool
	}{
		{"catalog_trigger_removed", `alter table source drop column note cascade; alter table source add column note text; update source set note='x'`, "source", false},
		{"renamed_trigger_removed", `alter table source rename note to body; alter table source drop column body cascade; alter table source add column note text; update source set note='x'`, "source", false},
		{"catalog_view_recreated", `alter table source drop column note cascade; alter table source add column note text; create view source_view as select id,note from source; update source_view set note='x'`, "source", false},
		{"independent_view_survives", `alter table source drop column note cascade; alter table source add column note text; update id_view set id=2`, "source", false},
		{"generated_dependency_removed", `alter table generated_source drop column note cascade; alter table generated_source add column note text; update generated_source set note='x'`, "generated_source", false},
		{"rollback_catalog_trigger", `savepoint s; alter table source drop column note cascade; alter table source add column note text; rollback to s; update source_view set note='x'`, "source", true},
		{"rollback_generated_dependency", `savepoint s; alter table generated_source drop column note cascade; alter table generated_source add column note text; rollback to s; update generated_source set note='x'`, "generated_source", true},
		{"local_trigger_removed", `drop trigger stamped on source; create trigger local_stamp after update of note on source for each row execute function dropped_stamp(); alter table source drop column note cascade; alter table source add column note text; update source set note='x'`, "source", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := []string{tc.source}
			if tc.effect {
				writes = append(writes, "sink")
				slices.Sort(writes)
			}
			columnLineageCase(t, conn, tc.sql, writes, tc.effect)
		})
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `alter table source drop column note`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "2BP01" {
		t.Errorf("DROP without CASCADE error=%v; want dependent-object refusal", err)
	}
}

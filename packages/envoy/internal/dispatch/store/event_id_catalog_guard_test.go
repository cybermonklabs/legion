package store

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/eventidtest"
	"github.com/jackc/pgx/v5"
)

const eventIDCatalogOffences = `
	with own as (
		select ad.oid from pg_attrdef ad join pg_attribute a on a.attrelid = ad.adrelid and a.attnum = ad.adnum
		where ad.adrelid = 'public.events'::regclass and a.attname = 'id'
			and pg_get_expr(ad.adbin, ad.adrelid) = 'nextval(''public.events_id_seq''::regclass)'
	)
	select pg_describe_object(d.classid, d.objid, d.objsubid) || ' depends on events_id_seq'
	from pg_depend d
	where d.refclassid = 'pg_class'::regclass and d.refobjid = 'public.events_id_seq'::regclass
		and not (d.classid = 'pg_attrdef'::regclass and d.objid in (select oid from own))
	union all
	select inhrelid::regclass::text || ' is a child or a partition of events'
	from pg_inherits where inhparent = 'public.events'::regclass
	union all
	select 'events is not a plain table (relkind ' || relkind::text || ')'
	from pg_class where oid = 'public.events'::regclass and relkind <> 'r'
	union all
	select 'events_id_seq is not a sequence'
	where not exists (select 1 from pg_sequence where seqrelid = 'public.events_id_seq'::regclass)
	union all
	select 'events_id_seq has CACHE ' || seqcache || ', where the safe horizon needs CACHE 1'
	from pg_sequence where seqrelid = 'public.events_id_seq'::regclass and seqcache <> 1
	union all
	select 'events_id_seq has INCREMENT ' || seqincrement || ', where the safe horizon needs INCREMENT 1'
	from pg_sequence where seqrelid = 'public.events_id_seq'::regclass and seqincrement <> 1
	union all
	select 'events_id_seq has CYCLE, where the safe horizon needs NO CYCLE'
	from pg_sequence where seqrelid = 'public.events_id_seq'::regclass and seqcycle
	union all
	select n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')'
		|| ' is a function of a sequence function''s name or code that is not Postgres''s own'
	from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	where (p.proname in ('currval', 'nextval', 'setval', 'lastval', 'pg_get_serial_sequence')
			or p.oid in (1574, 1575, 1576, 1765, 2559, 1665)
			or (p.prolang in (12, 13)
				and p.prosrc in ('nextval_oid', 'currval_oid', 'setval_oid', 'setval3_oid', 'lastval', 'pg_get_serial_sequence')))
		and not (n.nspname = 'pg_catalog' and p.prolang = 12
			and (p.proname, p.oid) in (values ('nextval'::name, 1574::oid), ('currval', 1575), ('setval', 1576),
				('setval', 1765), ('lastval', 2559), ('pg_get_serial_sequence', 1665)))
	union all
	select n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')'
		|| ' sets ' || split_part(c.setting, '=', 1) || ', under which PostgreSQL reads its body otherwise than the migration guard'
	from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		cross join lateral unnest(p.proconfig) as c(setting)
	where lower(split_part(c.setting, '=', 1)) = any($1)
	union all
	select n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')'
		|| ' is a function of the name or code of set_config, pg_reload_conf or lo_export that is not Postgres''s own'
	from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	where (p.proname in ('set_config', 'pg_reload_conf', 'lo_export')
			or (p.prolang in (12, 13) and p.prosrc in ('set_config_by_name', 'pg_reload_conf', 'be_lo_export')))
		and not (n.nspname = 'pg_catalog' and p.prolang = 12
			and (p.proname, p.oid) in (values ('set_config'::name, 2078::oid), ('pg_reload_conf', 2621), ('lo_export', 765)))
	union all
	select n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')'
		|| ' is a function of format''s name or code that is not Postgres''s own'
	from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	where (p.proname = 'format' or (p.prolang in (12, 13) and p.prosrc in ('text_format', 'text_format_nv')))
		and not (n.nspname = 'pg_catalog' and p.prolang = 12
			and (p.proname, p.oid) in (values ('format'::name, 3539::oid), ('format', 3540)))
	union all
	select 'pg_catalog.' || want.typname || ' is not Postgres''s own integer type'
	from (values ('int2'::name, 21::oid), ('int4', 23), ('int8', 20)) as want (typname, oid)
		left join pg_type t on t.typname = want.typname and t.typnamespace = 'pg_catalog'::regnamespace
	where t.oid is distinct from want.oid or t.typtype is distinct from 'b'
	union all
	select n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')'
		|| ' is in language ' || l.lanname || ', whose body the migration guard does not read'
	from pg_proc p join pg_namespace n on n.oid = p.pronamespace join pg_language l on l.oid = p.prolang
	where l.lanname not in ('sql', 'plpgsql') and p.oid >= 16384
		and not exists (select 1 from pg_depend d
			where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	union all
	select 'events.id has no nextval(''events_id_seq'') default: this check reads nothing'
	where not exists (select 1 from own)`

func readEventIDCatalogOffences(ctx context.Context, t *testing.T, db *Pool) []string {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local search_path = pg_catalog, pg_temp`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, eventIDCatalogOffences, eventidtest.TextReadingSettings)
	if err != nil {
		t.Fatal(err)
	}
	offences, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return offences
}

func TestOnlyTheEventsIDDefaultDrawsFromItsSequence(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()

	if offences := readEventIDCatalogOffences(ctx, t, store.Pool); len(offences) > 0 {
		t.Fatalf("the migrated schema lets an event id be drawn, or an event row be written, outside an "+
			"insert into events, changes a setting of events_id_seq the safe horizon rests on, or holds a "+
			"function or type the migration guard cannot have read:\n\t%s\nLet only events.id's default draw from "+
			"events_id_seq, keep events_id_seq at CACHE 1, INCREMENT 1 and NO CYCLE and events a plain table "+
			"with no child or partition, define no function of a sequence function's, set_config's, "+
			"pg_reload_conf's, lo_export's or format's name or code but Postgres's own, and leave pg_catalog's "+
			"int2, int4 and int8 Postgres's own. Give no function a SET clause "+
			"of %s, and write "+
			"each function that no extension owns in sql or plpgsql: the safe horizon dates a writer by the "+
			"RowExclusiveLock its insert takes on events (events/horizon.go), and the migration guard reads "+
			"each body under PostgreSQL's default settings.", strings.Join(offences, "\n\t"), textReadingSettingNames())
	}
}

const insertLatestTestEvent = `insert into events (seq, type, actor, payload, notify)
	values (0, 'latest.test', '{"kind":"system","id":"test"}', '{}', false) returning id`

func TestTheQualifiedLatestEventIDReadsTheSameRowWithoutDrawing(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const unqualifiedLatestEventID = `(select currval(pg_get_serial_sequence('events', 'id')))`
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := tx.Exec(ctx, `set local plan_cache_mode = `+mode); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			var inserted int64
			if err := tx.QueryRow(ctx, insertLatestTestEvent).Scan(&inserted); err != nil {
				t.Fatal(err)
			}
			var oldRow, newRow string
			var sequenceBefore, sequenceAfter int64
			if err := tx.QueryRow(ctx, `select last_value from events_id_seq`).Scan(&sequenceBefore); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `select row_to_json(e)::text from events e where e.id = `+unqualifiedLatestEventID).Scan(&oldRow); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `select row_to_json(e)::text from events e where e.id = `+LatestEventID).Scan(&newRow); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `select last_value from events_id_seq`).Scan(&sequenceAfter); err != nil {
				t.Fatal(err)
			}
			if oldRow != newRow || sequenceBefore != inserted || sequenceAfter != inserted {
				t.Fatalf("%s: old row %s, qualified row %s, sequence before/after %d/%d; want the same row and sequence still at inserted id %d",
					mode, oldRow, newRow, sequenceBefore, sequenceAfter, inserted)
			}
		}
	}
}

func TestTheLatestEventIDReadCannotBeShadowed(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, sql := range []string{
		`create schema event_id_shadow`,
		`create function event_id_shadow.currval(regclass) returns bigint language sql as $$ select pg_catalog.nextval($1) $$`,
		`create function event_id_shadow.pg_get_serial_sequence(text, text) returns text language sql as $$ select 'events_id_seq' $$`,
		`set local search_path = event_id_shadow, pg_catalog, public`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var inserted, read, sequence int64
	if err := tx.QueryRow(ctx, insertLatestTestEvent).Scan(&inserted); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select `+LatestEventID).Scan(&read); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select last_value from events_id_seq`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	if read != inserted || sequence != inserted {
		t.Fatalf("LatestEventID read %d, sequence %d, want the inserted id %d without another draw", read, sequence, inserted)
	}
}

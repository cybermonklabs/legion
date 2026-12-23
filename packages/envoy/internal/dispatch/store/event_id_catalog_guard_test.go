package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
)

// eventIDCatalogOffences reads the schema the migrations build, in no spelling at all, for the
// conditions events/horizon.go's coverage statement lists for this guard: only events.id's own
// default depends on events_id_seq, events has no child table and no partition, events is a plain
// table, events_id_seq has CACHE 1, INCREMENT 1 and NO CYCLE, so every backend draws from one
// shared counter in time order and no id comes round again, and every function named currval,
// nextval, setval, lastval or pg_get_serial_sequence, or calling the C function of one, is
// Postgres's own. A name resolves by the search path and by argument type, so a currval(text) of
// public is called before pg_catalog.currval(regclass) for a text argument, and one of those
// names in a schema placed before pg_catalog is called before pg_catalog's; either can draw from
// the sequence in its body, which names nothing a reading of the text could see. A superuser can
// also add one to pg_catalog (pg_catalog.currval(text)), replace Postgres's own in place, give one
// of Postgres's own another's name (nextval renamed currval: Postgres calls a function of its own
// by its oid, so the name currval then draws), or make a function of another name in the internal
// language that calls nextval's C function (as 'nextval_oid'). So a function counts as Postgres's
// own only as the oid initdb gives its name (pg_proc.dat: nextval 1574, currval 1575, setval 1576
// and 1765, lastval 2559, pg_get_serial_sequence 1665), in pg_catalog and still in the fixed
// pg_language.dat oid 12 (internal); every other function of one of those names or oids, or in
// language oid 12 (internal) or 13 (c) with one of their C functions as its source, is named. A
// function whose SET clause gives one of eventidtest.TextReadingSettings ($1) a value is named
// too: PL/pgSQL reads its body under that value when it runs, so the migration guard, which reads
// with libpg_query's fixed ones, cannot have read what runs. So is a function of the name of
// set_config, pg_reload_conf or lo_export, or with one of their C functions as its source, that is
// not Postgres's own (pg_proc.dat: set_config 2078, pg_reload_conf 2621, lo_export 765): each
// changes a setting by a name, or a file, that no text shows. So is a function of format's name, or
// with one of its C functions as its source, that is not Postgres's own (pg_proc.dat: format 3539
// and 3540): the migration guard reads a bare format() call an EXECUTE runs as Postgres's, and a
// format(text, integer) of any schema would run in its place for an integer argument. So are
// pg_catalog's int2, int4 and int8 where they are not Postgres's own base types (pg_type.dat: int2
// 21, int4 23, int8 20, typtype b): the grammar maps smallint, integer, int and bigint to them, and
// the migration guard reads a variable declared with one of those keywords as an integer, so a
// superuser's domain moved into pg_catalog under one of the names, or the type moved out, changes
// what the keyword declares. So is a type named regclass, in any schema, that is not Postgres's own
// (pg_type.dat: regclass 2205, typtype b, in pg_catalog), and so is the lack of Postgres's own: the
// migration guard reads a string literal cast to a bare regclass, or to pg_catalog's, as Postgres's
// regclass, whose input names the relation the literal names, and a type of that name in a schema
// placed before pg_catalog, or put in pg_catalog in its place, takes the cast instead and converts
// it to whatever relation its migration chooses. And so is a function in a language other than sql
// and plpgsql (internal, c, plpython3u, plperlu) that neither initdb made (an oid below 16384,
// FirstNormalObjectId) nor an extension owns, in pg_catalog too: the migration guard reads no such
// body, which can run SQL it computes. It answers one row per offence, and a row also when
// events.id has no nextval('events_id_seq') default, since the read would then see nothing. It
// names events and events_id_seq in public and runs under readEventIDCatalogOffences's fixed
// search path, where pg_get_expr prints the sequence's name with its schema.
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
	select n.nspname || '.' || t.typname || ' is a type of regclass''s name that is not Postgres''s own'
	from pg_type t join pg_namespace n on n.oid = t.typnamespace
	where t.typname = 'regclass' and not (t.oid = 2205 and n.nspname = 'pg_catalog' and t.typtype = 'b')
	union all
	select 'pg_catalog.regclass is not Postgres''s own regclass type'
	where not exists (select 1 from pg_type
		where oid = 2205 and typname = 'regclass' and typnamespace = 'pg_catalog'::regnamespace and typtype = 'b')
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

// readEventIDCatalogOffences runs eventIDCatalogOffences in a transaction of its own under the
// search path pg_catalog, pg_temp. A migration can give a role a lasting search path that puts a
// schema of its own before pg_catalog (ALTER ROLE ... SET search_path), and a function there of
// the name of one the query calls, such as pg_get_expr, would then answer in place of
// PostgreSQL's own; under this path every function and operator the query names is pg_catalog's.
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

// TestOnlyTheEventsIDDefaultDrawsFromItsSequence holds the migrated schema to
// eventIDCatalogOffences. A table made `like events including defaults` (or `including all`),
// `inherits (events)` or `partition of events` takes events' id default without its migration
// naming the sequence, and a write to it takes RowExclusiveLock on that table, not on events,
// which is the lock the horizon dates a writer by. A child's or a partition's rows are rows of
// events too, so the horizon would pass an id a write to one still holds open. The horizon's proof
// takes events_id_seq at CACHE 1, INCREMENT 1 and NO CYCLE: a larger cache hands each backend a
// block of ids ahead of its inserts, so a later draw can take a lower id; a negative increment
// hands later draws lower ids too; and a cycle hands out ids already used once the counter wraps.
// A view or a function with a SQL-standard body that names the sequence depends on it here as
// well; a body written as a string, in SQL or PL/pgSQL, a DO block, an operator or a cast records
// no dependency, and only TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault's reading of the
// text, as far as events/horizon.go's coverage statement says, can refuse a draw there. And a
// function named like one of Postgres's sequence functions that is not Postgres's own is refused
// by its name alone: its body need not name the sequence to draw from it (currval(text) calling
// nextval($1::regclass)), and a call elsewhere resolves to it, bare or, for one a superuser made in
// pg_catalog or put in place of Postgres's own, as pg_catalog's (store.LatestEventID names
// pg_catalog's). The other rows name what the migration guard cannot have read: a function whose
// SET clause changes how its body reads, one that imitates set_config, pg_reload_conf, lo_export or
// format, an integer type of pg_catalog that is not Postgres's own, a type named regclass that is
// not Postgres's own, and one in a language other than sql or plpgsql that no extension owns. Each
// is removed, not excused: the SET clause dropped, the imitation renamed, the type put back, the
// body rewritten in sql or plpgsql.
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
			"pg_reload_conf's, lo_export's or format's name or code but Postgres's own, leave pg_catalog's "+
			"int2, int4, int8 and regclass Postgres's own, and define no other type named regclass. "+
			"Give no function a SET clause of %s, and write "+
			"each function that no extension owns in sql or plpgsql: the safe horizon dates a writer by the "+
			"RowExclusiveLock its insert takes on events (events/horizon.go), and the migration guard reads "+
			"each body under PostgreSQL's default settings.", strings.Join(offences, "\n\t"), textReadingSettingNames())
	}
}

// The catalog guard refuses a type named regclass that is not Postgres's own. A domain of that
// name in a schema of its own takes a bare regclass cast, which the migration guard reads as
// Postgres's, under a search path that puts the schema before pg_catalog; the fixture checks that
// it does, so the refusal is of a shadow that works.
func TestTheCatalogGuardRefusesATypeThatShadowsRegclass(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	for _, sql := range []string{
		`create schema regclass_shadow`,
		`create domain regclass_shadow.regclass as pg_catalog.regclass`,
	} {
		if _, err := store.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local search_path = regclass_shadow, pg_catalog`); err != nil {
		t.Fatal(err)
	}
	var castTo uint32
	if err := tx.QueryRow(ctx, `select pg_typeof('pg_class'::regclass)::oid`).Scan(&castTo); err != nil {
		t.Fatal(err)
	}
	if castTo == 2205 {
		t.Fatalf("a bare regclass cast names Postgres's own regclass (oid 2205) under the search path regclass_shadow, pg_catalog: the fixture shadows nothing")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	offences := readEventIDCatalogOffences(ctx, t, store.Pool)
	if !slices.ContainsFunc(offences, func(offence string) bool {
		return strings.HasPrefix(offence, "regclass_shadow.regclass is a type of regclass's name")
	}) {
		t.Fatalf("the catalog guard answered %q over a domain regclass_shadow.regclass, want it named", offences)
	}
}

// insertLatestTestEvent appends one event through the insert's id default and returns its id.
const insertLatestTestEvent = `insert into events (seq, type, actor, payload, notify)
	values (0, 'latest.test', '{"kind":"system","id":"test"}', '{}', false) returning id`

// Qualifying LatestEventID changes function resolution, not the id a migrated database reads.
// Each plan-cache mode sees the same row before and after another insert, and neither expression
// draws an id. The catalog guard separately excludes replacements of Postgres's own functions.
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

// A search path can place another function before pg_catalog's. LatestEventID must still read
// the insert's id, not call a function which draws another id instead.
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

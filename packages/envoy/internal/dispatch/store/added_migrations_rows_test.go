package store

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	waiverRoute = "merge it only with a -- pgmigrate:large-table-reviewed <reason> line right before the statement"
	anySize     = "which the guard and CI refuse at any size"
	addedWaiver = "-- pgmigrate:large-table-reviewed t stays below 64 MiB in production\n"
	marker      = "-- pgmigrate:non-transactional\n"
	added       = "0002_added.up.sql"
)

func one(text string) map[string]string { return map[string]string{added: text} }

func dropRolesAtEnd(t *testing.T, admin url.URL, roles ...string) {
	t.Helper()
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), admin.String())
		if err != nil {
			t.Errorf("connect to drop the roles %q: %v", roles, err)
			return
		}
		defer conn.Close(context.Background())
		for _, role := range roles {
			if _, err := conn.Exec(context.Background(), "drop role if exists "+pgx.Identifier{role}.Sanitize()); err != nil {
				t.Errorf("drop the role %s: %v", role, err)
			}
		}
	})
}

func holdEachFormBase(t *testing.T) fixtureBase {
	t.Helper()
	return newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int not null);\ncreate index t_k_idx on t (k);\n" +
		"create table r (c int);\nalter table r rename to r2;\ncreate table p (id int not null) partition by list (id);\ncreate table p1 partition of p for values in (1, 2);\n" +
		"create function ib_owner(integer) returns boolean language sql stable as $f$ select true $f$;\n" +
		"create function ib_trigger() returns trigger language plpgsql as $f$ begin return new; end $f$;\n" +
		"create function fill_t() returns integer language sql as $f$ select 0 $f$;\n"}), nil)
}

// A migration a change adds is applied over a seeded base (holdEachFormBase): t (c, k not null)
// with the index t_k_idx, r renamed to r2, and the partitioned p with its partition p1. A plain
// non-unique build or a reindex of a relation of the base, a renamed one included, is refused with
// a marked build as its route, whatever -- squawk-ignore or waiver line stands before it, and so is
// a build on only an ordinary table. A plain unique build, a unique constraint or an inline unique,
// a primary key and an index's alter on a relation of the base, and a rewrite, a cluster, an
// attach, a partition of and a reindex on any table pass only where a
// -- pgmigrate:large-table-reviewed line with a reason stands right before the statement, the
// unique forms with a marked unique build as their other route. A column added with a volatile
// default rewrites its table, on a table the change creates and fills too, and an identity column
// rewrites a table the change creates. A table the change creates takes a plain build, a primary
// key and a unique key with no waiver. A trigger's execute function, a policy's using and with
// check, the alter role template, a default of now or of nextval, and a role's, a policy's, a
// grant's, a security definer function's and an owned sequence's statements pass.
func TestAddedMigrationsHoldEachFormToTheRule(t *testing.T) {
	t.Parallel()
	base := holdEachFormBase(t)
	suffix := time.Now().UnixNano()
	roles := []string{fmt.Sprintf("ib_reader_%d", suffix), fmt.Sprintf("ib_body_%d", suffix)}
	const fillW = "create table w (c int);\ninsert into w select g from generate_series(1, 10) g;\n"
	requireAddedRows(t, base, []addedRow{
		{name: "a build on t through its new name", added: one("create table s (c int);\nalter table s rename to s_old;\nalter index t rename to s;\ncreate index s_c on s (c);\n"), refused: []string{added + " runs create index s_c on s, a relation of its base", markedBuildRoute}},
		{name: "an if not exists over a table of the base", added: one("create table if not exists t (c int);\ncreate index t_c2 on t (c);\n"), refused: []string{added + " runs create index t_c2 on t, a relation of its base", markedBuildRoute}},
		{name: "an index alter of a base table's index", added: one("alter index t_k_idx set tablespace pg_default;\n"), refused: []string{added + " runs alter index t_k_idx of t, a relation of its base", waiverRoute}},
		{name: "a plain build", added: one("create index t_c on t (c);\n"), refused: []string{added + " runs create index t_c on t, a relation of its base, which no waiver admits", markedBuildRoute}},
		{name: "a plain build under squawk-ignore", added: one("-- squawk-ignore require-concurrent-index-creation\ncreate index t_c on t (c);\n"), refused: []string{added + " runs create index t_c on t,", markedBuildRoute}},
		{name: "a plain build under the waiver", added: one(addedWaiver + "create index t_c on t (c);\n"), refused: []string{added + " runs create index t_c on t,", markedBuildRoute}},
		{name: "a plain build of a renamed table of the base", added: one("create index r2_c on r2 (c);\n"), refused: []string{added + " runs create index r2_c on r2,", markedBuildRoute}},
		{name: "on only an ordinary table", added: one("create index t_c on only t (c);\n"), refused: []string{added + " runs create index t_c on only t,", markedBuildRoute}},
		{name: "a rename in one added file and a build in a later one", added: map[string]string{"0002_t3.up.sql": "alter table t rename to t3;\n", "0003_t3_c.up.sql": "create index t3_c on t3 (c);\n"}, refused: []string{"0003_t3_c.up.sql runs create index t3_c on t3,", markedBuildRoute}},
		{name: "a unique constraint", added: one("alter table t add constraint t_k unique (k);\n"), refused: []string{added + " adds a unique constraint t_k to t,", uniqueBuildRoute}},
		{name: "an inline unique", added: one("alter table t add column u int unique;\n"), refused: []string{added + " adds the column u with an inline unique to t,", uniqueBuildRoute}},
		{name: "a plain unique build", added: one("create unique index t_k on t (k);\n"), refused: []string{added + " runs create unique index t_k on t,", uniqueBuildRoute}},
		{name: "a plain unique build under squawk-ignore", added: one("-- squawk-ignore require-concurrent-index-creation\ncreate unique index t_k on t (k);\n"), refused: []string{added + " runs create unique index t_k on t,", uniqueBuildRoute}},
		{name: "a waived plain unique build", added: one(addedWaiver + "create unique index t_k on t (k);\n")},
		{name: "a waived unique constraint", added: one(addedWaiver + "alter table t add constraint t_k unique (k);\n")},
		{name: "a waived inline unique", added: one(addedWaiver + "alter table t add column u int unique;\n")},
		{name: "a waived inline unique with a volatile default", added: one(addedWaiver + "alter table t add column u uuid unique default gen_random_uuid();\n")},
		{name: "a waived unique build, then an unwaived one", added: one(addedWaiver + "create unique index t_k on t (k);\ncreate unique index t_kc on t (k, c);\n"), refused: []string{added + " runs create unique index t_kc on t,", uniqueBuildRoute}},
		{name: "a reindex of a table", added: one("reindex table t;\n"), refused: []string{added + " runs reindex table on t,", reindexBuildRoute}},
		{name: "a reindex with concurrently false", added: one("reindex (concurrently false) table t;\n"), refused: []string{added + " runs reindex table on t,", reindexBuildRoute}},
		{name: "a unique constraint with its index's tablespace", added: one("alter table t add constraint t_u unique (k) using index tablespace pg_default;\n"), refused: []string{added + " adds a unique constraint t_u to t,", uniqueBuildRoute}},
		{name: "a reindex of an index of the base", added: one("reindex index t_k_idx;\n"), refused: []string{added + " runs reindex index t_k_idx of t,", reindexBuildRoute}},
		{name: "a reindex of a marked build's index of a base table, which the step recorded owed", added: map[string]string{"0002_t_new.up.sql": marker + "create index concurrently if not exists t_new on t (c);\n", "0003_reindex.up.sql": "reindex index t_new;\n"}, count: -1, refused: []string{"0003_reindex.up.sql"}},
		{name: "an attach of a base table to a new parent", added: one("create table p2 (c int, k int not null) partition by list (c);\nalter table p2 attach partition t for values in (1, null);\n"), refused: []string{added + " attaches to p2 the partition t", definitionsRoute}},
		{name: "a cluster", added: one("cluster t using t_k_idx;\n"), refused: []string{added + " runs cluster on t", waiverRoute}},
		{name: "a set logged", added: one("alter table t set logged;\n"), refused: []string{added + " runs set logged on t", waiverRoute}},
		{name: "a volatile default", added: one("alter table t add column w timestamptz default clock_timestamp();\n"), refused: []string{added + ` runs "alter table t add column w timestamptz default clock_timestamp()", after which PostgreSQL holds t in a new file`, waiverRoute}},
		{name: "a waiver with no reason", added: one("-- pgmigrate:large-table-reviewed\ncluster t using t_k_idx;\n"), refused: []string{added + " runs cluster on t", waiverRoute}},
		{name: "a waiver of the statement before", added: one(addedWaiver + "select 1;\ncluster t using t_k_idx;\n"), refused: []string{added + " runs cluster on t", waiverRoute}},
		{name: "a waiver written before the semicolon of the statement before", added: one("select 1\n" + addedWaiver + ";\ncluster t using t_k_idx;\n"), refused: []string{added + " runs cluster on t", waiverRoute}},
		{name: "a marked build", added: one(marker + "create index concurrently if not exists t_c on t (c);\n")},
		{name: "on only a partitioned table of the base", added: one("create index p_id on only p (id);\n")},
		{name: "a waived primary key", added: one(addedWaiver + "alter table t add primary key (k);\n")},
		{name: "a waived type change", added: one(addedWaiver + "alter table t alter column c type bigint;\n")},
		{name: "a waived volatile default", added: one(addedWaiver + "alter table t add column v uuid default gen_random_uuid();\n")},
		{name: "a waived cluster", added: one(addedWaiver + "cluster t using t_k_idx;\n")},
		{name: "a volatile default on a table the change fills, with no waiver", added: one(fillW + "alter table w add column v uuid default gen_random_uuid();\n"),
			refused: []string{added + ` runs "alter table w add column v uuid default gen_random_uuid()", after which PostgreSQL holds w in a new file`, waiverRoute}},
		{name: "a waived volatile default on a table the change fills", added: one(fillW + addedWaiver + "alter table w add column v uuid default gen_random_uuid();\n")},
		{name: "a column added with a volatile default to w, which holds no row, with no waiver", added: one("create table w (c int);\nalter table w add column v uuid default gen_random_uuid();\n"),
			refused: []string{added + ` runs "alter table w add column v uuid default gen_random_uuid()", after which PostgreSQL holds w in a new file`, waiverRoute}},
		{name: "the same column added to w, which holds no row, under the waiver", added: one("create table w (c int);\n" + addedWaiver + "alter table w add column v uuid default gen_random_uuid();\n")},
		{name: "a cluster of w, which holds no row, with no waiver", added: one("create table w (c int);\ncreate index w_c on w (c);\ncluster w using w_c;\n"),
			refused: []string{added + " runs cluster on w", waiverRoute}},
		{name: "a waived cluster of w", added: one("create table w (c int);\ncreate index w_c on w (c);\n" + addedWaiver + "cluster w using w_c;\n")},
		{name: "a type change of a table the change creates, with no waiver", added: one("create table w (c int);\nalter table w alter column c type bigint;\n"),
			refused: []string{added + " runs alter column c type int8 on w", waiverRoute}},
		{name: "set logged on a table the change creates, with no waiver", added: one("create unlogged table w (c int);\nalter table w set logged;\n"),
			refused: []string{added + " runs set logged on w", waiverRoute}},
		{name: "an identity column added to a table the change creates, with no waiver", added: one("create table w (c int);\nalter table w add column i bigint generated always as identity;\n"),
			refused: []string{added + " adds the column i as an identity to w, which rewrites the table", waiverRoute}},
		{name: "keys on tables the change creates, with no waiver", added: one("create table w (c int, k int);\nalter table w add primary key (c);\nalter table w add constraint w_k unique (k);\ncreate table w2 (c int);\nalter table w2 add column j int primary key;\n")},
		{name: "a waived index alter", added: one(addedWaiver + "alter index t_k_idx set tablespace pg_default;\n")},
		{name: "a default of now", added: one("alter table t add column w timestamptz default now();\n")},
		{name: "a default of current_timestamp", added: one("alter table t add column w2 timestamptz default current_timestamp;\n")},
		{name: "a default of nextval in a table the change creates and as a base table's column default, with no waiver", added: one("create sequence graph_commit_position_seq;\n" +
			"create table w (id bigint default nextval('public.graph_commit_position_seq'));\nalter table t alter column c set default pg_catalog.nextval('public.graph_commit_position_seq'::regclass);\n")},
		{name: "an added column whose default calls nextval, with no waiver", added: one("create sequence s;\nalter table t add column n bigint default nextval('s');\n"),
			refused: []string{added + ` runs "alter table t add column n bigint default nextval('s')", after which PostgreSQL holds t in a new file`, waiverRoute}},
		{name: "a column of text", added: one("alter table t add column x text;\n")},
		{name: "a column of an enum the change creates", added: one("create type mood as enum ('a');\nalter table t add column m mood;\n")},
		{name: "a trigger's execute function", added: one("create trigger g before insert on t for each row execute function ib_trigger();\n")},
		{name: "a trigger's execute procedure", added: one("create trigger g before insert on t for each row execute procedure ib_trigger();\n")},
		{name: "the alter role template", added: one("do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$;\n")},
		{name: "roles, policies, grants, a security definer function and an owned sequence", added: one("create role " + roles[0] + " nologin;\ncreate policy t_read on t for select to " + roles[0] + " using (true);\n" +
			"grant select (c) on t to " + roles[0] + ";\ngrant " + roles[0] + " to current_user with set true, inherit false;\nrevoke all on all tables in schema public from " + roles[0] + ";\n" +
			"alter default privileges revoke all on tables from " + roles[0] + ";\nalter table t enable row level security;\n" +
			"create function ib_f(text) returns int language sql as $f$ select 1 $f$;\nalter function ib_f(text) security definer set search_path = public, pg_temp;\n" +
			"create sequence ib_seq;\nalter sequence ib_seq owned by t.c;\n")},
		{name: "a do body that makes a role", added: one("do $$ begin if not exists (select from pg_roles where rolname = '" + roles[1] + "') then create role " + roles[1] + " nologin; end if; end $$;\n")},
		{name: "a policy whose using and with check call a function of public", added: one("create policy t_own on t using (public.ib_owner(c)) with check (public.ib_owner(c));\nalter policy t_own on t using (public.ib_owner(k));\n")},
		{name: "a plain build of a table the migration creates", added: one("create table u (c int);\ncreate index u_c on u (c);\n")},
		{name: "a plain build of a table an earlier added migration creates", added: map[string]string{"0002_u.up.sql": "create table u (c int);\n", "0003_u_c.up.sql": "create index u_c on u (c);\n"}},
		{name: "a reindex of an index the migration builds on a table it creates, with no waiver", added: one("create table u (c int);\ncreate index u_c on u (c);\nreindex index u_c;\n"),
			refused: []string{added + " runs reindex index u_c: ", definitionsRoute}},
		{name: "a waived reindex of an index the migration builds on a table it creates", added: one("create table u (c int);\ncreate index u_c on u (c);\n" + addedWaiver + "reindex index u_c;\n")},
		{name: "a reindex table of a table the migration creates, with no waiver", added: one("create table u (c int);\nreindex table u;\n"),
			refused: []string{added + " runs reindex table on u, a table the change creates that holds no row: ", definitionsRoute}},
		{name: "a waived reindex table of a table the migration creates", added: one("create table u (c int);\n" + addedWaiver + "reindex table u;\n")},
		{name: "a waived reindex of an index the migration builds and renames", added: one("create table u (c int);\ncreate index u_c on u (c);\nalter index u_c rename to u_c2;\n" + addedWaiver + "reindex index u_c2;\n")},
		{name: "a waived reindex after a swap of index names", added: one("create table u (c int);\ncreate index u_c on u (c);\nalter index u_c rename to u_old;\nalter index t_k_idx rename to u_c;\n" + addedWaiver + "reindex index u_c;\n"),
			refused: []string{added + " runs reindex index u_c of t, a relation of its base", reindexBuildRoute}},
		{name: "an attach of a table the change creates to a keyed partitioned table it creates, whose bound calls public.fill_t(), with no waiver",
			added:   one("create table pk (id int primary key) partition by list (id);\ncreate table q (id int not null);\nalter table pk attach partition q for values in (public.fill_t());\n"),
			refused: []string{added + " attaches to pk the partition q: ", definitionsRoute}},
		{name: "the fill_t attach under the waiver", added: one("create table pk (id int primary key) partition by list (id);\ncreate table q (id int not null);\n" + addedWaiver + "alter table pk attach partition q for values in (public.fill_t());\n")},
		{name: "a plain attach of a table the change creates to a partitioned table it creates, with no waiver", added: one("create table pc (id int) partition by list (id);\ncreate table q (id int);\nalter table pc attach partition q for values in (1);\n"),
			refused: []string{added + " attaches to pc the partition q: ", definitionsRoute}},
		{name: "the plain attach under the waiver", added: one("create table pc (id int) partition by list (id);\ncreate table q (id int);\n" + addedWaiver + "alter table pc attach partition q for values in (1);\n")},
		{name: "a partition of a partitioned table the change creates, with no waiver", added: one("create table pc (id int) partition by list (id);\ncreate table pc1 partition of pc for values in (1);\n"),
			refused: []string{added + " creates pc1 as a partition of pc: ", definitionsRoute}},
		{name: "the partition under the waiver", added: one("create table pc (id int) partition by list (id);\n" + addedWaiver + "create table pc1 partition of pc for values in (1);\n")},
		{name: "a partition of a table of the base whose bound is a typed constant, with no waiver", added: one("create table q partition of p for values in ('3'::int);\n"),
			refused: []string{added + " creates q as a partition of p: ", definitionsRoute}},
		{name: "the base table's partition under the waiver", added: one(addedWaiver + "create table q partition of p for values in ('3'::int);\n")},
	})
}

// Over the seeded base of TestAddedMigrationsHoldEachFormToTheRule (holdEachFormBase), each form
// the guard refuses at any size is refused, the guard naming its fix, waiver or not: a statement
// the reader does not classify, an attribute change of a composite type, a rename or schema move of
// a function, a rename of a schema, DDL in a do body, a function's body or an execute, an execute
// of anything but a format template of the plain shape, a template's placeholder for a whole
// constraint or for an on conflict table, bare or as public.%I of a table keyed on the conflict's
// column, a template's lock table of a bare %I, a backslash before a quote in a body, a temporary
// relation, a relation, schema or function of another schema, a change of search_path or
// standard_conforming_strings, a definition under a pg_catalog name, an operator and a cast, and a
// domain whose check calls or applies a function of public. A template's lock table of public.%I
// passes. A do body that computes a check's bound from t's rows passes with its entry on the list,
// by version and the checksum of its text, which lifts only the refusal of its body's DDL and
// stands as its waiver; a %I in its template, a plain build of t at top level, a '…' body, a call,
// a typed constant or a using in its format call and an exception block are refused under it, and
// so is a plain build on a partition its body makes of a base table. A stored expression that
// depends on a function outside pg_catalog, directly, through an operator or by an unqualified
// name, needs the waiver, on only too, and so does a default that calls a function an earlier
// migration defines stable, which no rewrite shows. Over a base that holds public.ib_source,
// public.ib_marker, public.hid(public.ib_source), public.ib_a and public.ib_b, a template's unknown
// final %I in dotted field notation, s.%I or (s).%I, is refused before public.hid writes its row
// into public.ib_marker, its version unrecorded, and a template that joins public.ib_a and
// public.ib_b using (%I) passes.
func TestAddedMigrationsHoldEachBodyAndFunctionFormToTheRule(t *testing.T) {
	t.Parallel()
	base := holdEachFormBase(t)
	calleeBase := newFixtureBase(t, craftedSet(map[string]string{"0001_ib.up.sql": guardCalleeFixture + ";\ncreate table ib_a (id int);\ncreate table ib_b (id int);\n"}), nil)
	const boundText = "do $$ declare b bigint; begin select count(*) into b from t; execute format('alter table t add constraint k check (c between 0 and %s)', b); end $$;\n"
	const earlierBoundText = "do $$ declare b bigint; begin select count(*) + 1 into b from t; execute format('alter table t add constraint k check (c between 0 and %s)', b); end $$;\n"
	const namedBoundText = "do $$ declare b bigint; begin select count(*) into b from t; execute format('alter table %I add constraint k check (c between 0 and %s)', 't', b); end $$;\n"
	const boundAndBuildText = boundText + "create index t_c on t (c);\n"
	const uniqueBoundText = "do $$ declare b bigint; begin select count(*) into b from t; execute format('alter table t add constraint k check (c between 0 and %s)', b); alter table t add constraint u unique (c); end $$;\n"
	const quotedBoundText = "do 'declare b bigint; begin select count(*) into b from t; execute format(''alter table t add constraint k check (c between 0 and %s)'', b); end';\n"
	const callArgumentText = "do $$ begin execute format('alter table t add constraint k check (c <> %L)', public.fill_t()); end $$;\n"
	const variableArgumentText = "do $$ declare v integer := public.fill_t(); begin execute format('alter table t add constraint k check (c <> %L)', v); end $$;\n"
	const usingText = "do $$ begin execute format('alter table t add constraint k check (c > 0)') using public.fill_t(); end $$;\n"
	const typedArgumentText = "do $$ begin execute format('alter table t add constraint k check (c <> %L)', public.d '1'); end $$;\n"
	const handledText = "do $$ begin begin alter table t add constraint k check (c > 0); exception when others then null; end; end $$;\n"
	const partitionText = "do $$ declare n bigint; begin select coalesce(max(id), 0) + 1 into n from p; execute format('create table p_next partition of p for values in (%s)', n); end $$;\ncreate index p_next_id on p_next (id);\n"
	const checkFunction = "create function ib_k() returns int language plpgsql as $f$ begin alter table t add constraint j check (c > 0); return 1; end $f$;\n"
	const checkCall = "select ib_k();\n"
	boundEntry := func(text string) pgmigrate.AdmittedTexts {
		return pgmigrate.AdmittedTexts{{Version: 2, Checksum: tokenChecksum(t, text), Reason: "k bounds c by the count of t's rows, which only a body can read"}}
	}
	at := "migration " + added + ": "
	withIbF := func(text string) map[string]string {
		return map[string]string{"0002_f.up.sql": "create function ib_f() returns int language plpgsql as $f$ begin create index t_f on t (c); return 1; end $f$;\n", "0003_call.up.sql": text}
	}
	const immFunction = "create function imm(integer) returns integer language sql immutable as $f$ select $1 $f$;\n"
	requireAddedRows(t, base, []addedRow{
		{name: "a composite type's attribute change", added: one("alter type ib_comp add attribute b int;\n"), refused: []string{at, anySize}},
		{name: "a waived composite type's attribute change", added: one(addedWaiver + "alter type ib_comp add attribute b int;\n"), refused: []string{at, anySize}},
		{name: "a composite type's attribute's type change", added: one("alter type ib_comp alter attribute b type bigint;\n"), refused: []string{at, anySize}},
		{name: "a statement the reader does not know", added: one("refresh materialized view m;\n"), refused: []string{at, anySize}},
		{name: "an event trigger", added: one("create event trigger ib_et on ddl_command_start execute function ib_trigger();\n"), refused: []string{at, anySize}},
		{name: "a waived statement the reader does not know", added: one(addedWaiver + "refresh materialized view m;\n"), refused: []string{at, anySize}},
		{name: "a function's rename", added: one("alter function ib_owner(integer) rename to ib_safe;\n"), refused: []string{at, anySize}},
		{name: "a function's schema move", added: one("alter function ib_owner(integer) set schema ib2;\n"), refused: []string{at, anySize}},
		{name: "a schema's rename", added: one("alter schema ib rename to ib2;\n"), refused: []string{at, anySize}},
		{name: "a template's build of the table its %I names", added: one("do $$ begin execute format('create index t_c on %I (c)', 't'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's alter of the kind its %I names", added: one("do $$ begin execute format('alter %I t_c set tablespace pg_default', 'index'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's whole constraint", added: one("do $$ begin execute format('alter table t add constraint t_k %s', 'unique (k)'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's %s of a text variable for a whole constraint before not valid",
			added:   one("do $$ declare v text := 'check (c = 0), add constraint j unique (k), add constraint m check (true)'; begin execute format('alter table t add constraint t_k %s not valid', v); end $$;\n"),
			refused: []string{at, anySize}},
		{name: "a waived template's whole constraint on a table the change creates", added: one("create table u (c int);\n" + addedWaiver + "do $$ begin execute format('alter table u add constraint u_k %I', 'x'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a function's template of a whole constraint", added: one("create function ib_k() returns void language plpgsql as $f$ begin execute format('alter table t add constraint t_k %s', 'check (c > 0)'); end $f$;\n"), refused: []string{at, anySize}},
		{name: "a template's volatile default", added: one("do $$ begin execute format('alter table t add column u uuid default %s', 'gen_random_uuid()'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's new table name", added: one("do $$ begin execute format('alter table t rename to %I', 't2'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's %L inside a string literal", added: one("do $$ declare v text := '), add constraint j unique (k) --'; begin execute format('alter table t add constraint t_c check (c = '' %L '')', v); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's %I inside a comment", added: one("do $$ begin execute format('create table u (c int) -- %I', 'x'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a raise's format of a %s that is no integer", added: one("do $$ declare v text := 'x'; begin raise notice '%', format('select %s from %I where c = ''%L''', v, 't', v); end $$;\n")},
		{name: "a template's check of a text variable", added: one("do $$ declare v text := '1'; begin execute format('alter table t add constraint t_c check (c = %s)', v); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's ' right after a %L", added: one(`do $$ declare v text := 'a\b'; begin execute format('alter table t add constraint t_c check (c = %L''\'' ), add constraint j unique (k) --'')', v); end $$;` + "\n"), refused: []string{at, anySize}},
		{name: "a template's -%s of an integer before a %L that starts a new line", added: one("do $$ declare h integer := -1; v text := E'x\\n0), add constraint j unique (k) --'; begin execute format('alter table t add constraint t_c check (c = -%s), add constraint t_m check (c = %L) not valid', h, v); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's %-s of a text variable", added: one("do $$ declare v text := 'true), add constraint j unique (k'; begin execute format('alter table t add constraint t_c check (%-s)', v); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template with a comment", added: one("do $$ begin execute format('create index t_c on %I (c) /* a */', 't'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template with a quote", added: one("do $$ begin execute format('alter table %I add constraint t_q check (c <> ''x'')', 't'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template of an int4 variable", added: one("do $$ declare h int4 := 1; begin execute format('alter table t add constraint t_c check (c > %s)', h); end $$;\n"), refused: []string{at, anySize}},
		{name: "a positional placeholder", added: one("do $$ begin execute format('create index t_n on %1$I (c)', 't'); end $$;\n"), refused: []string{at, anySize}},
		{name: "an escaped literal", added: one("do $$ begin execute E'\\x63reate index t_n on t (c)'; end $$;\n"), refused: []string{at, anySize}},
		{name: "a do block a template writes", added: one("do $$ begin execute format('do %L', 'begin create index t_n on t (c); end'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template that is the whole statement", added: one("do $$ begin execute format('%s', 'create index t_c on t (c)'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template whose placeholder makes a build unique", added: one("do $$ begin execute format('create %s index t_c on t (c)', 'unique'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template whose placeholder picks a reindex's kind", added: one("do $$ begin execute format('reindex %s t', 'table'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a function that executes SQL that is not a literal", added: one("create function f() returns void language plpgsql as $f$ declare q text; begin q := 'select 1'; execute q; end $f$;\n"), refused: []string{at, anySize}},
		{name: "an execute of a string literal", added: one("do $$ begin execute 'select 1'; end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's placeholder for an on conflict table", added: one("do $$ begin execute format('insert into %I (k) values (1) on conflict (k) do nothing', 't'); end $$;\n"), refused: []string{at, anySize}},
		{name: "a template's placeholder for an on conflict table written as public.%I, t keyed on k", added: map[string]string{
			"0002_key.up.sql":      addedWaiver + "alter table t add constraint t_k unique (k);\n",
			"0003_conflict.up.sql": "do $$ begin execute format('insert into public.%I (k) values (1) on conflict (k) do nothing', 't'); end $$;\n"},
			refused: []string{"migration 0003_conflict.up.sql: ", guardConflictTable, anySize}},
		{name: "a template's lock table of a bare %I", added: one("do $$ begin execute format('lock table %I in access share mode', 't'); end $$;\n"), refused: []string{at, guardUnconfinedLock, anySize}},
		{name: "a template's lock table of public.%I", added: one("do $$ begin execute format('lock table public.%I in access share mode', 't'); end $$;\n")},
		{name: "a do block of a quoted body", added: one("do 'begin create index t_n on t (c); end';\n"), refused: []string{at, anySize}},
		{name: "a waived plain unique build in a do body", added: one(addedWaiver + "do $$ begin create unique index t_k on t (k); end $$;\n"), refused: []string{at, anySize}},
		{name: "a waived cluster in a do body", added: one(addedWaiver + "do $$ begin cluster t using t_k_idx; end $$;\n"), refused: []string{at, anySize}},
		{name: "a function whose body builds an index of a base table", added: one("create function ib_b() returns void language plpgsql as $f$ begin create index t_c on t (c); end $f$;\n"), refused: []string{at, anySize}},
		{name: "a template's %s call of an added function", added: withIbF("do $$ begin execute format('select %s', 'ib_f()'); end $$;\n"), count: 2,
			refused: []string{"migration 0002_f.up.sql: ", "migration 0003_call.up.sql: ", anySize}},
		{name: "a for loop over a template's %s call", added: withIbF("do $$ declare r record; begin for r in execute format('select %s', 'ib_f()') loop end loop; end $$;\n"), count: 2,
			refused: []string{"migration 0003_call.up.sql: ", anySize}},
		{name: "a do body's plain string that holds a backslash before a doubled quote", added: one(`do $$ begin perform 'x\'''; end $$;` + "\n"), refused: []string{at, anySize}},
		{name: "a function body's backslash before a quote", added: one(`create function ib_bq() returns void language plpgsql as $f$ begin perform 'a\'' ; alter table t add constraint j unique (k); --'; end $f$;` + "\n"), refused: []string{at, anySize}},
		{name: "a procedure body's backslash before a quote", added: one(`create procedure ib_bp() language plpgsql as $p$ begin perform 'a\'' ; alter table t add constraint j unique (k); --'; end $p$;` + "\n"), refused: []string{at, anySize}},
		{name: "a do body's escape string and a plain string of doubled backslashes", added: one(`do $$ begin perform E'a\'b', substring('v12' from '(\\d+)'); end $$;` + "\n")},
		{name: "a temporary table", added: one("create temporary table ib_tmp (c int);\n"), refused: []string{at, anySize}},
		{name: "a table of another schema", added: one("create table ib_s.x (c int);\n"), refused: []string{at, anySize}},
		{name: "a drop of a table of another schema", added: one("drop table if exists s.t;\n"), refused: []string{at, anySize}},
		{name: "a schema", added: one("create schema ib_s;\n"), refused: []string{at, anySize}},
		{name: "a function of another schema", added: one("create function ib_s.f() returns int language sql as $f$ select 1 $f$;\n"), refused: []string{at, anySize}},
		{name: "a set local of search_path", added: one("set local search_path = public, pg_temp;\n"), refused: []string{at, anySize}},
		{name: "a set_config of search_path", added: one("select set_config('search_path', 's, public', true);\n"), refused: []string{at, anySize}},
		{name: "a do body's set_config of standard_conforming_strings", added: one("do $$ begin perform set_config('standard_conforming_strings', 'off', true); end $$;\n"), refused: []string{at, anySize}},
		{name: "an alter role of search_path", added: one("alter role current_user set search_path = s, public;\n"), refused: []string{at, anySize}},
		{name: "a function's own set of standard_conforming_strings", added: one("create function ib_scs() returns int language sql set standard_conforming_strings = off as $f$ select 1 $f$;\n"), refused: []string{at, anySize}},
		{name: "a function under a pg_catalog function's name", added: one("create function public.format(text, integer) returns text language sql immutable as $f$ select 'x' $f$;\n"), refused: []string{at, anySize}},
		{name: "a temporary domain under a pg_catalog type's name", added: one("create domain pg_temp.text as pg_catalog.text check (value is distinct from 'x');\n"), refused: []string{at, anySize}},

		{name: "a do body's bound computed from rows, with no entry", added: one(boundText), refused: []string{at, anySize}},
		{name: "the same with the entry of an earlier text of its version", added: one(boundText), admitted: boundEntry(earlierBoundText), refused: []string{at, anySize}},
		{name: "the same with an entry of another version", added: one(boundText), admitted: pgmigrate.AdmittedTexts{{Version: 3, Checksum: tokenChecksum(t, boundText), Reason: "x"}}, refused: []string{at, anySize}},
		{name: "the same with its entry", added: one(boundText), admitted: boundEntry(boundText)},
		{name: "the same with its entry and the template's table written as %I", added: one(namedBoundText), admitted: boundEntry(namedBoundText), refused: []string{at, anySize}},
		{name: "the same with its entry and a plain build of t at top level", added: one(boundAndBuildText), admitted: boundEntry(boundAndBuildText), refused: []string{added + " runs create index t_c on t,", markedBuildRoute}},
		{name: "the same with its entry and a unique constraint of t in the body, the entry standing as its waiver", added: one(uniqueBoundText), admitted: boundEntry(uniqueBoundText)},
		{name: "a plain build of a partition a listed do body creates", added: one(partitionText), admitted: boundEntry(partitionText),
			refused: []string{added + " runs create index p_next_id on p_next,", markedBuildRoute}},
		{name: "a do body's bound written in a '…' literal, with its entry", added: one(quotedBoundText), admitted: boundEntry(quotedBoundText), refused: []string{at, anySize}},
		{name: "a template whose %L is a function call, with its entry", added: one(callArgumentText), admitted: boundEntry(callArgumentText), refused: []string{at, anySize}},
		{name: "the same with the call's value in a variable, with its entry", added: one(variableArgumentText), admitted: boundEntry(variableArgumentText)},
		{name: "a template's execute with a using, with its entry", added: one(usingText), admitted: boundEntry(usingText), refused: []string{at, anySize}},
		{name: "a template whose %L is a typed constant, with its entry", added: one(typedArgumentText), admitted: boundEntry(typedArgumentText), refused: []string{at, anySize}},
		{name: "a body's DDL in a block with an exception clause, with its entry", added: one(handledText), admitted: boundEntry(handledText), refused: []string{at, anySize}},
		{name: "an index on a table the change creates whose expression calls public.imm, which an earlier added migration defines, with no waiver", added: map[string]string{
			"0002_imm.up.sql": immFunction, "0003_w.up.sql": "create table w (c int);\ncreate index w_imm on w ((c + public.imm(0)));\n"},
			refused: []string{"0003_w.up.sql runs create index w_imm on w, after which index w_imm depends on function imm(integer)", functionRoute}},
		{name: "the imm index under the waiver", added: map[string]string{"0002_imm.up.sql": immFunction, "0003_w.up.sql": "create table w (c int);\n" + addedWaiver + "create index w_imm on w ((c + public.imm(0)));\n"}},
		{name: "an index on only a partitioned table the change creates whose expression calls public.imm, with no waiver", added: map[string]string{
			"0002_imm.up.sql": immFunction, "0003_pw.up.sql": "create table pw (c int) partition by list (c);\ncreate index pw_imm on only pw ((c + public.imm(0)));\n"},
			refused: []string{"0003_pw.up.sql runs create index pw_imm on only pw, after which index pw_imm depends on function imm(integer)", functionRoute}},
		{name: "the on only imm index under the waiver", added: map[string]string{"0002_imm.up.sql": immFunction, "0003_pw.up.sql": "create table pw (c int) partition by list (c);\n" + addedWaiver + "create index pw_imm on only pw ((c + public.imm(0)));\n"}},
		{name: "a domain whose check calls a function of public", added: one("create domain dk as integer check (public.fill_t() is not null);\n"), refused: []string{at, anySize}},
		{name: "a domain whose check applies an operator of public", added: one("create domain dk as integer check (value operator(public.===) 0);\n"), refused: []string{at, "applies the operator public.===", anySize}},
		{name: "a domain whose check calls pg_catalog's", added: one("create domain dk as text check (lower(value) = value);\n")},
		{name: "an operator", added: one("create operator public.=== (leftarg = integer, rightarg = integer, function = public.ib_eq);\n"), refused: []string{at, anySize}},
		{name: "a waived cast", added: one(addedWaiver + "create cast (integer as ib_c) with function ib_to_c(integer);\n"), refused: []string{at, anySize}},
		{name: "a default that calls a function an earlier added migration defines stable", added: map[string]string{
			"0002_g.up.sql": "create function g() returns int language sql stable as $f$ select 1 $f$;\n",
			"0003_z.up.sql": "alter table t add column z int default public.g();\n"},
			refused: []string{"0003_z.up.sql runs", "depends on function g()", functionRoute}},
		{name: "a listed function's body DDL and a listed call of the function", added: map[string]string{"0002_k.up.sql": checkFunction, "0003_call.up.sql": checkCall},
			admitted: pgmigrate.AdmittedTexts{{Version: 2, Checksum: tokenChecksum(t, checkFunction), Reason: "x"}, {Version: 3, Checksum: tokenChecksum(t, checkCall), Reason: "x"}}, count: 2,
			refused: []string{"migration 0002_k.up.sql: ", "migration 0003_call.up.sql: ", anySize}},
	})
	requireAddedRows(t, calleeBase, []addedRow{
		{name: "a template that joins public.ib_a and public.ib_b using (%I)", added: one("do $$ begin execute format('select a.id from public.ib_a a join public.ib_b b using (%I)', 'id'); end $$;\n")},
	})
	for _, row := range []addedRow{
		{name: "a template's s.%I, which public.hid(public.ib_source) would answer", added: one("do $$ begin execute format('select s.%I from public.ib_source s', 'hid'); end $$;\n"),
			refused: []string{at, guardPossibleCallee, anySize}},
		{name: "a template's (s).%I, which public.hid(public.ib_source) would answer", added: one("do $$ begin execute format('select (s).%I from public.ib_source s', 'hid'); end $$;\n"),
			refused: []string{at, guardPossibleCallee, anySize}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := requireAddedRow(t, calleeBase, row)
			var called bool
			if err := store.Pool.QueryRow(t.Context(), "select exists (select from public.ib_marker where called = 'public.hid')").Scan(&called); err != nil {
				t.Fatal(err)
			}
			if called {
				t.Error("public.hid ran: public.ib_marker holds its row")
			}
			if slices.Contains(recordedVersions(t, store), 2) {
				t.Error("the run recorded version 2, which the guard refused")
			}
		})
	}
}

// The forward migration of the revert of 20261221081302 that store/README.md names, the three
// text_trees down files in its order, passes by the checksum of its tokens on the list of landed
// texts, under a version of its own, its unreadable execute and its body's DDL included, and so
// does the same text with a comment changed: over a base whose text_trees is not partitioned it
// changes nothing. With no list, under an entry that is no landed text's, or with a statement
// changed, the guard refuses it at any size.
func TestAddedMigrationsAdmitTheRevertByItsChecksum(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_text_trees.up.sql": "create table text_trees (sum bytea not null, mode smallint not null, version integer not null, tree bytea not null);\n"}), nil)
	var revert strings.Builder
	for _, version := range []string{"20261221081302_text_trees_partitioned", "20261221081301_text_trees_legacy_validate", "20261221081300_text_trees_legacy_check"} {
		text, err := migrationFiles.ReadFile("migrations/" + version + ".down.sql")
		if err != nil {
			t.Fatalf("read the down file: %v", err)
		}
		revert.Write(text)
	}
	const revertName = "29991231000000_text_trees_unpartitioned.up.sql"
	revertList := pgmigrate.AdmittedTexts{{Checksum: tokenChecksum(t, revert.String()), Reason: "the revert's forward migration", Landed: true}}
	revertComment := strings.Replace(revert.String(), "-- Rollback of 20261221081302", "-- The rollback of 20261221081302", 1)
	revertChanged := strings.Replace(revert.String(), "drop table public.text_trees;", "drop table if exists public.text_trees;", 1)
	if revertComment == revert.String() || revertChanged == revert.String() {
		t.Fatalf("the down files no longer hold the comment or the statement the rows change")
	}
	refused := []string{"migration " + revertName + ": ", anySize}
	requireAddedRows(t, base, []addedRow{
		{name: "the revert's forward migration on the list of landed texts", added: map[string]string{revertName: revert.String()}, admitted: revertList},
		{name: "the same with no list of landed texts", added: map[string]string{revertName: revert.String()}, admitted: pgmigrate.AdmittedTexts{}, count: -1, refused: refused},
		{name: "the same with a comment changed", added: map[string]string{revertName: revertComment}, admitted: revertList},
		{name: "the same with a statement changed", added: map[string]string{revertName: revertChanged}, admitted: revertList, count: -1, refused: refused},
		{name: "the same under an entry that is no landed text's", added: map[string]string{revertName: revert.String()},
			admitted: pgmigrate.AdmittedTexts{{Checksum: tokenChecksum(t, revert.String()), Reason: "the revert's forward migration"}}, count: -1, refused: refused},
	})
}

// A reindex index passes under the waiver where PostgreSQL resolves its name to an index of a
// table the change creates and that holds no row, by the name PostgreSQL gave an unnamed build
// too. A build on a table the change creates under the name a base constraint's index was renamed
// to does not apply, since PostgreSQL holds a relation of that name; against a base without the
// rename, it passes.
func TestAddedMigrationsResolveAReindexedIndexByItsName(t *testing.T) {
	t.Parallel()
	const things = "create table things (c int primary key);\ncreate index things_c on things (c);\nalter index things_c rename to things_c2;\ncreate index things_d on things (c);\n"
	plain := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": things}), nil)
	withRename := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": things, "0002_k.up.sql": "alter table things add constraint things_c_k unique (c);\nalter table things rename constraint things_c_k to things_c_uniq;\n"}), nil)
	withoutRename := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": things, "0002_k.up.sql": "alter table things add constraint things_c_k unique (c);\n"}), nil)
	ownIndex := map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index things_c_uniq on u (c);\n" + addedWaiver + "reindex index things_c_uniq;\n"}
	t.Run("the plain base", func(t *testing.T) {
		requireAddedRows(t, plain, []addedRow{
			{name: "a reindex of an unnamed build's index by the name PostgreSQL gives it", added: map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index on u (c);\n" + addedWaiver + "reindex index u_c_idx;\n"}},
			{name: "a reindex of the index built by name", added: map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index u_c_idx on u (c);\n" + addedWaiver + "reindex index u_c_idx;\n"}},
		})
	})
	t.Run("the base that renames a constraint", func(t *testing.T) {
		requireAddedRows(t, withRename, []addedRow{
			{name: "a build under the name a base constraint's index was renamed to", added: ownIndex, refused: []string{"0003_u.up.sql does not apply", `relation "things_c_uniq" already exists`}},
		})
	})
	t.Run("the base that does not", func(t *testing.T) {
		requireAddedRows(t, withoutRename, []addedRow{{name: "the same against a base without the rename", added: ownIndex}})
	})
}

// A call of a function or procedure is judged by the body PostgreSQL holds or an earlier
// migration of the run defines: a body that runs a statement other than a data statement is
// refused at any size, a redefinition before the call passes, and one after the call, or after it
// in the calling migration, leaves the call refused. A call of pg_catalog's function passes. The
// base's function and procedure that run DDL are landed texts its list admits.
func TestAddedMigrationsFollowACallOfAnEarlierFunction(t *testing.T) {
	t.Parallel()
	const builds = "create function ib_g() returns void language plpgsql as $f$ begin create index t_c on t (c); end $f$;\n"
	const procedure = "create procedure ib_q() language plpgsql as $p$ begin create index t_q on t (c); end $p$;\n"
	const buildsNothing = "create or replace function ib_g() returns void language plpgsql as $f$ begin perform 1; end $f$;\n"
	base := newFixtureBase(t, craftedSet(map[string]string{"0010_t.up.sql": "create table t (c int);\n", "0020_f.up.sql": builds, "0025_p.up.sql": procedure}),
		pgmigrate.AdmittedTexts{{Checksum: tokenChecksum(t, builds), Reason: "the fixture's landed function", Landed: true}, {Checksum: tokenChecksum(t, procedure), Reason: "the fixture's landed procedure", Landed: true}})
	calls := []string{"migration 0040_call.up.sql: a call of ib_g", fixCalledBody}
	requireAddedRows(t, base, []addedRow{
		{name: "a call of an earlier function", added: map[string]string{"0040_call.up.sql": "select ib_g();\n"}, refused: calls},
		{name: "a redefinition before the call", added: map[string]string{"0030_f.up.sql": buildsNothing, "0040_call.up.sql": "select ib_g();\n"}},
		{name: "a redefinition after the call", added: map[string]string{"0040_call.up.sql": "select ib_g();\n", "0050_f.up.sql": buildsNothing}, refused: calls},
		{name: "a redefinition in the calling migration", added: map[string]string{"0040_call.up.sql": "select ib_g();\n" + buildsNothing}, refused: calls},
		{name: "a call of a function no migration defines", added: map[string]string{"0040_call.up.sql": "select now();\n"}},
		{name: "a call of an earlier procedure", added: map[string]string{"0045_call.up.sql": "call ib_q();\n"}, refused: []string{"migration 0045_call.up.sql: a call of ib_q", fixCalledBody}},
	})
}

// PostgreSQL holds the relations a base's migrations leave, by their oids: a table the change
// creates under the old name of a table the base renamed, or the name of one it dropped, takes a
// plain build, while the new name stays the base's, and so does a table that a base do body drops
// only in a branch that never ran or a base function drops in a body nothing called. The base's
// text, whose do and function bodies run DDL, is a landed text its list admits.
func TestAddedMigrationsReadTheBasesRelationsFromTheCatalog(t *testing.T) {
	t.Parallel()
	const landed = "create table ib_old (c int);\nalter table ib_old rename to ib_new;\ncreate table ib_gone (c int);\ndrop table ib_gone;\n" +
		"create table ib_branch (c int);\ndo $$ begin if false then drop table public.ib_branch; end if; end $$;\n" +
		"create table ib_body (c int);\ncreate function ib_drop() returns void language sql as $f$ drop table ib_body $f$;\n"
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": landed}), pgmigrate.AdmittedTexts{{Checksum: tokenChecksum(t, landed), Reason: "the fixture's landed text", Landed: true}})
	requireAddedRows(t, base, []addedRow{
		{name: "a table the change creates under the old name of a table the base renamed", added: one("create table ib_old (c int);\ncreate index ib_old_c on ib_old (c);\n")},
		{name: "a table the change creates under the name of a table the base dropped", added: one("create table ib_gone (c int);\ncreate index ib_gone_c on ib_gone (c);\n")},
		{name: "the new name of a table the base renamed", added: one("create index ib_new_c on ib_new (c);\n"), refused: []string{added + " runs create index ib_new_c on ib_new,", markedBuildRoute}},
		{name: "a table a base do body drops only in a branch that never ran", added: one("create index ib_branch_c on ib_branch (c);\n"), refused: []string{added + " runs create index ib_branch_c on ib_branch,", markedBuildRoute}},
		{name: "a table a base function's body drops", added: one("create index ib_body_c on ib_body (c);\n"), refused: []string{added + " runs create index ib_body_c on ib_body,", markedBuildRoute}},
	})
}

// A table the change creates counts as the base's, so a plain build on it is refused with a marked
// build as its route, once it holds a row at the statement, whichever statement wrote it, through
// its parent or a partition too; once a statement whose written target resolves to it read a
// relation that counts as the base's, though it wrote no row; once it is a partition of a relation
// of the base, a create table if not exists of one included; and once the change attaches a table
// of the base to it or makes one its inheritance child, a later detach included. A plain build
// passes on a partitioned or inheritance parent whose empty children the change creates, and on a
// table the change fills from an empty table it creates. Each attach and partition of stands under
// the waiver, which each needs. An attach or a partition of that makes a partition tree deeper than
// one level is refused at any size, in either order, and against the base's own tree; an attach to
// the base's root passes.
func TestAddedMigrationsCountACreatedTableAsTheBasesOnceItHoldsOrReadsTheBases(t *testing.T) {
	t.Parallel()
	const landed = "create table l (c int);\ncreate table lm (c int not null) partition by list (c);\ncreate table lm1 partition of lm for values in (1, 2);\n" +
		"create table lp (c int not null, d int not null) partition by list (c);\ncreate table lq (c int not null, d int not null) partition by list (d);\nalter table lp attach partition lq for values in (1, 2);\ncreate table lq1 partition of lq for values in (1, 2);\n"
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_l.up.sql": landed}), pgmigrate.AdmittedTexts{{Checksum: tokenChecksum(t, landed), Reason: "the fixture's two-level tree", Landed: true}})
	at := "migration " + added + ": "
	requireAddedRows(t, base, []addedRow{
		{name: "a base table attached to a partitioned table the change creates", added: one("create table p (c int) partition by list (c);\n" + addedWaiver + "alter table p attach partition l for values in (1, null);\ncreate index p_c on p (c);\n"),
			refused: []string{added + " runs create index p_c on p, a relation of its base", markedBuildRoute}},
		{name: "a base table made the child of a table the change creates", added: one("create table ip (c int);\nalter table l inherit ip;\ncreate index ip_c on ip (c);\n"),
			refused: []string{added + " runs create index ip_c on ip,", markedBuildRoute}},
		{name: "a detach at top level before a build on the parent", added: one("create table p (c int) partition by list (c);\n" + addedWaiver + "alter table p attach partition l for values in (1, null);\nalter table p detach partition l;\ncreate index on p (c);\n"),
			refused: []string{added + " runs create index on p, a relation of its base", markedBuildRoute}},
		{name: "a create table if not exists of a partition of a base table, then a plain build on it", added: one(addedWaiver + "create table if not exists lm1 partition of lm for values in (1);\ncreate index lm1_c on lm1 (c);\n"),
			refused: []string{added + " runs create index lm1_c on lm1,", markedBuildRoute}},
		{name: "a plain create of a partition of a base table, then a plain build on it", added: one(addedWaiver + "create table lm2 partition of lm for values in (3);\ncreate index lm2_c on lm2 (c);\n"),
			refused: []string{added + " runs create index lm2_c on lm2,", markedBuildRoute}},
		{name: "a create table as of a base table, then a plain build on it", added: one("create table t2 as select * from l;\ncreate index t2_c on t2 (c);\n"), refused: []string{added + " runs create index t2_c on t2,", markedBuildRoute}},
		{name: "a select into from a base table, then a plain build on it", added: one("select * into t2 from l;\ncreate index t2_c on t2 (c);\n"), refused: []string{added + " runs create index t2_c on t2,", markedBuildRoute}},
		{name: "an insert of a base table's rows, then a plain build", added: one("create table t2 (c int);\ninsert into t2 select c from l;\ncreate index t2_c on t2 (c);\n"), refused: []string{added + " runs create index t2_c on t2,", markedBuildRoute}},
		{name: "an update of an empty table from a base table, then a plain build", added: one("create table t2 (c int);\nupdate t2 set c = l.c from l;\ncreate index t2_c on t2 (c);\n")},
		{name: "an insert of a base table's rows into an attached partition, then a plain build on its parent", added: one("create table p (c int) partition by list (c);\ncreate table q (c int);\n" + addedWaiver + "alter table p attach partition q for values in (1);\ninsert into q select c from l where c = 1;\ncreate index p_c on p (c);\n"),
			refused: []string{added + " runs create index p_c on p,", markedBuildRoute}},
		{name: "a constant row written through a partitioned parent the change creates, then a plain build on the parent", added: one("create table p (c int) partition by list (c);\n" + addedWaiver + "create table p1 partition of p for values in (1);\ninsert into p values (1);\ncreate index p_c on p (c);\n"),
			refused: []string{added + " runs create index p_c on p, a relation of its base", markedBuildRoute}},
		{name: "an insert of literal values, then a plain build", added: one("create table t2 (c int);\ninsert into t2 values (1), (2);\ncreate index t2_c on t2 (c);\n"), refused: []string{added + " runs create index t2_c on t2,", markedBuildRoute}},
		{name: "a plain build, then an insert of literal values", added: one("create table t2 (c int);\ncreate index t2_c on t2 (c);\ninsert into t2 values (1), (2);\n")},
		{name: "a partitioned table the change creates with a partition it creates", added: one("create table p (c int) partition by range (c);\n" + addedWaiver + "create table p0 partition of p for values from (0) to (10);\ncreate index p_c on p (c);\n")},
		{name: "a table the change creates attached to a partitioned table it creates", added: one("create table p (c int) partition by range (c);\ncreate table q (c int);\n" + addedWaiver + "alter table p attach partition q for values from (0) to (10);\ncreate index p_c on p (c);\n")},
		{name: "an inheritance parent the change creates with a child it creates", added: one("create table ip (c int);\ncreate table ic () inherits (ip);\ncreate index ip_c on ip (c);\n")},
		{name: "a create table as of a table the change creates, then a plain build on it", added: one("create table u (c int);\ncreate table t2 as select * from u;\ncreate index t2_c on t2 (c);\n")},
		{name: "an attach of a partition to a partition, the parent's attach first", added: one("create table pp (c int, d int) partition by list (c);\ncreate table pq (c int, d int) partition by list (d);\n" + addedWaiver + "alter table pp attach partition pq for values in (1);\ncreate table pr (c int, d int);\nalter table pq attach partition pr for values in (1);\n"),
			count: -1, refused: []string{at, fixNestedPartition}},
		{name: "an attach after an attach of an earlier added migration that builds a two-level tree", added: map[string]string{
			"0002_pq.up.sql": "create table pp (c int, d int) partition by list (c);\ncreate table pq (c int, d int) partition by list (d);\n" + addedWaiver + "alter table pp attach partition pq for values in (1);\n",
			"0003_pr.up.sql": "create table pr (c int, d int);\nalter table pq attach partition pr for values in (1);\n"},
			count: -1, refused: []string{"migration 0003_pr.up.sql: ", fixNestedPartition}},
		{name: "an attach of a partition to a partition, the partition's attach first", added: one("create table pq (c int, d int) partition by list (d);\ncreate table pr (c int, d int);\n" + addedWaiver + "alter table pq attach partition pr for values in (1);\ncreate table pp (c int, d int) partition by list (c);\nalter table pp attach partition pq for values in (1);\n"),
			count: -1, refused: []string{at, fixNestedPartition}},
		{name: "a partition of a partition, the parent first", added: one("create table pp (c int, d int) partition by list (c);\n" + addedWaiver + "create table pq partition of pp for values in (1) partition by list (d);\ncreate table pr partition of pq for values in (1);\n"),
			count: -1, refused: []string{at, fixNestedPartition}},
		{name: "a partition of a partition, the partition first", added: one("create table pq (c int, d int) partition by list (d);\n" + addedWaiver + "create table pr partition of pq for values in (1);\ncreate table pp (c int, d int) partition by list (c);\nalter table pp attach partition pq for values in (1);\n"),
			count: -1, refused: []string{at, fixNestedPartition}},
		{name: "an attach to a partition of the base", added: one("create table lr (c int not null, d int not null);\n" + addedWaiver + "alter table lq attach partition lr for values in (3);\n"), refused: []string{at, fixNestedPartition}},
		{name: "a partitioned table of the base attached as a partition", added: one("create table root (c int) partition by list (c);\n" + addedWaiver + "alter table root attach partition lm for values in (1);\n"), refused: []string{at, fixNestedPartition}},
		{name: "an attach to the base's root", added: one("create table lr (c int not null, d int not null);\n" + addedWaiver + "alter table lp attach partition lr for values in (3);\n")},
	})
}

// A statement of a function's, a procedure's or a do block's body other than a data statement is
// refused at any size with no waiver, on any table, whether or not anything calls the function and
// whether or not a branch runs it: one that builds an index, runs reindex or cluster, changes a
// table, takes a relation away from its name or its tree, drops a column or a constraint, adds an
// inheritance parent or a nullable column, grants on a table or makes a policy; so is a body of a
// language the reader does not read. A body of data statements passes, a trigger's lock of tables
// and a do body's lock in a loop among them.
func TestAddedMigrationsRefuseABodyThatRebuildsOrMovesARelation(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n"}), nil)
	const u = "create table u (c int);\n"
	at := "migration " + added + ": "
	requireAddedRows(t, base, []addedRow{
		{name: "a build of a table the change creates", added: one(u + "create function ib_u() returns void language plpgsql as $f$ begin create index u_c on u (c); end $f$;\n"), refused: []string{at, anySize}},
		{name: "a waived reindex", added: one(u + addedWaiver + "create procedure ib_r() language plpgsql as $p$ begin reindex table u; end $p$;\n"), refused: []string{at, anySize}},
		{name: "a cluster", added: one(u + "create function ib_c() returns void language sql as $f$ cluster u using u_c $f$;\n"), refused: []string{at, anySize}},
		{name: "a type change", added: one(u + "create function ib_y() returns void language plpgsql as $f$ begin alter table u alter column c type bigint; end $f$;\n"), refused: []string{at, anySize}},
		{name: "a volatile default", added: one(u + "create function ib_v() returns void language plpgsql as $f$ begin alter table u add column z uuid default gen_random_uuid(); end $f$;\n"), refused: []string{at, anySize}},
		{name: "a trigger function that builds", added: one(u + "create function ib_t() returns trigger language plpgsql as $f$ begin create index if not exists u_t on u (c); return new; end $f$;\n"), refused: []string{at, anySize}},
		{name: "a body of a language the reader does not read", added: one("create function ib_py() returns int language plpython3u as $py$ return 1 $py$;\n"), refused: []string{at, anySize}},
		{name: "a function's rename of a table", added: one(u + "create function ib_m() returns void language plpgsql as $f$ begin alter table u rename to u2; end $f$;\n"), refused: []string{at, anySize}},
		{name: "a function's drop of a table", added: one(u + "create function ib_d() returns void language sql as $f$ drop table u $f$;\n"), refused: []string{at, anySize}},
		{name: "a function's drop of an index", added: one(u + "create function ib_i() returns void language plpgsql as $f$ begin drop index if exists u_c; end $f$;\n"), refused: []string{at, anySize}},
		{name: "a function's detach of a partition", added: one("create function ib_dp() returns void language plpgsql as $f$ begin alter table p detach partition t; end $f$;\n"), refused: []string{at, anySize}},
		{name: "a function's inherit", added: one(u + "create function ib_in() returns void language plpgsql as $f$ begin alter table t inherit u; end $f$;\n"), refused: []string{at, anySize}},
		{name: "a function's nullable added column", added: one("create function ib_ok() returns void language plpgsql as $f$ begin update t set c = c; alter table t add column if not exists z int; end $f$;\n"), refused: []string{at, anySize}},
		{name: "a function's create table", added: one("create function ib_ct() returns void language plpgsql as $f$ begin create table ib_x (c int); end $f$;\n"), refused: []string{at, anySize}},
		{name: "a function's grant on a table", added: one("create function ib_gr() returns void language plpgsql as $f$ begin grant select on t to public; end $f$;\n"), refused: []string{at, anySize}},
		{name: "a function's policy", added: one("create function ib_po() returns void language plpgsql as $f$ begin create policy t_p on t using (true); end $f$;\n"), refused: []string{at, anySize}},
		{name: "a do body's renames in a branch that never runs, then a build on the name", added: one(u + "do $$ begin if false then alter table u rename to u_old; alter table t rename to u; end if; end $$;\ncreate index u_c on u (c);\n"), count: 2,
			refused: []string{at, anySize}},
		{name: "a do body's drop of a constraint", added: one("do $$ begin alter table t drop constraint if exists t_k; end $$;\n"), refused: []string{at, anySize}},
		{name: "a do body's alter table in a loop", added: one("do $$ begin for i in 1..2 loop alter table t add column if not exists z int; end loop; end $$;\n"), refused: []string{at, anySize}},
		{name: "a body of data statements", added: one("create function ib_ok() returns void language plpgsql as $f$ begin update t set c = c; insert into t values (1, 1); perform 1; truncate t; raise notice 'n'; end $f$;\n")},
		{name: "a trigger function that locks tables", added: one(u + "create function ib_lk() returns trigger language plpgsql as $f$ begin if tg_op = 'INSERT' then lock table t, u in row exclusive mode; end if; return new; end $f$;\n")},
		{name: "a function whose body locks t in row exclusive mode", added: one("create function ib_lock() returns void language plpgsql as $l$ begin lock table t in row exclusive mode; end $l$;\n")},
		{name: "a do body of data statements in a loop", added: one("do $$ begin update t set c = c; for i in 1..2 loop delete from t where c = i; end loop; end $$;\n")},
		{name: "a do body's lock in a loop, then a build of a table the change creates", added: one(u + "do $$ begin for i in 1..2 loop lock table u, t in share mode; end loop; end $$;\ncreate index u_c on u (c);\n")},
	})
}

// A migration the base holds is landed, not added, whatever it runs: a head that adds nothing to
// a base that holds a plain build of t is judged on nothing. The control adds the same migration
// to a base that lacks it, which is refused.
func TestAddedMigrationsJudgeNoLandedMigration(t *testing.T) {
	t.Parallel()
	const table, build = "create table t (c int);\n", "create index t_c on t (c);\n"
	t.Run("landed", func(t *testing.T) {
		requireAddedRows(t, newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": table, "0002_t_c.up.sql": build}), nil), []addedRow{{name: "the head adds nothing", added: map[string]string{}}})
	})
	t.Run("added", func(t *testing.T) {
		requireAddedRows(t, newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": table}), nil), []addedRow{
			{name: "control: the same migration added", added: map[string]string{"0002_t_c.up.sql": build}, refused: []string{"0002_t_c.up.sql runs create index t_c on t,", markedBuildRoute}},
		})
	})
}

// A stored expression needs the waiver wherever PostgreSQL ties it to a function outside
// pg_catalog, however the text writes the call: an index expression that applies public.imm(0)
// through operator(pg_catalog.+), on only too, a check and a column default written so, and an
// unqualified hash(c) that calls public.hash, which pg_catalog holds no function of. The same check
// written with <> is refused alike, and the operator(…) index passes under the waiver.
func TestAddedMigrationsReadAStoredExpressionsFunctionsFromTheCatalog(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n"}), nil)
	const functions = "create function imm(integer) returns integer language sql immutable as $f$ select $1 $f$;\n" +
		"create function fill_t() returns integer language sql as $f$ select 0 $f$;\n" +
		"create function hash(integer) returns integer language sql immutable as $f$ select $1 $f$;\n"
	const fn, name = "0002_functions.up.sql", "0003_added.up.sql"
	with := func(text string) map[string]string { return map[string]string{fn: functions, name: text} }
	requireAddedRows(t, base, []addedRow{
		{name: "control: the imm index with +", added: with("create table w (c int);\ncreate index w_imm on w ((c + public.imm(0)));\n"), refused: []string{name + " runs create index w_imm on w, after which index w_imm depends on function imm(integer)", functionRoute}},
		{name: "the imm index with operator(pg_catalog.+)", added: with("create table w (c int);\ncreate index w_imm on w ((c operator(pg_catalog.+) public.imm(0)));\n"), refused: []string{name + " runs create index w_imm on w, after which index w_imm depends on function imm(integer)", functionRoute}},
		{name: "the on only imm index with operator(pg_catalog.+)", added: with("create table pw (c int) partition by list (c);\ncreate index pw_imm on only pw ((c operator(pg_catalog.+) public.imm(0)));\n"), refused: []string{name + " runs create index pw_imm on only pw, after which index pw_imm depends on function imm(integer)", functionRoute}},
		{name: "a check of a base table with operator(pg_catalog.<>)", added: with("alter table t add constraint t_f check (c operator(pg_catalog.<>) public.fill_t());\n"), refused: []string{name + " runs", "constraint t_f on table t depends on function fill_t()", functionRoute}},
		{name: "control: the same check with <>", added: with("alter table t add constraint t_f check (c <> public.fill_t());\n"), refused: []string{name + " runs", "constraint t_f on table t depends on function fill_t()", functionRoute}},
		{name: "a base table's column default with operator(pg_catalog.+)", added: with("alter table t alter column c set default 0 operator(pg_catalog.+) public.fill_t();\n"), refused: []string{name + " runs", "depends on function fill_t()", functionRoute}},
		{name: "an unqualified call of public.hash in an index expression", added: with("create table w (c int);\ncreate index w_h on w ((hash(c)));\n"), refused: []string{name + " runs create index w_h on w, after which index w_h depends on function hash(integer)", functionRoute}},
		{name: "control: the operator(…) imm index under the waiver", added: with("create table w (c int);\n" + addedWaiver + "create index w_imm on w ((c operator(pg_catalog.+) public.imm(0)));\n")},
	})
}

// A column added with a domain type rewrites its table where PostgreSQL makes it a rewrite: the
// domain has a check, or a default that calls gen_random_uuid, on a base table and on a table the
// change fills from generate_series, so the waiver is asked for, and under it either passes. The
// column's own gen_random_uuid default is refused alike.
func TestAddedMigrationsAskTheWaiverOfADomainColumnsRewrite(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n"}), nil)
	const posint = "create domain posint as integer check (value > 0);\n"
	const uid = "create domain uid as uuid default gen_random_uuid();\n"
	const fillW = "create table w (c int);\ninsert into w select g from generate_series(1, 10) g;\n"
	requireAddedRows(t, base, []addedRow{
		{name: "a column of a domain with a check, on a base table", added: one(posint + "alter table t add column p posint;\n"), refused: []string{added + ` runs "alter table t add column p posint", after which PostgreSQL holds t in a new file`, waiverRoute}},
		{name: "a column of a domain whose default calls gen_random_uuid, on a base table", added: one(uid + "alter table t add column u uid;\n"), refused: []string{added + ` runs "alter table t add column u uid", after which PostgreSQL holds t in a new file`, waiverRoute}},
		{name: "the same on w, which the change fills from generate_series", added: one(fillW + uid + "alter table w add column u uid;\n"), refused: []string{added + ` runs "alter table w add column u uid", after which PostgreSQL holds w in a new file`, waiverRoute}},
		{name: "control: the column's own gen_random_uuid default", added: one("alter table t add column u uuid default gen_random_uuid();\n"), refused: []string{"after which PostgreSQL holds t in a new file", waiverRoute}},
		{name: "control: the domain columns under the waiver", added: one(posint + uid + addedWaiver + "alter table t add column p posint, add column u uid;\n")},
	})
}

// A fill counts by the relation PostgreSQL resolves its written target to, whatever names the text
// writes, and each fill here is filtered so that no seeded row passes, so the table holds no row
// and counts only by the fill: a partition the change creates that a fill through its parent
// reaches, as one filled by name; a table a create table … as or an insert … select fills from
// public.t beside a with query named t, which PostgreSQL reads as the table; a table filled by a do
// body's execute of a template's insert into public.%I, whose table the rule cannot resolve, so
// every table the change created counts; and a table filled through a view of it. Each plain build
// on such a table is refused. The same template's insert into a bare %I is refused at any size
// before its fill or build runs, since its placeholder can name a relation outside public.
func TestAddedMigrationsCountAFillWherePostgreSQLWritesIt(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_l.up.sql": "create table t (c int, k int);\ncreate table l (c int);\n"}), nil)
	refused := func(table string) []string {
		return []string{added + " runs create index " + table + "_c on " + table + ", a relation of its base", markedBuildRoute}
	}
	requireAddedRows(t, base, []addedRow{
		{name: "a partition of a partitioned table the change creates, filled from l through the parent, then a plain build", added: one("create table p (c int) partition by list (c);\n" + addedWaiver + "create table p1 partition of p for values in (1);\ninsert into p select c from l where c = 12345;\ncreate index p1_c on p1 (c);\n"), refused: refused("p1")},
		{name: "control: the insert written into the partition", added: one("create table p (c int) partition by list (c);\n" + addedWaiver + "create table p1 partition of p for values in (1);\ninsert into p1 select c from l where c = 12345;\ncreate index p1_c on p1 (c);\n"), refused: refused("p1")},
		{name: "create table as of public.t in a with body after a with query named t", added: one("create table w as with t as (select 1 as c), y as (select c from public.t where c = 12345) select c from y;\ncreate index w_c on w (c);\n"), refused: refused("w")},
		{name: "insert … select of the same", added: one("create table w (c int);\ninsert into w with t as (select 1 as c), y as (select c from public.t where c = 12345) select c from y;\ncreate index w_c on w (c);\n"), refused: refused("w")},
		{name: "a recursive with query named t that reads public.t", added: one("create table w as with recursive t as (select c from public.t where c = 12345) select c from t;\ncreate index w_c on w (c);\n"), refused: refused("w")},
		{name: "control: the body with no with query of the name", added: one("create table w as with y as (select c from public.t where c = 12345) select c from y;\ncreate index w_c on w (c);\n"), refused: refused("w")},
		{name: "an execute template's insert into a placeholder from t, then a plain build on u", added: one("create table u (c int);\ndo $$ begin execute format('insert into %I select c from t where c = 12345', 'u'); end $$;\ncreate index u_c on u (c);\n"),
			refused: []string{"migration " + added + ": ", guardUnconfinedWrite, anySize}},
		{name: "an execute template's insert into public.%I from t, then a plain build on u", added: one("create table u (c int);\ndo $$ begin execute format('insert into public.%I select c from t where c = 12345', 'u'); end $$;\ncreate index u_c on u (c);\n"), refused: refused("u")},
		{name: "an insert into a view of u from t, then a plain build on u", added: one("create table u (c int);\ncreate view uv as select c from u;\ninsert into uv select c from t where c = 12345;\ncreate index u_c on u (c);\n"), refused: refused("u")},
		{name: "control: the insert into u at top level", added: one("create table u (c int);\ninsert into u select c from t where c = 12345;\ncreate index u_c on u (c);\n"), refused: refused("u")},
	})
}

// A fill that writes no row still counts where its statement reads a relation of the base, or a
// table that counts as the base's, as the transaction's scans show with partition pruning off: a
// filter on a column value of t, a table that is not partitioned, that the seeded row does not
// meet, at top level and in a do body; the same fill staged through a second table the change
// creates; and a read of text_trees filtered to a version above its legacy partition's bound, which
// pruning would leave unscanned. A fill from an empty table the change creates does not count.
func TestAddedMigrationsCountAFillThatWritesNoRow(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n" +
		"create table text_trees (sum bytea not null, mode smallint not null, version integer not null, tree bytea not null) partition by range (version);\n" +
		"create table text_trees_legacy partition of text_trees for values from (minvalue) to (100);\n"}), nil)
	requireAddedRows(t, base, []addedRow{
		{name: "a filtered fill, then a plain build", added: one("create table w (c int);\ninsert into w select c from t where c = 12345;\ncreate index w_c on w (c);\n"), refused: []string{added + " runs create index w_c on w, a relation of its base", markedBuildRoute}},
		{name: "the same fill in a do body", added: one("create table w (c int);\ndo $$ begin insert into w select c from t where c = 12345; end $$;\ncreate index w_c on w (c);\n"), refused: []string{added + " runs create index w_c on w, a relation of its base", markedBuildRoute}},
		{name: "the same fill staged through a second table", added: one("create table s as select * from t where c = 12345;\ncreate table t2 (c int, k int);\ninsert into t2 select * from s;\ncreate index t2_c on t2 (c);\n"), refused: []string{added + " runs create index t2_c on t2, a relation of its base", markedBuildRoute}},
		{name: "a fill from text_trees filtered to a version above the legacy partition's bound", added: one("create table w (version integer);\ninsert into w select version from text_trees where version >= 100;\ncreate index w_version on w (version);\n"), refused: []string{added + " runs create index w_version on w, a relation of its base", markedBuildRoute}},
		{name: "control: a fill from an empty table the change creates", added: one("create table u (c int);\ncreate table w (c int);\ninsert into w select c from u;\ncreate index w_c on w (c);\n")},
	})
}

// A skipped create index if not exists leaves the name with the base's index, which
// is no marked build's, so the waived reindex of that name, which PostgreSQL resolves to the base's
// index, is refused, whether the base named the index or PostgreSQL chose its name.
func TestAddedMigrationsRefuseAReindexOfANameASkippedBuildTook(t *testing.T) {
	t.Parallel()
	for name, things := range map[string]string{
		"the base's index has the name PostgreSQL chose": "create table things (c int);\ncreate index on things (c);\n",
		"the base's index is built by that name":         "create table things (c int);\ncreate index things_c_idx on things (c);\n",
	} {
		t.Run(name, func(t *testing.T) {
			requireAddedRows(t, newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": things}), nil), []addedRow{
				{name: "the skipped build and the waived reindex", added: one("create table ib_new (c int);\ncreate index if not exists things_c_idx on ib_new (c);\n" + addedWaiver + "reindex index things_c_idx;\n"),
					refused: []string{added + " runs reindex index things_c_idx of things, a relation of its base", reindexBuildRoute}},
			})
		})
	}
}

// A listed body's template keeps relation and object names literal: a %I that stands for the
// table it alters, for the index of unique using index or for the table a foreign key references is
// refused at any size under the body's entry, since the guard lifts no such template.
func TestAddedMigrationsRefuseAListedTemplatesPlaceholderForAName(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int);\ncreate table r (c int);\ncreate unique index t_k_u on t (k);\n"}), nil)
	entry := func(text string) pgmigrate.AdmittedTexts {
		return pgmigrate.AdmittedTexts{{Version: 2, Checksum: tokenChecksum(t, text), Reason: "DDL whose run the body decides from t's rows"}}
	}
	var rows []addedRow
	for name, text := range map[string]string{
		"control: a listed body whose template's %I stands for the constrained table":     "do $$ declare b bigint; begin select count(*) into b from t; execute format('alter table %I add constraint k check (c between 0 and %s)', 't', b); end $$;\n",
		"a listed body whose template's %I stands for the index of unique using index":    "do $$ declare b bigint; begin select count(*) into b from t; if b > 0 then execute format('alter table t add constraint t_k_key unique using index %I', 't_k_u'); end if; end $$;\n",
		"a listed body whose template's %I stands for the table a foreign key references": "do $$ declare b bigint; begin select count(*) into b from t; if b > 0 then execute format('alter table r add constraint r_c_fk foreign key (c) references %I (k)', 't'); end if; end $$;\n",
	} {
		rows = append(rows, addedRow{name: name, added: one(text), admitted: entry(text), count: -1, refused: []string{"migration " + added + ": ", anySize}})
	}
	requireAddedRows(t, base, rows)
}

// A fill counts where the statement that reads the base runs its write in a body: the body of a
// function the calling migration defines, or redefines, read as the catalog holds it at the call,
// as of one an earlier added migration defines; and an execute template's insert into public.%I,
// whose table the rule cannot resolve, its name given as a literal or a variable, so every table
// the change created counts. Each fill is filtered so that no seeded row passes. The same
// template's insert into a bare %I is refused at any size before its fill or build runs.
func TestAddedMigrationsCountAFillThroughACalledBodyOrATemplate(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n"}), nil)
	refused := func(migration, table string) []string {
		return []string{migration + " runs create index " + table + "_c on " + table + ", a relation of its base", markedBuildRoute}
	}
	const fill = "create function ib_fill() returns void language plpgsql as $f$ begin insert into w select c from t where c = 12345; end $f$;\n"
	requireAddedRows(t, base, []addedRow{
		{name: "a function the migration defines fills w from t, then a plain build on w", added: one("create table w (c int);\n" + fill + "select ib_fill();\ncreate index w_c on w (c);\n"), refused: refused(added, "w")},
		{name: "a function an earlier added migration defines, redefined in the calling migration to fill w", added: map[string]string{
			"0002_f.up.sql":    "create table s0 (c int);\ncreate function ib_fill() returns void language plpgsql as $f$ begin insert into s0 select c from t where c = 12345; end $f$;\n",
			"0003_call.up.sql": "create table w (c int);\ncreate or replace function ib_fill() returns void language plpgsql as $f$ begin insert into w select c from t where c = 12345; end $f$;\nselect ib_fill();\ncreate index w_c on w (c);\n"},
			refused: refused("0003_call.up.sql", "w")},
		{name: "control: the function in an earlier added migration, the call and the build in a later one", added: map[string]string{"0002_f.up.sql": "create table w (c int);\n" + fill, "0003_call.up.sql": "select ib_fill();\ncreate index w_c on w (c);\n"},
			refused: refused("0003_call.up.sql", "w")},
		{name: "a template's filtered insert into %I of a literal, then a plain build", added: one("create table u2 (c int);\ndo $$ begin execute format('insert into %I select c from t where c = 12345', 'u2'); end $$;\ncreate index u2_c on u2 (c);\n"),
			refused: []string{"migration " + added + ": ", guardUnconfinedWrite, anySize}},
		{name: "the same with the name in a variable", added: one("create table u2 (c int);\ndo $$ declare n text := 'u2'; begin execute format('insert into %I select c from t where c = 12345', n); end $$;\ncreate index u2_c on u2 (c);\n"),
			refused: []string{"migration " + added + ": ", guardUnconfinedWrite, anySize}},
		{name: "a template's filtered insert into public.%I of a literal, then a plain build", added: one("create table u2 (c int);\ndo $$ begin execute format('insert into public.%I select c from t where c = 12345', 'u2'); end $$;\ncreate index u2_c on u2 (c);\n"), refused: refused(added, "u2")},
		{name: "the same into public.%I with the name in a variable", added: one("create table u2 (c int);\ndo $$ declare n text := 'u2'; begin execute format('insert into public.%I select c from t where c = 12345', n); end $$;\ncreate index u2_c on u2 (c);\n"), refused: refused(added, "u2")},
		{name: "control: the filtered insert written at top level", added: one("create table u2 (c int);\ninsert into u2 select c from t where c = 12345;\ncreate index u2_c on u2 (c);\n"), refused: refused(added, "u2")},
		{name: "control: a filtered fill of w beside u, then a plain build on u, which stays the change's own", added: one("create table u (c int);\ncreate table w (c int);\ninsert into w select c from t where c = 12345;\ncreate index u_c on u (c);\n")},
	})
}

// A statement after which a pinned setting differs from its pin is refused, however it moved it: a
// set_config inside the query string query_to_xml runs, which the statement reader cannot see, or
// an update of a view of pg_settings, whose rule calls set_config. A statement after it counts
// what it writes, since its scans need not show, so the filtered fill after it is refused too. A
// set_config written at top level is refused at any size.
func TestAddedMigrationsRefuseAStatementAfterWhichAPinnedSettingDiffers(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n" +
		"create table text_trees (sum bytea not null, mode smallint not null, version integer not null, tree bytea not null) partition by range (version);\n" +
		"create table text_trees_legacy partition of text_trees for values from (minvalue) to (100);\n"}), nil)
	moved := func(setting, value, pin string) string {
		return fmt.Sprintf("after which %s is %q where CI pins it to %s", setting, value, pin)
	}
	requireAddedRows(t, base, []addedRow{
		{name: "pruning turned on inside query_to_xml's query, then the filtered fill from text_trees and a plain build",
			added: one("select pg_catalog.query_to_xml('select pg_catalog.set_config(''enable_partition_pruning'', ''on'', true)', true, false, '');\n" +
				"create table w (version integer);\ninsert into w select version from text_trees where version >= 100;\ncreate index w_version on w (version);\n"),
			count: 2, refused: []string{added + ` runs "select pg_catalog.query_to_xml(`, moved("enable_partition_pruning", "on", "off"), added + " runs create index w_version on w, a relation of its base"}},
		{name: "debug_parallel_query turned on inside query_to_xml's query, then a filtered create table as of t and a plain build",
			added: one("select pg_catalog.query_to_xml('select pg_catalog.set_config(''debug_parallel_query'', ''on'', true)', true, false, '');\ncreate table w as select c from t where c = 12345;\ncreate index w_c on w (c);\n"),
			count: 2, refused: []string{moved("debug_parallel_query", "on", "off"), added + " runs create index w_c on w, a relation of its base"}},
		{name: "an update of a view of pg_settings", added: one("create view ib_settings as select * from pg_settings;\nupdate ib_settings set setting = 'on' where name = 'enable_partition_pruning';\n"),
			refused: []string{added + ` runs "update ib_settings`, moved("enable_partition_pruning", "on", "off")}},
		{name: "control: the set_config written at top level", added: one("select pg_catalog.set_config('enable_partition_pruning', 'on', true);\n"), count: -1, refused: []string{"enable_partition_pruning", anySize}},
	})
}

// A rewrite is judged by what PostgreSQL did, and a type change by the guard's condition too: a
// change to a binary-coercible type that the guard admits passes with no waiver, while one the
// guard's condition counts as a rewrite form at the statement needs it, whatever PostgreSQL then
// does: a new collation, of an indexed column or not, a target written with a modifier, a change
// that keeps the column's index, a cast that is not binary-coercible, such as timestamp to
// timestamptz or int to bigint. A truncate and refill in a called function or in a trigger
// function, as in a do body, is no rewrite. A virtual generated column rewrites nothing, while a
// stored one does. A default that calls a pg_catalog function that runs a query or reads a
// relation it is given counts as volatile, so the column needs the waiver though PostgreSQL stores
// the default's one value and writes no new file.
func TestAddedMigrationsJudgeARewriteByWhatPostgreSQLDid(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int not null, v varchar(10), x text, y text, ts timestamp);\n" +
		"create index t_k_idx on t (k);\ncreate index t_x_idx on t (x);\ncreate table l (c int);\ncreate table u (c int);\n"}), nil)
	const guardForm = ", which the guard counts as a rewrite form at the statement"
	requireAddedRows(t, base, []addedRow{
		{name: "varchar(10) to text of a column no index names, with no waiver", added: one("alter table t alter column v type text;\n")},
		{name: "int to bigint, with no waiver", added: one("alter table t alter column c type bigint;\n"),
			refused: []string{added + " runs alter column c type int8 on t" + guardForm, waiverRoute}},
		{name: "a new collation of a column an index names, with no waiver", added: one("alter table t alter column x type text collate \"C\";\n"),
			refused: []string{added + " runs alter column x type text on t" + guardForm, "its collation", waiverRoute}},
		{name: "a new collation of a column no index names, with no waiver", added: one("alter table t alter column y type text collate \"C\";\n"),
			refused: []string{added + " runs alter column y type text on t" + guardForm, "its collation", waiverRoute}},
		{name: "varchar(10) to varchar(5), with no waiver", added: one("alter table t alter column v type varchar(5);\n"),
			refused: []string{added + " runs alter column v type varchar(5) on t" + guardForm, "modifier", waiverRoute}},
		{name: "varchar(10) to varchar(20), with no waiver", added: one("alter table t alter column v type varchar(20);\n"),
			refused: []string{added + " runs alter column v type varchar(20) on t" + guardForm, "modifier", waiverRoute}},
		{name: "text to varchar of a column an index names, which PostgreSQL keeps, with no waiver", added: one("alter table t alter column x type varchar;\n"),
			refused: []string{added + " runs alter column x type varchar on t" + guardForm, "an index of the table", waiverRoute}},
		{name: "timestamp to timestamptz, with no waiver", added: one("alter table t alter column ts type timestamptz;\n"),
			refused: []string{added + " runs alter column ts type timestamptz on t" + guardForm, "not binary-coercibly", waiverRoute}},
		{name: "a using clause that keeps each value, with no waiver", added: one("alter table t alter column c type integer using c;\n"),
			refused: []string{added + " runs alter column c type int4 on t" + guardForm, "using", waiverRoute}},
		{name: "the new collation under the waiver", added: one(addedWaiver + "alter table t alter column x type text collate \"C\";\n")},
		{name: "a called function truncates u and writes a row into it", added: one("create function ib_refill() returns void language plpgsql as $f$ begin truncate u; insert into u values (1); end $f$;\nselect ib_refill();\n")},
		{name: "a trigger function truncates u and writes a row into it", added: one("create function ib_refill_t() returns trigger language plpgsql as $f$ begin truncate u; insert into u values (1); return new; end $f$;\n" +
			"create trigger ib_rt after insert on l for each row execute function ib_refill_t();\ninsert into l values (1);\n")},
		{name: "control: the same in a do body", added: one("do $$ begin truncate u; insert into u values (1); end $$;\n")},
		{name: "a virtual generated column, with no waiver", added: one("alter table t add column g int generated always as (k * 2) virtual;\n")},
		{name: "control: a stored generated column, with no waiver", added: one("alter table t add column g int generated always as (k * 2) stored;\n"), refused: []string{added + " adds the column g stored generated to t", waiverRoute}},
		{name: "a column added to t with a default of pg_catalog.table_to_xml, with no waiver", added: one("alter table t add column z xml default pg_catalog.table_to_xml('t', true, false, '');\n"),
			refused: []string{added + ` runs "alter table t add column z xml default pg_catalog.table_to_xml(`, "whose default calls pg_catalog.table_to_xml", waiverRoute}},
		{name: "control: the same with pg_catalog.query_to_xml", added: one("alter table t add column z xml default pg_catalog.query_to_xml('select c from public.t', true, false, '');\n"),
			refused: []string{added + ` runs "alter table t add column z xml default pg_catalog.query_to_xml(`, waiverRoute}},
		{name: "control: the table_to_xml default under the waiver", added: one(addedWaiver + "alter table t add column z xml default pg_catalog.table_to_xml('t', true, false, '');\n")},
	})
}

// A table of the base that gains an index needs the waiver however it gains it: a marked build
// whose expression calls public.imm, which the step records owed on a table of the base, so the
// rule builds it in a transaction it rolls back to read what it stores, as where the step builds
// it on a table the change creates; and a child of t made with a unique constraint of its own,
// which needs the waiver as one added after it does, or with t's indexes copied by like, which no
// waiver admits, as a plain build of t's child. A copy by like with no inherits is the change's own
// table.
func TestAddedMigrationsJudgeAnIndexATableOfTheBaseGains(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table t (c int, k int not null, v varchar(10));\ncreate index t_k_idx on t (k);\n"}), nil)
	const imm = "create function imm(integer) returns integer language sql immutable as $f$ select $1 $f$;\n"
	requireAddedRows(t, base, []addedRow{
		{name: "a marked build of t whose expression calls public.imm, with no waiver",
			added:   map[string]string{"0002_imm.up.sql": imm, "0003_t_imm.up.sql": marker + "create index concurrently if not exists t_imm on t ((public.imm(c)));\n"},
			refused: []string{"0003_t_imm.up.sql runs create index t_imm on t, after which index t_imm depends on function imm(integer)", functionRoute}},
		{name: "the same marked build under the waiver", added: map[string]string{"0002_imm.up.sql": imm, "0003_t_imm.up.sql": marker + addedWaiver + "create index concurrently if not exists t_imm on t ((public.imm(c)));\n"}},
		{name: "control: the same marked build on w, a table the change creates",
			added:   map[string]string{"0002_imm.up.sql": imm + "create table w (c int);\n", "0003_w_imm.up.sql": marker + "create index concurrently if not exists w_imm on w ((public.imm(c)));\n"},
			refused: []string{"0003_w_imm.up.sql runs create index w_imm on w, after which index w_imm depends on function imm(integer)", functionRoute}},
		{name: "a child of t made with a unique constraint, with no waiver", added: one("create table x (c int, k int not null, constraint x_k unique (k)) inherits (t);\n"),
			refused: []string{added + ` runs "create table x`, "after which x, a relation of its base, holds the new unique index x_k", uniqueBuildRoute}},
		{name: "the same child under the waiver", added: one(addedWaiver + "create table x (c int, k int not null, constraint x_k unique (k)) inherits (t);\n")},
		{name: "a child of t made with t's indexes by like, under the waiver", added: one(addedWaiver + "create table x (like t including indexes) inherits (t);\n"),
			refused: []string{added + ` runs "create table x`, "after which x, a relation of its base, holds the new index x_k_idx, which no waiver admits", markedBuildRoute}},
		{name: "control: the child made first, its unique constraint added after", added: one("create table x () inherits (t);\nalter table x add constraint x_k unique (k);\n"),
			refused: []string{added + " adds a unique constraint x_k to x, a relation of its base", uniqueBuildRoute}},
		{name: "control: the like copy with no inherits", added: one("create table x (like t including indexes);\n")},
	})
}

// A table PostgreSQL empties is no rewrite, its new file read from the catalog at the statement:
// each partition of a truncated partitioned table, each inheritance child of a truncated parent,
// each table a truncate cascades to, and a table a function a view's query calls truncates, as a
// called function's. A truncate of public.%I, whose table an execute template leaves to its
// argument, which the rule cannot resolve, empties nothing it can name, so the refilled table's new
// file reads as a rewrite. A truncate of a bare %I is refused at any size before it runs.
func TestAddedMigrationsCountWhatATruncateEmpties(t *testing.T) {
	t.Parallel()
	base := newFixtureBase(t, craftedSet(map[string]string{"0001_t.up.sql": "create table p (id int not null) partition by list (id);\ncreate table p1 partition of p for values in (1, 2);\n" +
		"create table ih (c int);\ncreate table ihc (c int) inherits (ih);\ncreate table u (c int);\n" +
		"create table rk (k int primary key);\ncreate table rf (k int references rk);\n" +
		"create function ib_refill() returns void language plpgsql as $f$ begin truncate u; insert into u values (1); end $f$;\n"}), nil)
	requireAddedRows(t, base, []addedRow{
		{name: "a do body truncates the partitioned p and refills it through p", added: one("do $$ begin truncate p; insert into p values (1); end $$;\n")},
		{name: "a do body truncates the inheritance parent ih and refills its child", added: one("do $$ begin truncate ih; insert into ihc values (1); end $$;\n")},
		{name: "a do body truncates rk with cascade and refills rk and rf", added: one("do $$ begin truncate rk cascade; insert into rk values (1); insert into rf values (1); end $$;\n")},
		{name: "a function a view's query calls truncates u and refills it", added: one("create function ib_refill_v() returns integer language plpgsql as $f$ begin truncate u; insert into u values (1); return 1; end $f$;\n" +
			"create view ib_rv as select public.ib_refill_v() as x;\nselect x from ib_rv;\n")},
		{name: "control: a do body truncates p1 and refills it through p", added: one("do $$ begin truncate p1; insert into p values (1); end $$;\n")},
		{name: "control: a called function truncates u and refills it", added: one("select ib_refill();\n")},
		{name: "a truncate an execute template leaves to its argument, then a refill", added: one("do $$ begin execute format('truncate %I', 'u'); insert into u values (1); end $$;\n"),
			refused: []string{"migration " + added + ": ", guardUnconfinedWrite, anySize}},
		{name: "a truncate of public.%I an execute template leaves to its argument, then a refill", added: one("do $$ begin execute format('truncate public.%I', 'u'); insert into u values (1); end $$;\n"),
			refused: []string{added + ` runs "do $$`, "u, which held a row before it and holds one after it, has a new file, so it rewrote the table", waiverRoute}},
	})
}

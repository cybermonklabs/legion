package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

const cutVersion = 20261210000000

func cutSet(t *testing.T) crafted {
	return editedFixtureFile().with(crafted{
		"0001_tables.up.sql": "create extension if not exists btree_gin;\n" +
			"create table plain_t (id integer primary key, label text not null);\n" +
			"insert into plain_t (id, label) values (1, 'a'), (2, 'b');\n" +
			"alter table plain_t add constraint plain_t_label_check check (label <> '') not valid;\n" +
			"create function plain_t_touch() returns trigger language plpgsql as $$ begin return new; end $$;\n" +
			"create trigger plain_t_touch before update on plain_t for each row execute function plain_t_touch();\n" +
			"create table child_t (id integer primary key, parent integer not null references plain_t (id));\n" +
			"insert into child_t (id, parent) values (1, 1);\n" +
			"create table part_t (id integer, kind text, primary key (id, kind)) partition by list (kind);\n" +
			"create table part_t_a partition of part_t for values in ('a');\n" +
			"create table part_t_rest partition of part_t default;\n" +
			"insert into part_t (id, kind) values (2, 'z'), (1, 'z');\n" +
			"create temporary table scratch_rows (id integer) on commit drop;\n" +
			"create table session_text (id integer primary key, body text);\n" +
			"insert into session_text values (1, 'first\nSET lock_timeout = 5;\nSELECT pg_catalog.set_config(''search_path'', '''', false);\n-- Dumped by pg_dump version preserved\n\\restrict dispatchtest\nlast');\n" +
			"create function session_body() returns text language plpgsql as $body$\nbegin\nSET lock_timeout = '5s';\nreturn current_setting('lock_timeout');\nend\n$body$;\n" +
			"create table \"quoted\nSET lock_timeout = 5;\nidentifier\" (id integer primary key);\n" +
			"insert into \"quoted\nSET lock_timeout = 5;\nidentifier\" values (1);\n" +
			"do $do$ begin create rule session_text_keep as on delete to session_text do instead insert into session_text values (2, 'rule\nSET lock_timeout = 5;\nlast'); end $do$;\n",
		"0002_seeds.up.sql": "comment on table plain_t is 'the owner''s table;\nSET lock_timeout = 5;\nlast';\n" +
			"comment on column plain_t.label is 'a label that a later comment replaces';\n" +
			"comment on column plain_t.label is 'a label';\n" +
			"comment on column child_t.parent is 'a comment that goes';\n" +
			"comment on column child_t.parent is null;\n" +
			"do $do$ begin\n" +
			"  comment on constraint plain_t_label_check on plain_t is 'a check';\n" +
			"  comment on trigger plain_t_touch on plain_t is 'a trigger';\n" +
			"  comment on function plain_t_touch() is 'a function';\n" +
			"  comment on index child_t_pkey is 'an index';\n" +
			"  comment on rule session_text_keep on session_text is 'a rule';\n" +
			"  comment on schema public is 'the schema';\n" +
			"end $do$;\n" +
			"create table seeded (id integer primary key, made_at timestamptz not null default now(), xid xid8 not null default pg_current_xact_id());\n" +
			"insert into seeded (id) values (2), (1);\n" +
			"update plain_t set label = 'c' where id = 1;\n",
	})
}

func cutOf(t *testing.T, server, repo, from, release string, cut, version int) (string, error) {
	t.Helper()
	text, err := cutBaseline(context.Background(), &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo, from: from, release: release, cut: cut, version: version, lists: shipped})
	t.Logf("the cut of %s through %d ended with %v", from, cut, err)
	return text, err
}

func TestTheCutWritesTheSameBytesTwice(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	set := cutSet(t)
	repo := newScratchRepo(t)
	release := repo.commit(set.without("0002_seeds.up.sql"))
	from := repo.commit(set)
	repo.setMain(from)
	side := repo.sideCommit(from, set)
	const cut = 10
	firstText, err := cutOf(t, server, repo.dir, from, release, cut, cutVersion)
	if err != nil {
		t.Fatal(err)
	}
	secondText, err := cutOf(t, server, repo.dir, from, release, cut, cutVersion)
	if err != nil {
		t.Fatal(err)
	}
	if firstText != secondText {
		t.Fatalf("two cuts of one input gave different bytes:\n%s", schemaDiffOf(firstText, secondText))
	}
	name := strconv.Itoa(cutVersion) + "_baseline.up.sql"
	loaded, err := pgmigrate.Load(set.with(crafted{name: firstText}).fs(), "migrations")
	if err != nil {
		t.Fatalf("Load refuses the cut's baseline beside its set: %v", err)
	}
	baseline := migration(t, loaded, name)
	source := set.load(t)
	var want []pgmigrate.Covered
	for _, m := range source {
		if m.Version <= cut {
			want = append(want, pgmigrate.CoveredRecord(m))
		}
	}
	if got := baseline.Baseline.Covers; !equalCovers(got, want) {
		t.Errorf("the baseline covers %v; want %v", got, want)
	}
	earlier := migration(t, source, "0010_edited.up.sql")
	if pinned := baseline.Baseline.Covers[len(baseline.Baseline.Covers)-1]; pinned.Applied != earlier.Replaces[0].Checksum || pinned.Identity != earlier.Replaces[0] {
		t.Errorf("the baseline pins %s of the file the earlier-texts rule names; want its replaced identity and text, %s", pinned.Line(), earlier.Replaces[0])
	}
	if baseline.Baseline.From != from || baseline.Baseline.Release != release {
		t.Errorf("the baseline names the commits %s and %s; want %s and %s", baseline.Baseline.From, baseline.Baseline.Release, from, release)
	}
	text := string(firstText)
	for _, line := range []string{
		"SET LOCAL check_function_bodies = false;\n",
		"UPDATE public.seeded SET made_at = now() WHERE id IN ('1'::integer, '2'::integer);\n",
		"UPDATE public.seeded SET xid = pg_current_xact_id() WHERE id IN ('1'::integer, '2'::integer);\n",
		"COMMENT ON TABLE public.plain_t IS 'the owner''s table;\nSET lock_timeout = 5;\nlast';\n",
		"COMMENT ON COLUMN public.plain_t.label IS 'a label';\n",
		"COMMENT ON CONSTRAINT plain_t_label_check ON public.plain_t IS 'a check';\n",
		"COMMENT ON TRIGGER plain_t_touch ON public.plain_t IS 'a trigger';\n",
		"COMMENT ON FUNCTION public.plain_t_touch() IS 'a function';\n",
		"COMMENT ON INDEX public.child_t_pkey IS 'an index';\n",
		"COMMENT ON RULE session_text_keep ON public.session_text IS 'a rule';\n",
		"COMMENT ON SCHEMA public IS 'the schema';\n",
	} {
		if !strings.Contains(text, line) {
			t.Errorf("the baseline holds no line %q", line)
		}
	}
	if strings.Contains(text, "CLUSTER ON") {
		t.Error("the baseline marks an index clustered, which no replay does")
	}
	if count := strings.Count(text, "\nCOMMENT ON "); count != 8 {
		t.Errorf("the baseline holds %d comments; want the 8 that the files leave, without those of the extension", count)
	}
	for _, rows := range [][2]string{
		{"INSERT INTO public.plain_t (id, label) VALUES (1, 'c');", "INSERT INTO public.plain_t (id, label) VALUES (2, 'b');"},
		{"INSERT INTO public.part_t_rest (id, kind) VALUES (1, 'z');", "INSERT INTO public.part_t_rest (id, kind) VALUES (2, 'z');"},
	} {
		first, second := strings.Index(text, rows[0]), strings.Index(text, rows[1])
		if first < 0 || second < 0 || first > second {
			t.Errorf("the baseline does not write %q before %q", rows[0], rows[1])
		}
	}

	t.Run("session-looking SQL survives the cut", func(t *testing.T) {
		database := migrated(t, server, set.with(crafted{name: text}))
		var log strings.Builder
		o, err := compareHistory(context.Background(), &log, migrated(t, server, set).URL(), migrated(t, server, set).URL(), database.URL(), database.URL(), nil, source, baseline, shipped)
		if err != nil || len(o.findings) > 0 {
			t.Fatalf("the cut's history comparison answered %v with findings:%s\n%s", err, findingsOf(o.findings), log.String())
		}
		ctx := context.Background()
		conn, err := testdb.Connect(ctx, urlFlag, database.URL())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		var body, timeout string
		if err := conn.QueryRow(ctx, "select body, session_body() from session_text where id = 1").Scan(&body, &timeout); err != nil {
			t.Fatal(err)
		}
		if want := "first\nSET lock_timeout = 5;\nSELECT pg_catalog.set_config('search_path', '', false);\n-- Dumped by pg_dump version preserved\n\\restrict dispatchtest\nlast"; body != want {
			t.Errorf("the baseline's seed row is %q; want %q", body, want)
		}
		if timeout != "5s" {
			t.Errorf("the baseline's function sets lock_timeout to %q; want 5s", timeout)
		}
		var id int
		if err := conn.QueryRow(ctx, "select id from \"quoted\nSET lock_timeout = 5;\nidentifier\"").Scan(&id); err != nil || id != 1 {
			t.Errorf("the multiline identifier's row is %d, %v; want 1", id, err)
		}
		if _, err := conn.Exec(ctx, "delete from session_text where id = 1"); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(ctx, "select body from session_text where id = 2").Scan(&body); err != nil {
			t.Fatal(err)
		}
		if want := "rule\nSET lock_timeout = 5;\nlast"; body != want {
			t.Errorf("the baseline's rule writes %q; want %q", body, want)
		}
	})

	// seeded holds two rows on one page with room and an index on no column the UPDATE statements
	// set, so they are HOT where they run before the index is built.
	t.Run("the UPDATE statements follow the indexes", func(t *testing.T) {
		t.Parallel()
		first, last := strings.Index(text, "\nUPDATE "), strings.LastIndex(text, "\nUPDATE ")
		for _, kind := range []string{"INDEX", "CONSTRAINT"} {
			if at := strings.LastIndex(text, "; Type: "+kind+"; "); at > first {
				t.Errorf("the baseline writes an entry of type %s after its first UPDATE", kind)
			}
		}
		for _, kind := range []string{"CHECK CONSTRAINT", "TRIGGER", "FK CONSTRAINT"} {
			if at := strings.Index(text, "; Type: "+kind+"; "); at < 0 {
				t.Errorf("the baseline writes no entry of type %s", kind)
			} else if at < last {
				t.Errorf("the baseline writes an entry of type %s before its last UPDATE", kind)
			}
		}
		if held := indexesWithCheckXmin(t, migrated(t, server, set.with(crafted{name: text})).URL()); len(held) > 0 {
			t.Errorf("a database the baseline built holds indexes with indcheckxmin: %v", held)
		}
		if held := indexesWithCheckXmin(t, migrated(t, server, set.with(crafted{name: updatesBeforeThePostData(t, text)})).URL()); !slices.Contains(held, "seeded_pkey") {
			t.Errorf("a database the baseline built with its UPDATE statements before its indexes holds indexes with indcheckxmin %v; want seeded_pkey among them", held)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name          string
			from, release string
			cut, version  int
			want          []string
		}{
			{"a cut that is no file's version", from, release, 3, cutVersion, []string{"the cut 3", "no ordinary file"}},
			{"a version not above the set", from, release, cut, 10, []string{"the version 10", "not above"}},
			{"an invalid timestamp above the set", from, release, cut, 20261340000000, []string{"the version", "14-digit UTC timestamp"}},
			{"a source commit main does not hold", side, release, cut, cutVersion, []string{"the source commit", side, fetchOfMain}},
			{"a release main does not hold", from, side, cut, cutVersion, []string{"the release", side, fetchOfMain}},
			{"a release that is not an ancestor of the source commit", release, from, 2, cutVersion, []string{from, "not an ancestor of " + release}},
		} {
			_, err := cutOf(t, server, repo.dir, row.from, row.release, row.cut, row.version)
			for _, word := range row.want {
				if err == nil || !strings.Contains(err.Error(), word) {
					t.Errorf("%s: the cut is not refused with %q", row.name, word)
				}
			}
		}
	})

	t.Run("a clock that a file rounds to the minute", func(t *testing.T) {
		t.Parallel()
		repo := newScratchRepo(t)
		commit := repo.commit(refusalSet(t).with(crafted{"0002_extra.up.sql": "create table late (id integer primary key, at timestamptz);\ninsert into late values (1, date_trunc('minute', now() + interval '30 seconds'));\n"}))
		repo.setMain(commit)
		began := time.Now()
		_, err := cutBaseline(context.Background(), &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: 2, version: cutVersion, lists: shipped})
		if asks := (undecided{}); !errors.As(err, &asks) || asks.advice != ofAChangedClock || !strings.Contains(err.Error(), "late.at in the first replay") {
			t.Errorf("the cut answers %v; want a question to a person on late.at", err)
		}
		if took := time.Since(began); took < time.Minute {
			t.Errorf("the cut took %s, so its two replays can write one minute", took)
		}
	})

	for _, row := range []struct {
		name  string
		files crafted
		cut   int
		pause time.Duration
	}{
		{"a clock with an offset that ends in the run of the next file", crafted{"0002_extra.up.sql": "create table late (id integer primary key, at timestamptz);\ninsert into late values (1, clock_timestamp() + interval '3 seconds');\n", "0003_next.up.sql": "select pg_sleep(4);\n"}, 3, 0},
		{"a clock with an offset that ends after the replay and before the check", crafted{"0002_extra.up.sql": "create table late (id integer primary key, at timestamptz);\ninsert into late values (1, clock_timestamp() + interval '10 seconds');\n"}, 2, 10 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			repo := newScratchRepo(t)
			commit := repo.commit(refusalSet(t).with(row.files))
			repo.setMain(commit)
			log := watched{at: "cut: replayed the ", do: func() { time.Sleep(row.pause) }}
			_, err := cutBaseline(context.Background(), &log, cutInputs{noWait: true, server: server, repo: repo.dir, from: commit, release: commit, cut: row.cut, version: cutVersion, lists: shipped})
			if log.do != nil {
				t.Fatalf("the cut did not say that it replayed the files: %s", log.String())
			}
			if asks := (undecided{}); !errors.As(err, &asks) || asks.advice != ofAChangedClock || !strings.Contains(err.Error(), "late.at in the first replay") || !strings.Contains(err.Error(), "0002_extra.up.sql:2") {
				t.Errorf("the cut answers %v; want a question to a person on late.at", err)
			}
		})
	}

	login := loginOf(t, server)
	const afterReplay = "the replay made what no baseline carries"
	for _, row := range []struct {
		name, statement string
		want            []string
	}{
		{"a varying column of no kind", "create table rolled (id integer primary key, n double precision);\ninsert into rolled (id, n) values (1, random());\n", []string{"rolled.n", "0002_extra.up.sql:2", "random"}},
		{"a clock with an offset in the last file", "create table late (id integer primary key, at timestamptz);\ninsert into late values (1, clock_timestamp() + interval '30 seconds');\n", []string{"late.at in the first replay", "clock time", "0002_extra.up.sql:2"}},
		{"a transaction time with an offset", "create table late (id integer primary key, at timestamptz);\ninsert into late values (1, now() + interval '30 seconds');\n", []string{"late.at in the first replay", "transaction time", "0002_extra.up.sql:2"}},
		{"the day of the session", "create table dated (id integer primary key, day date);\ninsert into dated values (1, current_date);\n", []string{"dated.day", secondZone, "0002_extra.up.sql:2"}},
		{"the day of the session in a key", "create table dated (day date primary key);\ninsert into dated values (current_date);\n", []string{"differ in more than cells", "dated: row", "is in the first and not in the second"}},
		{"the day of the session in a table without a key", "create table dated (day date);\ninsert into dated values (current_date);\n", []string{"differ in more than cells", "dated has no primary key"}},
		{"the day of the session in a sequence", "create sequence numbers;\nselect setval('numbers', to_char(now(), 'YYYYMMDD')::bigint);\n", []string{"the sequences of two replays differ", firstZone, secondZone, "sequence numbers"}},
		{"the day of the session in the name of a table", "do $do$ begin execute format('create table %I (id integer primary key)', 'dated_' || current_date); end $do$;\n", []string{"the schemas of two replays differ", "dated_"}},
		{"the day of a transaction time", "create table dated (id integer primary key, day date);\ninsert into dated values (1, now());\n", []string{"dated.day in the first replay", "transaction time", "0002_extra.up.sql:2"}},
		{"a transaction time in a column without a zone", "create table late (id integer primary key, at timestamp);\ninsert into late values (1, now() at time zone 'UTC');\n", []string{"late.at in the first replay", "transaction time", "timestamp without time zone", "0002_extra.up.sql:2"}},
		{"a clock in a column without a zone", "create table late (id integer primary key, at timestamp);\ninsert into late values (1, clock_timestamp() at time zone 'UTC');\n", []string{"late.at in the first replay", "clock time", "timestamp without time zone", "0002_extra.up.sql:2"}},
		{"a fixed time with its zone in a column without one", "create table launches (id integer primary key, at timestamp);\ninsert into launches values (1, timestamptz '2027-01-31 09:00:00+00');\n", []string{"launches.at differs between two replays", "0002_extra.up.sql:2"}},
		{"a time without its zone", "create table launches (id integer primary key, at timestamptz);\ninsert into launches values (1, '2027-01-31');\n", []string{"launches.at differs between two replays", firstZone, secondZone, "0002_extra.up.sql:2"}},
		{"the hour of a clock", "create table dated (id integer primary key, hour timestamptz);\ninsert into dated values (1, date_trunc('hour', clock_timestamp()));\n", []string{"dated.hour in the first replay", "clock time", "0002_extra.up.sql:2"}},
		{"the day of the session from a function", "create table dated (id integer primary key, day date);\ncreate function fill_days() returns void language plpgsql as $f$ begin insert into dated values (1, current_date); end $f$;\nselect fill_days();\n", []string{"dated.day", secondZone}},
		{"the day of the session in a default that a block writes", "do $do$ begin execute format('alter table t add column day date default %L', current_date); end $do$;\n", []string{"the schemas of two replays differ", firstZone, secondZone, "day date DEFAULT"}},
		{"the disabled trigger of a foreign key", "create table child (id integer primary key references t (id));\nalter table child disable trigger all;\n", []string{afterReplay, "a trigger of constraint child_id_fkey on table child, on child, is not enabled"}},
		{"a comment on a function of an extension", "create extension if not exists btree_gin;\ncomment on function gin_extract_value_int4(int4, internal) is 'ours';\n", []string{afterReplay, "function gin_extract_value_int4(integer,internal): 'ours'"}},
		{"a comment on a function of PostgreSQL", "comment on function pg_catalog.now() is 'ours';\n", []string{afterReplay, "function now(): 'ours'"}},
		{"a comment on an extension in a block", "create extension if not exists btree_gin;\ndo $do$ begin comment on extension btree_gin is 'ours'; end $do$;\n", []string{afterReplay, "extension btree_gin: 'ours'"}},
		{"a comment on the database in a block", "do $do$ begin execute format('comment on database %I is %L', current_database(), 'ours'); end $do$;\n", []string{afterReplay, "the database: 'ours'"}},
		{"the comments on what PostgreSQL makes beside an object", "create table many (id integer primary key, c text, constraint many_t foreign key (id) references t, constraint many_id check (id > 0)) partition by range (id);\n" +
			"create trigger many_trg after insert on many for each row execute function trg_f();\ncreate table few partition of many for values from (1) to (9);\ncreate table more (constraint few_id check (id > 0)) inherits (t);\ncreate table fewer () inherits (more);\n" +
			"create view seen as select id from t;\n" +
			"comment on constraint many_t on few is 'a';\ncomment on constraint many_id on few is 'b';\ncomment on trigger many_trg on few is 'c';\ncomment on constraint few_id on fewer is 'd';\n" +
			"do $do$ begin create type span as range (subtype = integer); comment on rule \"_RETURN\" on seen is 'e'; comment on type few is 'f'; comment on type _span is 'g'; comment on function span(integer, integer) is 'h'; end $do$;\n",
			[]string{afterReplay, "constraint many_t on table few: 'a'", "constraint many_id on table few: 'b'", "trigger many_trg on table few: 'c'", "constraint few_id on table fewer: 'd'", "rule _RETURN on view seen: 'e'", "type few: 'f'", "type span[]: 'g'", "function span(integer,integer): 'h'"}},
		{"a grant on a table to another role", "do $do$ begin execute 'gr' || 'ant select on t to pg_monitor'; end $do$;\n", []string{afterReplay, "table t", "pg_monitor"}},
		{"a grant on a column to another role", "do $do$ begin execute 'gr' || 'ant select (c) on t to pg_monitor'; end $do$;\n", []string{afterReplay, "column c of table t", "pg_monitor"}},
		{"a grant on a function to another role", "do $do$ begin execute 'gr' || 'ant execute on function f() to pg_monitor'; end $do$;\n", []string{afterReplay, "function f()", "pg_monitor"}},
		{"a policy for another role", "create policy p on t to pg_monitor using (true);\n", []string{afterReplay, "policy p on table t", "pg_monitor"}},
		{"a policy that a later statement gives to another role", "create policy p on t using (true);\nalter policy p on t to pg_monitor;\n", []string{afterReplay, "policy p on table t", "pg_monitor"}},
		{"a policy on schema_migrations", "create policy p on schema_migrations to public using (true);\n", []string{afterReplay, "CREATE POLICY p ON public.schema_migrations"}},
		{"a policy on index_build_declarations", "create policy p on index_build_declarations to public using (true);\n", []string{afterReplay, "index_build_declarations, which the dump leaves out, has what the runner does not make: CREATE POLICY p ON public.index_build_declarations"}},
		{"an index on index_build_declarations", "create index owed on index_build_declarations (owed_since);\n", []string{afterReplay, "index_build_declarations, which the dump leaves out, has what the runner does not make: CREATE INDEX owed ON public.index_build_declarations"}},
		{"another default on index_build_declarations", "alter table index_build_declarations alter column unique_build set default true;\n", []string{afterReplay, "index_build_declarations, which the dump leaves out, has what the runner does not make: unique_build boolean DEFAULT true"}},
		{"a trigger on schema_migrations", "create trigger recorded before insert on schema_migrations for each row execute function trg_f();\n", []string{afterReplay, "CREATE TRIGGER recorded BEFORE INSERT ON public.schema_migrations"}},
		{"a statistics object on schema_migrations", "do $do$ begin create statistics named on name, checksum from schema_migrations; end $do$;\n", []string{afterReplay, "CREATE STATISTICS public.named ON name, checksum FROM public.schema_migrations"}},
		{"a policy on schema_migrations that a block makes", "do $do$ begin execute 'create pol' || 'icy p on schema_migrations to public using (true)'; end $do$;\n", []string{afterReplay, "CREATE POLICY p ON public.schema_migrations"}},
		{"row security on schema_migrations", "alter table schema_migrations enable row level security;\n", []string{afterReplay, "ALTER TABLE public.schema_migrations ENABLE ROW LEVEL SECURITY"}},
		{"forced row security on schema_migrations", "alter table schema_migrations force row level security;\n", []string{afterReplay, "ALTER TABLE ONLY public.schema_migrations FORCE ROW LEVEL SECURITY"}},
		{"a check constraint on schema_migrations", "alter table schema_migrations add constraint named check (name <> '');\n", []string{afterReplay, "CONSTRAINT named CHECK ((name <> ''::text))"}},
		{"a storage option of schema_migrations", "alter table schema_migrations set (fillfactor = 50);\n", []string{afterReplay, "fillfactor"}},
		{"another default on schema_migrations", "alter table schema_migrations alter column applied_at set default clock_timestamp();\n", []string{afterReplay, "has what the runner does not make: applied_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL", "lacks what the runner makes: applied_at timestamp with time zone DEFAULT now() NOT NULL"}},
		{"a grant on a type to another role", "do $do$ begin execute 'gr' || 'ant usage on type ty to pg_monitor'; end $do$;\n", []string{afterReplay, "type ty", "pg_monitor"}},
		{"a grant on a schema to another role", "do $do$ begin execute 'gr' || 'ant usage on schema s to pg_monitor'; end $do$;\n", []string{afterReplay, "schema s", "pg_monitor"}},
		{"a grant on schema public to another role", "do $do$ begin execute 'gr' || 'ant create on schema public to pg_monitor'; end $do$;\n", []string{afterReplay, "schema public", "pg_monitor"}},
		{"the owner's own right revoked by a text that a block builds", "do $do$ begin execute 'rev' || 'oke insert on t from current_user'; end $do$;\n", []string{afterReplay, "table t", login}},
		{"default privileges by a text that a block builds", "do $do$ begin execute 'alter default priv' || 'ileges in schema public gr' || 'ant select on tables to public'; end $do$;\n", []string{"the replay's default privileges are not the ones that the statements in guards give", "=r/", "the statements give none"}},
		{"a table of another owner", "alter table t owner to pg_database_owner;\n", []string{afterReplay, "owner of table t is pg_database_owner"}},
		{"a function of another owner", "do $do$ begin alter function f() owner to pg_database_owner; end $do$;\n", []string{afterReplay, "owner of function f() is pg_database_owner"}},
		{"a type of another owner", "do $do$ begin alter type ty owner to pg_database_owner; end $do$;\n", []string{afterReplay, "owner of type ty is pg_database_owner"}},
		{"a schema of another owner", "do $do$ begin alter schema s owner to pg_database_owner; end $do$;\n", []string{afterReplay, "owner of schema s is pg_database_owner"}},
		{"schema public's owner", "do $do$ begin alter schema public owner to " + login + "; end $do$;\n", []string{afterReplay, "schema public", login}},
		{"a grant on a function to the login that cuts", "revoke execute on function f() from public;\ngrant execute on function f() to " + login + ";\n", []string{"0002_extra.up.sql: grant execute on function f() to " + login, "a role that the baseline does not make"}},
		{"a grant on a table to the login that cuts", "grant select on t to " + login + ";\n", []string{"0002_extra.up.sql: grant select on t to " + login, "a role that the baseline does not make"}},
		{"a grant on a schema to the login that cuts", "grant usage on schema s to " + login + ";\n", []string{"0002_extra.up.sql: grant usage on schema s to " + login, "a role that the baseline does not make"}},
		{"a kind of statement that no file holds", "drop owned by absent_reader;\n", []string{"0002_extra.up.sql: drop owned by absent_reader", "no baseline is known to carry"}},
		{"a right on the database by a text that a block builds", "do $$ begin execute format('gr' || 'ant connect on database %I to public', current_database()); end $$;\n", []string{afterReplay, "rights on the database: {"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			repo := newScratchRepo(t)
			commit := repo.commit(refusalSet(t).with(crafted{"0002_extra.up.sql": row.statement}))
			repo.setMain(commit)
			_, err := cutOf(t, server, repo.dir, commit, commit, 2, cutVersion)
			for _, word := range row.want {
				if err == nil || !strings.Contains(err.Error(), word) {
					t.Errorf("the cut is not refused with %q", word)
				}
			}
			asks, advice := undecided{}, ofAStatement
			if !errors.As(err, &asks) {
				t.Fatalf("the cut answers %v; want a question to a person", err)
			}
			for words, of := range map[string]string{
				"differs between two replays": ofAVaryingColumn, "differ in more than cells": ofAVaryingColumn, "the sequences of two replays differ": ofASequence, "the files leave another value": ofAChangedClock,
				"the schemas of two replays differ": ofTheSchemas, afterReplay: ofAnObject, "the replay's default privileges": ofAnObject,
			} {
				if strings.Contains(asks.Error(), words) {
					advice = of
				}
			}
			if asks.advice != advice {
				t.Errorf("the cut advises %q; want %q", asks.advice, advice)
			}
		})
	}
}

func TestTheCutPreservesQuotedRoleOwnershipChecks(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	database := testDatabase(t, server)
	role := database.Name + ` Pro "be`
	quotedRole := pgx.Identifier{role}.Sanitize()
	execOn(t, server, "create role "+quotedRole+" superuser nologin")
	t.Cleanup(func() { execOn(t, server, "drop role "+quotedRole) })
	admin, err := testdb.Connect(ctx, urlFlag, database.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	var login string
	if err := admin.QueryRow(ctx, "select session_user").Scan(&login); err != nil {
		t.Fatal(err)
	}
	parsed, err := testdb.ServerOf(urlFlag, server)
	if err != nil {
		t.Fatal(err)
	}
	options := "-c role=" + strings.ReplaceAll(strings.ReplaceAll(role, `\`, `\\`), " ", `\ `)
	if prior := pgdsn.Setting(server, "options"); prior != "" {
		options = prior + " " + options
	}
	asRole := testdb.DatabaseURL(parsed, database.Name, "options="+strings.ReplaceAll(url.QueryEscape(options), "+", "%20"))
	conn, err := testdb.Connect(ctx, urlFlag, asRole)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var currentUser, sessionUser string
	var superuser, canLogin, noPassword bool
	if err := conn.QueryRow(ctx, `select current_user, session_user, rolsuper, rolcanlogin, rolpassword is null
		from pg_authid where rolname = current_user`).Scan(&currentUser, &sessionUser, &superuser, &canLogin, &noPassword); err != nil {
		t.Fatal(err)
	}
	if currentUser != role || sessionUser != login {
		t.Fatalf("fresh connection current_user = %q, session_user = %q; want %q, %q", currentUser, sessionUser, role, login)
	}
	if !superuser || canLogin || !noPassword {
		t.Fatalf("quoted role superuser = %t, can log in = %t, has no password = %t; want true, false, true", superuser, canLogin, noPassword)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := pgmigrate.Pin(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "select current_user, session_user").Scan(&currentUser, &sessionUser); err != nil {
		t.Fatal(err)
	}
	if currentUser != role || sessionUser != login {
		t.Fatalf("pinned migration current_user = %q, session_user = %q; want %q, %q", currentUser, sessionUser, role, login)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	identities, err := dbcompare.Client(ctx, dbcompare.Command{
		Program: "psql", Shown: "read the quoted role's connection identities", DatabaseURL: asRole,
		Args: []string{"--no-psqlrc", "--tuples-only", "--no-align", "--command=select current_user; select session_user"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := role + "\n" + login + "\n"; identities != want {
		t.Fatalf("libpq connection identities = %q; want %q", identities, want)
	}
	set := refusalSet(t)
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: asRole, repo: repo.dir, from: commit, release: commit, cut: 10, version: cutVersion})
	if err != nil {
		t.Fatalf("cut as the quoted role: %v", err)
	}
	migrated(t, asRole, set.with(crafted{baselineName(cutVersion): text}))
	for _, row := range []struct {
		name, statement, want string
	}{
		{"table", "alter table t owner to pg_database_owner", "owner of table t is pg_database_owner"},
		{"function", "do $do$ begin alter function f() owner to pg_database_owner; end $do$", "owner of function f() is pg_database_owner"},
		{"type", "do $do$ begin alter type ty owner to pg_database_owner; end $do$", "owner of type ty is pg_database_owner"},
		{"schema", "do $do$ begin alter schema s owner to pg_database_owner; end $do$", "owner of schema s is pg_database_owner"},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := set.with(crafted{"0002_owner.up.sql": row.statement + ";\n"})
			from := repo.commit(changed)
			repo.setMain(from)
			if _, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: asRole, repo: repo.dir, from: from, release: from, cut: 10, version: cutVersion}); !errors.As(err, new(undecided)) || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("cut as the quoted role with another %s owner answered %v; want %q", row.name, err, row.want)
			}
		})
	}
}

func TestTheWaitBetweenTheReplaysIsLongerThanTheStatementTimeoutOfTheServer(t *testing.T) {
	t.Parallel()
	database := testDatabase(t, testServer(t))
	execOn(t, database.URL(), "do $$ begin execute format('alter database %I set statement_timeout = 50', current_database()); end $$")
	if err := waitUntil(context.Background(), database.URL(), "clock_timestamp() + interval '200 milliseconds'"); err != nil {
		t.Error(err)
	}
}

func refusalSet(t *testing.T) crafted {
	return editedFixtureFile().with(crafted{
		"0001_objects.up.sql": "create table t (id integer primary key, c text);\n" +
			"create function trg_f() returns trigger language plpgsql as $$ begin return new; end $$;\n" +
			"create trigger trg before insert on t for each row execute function trg_f();\n" +
			"create function f() returns integer language sql as $$ select 1 $$;\n" +
			"do $do$ begin create type ty as (a integer); create schema s; end $do$;\n",
	})
}

func loginOf(t *testing.T, server string) string {
	t.Helper()
	database := testDatabase(t, server)
	conn, err := testdb.Connect(context.Background(), urlFlag, database.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var login string
	if err := conn.QueryRow(context.Background(), "select current_user").Scan(&login); err != nil {
		t.Fatal(err)
	}
	return login
}

func TestTheCutRefusesADatabaseThatHoldsAnObject(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	if err := refuseHeldObjects(ctx, copyOf(t, server, "template0").URL()); err != nil {
		t.Errorf("refuseHeldObjects refuses a copy of template0: %v", err)
	}
	held := copyOf(t, server, "template0")
	execOn(t, held.URL(), "create extension btree_gin")
	execOn(t, held.URL(), "create table public.stray (x int)")
	err := refuseHeldObjects(ctx, held.URL())
	if err == nil {
		t.Fatal("refuseHeldObjects passes a database that holds btree_gin and the table stray")
	}
	for _, name := range []string{"extension btree_gin", "table stray"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal names no %s: %v", name, err)
		}
	}
}

func TestTheCutRefusesACutNoFileHoldsBeforeItBuildsTheSourceDriver(t *testing.T) {
	t.Parallel()
	repo := newScratchRepo(t)
	broken := filepath.Join(repo.dir, "packages", "envoy", "internal", "dispatch", "store", "store.go")
	if err := os.WriteFile(broken, []byte("package store\n\nthis does not compile\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	from := repo.commit(cutSet(t))
	repo.setMain(from)
	_, err := cutBaseline(context.Background(), &testLog{t: t}, cutInputs{noWait: true, repo: repo.dir, from: from, release: from, cut: 7, version: cutVersion})
	if err == nil || errors.As(err, new(undecided)) || !strings.Contains(err.Error(), "the cut 7 is no ordinary file's version") {
		t.Fatalf("the cut through version 7, which no file holds, answered %v; want the refusal of the cut before any build", err)
	}
}

func TestTheCutTakesSchemaFactsThatEachReplayNumbersInAnotherOrder(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	set := crafted{
		"0001_facts.up.sql": graphFacts + "('attribute', 'first', 'since', 'value', '24');\n",
		"0002_more.up.sql": "insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at)\n" +
			"select 'attribute', case when n % 2 = 0 then 'stamped-' else 'dated-' end || n, 'since', 'value', '24', case when n % 2 = 0 then now() else '2026-01-01 00:00:00+00' end\n" +
			"from generate_series(1, 40) n order by random();\n",
	}
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	text, err := cutOf(t, server, repo.dir, commit, commit, 2, cutVersion)
	if err != nil {
		t.Fatal(err)
	}
	loaded := testDatabase(t, server)
	if err := migrateWithTexts(t, loaded.URL(), set.with(crafted{baselineName(cutVersion): text})); err != nil {
		t.Fatal(err)
	}
	conn, err := testdb.Connect(ctx, urlFlag, loaded.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var stamped, dated int
	if err := conn.QueryRow(ctx, `select count(*) filter (where from_id like 'stamped-%' and at = (select applied_at from schema_migrations where version = $1)),
			count(*) filter (where from_id not like 'stamped-%' and at = '2026-01-01 00:00:00+00')
		from graph_tuples`, cutVersion).Scan(&stamped, &dated); err != nil {
		t.Fatal(err)
	}
	if stamped != 20 || dated != 21 {
		t.Errorf("the baseline gives %d of 20 stamped facts its own time, and leaves %d of 21 dated facts at theirs", stamped, dated)
	}
}

func equalCovers(a, b []pgmigrate.Covered) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func schemaDiffOf(a, b string) string {
	var diff strings.Builder
	writeWholeDiff(&diff, "first", a, "second", b)
	return diff.String()
}

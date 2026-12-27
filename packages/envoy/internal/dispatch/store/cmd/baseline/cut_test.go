package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const cutVersion = 20261210000000

// cutSet is the crafted set the cut's bytes are read over: a table whose row a later file updates,
// so its heap holds its rows out of key order, with a NOT VALID check, a trigger and a table whose
// foreign key names it, entries the post-data writes after its indexes; a partitioned table with
// a primary key and its rows out of key order in its default partition, so the rewrite in key
// order and the clearing of its marks run on a partition; btree_gin, whose comment and member
// objects the refusals pass; a temporary table, whose pg_temp schemas they pass too; and a row of
// each kind of replay-varying value.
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
			"create temporary table scratch_rows (id integer) on commit drop;\n",
		"0002_seeds.up.sql": "create table seeded (id integer primary key, made_at timestamptz not null default now(), xid xid8 not null default pg_current_xact_id());\n" +
			"insert into seeded (id) values (2), (1);\n" +
			"update plain_t set label = 'c' where id = 1;\n",
	})
}

// afterTheIndexes puts the statements after the run of index entries, whatever stands before
// the run, and refuses a text in which they could come before an index or after a trigger.
func TestTheRecomputeStatementsFollowTheRunOfIndexes(t *testing.T) {
	t.Parallel()
	entry := func(name, kind, sql string) string {
		return "--\n-- Name: " + name + "; Type: " + kind + "; Schema: public; Owner: -\n--\n\n" + sql + "\n\n\n"
	}
	open, end := "--\n-- PostgreSQL database dump\n--\n\n", "--\n-- PostgreSQL database dump complete\n--\n\n"
	check := entry("t t_n_check", "CHECK CONSTRAINT", "ALTER TABLE public.t ADD CONSTRAINT t_n_check CHECK ((n > 0)) NOT VALID;")
	key := entry("t t_pkey", "CONSTRAINT", "ALTER TABLE ONLY public.t ADD CONSTRAINT t_pkey PRIMARY KEY (id);")
	index := entry("t_n", "INDEX", "CREATE INDEX t_n ON public.t USING btree (n);")
	trigger := entry("t t_touch", "TRIGGER", "CREATE TRIGGER t_touch BEFORE UPDATE ON public.t FOR EACH ROW EXECUTE FUNCTION public.touch();")
	foreign := entry("u u_t_fkey", "FK CONSTRAINT", "ALTER TABLE ONLY public.u ADD CONSTRAINT u_t_fkey FOREIGN KEY (t) REFERENCES public.t(id);")
	update := "UPDATE public.t SET at = now() WHERE id IN ('1'::integer);"
	for _, row := range []struct {
		name    string
		entries []string
		indexes int
		want    []string // the entries with the update placed, or none where the text is refused
	}{
		{"before the trigger that follows the indexes", []string{key, index, trigger, foreign}, 2, []string{key, index, update + "\n", trigger, foreign}},
		{"after a check that stands before the indexes", []string{check, key, index, trigger}, 2, []string{check, key, index, update + "\n", trigger}},
		{"before the closing comment where no entry follows", []string{key, index}, 2, []string{key, index, update + "\n"}},
		{"before the first entry where no index stands", []string{trigger}, 0, []string{update + "\n", trigger}},
		{"a trigger before the indexes", []string{trigger, key, index}, 2, nil},
		{"an index apart from the others", []string{key, trigger, index}, 2, nil},
		{"more index entries than the list moved", []string{key, index}, 1, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			post := open + strings.Join(row.entries, "") + end
			got, err := afterTheIndexes(post, row.indexes, []string{update})
			switch {
			case row.want == nil && err == nil:
				t.Errorf("afterTheIndexes placed the statement in a text it should refuse:\n%s", got)
			case row.want != nil && err != nil:
				t.Errorf("afterTheIndexes refuses: %v", err)
			case row.want != nil && got != open+strings.Join(row.want, "")+end:
				t.Errorf("afterTheIndexes wrote:\n%s\nwant:\n%s", got, open+strings.Join(row.want, "")+end)
			}
			if unchanged, err := afterTheIndexes(post, row.indexes, nil); err != nil || unchanged != post {
				t.Errorf("afterTheIndexes with no statement changed the text or refused it: %v", err)
			}
		})
	}
}

func cutArgs(server, repo, from, release string, cut, version int, out string) []string {
	return []string{"cut", "--database-url", server, "--repo", repo, "--from", from, "--release", release,
		"--cut", strconv.Itoa(cut), "--version", strconv.Itoa(version), "--out", out}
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
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.sql"), filepath.Join(dir, "second.sql")
	for _, out := range []string{first, second} {
		if code, _, _ := runCommand(t, cutArgs(server, repo.dir, from, release, cut, cutVersion, out)...); code != exitDone {
			t.Fatalf("cut exited %d; want %d", code, exitDone)
		}
	}
	firstText, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	secondText, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstText) != string(secondText) {
		t.Fatalf("two cuts of one input wrote different bytes:\n%s", schemaDiffOf(string(firstText), string(secondText)))
	}
	name := strconv.Itoa(cutVersion) + "_baseline.up.sql"
	loaded, err := pgmigrate.Load(set.with(crafted{name: string(firstText)}).fs(), "migrations")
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
	} {
		if !strings.Contains(text, line) {
			t.Errorf("the baseline holds no line %q", line)
		}
	}
	if strings.Contains(text, "CLUSTER ON") {
		t.Error("the baseline marks an index clustered, which no replay does")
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
		if held := indexesWithCheckXmin(t, migrated(t, server, set.with(crafted{name: text})).url); len(held) > 0 {
			t.Errorf("a database the baseline built holds indexes with indcheckxmin: %v", held)
		}
		if held := indexesWithCheckXmin(t, migrated(t, server, set.with(crafted{name: updatesBeforeThePostData(t, text)})).url); !slices.Contains(held, "seeded_pkey") {
			t.Errorf("a database the baseline built with its UPDATE statements before its indexes holds indexes with indcheckxmin %v; want seeded_pkey among them", held)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		out := filepath.Join(t.TempDir(), "refused.sql")
		for _, row := range []struct {
			name          string
			from, release string
			cut, version  int
			want          []string
		}{
			{"a cut that is no file's version", from, release, 3, cutVersion, []string{"--cut 3", "no ordinary file"}},
			{"a version not above the set", from, release, cut, 10, []string{"--version 10", "not above"}},
			{"an invalid timestamp above the set", from, release, cut, 20261340000000, []string{"--version", "14-digit UTC timestamp"}},
			{"a --from main does not hold", side, release, cut, cutVersion, []string{side, "git fetch origin main"}},
			{"a --release main does not hold", from, side, cut, cutVersion, []string{side, "git fetch origin main"}},
			{"a --release that is not an ancestor of --from", release, from, 2, cutVersion, []string{from, "not an ancestor of " + release}},
		} {
			code, _, stderr := runCommand(t, cutArgs(server, repo.dir, row.from, row.release, row.cut, row.version, out)...)
			if code != exitNoAnswer {
				t.Errorf("%s: cut exited %d; want %d", row.name, code, exitNoAnswer)
			}
			for _, word := range row.want {
				if !strings.Contains(stderr, word) {
					t.Errorf("%s: the refusal names no %q", row.name, word)
				}
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("%s: the cut wrote %s (%v)", row.name, out, err)
			}
		}
	})

	login := loginOf(t, server)
	for _, row := range []struct {
		name, statement string
		want            []string
	}{
		{"a varying column of no kind", "create table rolled (id integer primary key, n double precision);\ninsert into rolled (id, n) values (1, random());\n", []string{"rolled.n", "0002_extra.up.sql:2", "random"}},
		{"a comment on a table", "comment on table t is 'a table';\n", []string{"comment on table t"}},
		{"a comment on a trigger", "comment on trigger trg on t is 'a trigger';\n", []string{"comment on trigger trg on table t"}},
		{"a grant on a table", "grant select on t to public;\n", []string{"privileges of table t"}},
		{"a grant on a column", "grant select (c) on t to public;\n", []string{"privileges of column c of table t"}},
		{"default privileges", "alter default privileges in schema public grant select on tables to public;\n", []string{"default privileges"}},
		{"a table of another owner", "alter table t owner to pg_database_owner;\n", []string{"owner of table t is pg_database_owner"}},
		{"a revoke on a function", "revoke execute on function f() from public;\n", []string{"privileges of function f()"}},
		{"a revoke on a type", "revoke usage on type ty from public;\n", []string{"privileges of type ty"}},
		{"a grant on a schema", "grant usage on schema s to public;\n", []string{"privileges of schema s"}},
		{"a function of another owner", "alter function f() owner to pg_database_owner;\n", []string{"owner of function f() is pg_database_owner"}},
		{"a type of another owner", "alter type ty owner to pg_database_owner;\n", []string{"owner of type ty is pg_database_owner"}},
		{"a schema of another owner", "alter schema s owner to pg_database_owner;\n", []string{"owner of schema s is pg_database_owner"}},
		{"a comment on schema public", "comment on schema public is 'another comment';\n", []string{"schema public", "another comment"}},
		{"a grant on schema public", "grant create on schema public to public;\n", []string{"schema public"}},
		{"schema public's owner", "alter schema public owner to " + login + ";\n", []string{"schema public", login}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			repo := newScratchRepo(t)
			commit := repo.commit(refusalSet(t).with(crafted{"0002_extra.up.sql": row.statement}))
			repo.setMain(commit)
			out := filepath.Join(t.TempDir(), "refused.sql")
			code, _, stderr := runCommand(t, cutArgs(server, repo.dir, commit, commit, 2, cutVersion, out)...)
			if code != exitNoAnswer {
				t.Errorf("cut exited %d; want %d", code, exitNoAnswer)
			}
			for _, word := range row.want {
				if !strings.Contains(stderr, word) {
					t.Errorf("the refusal names no %q", word)
				}
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("the cut wrote %s (%v)", out, err)
			}
		})
	}
}

func TestTheCutRefusesAReleaseThatHoldsOnlyTheSupersededFile(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	const oldName, newName = "0002_old.up.sql", "0003_new.up.sql"
	const oldSQL = "alter table cut_pair add column legacy text;\n"
	set := crafted{
		"0001_setup.up.sql": "create table cut_pair(id integer primary key);\n",
		oldName:             oldSQL,
		newName:             "-- pgmigrate:supersedes " + oldName + " sha256:" + pgmigrate.Checksum([]byte(oldSQL)) + "\ncreate table cut_new(id integer primary key);\n",
	}
	repo := newScratchRepo(t)
	neither := repo.commit(set.without(oldName, newName))
	onlyL := repo.commit(set.without(newName))
	both := repo.commit(set)
	repo.setMain(both)
	for _, tc := range []struct {
		name, release string
		refused       bool
	}{
		{"L without N", onlyL, true},
		{"N present", both, false},
		{"neither file", neither, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "baseline.sql")
			code, _, stderr := runCommand(t, cutArgs(server, repo.dir, both, tc.release, 3, cutVersion, out)...)
			if tc.refused {
				if code != exitNoAnswer || !strings.Contains(stderr, oldName) || !strings.Contains(stderr, newName) ||
					!strings.Contains(stderr, "--release") {
					t.Fatalf("cut accepted L-only proof release: exit=%d stderr=%s", code, stderr)
				}
				if _, err := os.Stat(out); !os.IsNotExist(err) {
					t.Fatalf("refused cut wrote output: %v", err)
				}
			} else if code != exitDone {
				t.Fatalf("cut refused compatible proof release: exit=%d stderr=%s", code, stderr)
			}
		})
		if tc.refused {
			t.Run(tc.name+" with N above the cut", func(t *testing.T) {
				out := filepath.Join(t.TempDir(), "baseline.sql")
				code, _, stderr := runCommand(t, cutArgs(server, repo.dir, both, tc.release, 1, cutVersion, out)...)
				if code != exitNoAnswer || !strings.Contains(stderr, oldName) || !strings.Contains(stderr, newName) || !strings.Contains(stderr, "--release") {
					t.Fatalf("cut below N accepted L-only proof release: exit=%d stderr=%s", code, stderr)
				}
				if _, err := os.Stat(out); !os.IsNotExist(err) {
					t.Fatalf("refused cut wrote output: %v", err)
				}
			})
		}
	}
}

func refusalSet(t *testing.T) crafted {
	return editedFixtureFile().with(crafted{
		"0001_objects.up.sql": "create table t (id integer primary key, c text);\n" +
			"create function trg_f() returns trigger language plpgsql as $$ begin return new; end $$;\n" +
			"create trigger trg before insert on t for each row execute function trg_f();\n" +
			"create function f() returns integer language sql as $$ select 1 $$;\n" +
			"create type ty as (a integer);\n" +
			"create schema s;\n",
	})
}

func loginOf(t *testing.T, server string) string {
	t.Helper()
	database := testDatabase(t, server)
	conn, err := connect(context.Background(), database.url)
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

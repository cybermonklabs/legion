package main

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// pg_dump writes the quoted SQL function before the table its body reads, so loading the dump
// requires check_function_bodies to be off.
func comparisonSet(t *testing.T) crafted {
	return editedFixtureFile().with(crafted{
		"0001_a.up.sql": "create table a_t (id integer primary key, v text);\ncreate index a_t_v on a_t (v);\ncreate index a_t_id_v on a_t (id, v);\n",
		"0002_seed.up.sql": "create sequence b_seq;\n" +
			"create table seed_t (id bigint primary key default nextval('b_seq'), label text not null);\n" +
			"insert into seed_t (label) values ('seed');\n",
		"0003_stamps.up.sql": "create table stamp_t (id integer primary key, at timestamptz not null default now());\n" +
			"insert into stamp_t (id) values (1);\n" +
			"create table fill_t (id integer primary key, migration_xid xid8 not null);\n" +
			"insert into fill_t (id, migration_xid) values (1, pg_current_xact_id());\n",
		"0004_reads.up.sql": "create function reads_a() returns bigint language sql stable as $$ select count(*) from a_t $$;\n" +
			"comment on column a_t.v is 'a value';\n",
	})
}

func TestTheComparisonFindsEachControl(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	set := comparisonSet(t)
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: commit, release: commit, cut: 4, version: cutVersion, lists: shipped})
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	name := strconv.Itoa(cutVersion) + "_baseline.up.sql"
	withBaseline := set.with(crafted{name: text})
	later := crafted{"20261211000000_later.up.sql": "create table later_t (id integer primary key, at timestamptz not null default now());\ninsert into later_t (id) values (1);\n"}
	head := withBaseline.with(later)
	source := set.load(t)

	a1, a2 := migrated(t, server, set), migrated(t, server, set)
	b := migrated(t, server, withBaseline)
	c0 := migrated(t, server, set.without("0004_reads.up.sql"))
	c0Rows, err := readVersionRows(ctx, c0.URL(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := copyDatabase(t, server, c0)
	cMigrated := migrateWithTexts(t, c.URL(), head)
	fresh1, fresh2 := migrated(t, server, head), migrated(t, server, head)

	history := func(t *testing.T, b testdb.Scratch, bMigrated error, baseline string) ([]finding, string) {
		t.Helper()
		var log strings.Builder
		o, err := compareHistory(ctx, &log, a1.URL(), a2.URL(), b.URL(), b.URL(), bMigrated, source, migration(t, set.with(crafted{name: baseline}).load(t), name), shipped)
		t.Logf("history log:\n%sfindings:%s", log.String(), findingsOf(o.findings))
		if err != nil {
			t.Fatalf("the history half has no answer: %v", err)
		}
		return o.findings, log.String()
	}
	upgrade := func(t *testing.T, c testdb.Scratch, cMigrated error, fresh1, fresh2 testdb.Scratch, head crafted) []finding {
		t.Helper()
		var log strings.Builder
		o, err := compareUpgrade(ctx, &log, c.URL(), c0Rows, cMigrated, fresh1.URL(), fresh2.URL(), head.load(t))
		t.Logf("upgrade log:\n%sfindings:%s", log.String(), findingsOf(o.findings))
		if err != nil {
			t.Fatalf("the upgrade half has no answer: %v", err)
		}
		return o.findings
	}

	t.Run("the unchanged baseline", func(t *testing.T) {
		findings, log := history(t, b, nil, text)
		if len(findings) > 0 {
			t.Errorf("the history half finds:%s", findingsOf(findings))
		}
		if !strings.Contains(log, "CREATE TABLE public.schema_migrations") {
			t.Error("the log of the lines the round trip absorbed holds no CREATE TABLE public.schema_migrations")
		}
		if findings := upgrade(t, c, cMigrated, fresh1, fresh2, head); len(findings) > 0 {
			t.Errorf("the upgrade half finds:%s", findingsOf(findings))
		}
	})

	t.Run("a column of B's schema_migrations alone", func(t *testing.T) {
		extra := copyDatabase(t, server, b)
		execOn(t, extra.URL(), "alter table schema_migrations add column extra text")
		findings, log := history(t, extra, nil, text)
		if len(findings) > 0 {
			t.Errorf("the history half finds:%s", findingsOf(findings))
		}
		if !strings.Contains(log, "extra") {
			t.Error("the history half does not log the column B has and A1 lacks")
		}
	})

	t.Run("a column of C's schema_migrations alone", func(t *testing.T) {
		extra := copyDatabase(t, server, c)
		execOn(t, extra.URL(), "alter table schema_migrations add column extra text")
		if findings := upgrade(t, extra, nil, fresh1, fresh2, head); len(findings) > 0 {
			t.Errorf("the upgrade half finds:%s", findingsOf(findings))
		}
	})

	t.Run("a C0 row's applied_at changed in C", func(t *testing.T) {
		changed := copyDatabase(t, server, c)
		execOn(t, changed.URL(), "update schema_migrations set applied_at = applied_at + interval '1 second' where version = 1")
		if findings := upgrade(t, changed, nil, fresh1, fresh2, head); !hasFinding(findings, "versions", "version 1", "applied_at") {
			t.Errorf("the upgrade half does not name version 1's applied_at; findings:%s", findingsOf(findings))
		}
	})

	t.Run("a covered file is gone from the set, and C lacks its row", func(t *testing.T) {
		lacking := copyDatabase(t, server, c)
		execOn(t, lacking.URL(), "delete from schema_migrations where version = 4")
		findings, err := checkNothingOwed(ctx, "C", lacking.URL(), head.without("0004_reads.up.sql").load(t))
		if err != nil || !hasFinding(findings, "pending", "C lacks versions", "(1, the first 4)") {
			t.Errorf("checkNothingOwed answers the error %v and does not name version 4; findings:%s", err, findingsOf(findings))
		}
	})

	t.Run("one of B's ordinary rows' checksum changed", func(t *testing.T) {
		changed := copyDatabase(t, server, b)
		execOn(t, changed.URL(), "update schema_migrations set checksum = repeat('0', 64) where version = 10")
		if findings, _ := history(t, changed, nil, text); !hasFinding(findings, "versions", "version 10", "checksum") {
			t.Errorf("the history half does not name version 10's checksum; findings:%s", findingsOf(findings))
		}
	})

	t.Run("an extension version differs", func(t *testing.T) {
		changed := copyDatabase(t, server, b)
		execOn(t, changed.URL(), "update pg_extension set extversion = '0.0-probe' where extname = 'plpgsql'")
		if findings, _ := history(t, changed, nil, text); !hasFinding(findings, "extensions", "plpgsql", "0.0-probe") {
			t.Errorf("the history half does not name plpgsql's changed version; findings:%s", findingsOf(findings))
		}
		upgraded := copyDatabase(t, server, c)
		execOn(t, upgraded.URL(), "update pg_extension set extversion = '0.0-probe' where extname = 'plpgsql'")
		if findings := upgrade(t, upgraded, nil, fresh1, fresh2, head); !hasFinding(findings, "extensions", "plpgsql", "0.0-probe") {
			t.Errorf("the upgrade half does not name plpgsql's changed version; findings:%s", findingsOf(findings))
		}
	})

	for _, row := range []struct {
		name, line, check string
		words             []string
	}{
		{"a baseline without the index", "CREATE INDEX a_t_v ON public.a_t USING btree (v);\n", "schema", []string{"a_t_v"}},
		{"a baseline without the seed row", "INSERT INTO public.seed_t (id, label) VALUES (1, 'seed');\n", "rows", []string{"seed_t"}},
		{"a baseline without the sequence's setval", "SELECT pg_catalog.setval('public.b_seq', 1, true);\n", "sequences", []string{"b_seq"}},
		{"a baseline without the UPDATE", "UPDATE public.stamp_t SET at = now() WHERE id IN ('1'::integer);\n", "assertion", []string{"stamp_t.at"}},
		{"a baseline without the comment", "COMMENT ON COLUMN public.a_t.v IS 'a value';\n", "schema", []string{"comments", "-COMMENT ON COLUMN public.a_t.v IS 'a value'"}},
		{"a baseline without one manifest line", pgmigrate.CoveredRecord(migration(t, source, "0002_seed.up.sql")).Line() + "\n", "coverage", []string{"0002_seed.up.sql"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			doctored := removeLine(t, text, row.line)
			bad := testDatabase(t, server)
			badMigrated := migrateWithTexts(t, bad.URL(), set.with(crafted{name: doctored}))
			if row.check != "coverage" && badMigrated != nil {
				t.Fatalf("the runner does not load the doctored baseline: %v", badMigrated)
			}
			if findings, _ := history(t, bad, badMigrated, doctored); !hasFinding(findings, row.check, row.words...) {
				t.Errorf("the history half finds no %s naming %q; findings:%s", row.check, row.words, findingsOf(findings))
			}
		})
	}

	t.Run("a baseline that builds a_t's indexes in the order of their names", func(t *testing.T) {
		built, byName := "CREATE INDEX a_t_v ON public.a_t USING btree (v);\n", "CREATE INDEX a_t_id_v ON public.a_t USING btree (id, v);\n"
		if at := strings.Index(text, built); at < 0 || strings.Index(text, byName) < at {
			t.Fatalf("the cut does not build a_t_v before a_t_id_v, as 0001_a.up.sql does; baseline:\n%s", text)
		}
		doctored := strings.Replace(removeLine(t, text, built), byName, byName+built, 1)
		bad := testDatabase(t, server)
		if err := migrateWithTexts(t, bad.URL(), set.with(crafted{name: doctored})); err != nil {
			t.Fatalf("the runner does not load the doctored baseline: %v", err)
		}
		if findings, _ := history(t, bad, nil, doctored); !hasFinding(findings, "indexes", "a_t_v", "a_t_id_v") {
			t.Errorf("the history half finds no indexes naming a_t_v and a_t_id_v; findings:%s", findingsOf(findings))
		}
	})

	// stamp_t and fill_t each hold a row on a page with room and an index on no column their
	// UPDATE sets, so the UPDATE is HOT where it runs before the index is built.
	t.Run("a baseline that updates its tables before their indexes", func(t *testing.T) {
		doctored := updatesBeforeThePostData(t, text)
		bad := testDatabase(t, server)
		if err := migrateWithTexts(t, bad.URL(), set.with(crafted{name: doctored})); err != nil {
			t.Fatalf("the runner does not load the doctored baseline: %v", err)
		}
		if findings, _ := history(t, bad, nil, doctored); !hasFinding(findings, "indexes", "stamp_t_pkey", "indcheckxmin", "A1") {
			t.Errorf("the history half finds no indexes naming stamp_t_pkey's indcheckxmin; findings:%s", findingsOf(findings))
		}
		doctoredHead := set.with(crafted{name: doctored}).with(later)
		badFresh1, badFresh2 := migrated(t, server, doctoredHead), migrated(t, server, doctoredHead)
		if findings := upgrade(t, c, cMigrated, badFresh1, badFresh2, doctoredHead); !hasFinding(findings, "indexes", "stamp_t_pkey", "indcheckxmin", "the fresh database") {
			t.Errorf("the upgrade half finds no indexes naming stamp_t_pkey's indcheckxmin; findings:%s", findingsOf(findings))
		}
	})

	t.Run("C lacks a lower file that indexes a table a higher file indexes too", func(t *testing.T) {
		lower := crafted{"20261212000000_lower.up.sql": "create index a_t_lower on a_t (id desc);\n"}
		higher := crafted{"20261213000000_higher.up.sql": "create index a_t_higher on a_t (v desc);\n"}
		late := withBaseline.with(lower).with(higher)
		released := migrated(t, server, set.with(higher))
		releasedRows, err := readVersionRows(ctx, released.URL(), nil)
		if err != nil {
			t.Fatal(err)
		}
		lateMigrated := migrateWithTexts(t, released.URL(), late)
		var log strings.Builder
		o, err := compareUpgrade(ctx, &log, released.URL(), releasedRows, lateMigrated, migrated(t, server, late).URL(), migrated(t, server, late).URL(), late.load(t))
		findings := o.findings
		t.Logf("upgrade log:\n%sfindings:%s", log.String(), findingsOf(findings))
		if err != nil {
			t.Fatalf("the upgrade half has no answer: %v", err)
		}
		if len(findings) > 0 {
			t.Errorf("the upgrade half refuses a database that built a_t_lower after a_t_higher:%s", findingsOf(findings))
		}
	})

	t.Run("a later file that writes clock_timestamp()", func(t *testing.T) {
		clocked := withBaseline.with(crafted{"20261211000000_clock.up.sql": "create table clock_t (id integer primary key, at timestamptz not null default clock_timestamp());\ninsert into clock_t (id) values (1);\n"})
		over := copyDatabase(t, server, c0)
		overMigrated := migrateWithTexts(t, over.URL(), clocked)
		clocked1, clocked2 := migrated(t, server, clocked), migrated(t, server, clocked)
		if findings := upgrade(t, over, overMigrated, clocked1, clocked2, clocked); len(findings) > 0 {
			t.Errorf("the upgrade half refuses clock_t.at, which its file's clock wrote:%s", findingsOf(findings))
		}
		execOn(t, over.URL(), "update clock_t set at = (select applied_at from schema_migrations where version = 20261211000000) - interval '1 microsecond'")
		if findings := upgrade(t, over, overMigrated, clocked1, clocked2, clocked); !hasFinding(findings, "assertion", "clock_t.at in C") {
			t.Errorf("the upgrade half finds no assertion naming clock_t.at in C, whose cell lies before its file ran; findings:%s", findingsOf(findings))
		}
		execOn(t, over.URL(), "update clock_t set at = clock_timestamp() + interval '1 day'")
		if findings := upgrade(t, over, overMigrated, clocked1, clocked2, clocked); !hasFinding(findings, "assertion", "clock_t.at in C") {
			t.Errorf("the upgrade half finds no assertion naming clock_t.at in C, whose cell lies after the check; findings:%s", findingsOf(findings))
		}
	})

	t.Run("the baseline's text run over C0", func(t *testing.T) {
		over := copyDatabase(t, server, c0)
		ran := execInTransaction(ctx, over.URL(), text)
		findings := upgrade(t, over, ran, fresh1, fresh2, head)
		if !hasFinding(findings, "migration", pgerrcode.DuplicateTable, "a_t") {
			t.Errorf("the upgrade half does not fail on the existing table a_t; findings:%s", findingsOf(findings))
		}
	})
}

const graphFacts = "create table graph_tuples (seq bigserial primary key, from_kind text not null, from_id text not null, kind text not null, " +
	"to_kind text not null, to_id text not null, source_event bigint not null default 0, at timestamptz not null default '2026-01-01 00:00:00+00');\n" +
	"insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id) values "

func TestTheProofComparesASchemaFactByItsPlaceInItsHistory(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	const (
		role     = "('attribute', 'plan_task/role', 'since', 'value', '24')"
		roleNext = "('attribute', 'plan_task/role', 'since', 'value', '25')"
		task     = "('supertag', 'plan_task', 'since', 'value', '24')"
		early    = "('block', 'early', 'part_of', 'lens', 'one-lens')"
		late     = "('block', 'late', 'part_of', 'lens', 'one-lens')"
	)
	for _, row := range []struct {
		name            string
		fresh, upgraded []string
		renumber        string
		words           []string
	}{
		{"two subjects' facts in another order", []string{role, task, roleNext}, []string{task, role, roleNext}, "", nil},
		{"two facts of one subject and predicate in another order", []string{role, roleNext}, []string{roleNext, role}, "", []string{"to_id", "plan_task/role", "since"}},
		{"a missing fact", []string{role, roleNext, task}, []string{role, task}, "", []string{"plan_task/role", "in the fresh database and not in C"}},
		{"an extra fact", []string{role, task}, []string{role, task, roleNext}, "", []string{"plan_task/role", "in C and not in the fresh database"}},
		{"a fact numbered above the sequence", []string{role, task}, []string{role, task}, "update graph_tuples set seq = 9 where from_id = 'plan_task'", []string{`number ["9"]`, "plan_task", "in C and not in the fresh database"}},
		{"two findings of a lens in another order", []string{early, late}, []string{late, early}, "", []string{"from_id", "early", "late"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fresh, upgraded := testDatabase(t, server), testDatabase(t, server)
			execOn(t, fresh.URL(), graphFacts+strings.Join(row.fresh, ", "))
			execOn(t, upgraded.URL(), graphFacts+strings.Join(row.upgraded, ", ")+";\n"+row.renumber)
			findings, err := compareRows(ctx, "the fresh database", fresh.URL(), "C", upgraded.URL(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if row.words == nil && len(findings) > 0 {
				t.Errorf("the rows differ:%s", findingsOf(findings))
			}
			if row.words != nil && !hasFinding(findings, "rows", row.words...) {
				t.Errorf("no finding names %q; findings:%s", row.words, findingsOf(findings))
			}
		})
	}
}

func TestTheProofReadsAVaryingFactAtItsPlaceInItsHistory(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	const (
		versions = "create table schema_migrations (version bigint primary key, applied_at timestamptz not null);\ninsert into schema_migrations values (1, now());\n"
		stamped  = "('attribute', 'stamped', 'since', 'value', '24')"
		dated    = "('attribute', 'dated', 'since', 'value', '24')"
		stamp    = ";\nupdate graph_tuples set at = now() where from_id = 'stamped'"
	)
	first, second, c := testDatabase(t, server), testDatabase(t, server), testDatabase(t, server)
	for _, fresh := range []testdb.Scratch{first, second} {
		execOn(t, fresh.URL(), versions+graphFacts+stamped+", "+dated+stamp)
	}
	execOn(t, c.URL(), versions+graphFacts+dated+", "+stamped+stamp)
	varying, problem, err := varyingColumns(ctx, first.URL(), second.URL())
	if err != nil || problem != "" {
		t.Fatalf("read the varying cells of the fresh databases: %v %s", err, problem)
	}
	at := column{Schema: "public", Table: "graph_tuples", Column: "at"}
	if len(varying) != 1 || len(varying[at]) != 1 {
		t.Fatalf("the fresh databases vary at %v; want one cell of %s", varying, at)
	}
	check := func() []finding {
		t.Helper()
		findings, err := checkKind(ctx, c.URL(), "C", atTheCheck, at, varyingKind{kind: &transactionTime, versions: []int{1}}, varying[at])
		if err != nil {
			t.Fatal(err)
		}
		return findings
	}
	if findings := check(); len(findings) > 0 {
		t.Errorf("the stamped fact fails its assertion where another number holds it:%s", findingsOf(findings))
	}
	execOn(t, c.URL(), "update graph_tuples set at = '2026-01-01 00:00:00+00' where from_id = 'stamped'")
	if findings := check(); !hasFinding(findings, "assertion", "graph_tuples.at in C") {
		t.Errorf("a stamped fact at a fixed time passes its assertion; findings:%s", findingsOf(findings))
	}
	execOn(t, c.URL(), "delete from graph_tuples where from_id = 'stamped'")
	if findings := check(); !hasFinding(findings, "assertion", "C holds no row", "stamped") {
		t.Errorf("no finding names the stamped fact that C lacks; findings:%s", findingsOf(findings))
	}
}

func TestTheProofComparesEachCellThatHoldsAFixedTimeInAColumnWithAClock(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	rows := func() string {
		database := testDatabase(t, server)
		execOn(t, database.URL(), "create table stamps (id integer primary key, at timestamptz not null);\ninsert into stamps values (1, now()), (2, '2026-01-01 00:00:00+00');\n")
		return database.URL()
	}
	first, second, c := rows(), rows(), rows()
	varying, problem, err := varyingColumns(ctx, first, second)
	if err != nil || problem != "" {
		t.Fatalf("read the varying cells of the fresh databases: %v %s", err, problem)
	}
	findings, err := compareRows(ctx, "the fresh database", first, "C", c, varying)
	if err != nil || len(findings) > 0 {
		t.Fatalf("compareRows answers the error %v and finds:%s; want only the clock to differ", err, findingsOf(findings))
	}
	execOn(t, c, "update stamps set at = '2026-02-02 00:00:00+00' where id = 2")
	findings, err = compareRows(ctx, "the fresh database", first, "C", c, varying)
	if err != nil || !hasFinding(findings, "rows", "stamps", `["2"]`) {
		t.Errorf("compareRows answers the error %v and finds:%s; want the fixed time of row 2", err, findingsOf(findings))
	}
}

func TestAReadThatFailsLeavesTheProofWithNoAnswer(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()

	t.Run("the history half", func(t *testing.T) {
		t.Parallel()
		set := comparisonSet(t)
		repo := newScratchRepo(t)
		commit := repo.commit(set)
		repo.setMain(commit)
		text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: commit, release: commit, cut: 4, version: cutVersion, lists: shipped})
		if err != nil {
			t.Fatalf("cut: %v", err)
		}
		withBaseline := set.with(crafted{baselineName(cutVersion): text})
		head := withBaseline.load(t)
		source := set.load(t)
		baseline := migration(t, head, baselineName(cutVersion))
		a1, a2 := migrated(t, server, set), migrated(t, server, set)
		b := migrated(t, server, withBaseline)
		if err := b.Drop(ctx, server); err != nil {
			t.Fatal(err)
		}

		log := &testLog{t: t}
		o, err := compareHistory(ctx, log, a1.URL(), a2.URL(), b.URL(), b.URL(), nil, source, baseline, shipped)
		if err == nil || !strings.Contains(err.Error(), " in B: ") {
			t.Errorf("compareHistory answers the error %v; want one that names a read of B", err)
		}
		if len(o.findings) > 0 {
			t.Errorf("compareHistory finds:%s", findingsOf(o.findings))
		}
		var printed strings.Builder
		(&proof{log: &printed}).report("the history", historyChecks, o, err)
		t.Logf("report:\n%s", printed.String())
		var got []string
		for line := range strings.Lines(printed.String()) {
			if rest, ok := strings.CutPrefix(line, "prove: the history: "); ok {
				check, status, _ := strings.Cut(strings.TrimSpace(rest), ": ")
				status, _, _ = strings.Cut(status, ":")
				got = append(got, check+": "+status)
			}
		}
		want := []string{"coverage: ok", "migration: ok", "varying: ok", "kind: ok", "assertion: no answer",
			"rows: not run", "schema: not run", "extensions: not run", "indexes: not run", "sequences: not run", "settings: not run", "version rights: not run", "rights: not run", "versions: not run"}
		if !slices.Equal(got, want) {
			t.Errorf("report prints %q; want %q", got, want)
		}

		varying, _, err := varyingColumns(ctx, a1.URL(), a2.URL())
		if err != nil {
			t.Fatal(err)
		}
		kinds, _, _ := kindsOf(source, varying)
		a1Rows, err := readVersionRows(ctx, a1.URL(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, read := range []step{
			{"checkKinds", func() ([]finding, error) {
				return checkKinds(ctx, [][2]string{{"B", b.URL()}}, atTheCheck, varying, kinds)
			}},
			{"compareRows", func() ([]finding, error) { return compareRows(ctx, "A1", a1.URL(), "B", b.URL(), varying) }},
			{"compareSchemas", func() ([]finding, error) { return compareSchemas(ctx, log, "A1", a1.URL(), "B", b.URL()) }},
			{"compareCatalogs", func() ([]finding, error) { return compareCatalogs(ctx, log, "A1", a1.URL(), "B", b.URL(), inOIDOrder) }},
			{"compareIndexUse", func() ([]finding, error) { return compareIndexUse(ctx, "B", b.URL(), "A1", a1.URL()) }},
			{"compareRights", func() ([]finding, error) {
				return compareRights(ctx, log, a2.URL(), b.URL(), baseline, []string{"PUBLIC"})
			}},
			{"compareHistoryVersions", func() ([]finding, error) { return compareHistoryVersions(ctx, log, a1.URL(), b.URL(), baseline) }},
			{"compareUpgradeVersions", func() ([]finding, error) { return compareUpgradeVersions(ctx, log, b.URL(), a1Rows, head) }},
			{"checkNothingOwed", func() ([]finding, error) { return checkNothingOwed(ctx, "B", b.URL(), head) }},
		} {
			if found, err := read.run(); err == nil || len(found) > 0 {
				t.Errorf("%s over a database it cannot read answers the error %v and finds:%s; want an error and no finding", read.name, err, findingsOf(found))
			}
		}
	})

	t.Run("a proof whose read fails", func(t *testing.T) {
		t.Parallel()
		set := crafted{"0001_a.up.sql": "create table a (id integer primary key);\n"}
		repo := newScratchRepo(t)
		commit := repo.commit(set)
		repo.setMain(commit)
		text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: commit, release: commit, cut: 1, version: cutVersion})
		if err != nil {
			t.Fatalf("cut: %v", err)
		}
		files := set.with(crafted{baselineName(cutVersion): text}).fs()
		unreadable := func() (headSet, error) {
			migrations, err := pgmigrate.Load(files, "migrations")
			if err != nil {
				return headSet{}, err
			}
			return headSet{migrations: migrations, migrate: func(ctx context.Context, opened *store.Store) error {
				if err := migrateSet(ctx, opened, files, nil); err != nil {
					return err
				}
				_, err := opened.Pool.Exec(ctx, "drop table schema_migrations")
				return err
			}}, nil
		}
		var stdout, stderr bytes.Buffer
		code := runProve(t.Context(), []string{"--database-url", server, "--repo", repo.dir}, &stdout, &stderr, unreadable)
		t.Logf("baseline prove exited %d\nstdout:\n%sstderr:\n%s", code, stdout.String(), stderr.String())
		if code != exitNoAnswer {
			t.Errorf("prove exited %d; want %d", code, exitNoAnswer)
		}
		if !strings.Contains(stderr.String(), "prove: no answer: the upgrade: ") {
			t.Error("prove prints no line saying the upgrade has no answer")
		}
		versions := "prove: the upgrade from " + commit + ": versions: "
		if !strings.Contains(stdout.String(), versions+"no answer: ") {
			t.Error("prove prints no answer for the upgrade half's versions check")
		}
		for _, status := range []string{versions + "FAILED", versions + "ok"} {
			if strings.Contains(stdout.String(), status) {
				t.Errorf("prove prints %q for a check whose read failed", status)
			}
		}
	})
}

func removeLine(t *testing.T, text, line string) string {
	t.Helper()
	at := strings.Index(text, line)
	if at < 0 || (at > 0 && text[at-1] != '\n') {
		t.Fatalf("the baseline holds no line %q", line)
	}
	end := strings.IndexByte(text[at:], '\n')
	return text[:at] + text[at+end+1:]
}

func execOn(t *testing.T, databaseURL, statement string) {
	t.Helper()
	ctx := context.Background()
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func execInTransaction(ctx context.Context, databaseURL, text string) error {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, text); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

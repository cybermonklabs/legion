package main

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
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
		"0004_reads.up.sql": "create function reads_a() returns bigint language sql stable as $$ select count(*) from a_t $$;\n",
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
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: 4, version: cutVersion, guards: guards})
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
	c0Rows, err := readVersionRows(ctx, c0.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := copyDatabase(t, server, c0)
	cMigrated := migrateWithTexts(t, c.url, head)
	fresh1, fresh2 := migrated(t, server, head), migrated(t, server, head)

	history := func(t *testing.T, b scratchDatabase, bMigrated error, baseline string) ([]finding, string) {
		t.Helper()
		var log strings.Builder
		findings := compareHistory(ctx, &log, a1.url, a2.url, b.url, bMigrated, source, migration(t, set.with(crafted{name: baseline}).load(t), name))
		t.Logf("history log:\n%sfindings:%s", log.String(), findingsOf(findings))
		return findings, log.String()
	}
	upgrade := func(t *testing.T, c scratchDatabase, cMigrated error, fresh1, fresh2 scratchDatabase, baseline string, head crafted) []finding {
		t.Helper()
		var log strings.Builder
		findings := compareUpgrade(ctx, &log, c.url, c0Rows, cMigrated, fresh1.url, fresh2.url, source, migration(t, set.with(crafted{name: baseline}).load(t), name), head.load(t))
		t.Logf("upgrade log:\n%sfindings:%s", log.String(), findingsOf(findings))
		return findings
	}

	t.Run("the unchanged baseline", func(t *testing.T) {
		findings, log := history(t, b, nil, text)
		if len(findings) > 0 {
			t.Errorf("the history half finds:%s", findingsOf(findings))
		}
		if !strings.Contains(log, "CREATE TABLE public.schema_migrations") {
			t.Error("the log of the lines the round trip absorbed holds no CREATE TABLE public.schema_migrations")
		}
		if findings := upgrade(t, c, cMigrated, fresh1, fresh2, text, head); len(findings) > 0 {
			t.Errorf("the upgrade half finds:%s", findingsOf(findings))
		}
	})

	t.Run("a column of B's schema_migrations alone", func(t *testing.T) {
		extra := copyDatabase(t, server, b)
		execOn(t, extra.url, "alter table schema_migrations add column extra text")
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
		execOn(t, extra.url, "alter table schema_migrations add column extra text")
		if findings := upgrade(t, extra, nil, fresh1, fresh2, text, head); len(findings) > 0 {
			t.Errorf("the upgrade half finds:%s", findingsOf(findings))
		}
	})

	t.Run("a C0 row's applied_at changed in C", func(t *testing.T) {
		changed := copyDatabase(t, server, c)
		execOn(t, changed.url, "update schema_migrations set applied_at = applied_at + interval '1 second' where version = 1")
		if findings := upgrade(t, changed, nil, fresh1, fresh2, text, head); !hasFinding(findings, "versions", "version 1", "applied_at") {
			t.Errorf("the upgrade half does not name version 1's applied_at; findings:%s", findingsOf(findings))
		}
	})

	t.Run("one of B's ordinary rows' checksum changed", func(t *testing.T) {
		changed := copyDatabase(t, server, b)
		execOn(t, changed.url, "update schema_migrations set checksum = repeat('0', 64) where version = 10")
		if findings, _ := history(t, changed, nil, text); !hasFinding(findings, "versions", "version 10", "checksum") {
			t.Errorf("the history half does not name version 10's checksum; findings:%s", findingsOf(findings))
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
		{"a baseline without one manifest line", pgmigrate.CoveredRecord(migration(t, source, "0002_seed.up.sql")).Line() + "\n", "coverage", []string{"0002_seed.up.sql"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			doctored := removeLine(t, text, row.line)
			bad := testDatabase(t, server)
			badMigrated := migrateWithTexts(t, bad.url, set.with(crafted{name: doctored}))
			if row.check != "coverage" && badMigrated != nil {
				t.Fatalf("the runner does not load the doctored baseline: %v", badMigrated)
			}
			if findings, _ := history(t, bad, badMigrated, doctored); !hasFinding(findings, row.check, row.words...) {
				t.Errorf("the history half finds no %s naming %q; findings:%s", row.check, row.words, findingsOf(findings))
			}
			if row.check == "coverage" {
				if findings := upgrade(t, c, cMigrated, fresh1, fresh2, doctored, head); !hasFinding(findings, row.check, row.words...) {
					t.Errorf("the upgrade half finds no %s naming %q; findings:%s", row.check, row.words, findingsOf(findings))
				}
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
		if err := migrateWithTexts(t, bad.url, set.with(crafted{name: doctored})); err != nil {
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
		if err := migrateWithTexts(t, bad.url, set.with(crafted{name: doctored})); err != nil {
			t.Fatalf("the runner does not load the doctored baseline: %v", err)
		}
		if findings, _ := history(t, bad, nil, doctored); !hasFinding(findings, "indexes", "stamp_t_pkey", "indcheckxmin", "A1") {
			t.Errorf("the history half finds no indexes naming stamp_t_pkey's indcheckxmin; findings:%s", findingsOf(findings))
		}
		doctoredHead := set.with(crafted{name: doctored}).with(later)
		badFresh1, badFresh2 := migrated(t, server, doctoredHead), migrated(t, server, doctoredHead)
		if findings := upgrade(t, c, cMigrated, badFresh1, badFresh2, doctored, doctoredHead); !hasFinding(findings, "indexes", "stamp_t_pkey", "indcheckxmin", "the fresh database") {
			t.Errorf("the upgrade half finds no indexes naming stamp_t_pkey's indcheckxmin; findings:%s", findingsOf(findings))
		}
	})

	t.Run("C lacks a lower file that indexes a table a higher file indexes too", func(t *testing.T) {
		lower := crafted{"20261212000000_lower.up.sql": "create index a_t_lower on a_t (id desc);\n"}
		higher := crafted{"20261213000000_higher.up.sql": "create index a_t_higher on a_t (v desc);\n"}
		late := withBaseline.with(lower).with(higher)
		released := migrated(t, server, set.with(higher))
		releasedRows, err := readVersionRows(ctx, released.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		lateMigrated := migrateWithTexts(t, released.url, late)
		var log strings.Builder
		findings := compareUpgrade(ctx, &log, released.url, releasedRows, lateMigrated, migrated(t, server, late).url, migrated(t, server, late).url, source, migration(t, late.load(t), name), late.load(t))
		t.Logf("upgrade log:\n%sfindings:%s", log.String(), findingsOf(findings))
		if len(findings) > 0 {
			t.Errorf("the upgrade half refuses a database that built a_t_lower after a_t_higher:%s", findingsOf(findings))
		}
	})

	t.Run("a later file that writes clock_timestamp()", func(t *testing.T) {
		clocked := withBaseline.with(crafted{"20261211000000_clock.up.sql": "create table clock_t (id integer primary key, at timestamptz not null default clock_timestamp());\ninsert into clock_t (id) values (1);\n"})
		over := copyDatabase(t, server, c0)
		overMigrated := migrateWithTexts(t, over.url, clocked)
		clocked1, clocked2 := migrated(t, server, clocked), migrated(t, server, clocked)
		if findings := upgrade(t, over, overMigrated, clocked1, clocked2, text, clocked); len(findings) > 0 {
			t.Errorf("the upgrade half refuses clock_t.at, which its file's clock wrote:%s", findingsOf(findings))
		}
		execOn(t, over.url, "update clock_t set at = (select applied_at from schema_migrations where version = 20261211000000) - interval '1 microsecond'")
		if findings := upgrade(t, over, overMigrated, clocked1, clocked2, text, clocked); !hasFinding(findings, "assertion", "clock_t.at in C") {
			t.Errorf("the upgrade half finds no assertion naming clock_t.at in C, whose cell lies before its file ran; findings:%s", findingsOf(findings))
		}
		execOn(t, over.url, "update clock_t set at = clock_timestamp() + interval '1 day'")
		if findings := upgrade(t, over, overMigrated, clocked1, clocked2, text, clocked); !hasFinding(findings, "assertion", "clock_t.at in C") {
			t.Errorf("the upgrade half finds no assertion naming clock_t.at in C, whose cell lies after the check; findings:%s", findingsOf(findings))
		}
	})

	t.Run("the baseline's text run over C0", func(t *testing.T) {
		over := copyDatabase(t, server, c0)
		ran := execInTransaction(ctx, over.url, text)
		findings := upgrade(t, over, ran, fresh1, fresh2, text, head)
		if !hasFinding(findings, "migration", "42P07", "a_t") {
			t.Errorf("the upgrade half does not fail on the existing table a_t; findings:%s", findingsOf(findings))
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
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func execInTransaction(ctx context.Context, databaseURL, text string) error {
	conn, err := connect(ctx, databaseURL)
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

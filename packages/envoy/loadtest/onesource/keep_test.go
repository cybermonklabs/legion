package onesource_test

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestARunJudgesTheTwoSetsAndTheirControl(t *testing.T) {
	t.Parallel()
	const (
		another = "a row is another one after the migration"
		none    = "the server showed no row of a kind"
		apart   = "a fact by the server is another one than by the graph"
		broken  = "the server failed to show a row, so nobody compared what it shows"
	)
	for _, c := range []struct {
		name  string
		spoil func(m *onesource.Marks, first, second map[onesource.Word]*onesource.Saving)
		want  []string
		named string
	}{
		{"both sets are the same", func(*onesource.Marks, map[onesource.Word]*onesource.Saving, map[onesource.Word]*onesource.Saving) {}, nil, ""},
		{"a row that the control does not touch", func(m *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			second["comment"].Rows[otherComment] = onesource.MarksOf(m, `{"comment": {"author": {"id": "u"}, "body": "a-planted-word"}}`)
		}, []string{another}, otherComment},
		{"the row that the control changes", func(m *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			second["question"].Rows[keptAsk] = onesource.MarksOf(m, `{"ask": {"state": "resolved"}}`)
		}, []string{another, "no row is left for the control"}, keptAsk},
		{"a lost row", func(_ *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			delete(second["queued run"].Rows, keptRun)
		}, []string{another}, keptRun},
		{"no row that anybody sees", func(_ *onesource.Marks, first, _ map[onesource.Word]*onesource.Saving) {
			first["queued run"].Read = 0
		}, []string{none}, ""},
		{"a fact that the graph has otherwise", func(_ *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			second["question"].Differ = []onesource.Difference{{Kind: "question", ID: keptAsk, Fields: []string{"state"}}}
		}, []string{apart}, ""},
		{"a row that the server of the older build failed to show", func(_ *onesource.Marks, first, _ map[onesource.Word]*onesource.Saving) {
			first["comment"].Failed = []onesource.Difference{{Kind: "comment", ID: keptComment}}
		}, []string{broken}, ""},
		{"a row that the server of the head failed to show", func(_ *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			second["comment"].Failed = []onesource.Difference{{Kind: "comment", ID: keptComment}}
		}, []string{broken}, ""},
	} {
		m := onesource.NewMarks()
		m.Names = map[string]bool{"comment": true, "ask": true, "author": true, "id": true, "state": true}
		set := func() map[onesource.Word]*onesource.Saving {
			return map[onesource.Word]*onesource.Saving{
				"comment": {Read: 2, Rows: onesource.Rows{
					keptComment: onesource.MarksOf(m, `{"comment": {"author": {"id": "u"}, "body": ""}}`), otherComment: onesource.MarksOf(m, `{"comment": {"author": {"id": "u"}, "body": ""}}`)}},
				"question":   {Read: 1, Rows: onesource.Rows{keptAsk: onesource.MarksOf(m, `{"ask": {"state": "open"}}`)}},
				"queued run": {Read: 1, Rows: onesource.Rows{keptRun: onesource.MarksOf(m, `{"id": "r1"}`)}},
			}
		}
		first, second := set(), set()
		c.spoil(m, first, second)
		var log bytes.Buffer
		k := &onesource.Keep{Station: &onesource.Station{Log: onesource.NewLog(&log, time.Now)}, Saver: onesource.Saver{Marks: m}, Builds: []onesource.Build{"older", "head"}}
		wrong, err := onesource.WrongOf(k, first, second)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, one := range wrong {
			got = append(got, string(one))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: wrong are %q; want %q", c.name, got, c.want)
		}
		if named := strings.Contains(log.String(), `"a row that differs"`); named != (c.named != "") || c.named != "" && !strings.Contains(log.String(), `"id":"`+c.named) {
			t.Errorf("%s: the log names no row %q: %s", c.name, c.named, log.String())
		}
		if strings.Contains(log.String(), "a-planted-word") {
			t.Errorf("%s: the log holds a text of a row", c.name)
		}
	}
}

func TestAnEarlierBuildHasItsTimesAndItsWorkerDoesWhatItOwes(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	conn := connected(t)
	mustExec(t, conn, `drop table if exists public.moved_posts_copy; drop table if exists public.index_build_declarations cascade; update search_upkeep_state set activated_at = '2026-12-31T09:00:00Z';
		create table public.moved_posts_copy (step int, done boolean not null); insert into public.moved_posts_copy values (1, false);
		create table public.index_build_declarations (schema text, table_name text, index_name text); insert into public.index_build_declarations values ('public', 'going_runs', 'going_runs_owed')`)
	var log bytes.Buffer
	keep := &onesource.Keep{Settled: time.Nanosecond, Station: &onesource.Station{
		Log: onesource.NewLog(&log, time.Now), Dir: t.TempDir(), Database: conn.Config(), Program: func(onesource.Build) string { return self }, Deferred: 5 * time.Second,
		Settings: []string{
			asServer + "=says", migrates + "=insert into schema_migrations (version, name, checksum) values (20990101000000, '20990101000000_later.up.sql', 'a')",
			works + "=update public.moved_posts_copy set done = true; create index going_runs_owed on public.going_runs (id)",
		},
	}}
	if err := onesource.FirstBuild(t.Context(), keep, "older"); err != nil {
		t.Fatalf("the earlier build: %v, %s", err, log.String())
	}
	if err := onesource.SettleBuild(t.Context(), keep, "older"); err != nil {
		t.Fatalf("its worker: %v, %s", err, log.String())
	}
	for _, want := range []string{
		`"what":"the servers' upkeep of the search","this_build_has_it":true,"has_begun":true,"the_older_one_still_stands":false`, `"since":"2026-12-31T09:00:00Z"`, `"what":"a migration of an earlier build","build":"older","version":20990101000000`,
		`"what":"a build leaves work to its worker, for which the next one waits","build":"older","work":"the copying of the old messages, the building of indexes"`,
		`"what":"the copying of the old messages","done":true`, `"what":"the indexes that the worker has to build","missing":0`, `"what":"the worker of the build has done it","whole":true`,
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, log.String())
		}
	}
}

func TestOnlyOneEarlierBuildIsWaitedForUntilItKeepsTheSearchUp(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	conn := connected(t)
	mustExec(t, conn, `drop table if exists public.moved_posts_copy; drop table if exists public.index_build_declarations cascade; update search_upkeep_state set activated_at = null`)
	var log bytes.Buffer
	keep := &onesource.Keep{Upkept: 50 * time.Millisecond, Station: &onesource.Station{
		Log: onesource.NewLog(&log, time.Now), Dir: t.TempDir(), Database: conn.Config(), Settings: []string{asServer + "=says"}, Program: func(onesource.Build) string { return self }, Deferred: 5 * time.Second,
	}}
	for _, c := range []struct {
		build onesource.Build
		waits string
	}{{"older", `"at_most":50}`}, {"newer", `"at_most":0}`}} {
		log.Reset()
		if err := onesource.SettleBuild(t.Context(), keep, c.build); err != nil {
			t.Fatalf("the worker of %s: %v, %s", c.build, err, log.String())
		}
		if said := log.String(); !strings.Contains(said, c.waits) || !strings.Contains(said, `"whole":true`) {
			t.Errorf("after the start of %s the program does not wait for %s ms:\n%s", c.build, c.waits, said)
		}
	}
}

func TestTheRightsAreTakenBeforeTheFirstBuild(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `create function public.restored_one() returns int language sql as 'select 1'`)
	restored, err := restoredFrom(t, "grant execute on function public.restored_one() to a_role_that_nobody_made;\n")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	keep := &onesource.Keep{Builds: []onesource.Build{"older", "head"}, Expected: onesource.Expected{Bare: true}, Station: &onesource.Station{
		Log: onesource.NewLog(&log, time.Now), Dir: t.TempDir(), Database: conn.Config(), Restored: restored, Program: func(onesource.Build) string { return "a-program-that-nobody-made" },
	}}
	if err := keep.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "the rights of the function restored_one") {
		t.Errorf("a run goes on without its rights: %v, %s", err, log.String())
	}
}

//go:build testhooks

package step3_test

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const step3RealFill = `
	insert into public.artifact_version_sections (artifact_id, section, word, ends, words, spans, starts, places)
		select artifact_id, section, word, ends, words, spans, starts, at from proof.pack_@ order by artifact_id, section, word;
	update public.artifact_version_forms set word_pieces = pieces_@, word_starts = starts_@ where pieces_@ is not null`

// realTables puts the proof's sections into the tables of the release where STEP3_REAL is fill, and shows that they hold the same rows
// and that the release's own function gives versions their stored lists back.
func (b *step3Bench) realTables(cut int) {
	b.t.Helper()
	with := func(sql string) string { return strings.ReplaceAll(sql, "@", strconv.Itoa(cut)) }
	if os.Getenv("STEP3_REAL") == "fill" {
		b.exec("put the sections into the release's tables", with(step3RealFill))
		b.exec("vacuum the release's sections", `vacuum (analyze) public.artifact_version_sections`)
		b.exec("vacuum the versions' forms", `vacuum (analyze) public.artifact_version_forms`)
	}
	rows := step3One[string](b, "the rows of both", with(`select (select count(*) from proof.pack_@) || ' ' || (select count(*) from public.artifact_version_sections) || ' ' ||
		(select count(*) from public.artifact_version_forms where pieces_@ is not null) || ' ' || (select count(*) from public.artifact_version_forms where word_pieces is not null)`))
	counts := strings.Fields(rows)
	if counts[0] == "0" || counts[0] != counts[1] || counts[2] == "0" || counts[2] != counts[3] {
		b.t.Fatalf("the proof's sections and folded versions, each beside the release's: %s; want the same numbers, and some", rows)
	}
	most, err := strconv.Atoi(cmp.Or(os.Getenv("STEP3_REREAD"), "2000"))
	if err != nil {
		b.t.Fatal(step3Told(err))
	}
	wrong := step3List[string](b, "compare versions with the release's sections", `select v.artifact_id || ' ' || v.number
		from (select v.artifact_id, v.number, v.id, v.search from public.artifact_version_forms f join public.artifact_versions v on v.id = f.version_id
			where f.word_pieces is not null order by md5(f.version_id::text) limit $1) v
		where `+strings.ReplaceAll(versions.SearchOf("v"), "v.search", `array_to_tsvector(array['folded ' || v.id::text])`)+` is distinct from v.search`, most)
	if len(wrong) > 0 {
		b.t.Fatalf("%d versions don't come back from the release's sections, among them %v", len(wrong), wrong[:min(5, len(wrong))])
	}
	b.t.Logf("the release's tables hold the proof's sections (%s), and up to %d versions come back from them as they are stored", rows, most)
}

// TestStep3On asks made-up searches in the three ways: each gives the same results in the same order, and where rows of sections are gone,
// both folded ways fail or give the same, and today's reads none of them.
func TestStep3On(t *testing.T) {
	b := &step3Bench{t: t, shown: map[string]int{}, texts: map[[2]any][]byte{}, first: map[int]string{}}
	var searches []step3Search
	var address string
	{
		handler, database, served, made := step3MadeUp(t)
		b.handler, b.served, searches, b.asks = handler, served, made, database.Pool
		var name string
		if err := database.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&name); err != nil {
			t.Fatal(step3Told(err))
		}
		server, err := url.Parse(os.Getenv("DISPATCH_TEST_DATABASE_URL"))
		if err != nil {
			t.Fatal(step3Told(err))
		}
		server.Path = "/" + name
		address = server.String()
	}
	config, err := pgxpool.ParseConfig(address)
	if err != nil {
		t.Fatal(step3Told(err))
	}
	config.ConnConfig.RuntimeParams["statement_timeout"] = "0"
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
	if b.pool, err = pgxpool.NewWithConfig(t.Context(), config); err != nil {
		t.Fatal(step3Told(err))
	}
	t.Cleanup(b.pool.Close)
	b.plan = step3Chosen("folded 2 kB,folded whole", 20, 41)
	if len(step3Forms) != 3 {
		t.Fatalf("there are %d forms, want three", len(step3Forms))
	}
	b.build(2)
	cut := b.plan.folded[0]
	b.chain(cut)
	t.Setenv("STEP3_REAL", "fill")
	b.realTables(cut)

	different, answered := b.differing(searches, step3Forms[1:])
	t.Logf("%d searches compared, %d of them find something today; other answers: %v", len(searches), answered, different)
	if len(different) > 0 || answered == 0 {
		t.Errorf("searches %v answer otherwise in a folded form, and %d find something today", different, answered)
	}
	b.exec("take the first rows of the sections", `create table proof.taken as select * from public.artifact_version_sections where word = ''; delete from public.artifact_version_sections where word = ''`)
	for _, form := range step3Forms[1:] {
		failed, other := []int{}, []int{}
		for _, search := range searches {
			searchkit.UseStep3Form(nil)
			today := b.ask(search, step3Forms[0])
			searchkit.UseStep3Form(form.form)
			switch run := b.ask(search, form); {
			case today.status != http.StatusOK:
				t.Errorf("without the sections' first rows, today's form fails on search %d", search.n)
			case run.status != http.StatusOK:
				failed = append(failed, search.n)
			case run.answer != today.answer:
				other = append(other, search.n)
			}
		}
		t.Logf("without the sections' first rows, %s fails on %d of %d searches", form.name, len(failed), len(searches))
		if len(failed) == 0 || len(other) > 0 {
			t.Errorf("without the sections' first rows, %s fails on %v and answers otherwise on %v; want some and none", form.name, failed, other)
		}
	}
	searchkit.UseStep3Form(nil)
	for round := range 2 {
		names := []string{}
		for _, form := range step3Ordered(searches[0], round) {
			names = append(names, form.name)
		}
		if slices.Contains(names, "folded whole") != (round == 0) || len(names) != 3-round {
			t.Errorf("round %d asks in %v; want the joined list in round 0 alone", round, names)
		}
	}

	b.exec("put the rows back", `insert into public.artifact_version_sections select * from proof.taken; drop table proof.taken`)
	b.exec("records of every row", `update public.search_records r
		set searched_at = (filters->>'as_of')::timestamptz + (array['30 minutes', '12 hours', '3 days', '20 days', '60 days'])[1 + turn % 5]::interval
		from (select id, row_number() over (order by md5(id::text)) as turn from public.search_records where filters ? 'as_of') t where t.id = r.id`)
	t.Run("the look itself, on a given database", func(t *testing.T) {
		directory := t.TempDir()
		for name, value := range map[string]string{
			"DSN": address, "REAL": "", "BUILT": "1", "NOT_BY": "nobody", "FORMS": "folded 2 kB,folded whole", "FOLD_OVER": "41", "OUT": directory,
			"BATCHES": "1", "FINISHED": "3 2 4 6 5", "FAILED": "0", "REST": "no", "OLDER": "0", "LAST_COLD": "0",
			"WARM_ROUNDS": "2", "COLD_ROUNDS": "2", "EIGHT_COLD_ROUNDS": "0", "EIGHT_WARM_ROUNDS": "0",
		} {
			t.Setenv("STEP3_"+name, value)
		}
		step3Measure(t)
		runs, err := os.ReadFile(filepath.Join(directory, "runs.csv"))
		if err != nil {
			t.Fatal(step3Told(err))
		}
		got, want := map[string]int{}, map[string]int{}
		for _, line := range strings.Split(strings.TrimSpace(string(runs)), "\n") {
			fields := strings.Split(line, ",")
			if turn, err := strconv.Atoi(fields[6]); err != nil || turn >= step3Again {
				continue
			}
			got[strings.Join(fields[3:7], " ")]++
			if fields[9] != "same" && fields[9] != "first" {
				t.Errorf("a search answers otherwise than in the first form it was asked in: %s", line)
			}
		}
		for _, cold := range []string{"false", "true"} {
			for _, key := range []string{"today %s 1 0", "today %s 1 1", "folded 2 kB %s 1 0", "folded 2 kB %s 1 1", "folded whole %s 1 0"} {
				want[fmt.Sprintf(key, cold)] = 20
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("the look asked %v, want %v", got, want)
		}
	})
}

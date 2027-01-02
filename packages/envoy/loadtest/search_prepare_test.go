package main

import (
	"context"
	"encoding/json"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func searchTestTables(t *testing.T, issues, words int) *pgx.Conn {
	t.Helper()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset")
	}
	conn, err := pgx.Connect(t.Context(), testdb.DatabaseOn(t, admin, "", "search_pools"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), `create table projects(key text primary key);
		create table issues(key text primary key, project_key text, number int);
		create index on issues(project_key, number);
		create table search_items(kind text, id text, project_key text, search tsvector);
		create table search_items_fill(done boolean);
		create table search_word_projects(project_key text primary key, items int, listed boolean);
		create table search_word_counts(project_key text, word text, items int, primary key(project_key, word));
		insert into projects values ('BIG'), ('NEXT');
		insert into search_items_fill values (true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `insert into issues select project || '-' || n, project, n
		from (select n, case when n % 4 = 0 then 'NEXT' else 'BIG' end project from generate_series(1, $1::int) n) q`, issues); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `insert into search_items
		select 'issue', key, project_key, to_tsvector('pg_catalog.english', key || ' queue lex' || translate(lpad((number % $1::int)::text, 6, '0'), '0123456789', 'bcdfghjklm')) from issues`, words); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `insert into search_word_projects select project_key, count(*), false from search_items group by 1;
		insert into search_word_counts select project_key, word, count(*) from search_items cross join lateral unnest(tsvector_to_array(search)) w(word) group by 1, 2;
		analyze`); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestSearchPoolsTakeWordsAndKeysFromTheWholeCopy(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	const issues, words = 40000, 12000
	conn := searchTestTables(t, issues, words)
	pools, err := loadSearchPools(t.Context(), conn, input.Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	late, keys := 0, 0
	for _, pool := range pools.Projects[0].Keys {
		for _, key := range pool {
			_, number, err := splitIssueKey(key.Text)
			if err != nil {
				t.Fatal(err)
			}
			keys++
			if number > issues*9/10 {
				late++
			}
		}
	}
	if share := float64(late) / float64(keys); share < .05 || share > .15 {
		t.Errorf("%.4f of %d keys stand in the last tenth of the project's numbers, want about 0.1", share, keys)
	}
	middle, after := "lexbbhbbb", 0
	for _, word := range pools.Terms[0] {
		if word > middle {
			after++
		}
	}
	if share := float64(after) / float64(len(pools.Terms[0])); math.Abs(share-float64(words-5000)/words) > .1 {
		t.Errorf("%.4f of %d light words stand after the 5,000th in the alphabet, want about %.4f", share, len(pools.Terms[0]), float64(words-5000)/words)
	}
}

func TestSearchPoolsWeighEachIssueAndHoldNoProbeOrLongWord(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	const issues = 40000
	conn := searchTestTables(t, issues, 100)
	input.Profile.Limits[3] = .2
	if _, err := conn.Exec(t.Context(), `insert into projects values ($1), ($2)`, probeProjectA, probeProjectB); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `insert into issues values ($1::text || '-1', $1::text, 1)`, probeProjectA); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `insert into search_word_projects values ($1, 1, false)`, probeProjectA); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `insert into search_word_counts values ('BIG', repeat('b', 25), 1)`); err != nil {
		t.Fatal(err)
	}
	pools, err := loadSearchPools(t.Context(), conn, input.Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range pools.Projects {
		if project.Key == probeProjectA || project.Key == probeProjectB {
			t.Errorf("a search can name the probe project %s, which a run can make private", project.Key)
		}
	}
	if pools.Items != issues+1 {
		t.Errorf("the copy holds %d items, want each project's: %d", pools.Items, issues+1)
	}
	if !slices.Contains(pools.Terms[0], strings.Repeat("b", 25)) {
		t.Fatal("a valid copy word was excluded merely for its length")
	}
	sampler, r := &searchSampler{input: input, pools: pools}, rand.New(rand.NewPCG(61, 67))
	next, keys := 0, 4000
	for range keys {
		d := sampler.materialize(r, searchDraw{searchCell: searchCell{Scope: "every", Form: "key alone", Words: 1, Class: 5}}, 5, 1)
		if d.Missing != "" {
			t.Fatal(d.Missing)
		}
		if strings.HasPrefix(d.Key, "NEXT-") {
			next++
		}
	}
	if share := float64(next) / float64(keys); math.Abs(share-.25) > .05 {
		t.Errorf("%.4f of the keys name the project that holds a quarter of the issues, want about 0.25", share)
	}
	longPools := &searchPools{Items: 1}
	longPools.Terms[0] = []string{strings.Repeat("b", 1001)}
	longSampler := &searchSampler{input: &searchProfileInput{}, pools: longPools}
	tooLong := longSampler.materialize(r, searchDraw{searchCell: searchCell{Scope: "every", Form: "one other word", Words: 1, Class: 1}}, 1, 1)
	if tooLong.Missing == "" || tooLong.query(true) != "" {
		t.Fatal("a query past the server's 1,000-character limit can be sent")
	}
}

func TestSearchPoolsCountTheItemsWhereTheKeptCountsAreNotComplete(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	conn := searchTestTables(t, 2000, 500)
	kept, err := loadSearchPools(t.Context(), conn, input.Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{
		`update search_items_fill set done = false; update search_word_projects set items = items / 2; delete from search_word_counts where project_key = 'NEXT'`,
		`update search_items_fill set done = true; update search_word_projects set listed = true`,
		`drop table search_items_fill`,
		`drop table search_word_counts, search_word_projects`,
	} {
		if _, err := conn.Exec(t.Context(), change); err != nil {
			t.Fatal(err)
		}
		counted, err := loadSearchPools(t.Context(), conn, input.Profile, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		if counted.Source == kept.Source || counted.Items != kept.Items || !slices.EqualFunc(counted.Terms[:], kept.Terms[:], slices.Equal) || !reflect.DeepEqual(counted.Projects, kept.Projects) {
			t.Errorf("after %q the pools hold %d items by %q, want the kept counts' %d items, words and keys by a count of the items", change, counted.Items, counted.Source, kept.Items)
		}
	}
	retired := searchTestTables(t, 2000, 500)
	if _, err := retired.Exec(t.Context(), `drop table search_items_fill`); err != nil {
		t.Fatal(err)
	}
	counted, err := loadSearchPools(t.Context(), retired, input.Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if counted.Source != kept.Source || counted.Items != kept.Items || !reflect.DeepEqual(counted.Projects, kept.Projects) {
		t.Errorf("retired fill marker lost complete kept counts: items=%d source=%q", counted.Items, counted.Source)
	}
}

func TestSearchPoolsPreparationGrowth(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{3864, 100000} {
		conn := searchTestTables(t, n, n)
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		started := time.Now()
		pools, err := loadSearchPools(t.Context(), conn, input.Profile, func(string) {})
		elapsed := time.Since(started)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		if pools.Items != int64(n) || pools.Bytes == 0 {
			t.Fatalf("preparation dropped items: %+v", pools)
		}
		t.Logf("pool growth items=%d duration_s=%.6f retained_payload_bytes=%d allocated_bytes=%d heap_growth_bytes=%d", pools.Items, elapsed.Seconds(), pools.Bytes, after.TotalAlloc-before.TotalAlloc, int64(after.HeapAlloc)-int64(before.HeapAlloc))
		if n == 3864 {
			dir := t.TempDir()
			dsn := filepath.Join(dir, "pg-url")
			if err := os.WriteFile(dsn, []byte(conn.Config().ConnString()+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-profile", "testdata/mix/search-profile.json", "-copy", copyFixtureFile, "-pg-file", dsn, "-out", filepath.Join(dir, "private", "pools.json"), "-plan-dir", filepath.Join(dir, "step")}
			if err := runSearchPrepare(args); err != nil {
				t.Fatalf("search-prepare on an isolated copy: %v", err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "step", searchPreparedPlanFile))
			if err != nil {
				t.Fatal(err)
			}
			var prepared searchRecord
			if err := json.Unmarshal(raw, &prepared); err != nil || prepared.Items != int64(n) || len(prepared.Availability) != 2 {
				t.Fatalf("search-prepare did not publish the copy's plan: items=%d scopes=%d error=%v", prepared.Items, len(prepared.Availability), err)
			}
			if err := runSearchPrepare([]string{"-profile", "absent-profile"}); err == nil {
				t.Fatal("search-prepare with missing inputs succeeded")
			}
			t.Logf("search-prepare command: items=%d scopes=%d; missing inputs refused", prepared.Items, len(prepared.Availability))
		}
	}
}

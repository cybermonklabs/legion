package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func searchSeed(t *testing.T) (targetCopy, *searchProfileInput, *searchPools) {
	t.Helper()
	base := targetCopyFilled(t)
	database := storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-search-profile-seed", From: &base, Fill: func(ctx context.Context, database *store.Store) error {
		return fillSearchSeed(ctx, database)
	}})
	c := openTargetCopy(t, database)
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	pools, err := loadSearchPools(ctx, conn, input.Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("seed pools: %d items, %.6f s, retained payload %d bytes, terms %v; source %s", pools.Items, pools.PreparationS, pools.Bytes, []int{len(pools.Terms[0]), len(pools.Terms[1]), len(pools.Terms[2]), len(pools.Terms[3]), len(pools.Terms[4])}, pools.Source)
	return c, input, pools
}

func fillSearchSeed(ctx context.Context, database *store.Store) error {
	counts := []int{1900, 760, 472, 364, 248, 40, 32, 20, 8, 4, 2, 1, 1}
	start := 100
	for i, count := range counts {
		project := fmt.Sprintf("SX%c", 'A'+i)
		if _, err := database.Pool.Exec(ctx, `insert into projects(key,name,default_assignee,next_number) values($1,$1,'alice',$2)`, project, start+count+1); err != nil {
			return err
		}
		if _, err := database.Pool.Exec(ctx, `insert into issues(key,project_key,number,title,status,created_by,rank) select $1||'-'||n,$1,n,'queue pool lane','triage','{"kind":"user","id":"alice"}'::jsonb,n::text from generate_series($2::int,$3::int)n`, project, start, start+count-1); err != nil {
			return err
		}
		start += count
	}
	for class, n := range []int{1, 30, 180, 600, 1800} {
		terms := []string{}
		for j := range 40 {
			terms = append(terms, fmt.Sprintf("lex%c%c%c", 'a'+class, 'a'+j/20, 'a'+j%20))
		}
		if _, err := database.Pool.Exec(ctx, `update issues set title=title||' '||$1 where key in(select key from issues order by key limit $2)`, strings.Join(terms, " "), n); err != nil {
			return err
		}
	}
	for {
		n, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			return err
		}
		if n == 0 {
			break
		}
	}
	_, err := database.FillSearchWordCounts(ctx, map[string]int{})
	return err
}

func TestAScopedSearchNamesAProjectWhateverItRead(t *testing.T) {
	t.Parallel()
	d := &mixDrawer{s: &mixSetup{pools: mixPools{words: []string{"queue"}}, projects: []string{"FIXT"}, spanCum: []int{1}}}
	r := rand.New(rand.NewPCG(1, 1))
	for shape, want := range map[string]string{"meaning-scoped": "FIXT", "meaning-joined" + searchVectorsMark: "FIXT", "meaning-scoped" + searchVectorsMark: "FIXT", "meaning-every" + searchVectorsMark: ""} {
		q, err := url.ParseQuery(d.searchQuery(r, &mixEntry{source: &mixRoute{SearchShapes: map[string]float64{shape: 1}}, searchKeys: []string{shape}}))
		if err != nil || q.Get("project") != want {
			t.Errorf("a search of the shape %s names the project %q (%v), want %q", shape, q.Get("project"), err, want)
		}
	}
}

func TestSearchTextFormsFollowTheProfile(t *testing.T) {
	c, input, pools := searchSeed(t)
	s := &mixSetup{opt: mixReplayOptions{searchProfile: input}, pools: mixPools{search: pools, words: []string{"queue", "pool", "lane"}}}
	r := rand.New(rand.NewPCG(19, 23))
	for _, scope := range []string{"every", "one"} {
		shape := "keyword"
		if scope == "one" {
			shape = "meaning-scoped"
		}
		e := &mixEntry{source: &mixRoute{SearchShapes: map[string]float64{shape: 1}}, searchKeys: []string{shape}}
		forms, classes := map[string]int{}, map[string][5]int{}
		texts := []string{}
		textForms := []string{}
		const draws = 40000
		for range draws {
			d := &mixDrawer{s: s}
			q, err := url.ParseQuery(d.searchQuery(r, e))
			if err != nil {
				t.Fatal(err)
			}
			if d.search == nil {
				t.Fatal("search text was not profiled")
			}
			if d.search.Missing != "" {
				continue
			}
			form := searchTextForm(q.Get("q"))
			forms[form]++
			texts = append(texts, q.Get("q"))
			textForms = append(textForms, form)
		}
		measured := measureSearchClasses(t, c, texts, input.Profile.Limits)
		for i, class := range measured {
			counts := classes[textForms[i]]
			counts[class-1]++
			classes[textForms[i]] = counts
		}
		total := 0
		wantForms := map[string]int{}
		wantClasses := map[string][5]int{}
		for _, row := range input.Profile.Mix {
			if row.Scope == scope {
				total += row.Searches
				wantForms[row.Form] += row.Searches
				counts := wantClasses[row.Form]
				counts[row.Class-1] += row.Searches
				wantClasses[row.Form] = counts
			}
		}
		for _, form := range searchForms {
			got, want := float64(forms[form])/float64(len(texts)), float64(wantForms[form])/float64(total)
			t.Logf("%s form %s profile %.4f drawn %.4f", scope, form, want, got)
			if forms[form] == 0 || math.Abs(got-want) > .05 {
				t.Errorf("%s form %s profile %.4f drawn %.4f", scope, form, want, got)
			}
			for class, n := range wantClasses[form] {
				if n == 0 {
					continue
				}
				got, want := float64(classes[form][class])/float64(forms[form]), float64(n)/float64(wantForms[form])
				t.Logf("%s %s class %d profile %.4f drawn %.4f", scope, form, class+1, want, got)
				if math.Abs(got-want) > .05 {
					t.Errorf("%s %s class %d differs by more than 0.05", scope, form, class+1)
				}
				if classes[form][class] == 0 {
					t.Errorf("%s %s class %d vanished despite an eligible seed pool", scope, form, class+1)
				}
			}
		}
		measureOtherSearchWords(t, c, texts, input.Profile.Limits)
	}
}

func searchTextForm(text string) string {
	if strings.Contains(text, "SX") || strings.Contains(text, "ED-") {
		if len(strings.Fields(text)) == 1 && !strings.Contains(text, ",") {
			return "key alone"
		}
		return "key among words"
	}
	if len(strings.Fields(text)) == 1 {
		return "one other word"
	}
	return "words"
}

func measureSearchClasses(t *testing.T, c targetCopy, texts []string, limits []float64) []int {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(), `with counts as materialized(select word,sum(items) n from search_word_counts group by word), total as(select sum(items)::float8 n from search_word_projects) select 1+(coalesce(max(c.n),0)/max(total.n) >= $2)::int+(coalesce(max(c.n),0)/max(total.n) >= $3)::int+(coalesce(max(c.n),0)/max(total.n) >= $4)::int+(coalesce(max(c.n),0)/max(total.n) >= $5)::int from unnest($1::text[])with ordinality q(text,at) cross join total cross join lateral unnest(tsvector_to_array(to_tsvector('pg_catalog.english',q.text)))l(word) left join counts c using(word) group by q.at order by q.at`, texts, limits[0], limits[1], limits[2], limits[3])
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(texts) {
		t.Fatalf("measured %d queries, drew %d", len(out), len(texts))
	}
	return out
}

func TestSearchKeysExistAndAreFound(t *testing.T) {
	c, input, pools := searchSeed(t)
	sampler := searchSampler{input: input, pools: pools}
	r := rand.New(rand.NewPCG(7, 13))
	found := false
	for range 2000 {
		d := sampler.draw(r, "every")
		if d.Form != "key alone" || d.Missing != "" {
			continue
		}
		var exists bool
		if err := c.database.Pool.QueryRow(context.Background(), `select exists(select from issues where key=$1)`, d.Text).Scan(&exists); err != nil || !exists {
			t.Fatalf("key does not exist: %v", err)
		}
		code, answer := editTestCall(t, c.handler, "GET", "/api/v1/search?"+d.query(true), "alice", nil)
		if code != 200 || !strings.Contains(string(answer), d.Text) {
			t.Fatalf("existing key search answered %d: %.400s", code, answer)
		}
		code, _ = editTestCall(t, c.handler, "GET", "/api/v1/search?q=SXZ-999999999&keywords_only=true", "alice", nil)
		if code != 200 {
			t.Fatalf("missing key query answered %d", code)
		}
		found = true
		break
	}
	if !found {
		t.Fatal("no existing key was drawn")
	}
}

func TestSearchOtherWordsKeepScopedAndPooledClasses(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	p := input.Profile
	cell := searchCell{Scope: "every", Form: "key among words", Words: 1, Class: 3}
	weights := p.otherWeights(cell)
	if weights[0] != 8 || weights[1] != 1 {
		t.Fatalf("scoped plus pooled weights = %v, want class1 8 class2 1", weights)
	}
	p.Other = append(slices.Clone(p.Other), searchProfileRow{searchCell: cell, WordClass: 2, Searches: 3})
	if err := p.check(); err == nil || !strings.Contains(err.Error(), "pooled") {
		t.Fatalf("overlapping scoped/pooled word class accepted: %v", err)
	}
	for _, bad := range []searchProfileRow{{searchCell: searchCell{Scope: "every", Form: "bad form", Words: 1, Class: 3}, WordClass: 1, Searches: 1}, {searchCell: cell, WordClass: 7, Searches: 1}} {
		p = input.Profile
		p.Other = []searchProfileRow{bad}
		if err := p.check(); err == nil {
			t.Fatalf("unknown form/class accepted: %+v", bad)
		}
	}
}

func TestSearchMissingClassesStayUnsent(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	sampler := searchSampler{input: input, pools: &searchPools{Items: 100, Projects: []searchProjectPool{{Key: "ZZ", Items: 100}}}}
	ledger := newSearchLedger(input)
	d := sampler.draw(rand.New(rand.NewPCG(2, 3)), "every")
	ledger.observe(&d, false)
	if d.Missing == "" || d.query(true) != "" {
		t.Fatalf("missing class silently substituted: %+v", d)
	}
	rec := ledger.record(sampler.pools)
	if len(rec.Missing) != 1 || rec.Missing[0].Share <= 0 {
		t.Fatalf("missing class share not disclosed: %+v", rec)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("missing class: %s", raw)
}

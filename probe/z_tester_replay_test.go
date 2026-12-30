package api

import (
	"cmp"
	"context"
	"encoding/csv"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// zSlowEmbedder answers each query after the time that its request brought, or after wait.
type zSlowEmbedder struct {
	*fakeEmbedder
	wait atomic.Int64

	mu   sync.Mutex
	owed map[string][]int64
}

func (z *zSlowEmbedder) owe(text string, wait int64) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.owed == nil {
		z.owed = map[string][]int64{}
	}
	z.owed[text] = append(z.owed[text], wait)
}

func (z *zSlowEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	wait := z.wait.Load()
	z.mu.Lock()
	if len(texts) == 1 && len(z.owed[texts[0]]) > 0 {
		wait, z.owed[texts[0]] = z.owed[texts[0]][0], z.owed[texts[0]][1:]
	}
	z.mu.Unlock()
	select {
	case <-time.After(time.Duration(wait) * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return z.fakeEmbedder.Embed(ctx, texts, inputType)
}

// zReplayed is one search of production's table and the search of database S that stands for it.
type zReplayed struct {
	N           string    `json:"n"`
	Mode        string    `json:"mode"`
	Project     string    `json:"project"`
	Kinds       string    `json:"kinds"`
	Words       int       `json:"words"`
	Matching    int       `json:"matching"`
	ByWords     int       `json:"by_words"`
	WordsKnown  bool      `json:"words_known"`
	FoundWords  int       `json:"found_by_words"`
	FoundNear   int       `json:"found_by_meaning"`
	NearKinds   string    `json:"found_by_meaning_kinds"`
	Distinct    int       `json:"distinct_words"`
	EmbeddingMS int64     `json:"embedding_ms"`
	Production  string    `json:"production_ms"`
	Age         float64   `json:"age_seconds"`
	AsOf        time.Time `json:"as_of"`
	Query       string    `json:"query"`
	Target      string    `json:"target"`
	Route       string    `json:"route"`
	Raise       float64   `json:"raise"`
	Joined      string    `json:"joined"`
	UnionKnown  bool      `json:"union_known"`
	Vector      []float32 `json:"vector,omitempty"`
}

func zCommonDirection() []float64 {
	random := rand.New(rand.NewPCG(7377, 1))
	direction := make([]float64, embed.Dimension)
	asOfSyntheticUnit(random, direction)
	return direction
}

var zCommon, zAllNear = zCommonDirection(), os.Getenv("Z_ALL_NEAR") != ""

// zLean gives a text's vector a part of the direction that all texts share, as real texts have, so
// that a query can lie near as many texts as a search of production found.
func zLean(random *rand.Rand, components []float64) {
	lean := math.Min(math.Abs(random.NormFloat64())*0.35, 0.9)
	if zAllNear {
		lean = 0.35 + 0.5*random.Float64()
	}
	rest := math.Sqrt(1 - lean*lean)
	for index := range components {
		components[index] = lean*zCommon[index] + rest*components[index]
	}
}

type zBits []uint64

func (z zBits) set(n int32) { z[n/64] |= 1 << (n % 64) }

func zCount(a, b zBits) int {
	total := 0
	for index, word := range a {
		total += bits.OnesCount64(word & b[index])
	}
	return total
}

func zAnd(a, b zBits) zBits {
	out := make(zBits, len(a))
	for index, word := range a {
		out[index] = word & b[index]
	}
	return out
}

func zOr(a, b zBits) zBits {
	out := make(zBits, len(a))
	for index, word := range a {
		out[index] = word | b[index]
	}
	return out
}

type zItem struct {
	Kind, Project string
	At            time.Time
}

// TestTesterReplayBuild writes, for each row of Z_MIX, a search of the kept database Z_DB with the
// row's kinds, project and number of words, and with as many matches as the row found.
func TestTesterReplayBuild(t *testing.T) {
	database := zOpen(t)
	ctx := t.Context()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, setting := range []string{"set statement_timeout = 0", "set enable_seqscan = off", "set hnsw.ef_search = 400", "set hnsw.iterative_scan = relaxed_order"} {
		if _, err := conn.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	var oldest, newest time.Time
	if err := conn.QueryRow(ctx, `select min(created_at), max(created_at) from public.events`).Scan(&oldest, &newest); err != nil {
		t.Fatal(err)
	}
	var projects []string
	if err := conn.QueryRow(ctx, `select array_agg(key order by n desc, key) from (select project_key as key, count(*) as n from public.issues group by 1) p`).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	texts := []struct{ kind, all, found string }{
		{"document", `select d.artifact_id::text, a.project_key, a.created_at from public.document_search d join public.artifacts a on a.id = d.artifact_id`, `select artifact_id::text from public.document_search where search @@ websearch_to_tsquery('english', $1)`},
		{"issue", `select key, project_key, created_at from public.issues`, `select key from public.issues where search @@ websearch_to_tsquery('english', $1)`},
	}
	for _, kind := range []string{"comment", "message", "ask"} {
		texts = append(texts, struct{ kind, all, found string }{kind, `select id, min(project_key), min(started_at) from public.search_text_versions where kind = '` + kind + `' group by 1`,
			`select distinct id from public.search_text_versions where kind = '` + kind + `' and search @@ websearch_to_tsquery('english', $1)`})
	}
	kept := struct {
		Items    []zItem
		Postings map[string]zBits
	}{}
	if held, err := os.Open(os.Getenv("Z_POSTINGS")); err == nil {
		err := gob.NewDecoder(held).Decode(&kept)
		_ = held.Close()
		if err != nil {
			t.Fatal(err)
		}
		texts = nil
	}
	items := kept.Items
	numbers := map[string]int32{}
	for _, of := range texts {
		rows, err := conn.Query(ctx, of.all)
		if err != nil {
			t.Fatalf("%s: %v", of.kind, err)
		}
		var id, project string
		var at time.Time
		if _, err := pgx.ForEachRow(rows, []any{&id, &project, &at}, func() error {
			numbers[of.kind+id] = int32(len(items))
			items = append(items, zItem{of.kind, project, at})
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", of.kind, err)
		}
	}
	_, vocabulary := asOfSyntheticItems()
	random := rand.New(rand.NewPCG(7377, 2))
	random.Shuffle(len(vocabulary), func(a, b int) { vocabulary[a], vocabulary[b] = vocabulary[b], vocabulary[a] })
	size := (len(items) + 63) / 64
	postings := kept.Postings
	words := vocabulary[:min(len(vocabulary), 900)]
	for _, word := range words {
		if texts == nil {
			break
		}
		if postings == nil {
			postings = map[string]zBits{}
		}
		posting := make(zBits, size)
		for _, of := range texts {
			rows, err := conn.Query(ctx, of.found, word)
			if err != nil {
				t.Fatal(err)
			}
			var id string
			if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
				if n, ok := numbers[of.kind+id]; ok {
					posting.set(n)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		postings[word] = posting
	}
	if texts != nil {
		kept.Items, kept.Postings = items, postings
		out, err := os.Create(os.Getenv("Z_POSTINGS"))
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(gob.NewEncoder(out).Encode(kept), out.Close()); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Printf("ZZREPLAY %d items, %d words, S spans %.1f days\n", len(items), len(words), newest.Sub(oldest).Hours()/24)

	file, err := os.Open(os.Getenv("Z_MIX"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	reader := csv.NewReader(file)
	reader.Comma = '\t'
	table, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	column := map[string]int{}
	for index, name := range table[0] {
		column[name] = index
	}
	productionSpan, err := strconv.ParseFloat(os.Getenv("Z_PRODUCTION_SPAN_DAYS"), 64)
	if err != nil {
		t.Fatal(err)
	}
	most := map[string]int{}
	for _, row := range table[1:] {
		if count, exact := zWordTexts(row[column["word_matching_texts"]]); exact {
			scope := row[column["project"]] + " " + row[column["kinds"]]
			most[scope] = max(most[scope], count)
		}
	}
	raised := map[string]float64{}
	if held, err := os.ReadFile(os.Getenv("Z_RAISE")); err == nil {
		if err := json.Unmarshal(held, &raised); err != nil {
			t.Fatal(err)
		}
	}
	planted := map[string]struct {
		Query string `json:"query"`
		Found int    `json:"found"`
	}{}
	if held, err := os.ReadFile(os.Getenv("Z_PLANTED")); err == nil {
		if err := json.Unmarshal(held, &planted); err != nil {
			t.Fatal(err)
		}
	}
	made, used := map[string]*zReplayed{}, map[string]bool{}
	var replay []*zReplayed
	for _, row := range table[1:] {
		at := func(name string) string {
			if index, ok := column[name]; ok && index < len(row) {
				return row[index]
			}
			return ""
		}
		number := func(name string) int { value, _ := strconv.Atoi(at(name)); return value }
		one := &zReplayed{N: at("n"), Mode: at("mode"), Project: at("project"), Kinds: at("kinds"), Words: number("words"), Matching: number("matching_texts"),
			EmbeddingMS: int64(number("embedding_ms")), Production: at("production_ms")}
		age := float64(number("cut_age_seconds"))
		one.Age = age
		if age > 86_400 && age < productionSpan*86_400 {
			one.Age = max(86_400, age*newest.Sub(oldest).Hours()/24/productionSpan)
		}
		one.AsOf = newest.Add(-time.Duration(one.Age * float64(time.Second)))
		one.ByWords, one.WordsKnown = one.Matching, false
		one.UnionKnown = at("matching_from") == "recorded"
		least, exact := zWordTexts(at("word_matching_texts"))
		switch {
		case exact:
			one.ByWords, one.WordsKnown = least, true
		case !one.UnionKnown: // a declared heavy load, no less than the most measured for the row's project and kinds
			one.ByWords = max(least, one.ByWords, most[one.Project+" "+one.Kinds])
		}
		one.Raise = cmp.Or(raised[one.N], 1)
		same := fmt.Sprint(one.Raise, "|", one.Mode, "|", one.Project, "|", one.Kinds, "|", one.Words, "|", one.Matching, "|", one.ByWords, "|", int(one.Age)/600, "|", planted[one.N].Query)
		if earlier := made[same]; earlier != nil {
			one.Query, one.Vector, one.FoundWords, one.FoundNear, one.Distinct, one.Joined = earlier.Query, earlier.Vector, earlier.FoundWords, earlier.FoundNear, earlier.Distinct, earlier.Joined
			one.NearKinds = earlier.NearKinds
		} else {
			if held, ok := planted[one.N]; ok {
				if len(strings.Fields(held.Query)) != one.Words {
					t.Fatalf("row %s: the planted query has %d words, want %d", one.N, len(strings.Fields(held.Query)), one.Words)
				}
				seed, _ := strconv.ParseUint(one.N, 10, 64)
				one.Query, one.FoundWords, one.Distinct, one.Joined = held.Query, held.Found, len(strings.Fields(held.Query)), "planted"
				zFit(t, conn.Conn(), one, zProjectOf(one, projects), rand.New(rand.NewPCG(7377, 100+seed)))
			} else {
				zMatch(t, conn.Conn(), database, one, items, postings, words, vocabulary, projects, size, used)
			}
			made[same], used[one.Query] = one, true
		}
		values := url.Values{"q": {one.Query}}
		if project := zProjectOf(one, projects); project != "" {
			values.Set("project", project)
		}
		if one.Kinds != "all" {
			values["kind"] = strings.Split(one.Kinds, ",")
		}
		if one.Mode != "meaning" {
			values.Set("keywords_only", "true")
		}
		one.Route = cmp.Or(at("route"), "/api/v1/search/results")
		one.Target = one.Route + "?" + values.Encode()
		replay = append(replay, one)
		fmt.Printf("ZZROW %s %s %s %s | %d words, %d of them different | by words %d of %d wanted | by meaning %d of %d (%s) | query of %d words and %d characters | %.1f h back | joined by %s, raised %.2f\n", one.N, one.Mode, one.Project, one.Kinds,
			one.Words, one.Distinct, one.FoundWords, one.ByWords, one.FoundNear, one.Matching-one.ByWords, one.NearKinds, zWords(one.Query), len(one.Query), one.Age/3600, one.Joined, one.Raise)
	}
	text, err := json.Marshal(replay)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("Z_REPLAY"), text, 0o644); err != nil {
		t.Fatal(err)
	}
}

// zWordTexts reads a count of the words' matches: exact, or the lower bound of a count that is marked
// as one, or 0 where the table does not know it.
func zWordTexts(held string) (least int, exact bool) {
	if count, err := strconv.Atoi(held); err == nil {
		return count, true
	}
	least, _ = strconv.Atoi(strings.Trim(held, "<>=≥+~ "))
	return least, false
}

func zProjectOf(one *zReplayed, projects []string) string {
	switch one.Project {
	case "largest":
		return projects[0]
	case "other":
		return projects[min(1, len(projects)-1)]
	}
	return ""
}

// zPadded joins the words, and repeats them where a row has more words than were chosen: a repeated
// word asks for nothing more.
// zFitting exchanges the longest words for the short words of English until the query is one that the
// server takes, as the long questions of production were.
func zFitting(picked []string) []string {
	short := []string{"the", "of", "to", "in", "is", "a", "and", "for"}
	for turn := 0; len(strings.Join(picked, " ")) > contracts.SearchQueryMax; turn++ {
		at := 0
		for index, word := range picked {
			if len(word) > len(picked[at]) {
				at = index
			}
		}
		picked[at] = short[turn%len(short)]
	}
	return picked
}

// zWords counts the words of a query, without the operators that join them.
func zWords(query string) int {
	return len(strings.Fields(strings.ReplaceAll(query, " OR ", " ")))
}

func zPadded(chosen []string, count int) string {
	padded := slices.Clone(chosen)
	for len(padded) < count {
		padded = append(padded, chosen[len(padded)%len(chosen)])
	}
	return strings.Join(padded, " ")
}

// zOff says how far a count is from the wanted one. A count below it is as far as nothing above it can
// be: a search that stands for one of production may do more work than it, not less.
func zOff(found, want int) float64 {
	off := math.Log(float64(found+1) / float64(want+1))
	if off < 0 {
		return 100 - off
	}
	return off
}

func zMatch(t *testing.T, conn *pgx.Conn, database *store.Store, one *zReplayed, items []zItem, postings map[string]zBits, words, vocabulary, projects []string, size int, used map[string]bool) {
	t.Helper()
	project := zProjectOf(one, projects)
	scope := make(zBits, size)
	for n, item := range items {
		if (project == "" || item.Project == project) && (one.Kinds == "all" || slices.Contains(strings.Split(one.Kinds, ","), item.Kind)) && !item.At.After(one.AsOf) {
			scope.set(int32(n))
		}
	}
	seed, _ := strconv.ParseUint(one.N, 10, 64)
	random := rand.New(rand.NewPCG(7377, 100+seed))
	wanted := int(math.Ceil(float64(one.ByWords) * one.Raise))
	pick := func(count int) ([]string, int, float64) {
		best, found, miss := []string(nil), 0, math.Inf(1)
		for range 16 {
			held, picked := scope, []string{}
			for step := range count {
				last := step == count-1
				choice, at, off := "", 0, math.Inf(1)
				tried := words
				if !last {
					start := random.IntN(len(words))
					tried = append(slices.Clone(words[start:]), words[:start]...)[:40]
				}
				for _, word := range tried {
					if slices.Contains(picked, word) {
						continue
					}
					n := zCount(held, postings[word])
					distance := zOff(n, wanted)
					if !last && n >= wanted {
						distance = random.Float64() / 10
					}
					if distance < off && !(last && used[zPadded(append(slices.Clone(picked), word), one.Words)]) {
						choice, at, off = word, n, distance
					}
				}
				picked = append(picked, choice)
				held = zAnd(held, postings[choice])
				if last && off < miss {
					best, found, miss = picked, at, off
				}
			}
			if miss < 0.05 {
				break
			}
		}
		return best, found, miss
	}
	switch {
	case one.Words > 22:
		start := random.IntN(len(vocabulary))
		picked := append(slices.Clone(vocabulary[start:]), vocabulary[:start]...)[:one.Words]
		picked = zFitting(picked)
		one.Query, one.Distinct = strings.Join(picked, " "), len(slices.Compact(slices.Sorted(slices.Values(picked))))
	default:
		best, found, miss := pick(one.Words)
		for fewer := one.Words - 1; fewer > 0 && miss > 0.2; fewer-- {
			if other, n, off := pick(fewer); off < miss-0.05 {
				best, found, miss = other, n, off
			}
		}
		one.Distinct, one.FoundWords, one.Joined = len(best), found, "and"
		one.Query = zPadded(best, one.Words)
		if found < wanted {
			either, chosen := make(zBits, size), []string{}
			for len(chosen) < len(words) && (len(chosen) < max(2, (one.Words+1)/2) && found < wanted || len(chosen) < 2 || used[strings.Join(chosen, " OR ")]) {
				word, most := "", -1
				for _, other := range words {
					if n := zCount(scope, zOr(either, postings[other])); n > most && !slices.Contains(chosen, other) {
						word, most = other, n
					}
				}
				chosen, either, found = append(chosen, word), zOr(either, postings[word]), most
			}
			one.Query, one.Distinct, one.FoundWords, one.Joined = strings.Join(chosen, " OR "), len(chosen), found, "or"
		}
		if used[one.Query] {
			t.Errorf("row %s has the words of an earlier row that is another search: %q", one.N, one.Query)
		}
	}
	zFit(t, conn, one, project, random)
}

// zMostShare is the largest part of the common direction in a query's vector. A whole 1 would give
// each such query the same vector.
const zMostShare = 0.9995

// zFit gives a search by meaning a vector that finds what the row's union holds beyond its word matches.
func zFit(t *testing.T, conn *pgx.Conn, one *zReplayed, project string, random *rand.Rand) {
	t.Helper()
	if one.Mode != "meaning" {
		return
	}
	side := make([]float64, embed.Dimension)
	asOfSyntheticUnit(random, side)
	lean := func(share float64) []float32 {
		share = min(share, zMostShare)
		out := make([]float32, embed.Dimension)
		for index := range out {
			out[index] = float32(share*zCommon[index] + math.Sqrt(1-share*share)*side[index])
		}
		return out
	}
	kinds := map[float64]string{}
	order := "embedding <=> $1::vector"
	near := func(share float64) int {
		total := 0
		var parts []string
		for _, of := range []struct {
			kind, texts string
			limit       int
		}{{"issue", "issue", 100}, {"ask", "ask_part", 1000}, {"message", "message_block", 1000}} {
			if one.Kinds != "all" && !slices.Contains(strings.Split(one.Kinds, ","), of.kind) {
				continue
			}
			where, args := "", []any{embed.Literal(lean(share)), (&fakeEmbedder{}).Identity(), one.AsOf, 1 - searchMeaningFloor}
			if project != "" {
				where, args = " and project_key = $5", append(args, project)
			}
			var held, windows int
			if err := conn.QueryRow(t.Context(), `select count(distinct split_part(id, '#', 1)) filter (where distance <= $4), count(*) from (select id, embedding <=> $1::vector as distance from public.embeddings
				where kind = '`+of.texts+`' and embedding is not null and model = $2 and embedded_at <= $3`+where+` order by `+order+` limit `+strconv.Itoa(of.limit)+`) nearest`, args...).Scan(&held, &windows); err != nil {
				t.Fatal(err)
			}
			total += held
			parts = append(parts, fmt.Sprintf("%s %d from %d of %d windows", of.kind, held, windows, of.limit))
		}
		kinds[share] = strings.Join(parts, ", ")
		return total
	}
	chosen := 0.0
	defer func() {
		order = "(embedding <=> $1::vector) + 0"
		one.FoundNear = near(chosen)
		one.NearKinds = kinds[chosen]
	}()
	if !one.WordsKnown {
		one.Vector, one.FoundNear, chosen = lean(1), near(1), 1
		return
	}
	want := int(math.Ceil(float64(one.Matching)*one.Raise)) - one.FoundWords
	fit := func(steps int) {
		least, most := 0.0, 1.0
		one.Vector, one.FoundNear, chosen = lean(0), near(0), 0
		if want <= one.FoundNear {
			return
		}
		if full := near(1); zOff(full, want) < zOff(one.FoundNear, want) {
			one.Vector, one.FoundNear, chosen = lean(1), full, 1
		}
		for range steps {
			share := (least + most) / 2
			found := near(share)
			if zOff(found, want) < zOff(one.FoundNear, want) {
				one.Vector, one.FoundNear, chosen = lean(share), found, share
			}
			if found < want {
				least = share
			} else {
				most = share
			}
		}
	}
	fit(10)
	order = "(embedding <=> $1::vector) + 0"
	if found := near(chosen); found < want || found > want+max(5, want/20) {
		fit(12)
	}
	if !one.UnionKnown {
		return
	}
	limit := map[string]int{"issue": 100, "ask": 1000, "message": 1000}
	most := 0
	for kind, windows := range limit {
		if one.Kinds == "all" || slices.Contains(strings.Split(one.Kinds, ","), kind) {
			most += windows
		}
	}
	// both is how many of the texts near the chosen vector the words of the row find too. A search at a
	// past time passes over a text that changed since, and takes the next one.
	both := func() (vectors [][]float64) {
		for kind, texts := range map[string]string{"issue": "issue", "ask": "ask_part", "message": "message_block"} {
			if one.Kinds != "all" && !slices.Contains(strings.Split(one.Kinds, ","), kind) {
				continue
			}
			where, args := "", []any{embed.Literal(lean(chosen)), (&fakeEmbedder{}).Identity(), one.AsOf, 1 - searchMeaningFloor, one.Query}
			if project != "" {
				where, args = " and project_key = $6", append(args, project)
			}
			rows, err := conn.Query(t.Context(), `select distinct on (nearest.text) nearest.embedding::text from (select split_part(id, '#', 1) as text, embedding, embedding <=> $1::vector as distance from public.embeddings
				where kind = '`+texts+`' and embedding is not null and model = $2 and embedded_at <= $3`+where+`
					and not exists (select from public.search_text_versions later where later.kind = '`+kind+`' and later.id = split_part(embeddings.id, '#', 1) and later.started_at > $3)
				order by (embedding <=> $1::vector) + 0 limit `+strconv.Itoa(limit[kind])+`) nearest
				where nearest.distance <= $4 and exists (select from public.search_text_versions v where v.kind = '`+kind+`' and v.id = nearest.text
					and v.search @@ websearch_to_tsquery('english', `+strings.ReplaceAll(searchWebsearchText, "$1", "$5")+`)) order by nearest.text`, args...)
			if err != nil {
				t.Fatal(err)
			}
			literals, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			for _, literal := range literals {
				var vector []float64
				if err := json.Unmarshal([]byte(literal), &vector); err != nil {
					t.Fatal(err)
				}
				vectors = append(vectors, vector)
			}
		}
		return vectors
	}
	// A row that needs every text that its meaning may find has none to spare for one that its words
	// find too. Its vector is turned away from each such text until none is among those it finds.
	need := one.Matching - one.FoundWords
	one.FoundNear = near(chosen)
	if one.FoundNear < most || need != most {
		return
	}
	fitted, twice, turns := chosen, both(), 0
	first, away := len(twice), [][]float64{}
	for ; len(twice) > 0 && turns < 40; turns++ {
		if turns%5 == 0 {
			away = append(away, twice...)
		}
		clear(side)
		for _, text := range away {
			along := 0.0
			for index := range text {
				along += text[index] * zCommon[index]
			}
			for index := range text {
				side[index] -= text[index] - along*zCommon[index]
			}
		}
		length := 0.0
		for _, component := range side {
			length += component * component
		}
		for index := range side {
			side[index] /= math.Sqrt(length)
		}
		chosen = []float64{0.995, 0.99, 0.98, 0.95, 0.9}[turns%5]
		if one.FoundNear = near(chosen); one.FoundNear == most {
			twice = both()
		}
	}
	one.Vector = lean(chosen)
	fmt.Printf("ZZDRAWN row %s: %d of its %d texts by meaning were found by its words too; after %d turns away from them %d are, and %d are found by meaning | share %.3f, then %.3f\n", one.N, first, most, turns, len(twice), one.FoundNear, fitted, chosen)
}

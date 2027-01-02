package foldedwords_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/versions/deltatest"
)

func TestTesterTextsAndSearchesAsAPersonWritesThem(t *testing.T) {
	t.Parallel()
	const old, queries = 100, 800
	parts := []string{
		"rope", "ropes", "sailing", "anchor", "the", "a", "INFRA-7363", "x86_64", "foo_bar", "foo-bar-baz", "3.14", "-2e10", "v1.2.3", "10%", "$5",
		"https://a.example/b/c?d=<e>&f=g#h", "http://a.example/<2>/x", "a.example/x<->y", "alice@a.example", "<alice@a.example>", "<b>", "</b>", `<a href="x/y">`, "<->", "<2>", "a<2>b", "a<-b", "x->y", "a < b", "b > c",
		"&amp;", "&lt;2&gt;", "C:\\temp\\x", `\\`, `\n`, "it's", "l'eau", "don't", "''", `"quoted"`, "`code`", "[link](https://b.example/p_q)", "| a | b |", "* item", "# head", "комната", "日本語", "naïve", "é", "😀", "ß", "İ", "ǅ",
		"/usr/bin/env", "./a/b.go", "~/x", "a/b", "1/2", "2027-01-02", "12:30", "+1-555", "key=value", "{json:1}", "(x)", "!important", "a&b", "a|b", "a:b", "b:*", "c:A", "!!", "&&", "<!-- note -->", "<?php", "]]>", "\t", "\n\n", "\u00a0", "\u200b", "\u0301",
	}
	for seed := range uint64(12) {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			random := rand.New(rand.NewPCG(seed, 99))
			part := func() string {
				next := parts[random.IntN(len(parts))]
				for random.IntN(6) == 0 {
					next += parts[random.IntN(len(parts))]
				}
				return next
			}
			id := deltatest.SeedDocument(t, db.Pool, "FLD", "FLD-1", 1, fmt.Sprintf("text-%d", seed))
			text := make([]string, 30+random.IntN(900))
			for i := range text {
				text[i] = part()
			}
			for number := 1; number <= old+1; number++ {
				for range 1 + random.IntN(4) {
					text[random.IntN(len(text))] = part()
				}
				if random.IntN(4) == 0 {
					text = slices.Insert(text, random.IntN(len(text)), part(), part())
				}
				storetest.PastTheTriggersWithoutTimeout(t, db, `insert into artifact_versions (artifact_id, number, markdown, authors, search)
					select $1::uuid, $2, $3, '[]', document_version_words($3)`, id, number, strings.Join(text, " "))
			}
			storetest.PastTheTriggers(t, db, "keep the lists",
				fmt.Sprintf(`insert into artifact_version_counts (artifact_id, version_count) values ('%s', %d) on conflict (artifact_id) do update set version_count = excluded.version_count`, id, old+1),
				`create table public.tester_before as select number, search from artifact_versions`)
			before := wordsRead(t, db, id, "v.search")
			foldToTheEnd(t, db)
			if folded := foldedNumbers(t, db, id); len(folded) != old {
				t.Fatalf("%d versions are folded, want %d", len(folded), old)
			}
			requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
			var angled, lexemes int
			if err := db.Pool.QueryRow(t.Context(), `select count(*) filter (where lexeme ~ '[<>]'), count(distinct lexeme) from tester_before, unnest(search)`).Scan(&angled, &lexemes); err != nil {
				t.Fatal(err)
			}
			if angled > 0 {
				t.Errorf("%d words of the texts hold < or >", angled)
			}
			wrong, matching, needed, angledQueries := 0, 0, 0, 0
			for range queries {
				var query []string
				for range 1 + random.IntN(4) {
					piece := part()
					if random.IntN(3) == 0 {
						at := random.IntN(len(text) - 3)
						piece = `"` + strings.Join(text[at:at+1+random.IntN(3)], " ") + `"`
					}
					if random.IntN(5) == 0 {
						piece = "-" + piece
					}
					if random.IntN(6) == 0 {
						piece = "or " + piece
					}
					query = append(query, piece)
				}
				words := strings.Join(query, " ")
				var matches, others int
				var asked string
				var isNeeded, hasAngle bool
				if err := db.Pool.QueryRow(t.Context(), `
					with q as materialized (select websearch_to_tsquery('english', $2) as tsq)
					select min(q.tsq::text), bool_or(querytree(q.tsq) not in ('T', '')), bool_or(exists (select from regexp_matches(q.tsq::text, '''((?:[^'']|'''')+)''', 'g') m where m[1] ~ '[<>]')),
					       count(*) filter (where b.search @@ q.tsq),
					       count(*) filter (where b.search @@ q.tsq is distinct from coalesce(w.search @@ q.tsq, false)
					                           or b.search @@ q.tsq and ts_rank_cd(b.search, q.tsq, 32) is distinct from ts_rank_cd(w.search, q.tsq, 32)
					                           or b.search @@ q.tsq is distinct from w.part @@ q.tsq
					                           or ts_rank_cd(b.search, q.tsq, 32) is distinct from ts_rank_cd(w.part, q.tsq, 32))
					  from q cross join artifact_versions v join tester_before b on b.number = v.number
					 cross join lateral (select `+versions.SearchForQuery("v", foldedQuery)+` as search, `+versions.WordsForQuery("v", foldedQuery)+` as part offset 0) w
					 where v.artifact_id = $1::uuid`, id, words).Scan(&asked, &isNeeded, &hasAngle, &matches, &others); err != nil {
					t.Errorf("ask for %q: %v", words, err)
					continue
				}
				if matches > 0 {
					matching++
				}
				if isNeeded {
					needed++
				}
				if hasAngle {
					angledQueries++
				}
				if others > 0 {
					wrong++
					if wrong <= 5 {
						t.Errorf("for %q, which is %s, %d versions answer otherwise", words, asked, others)
					}
				}
			}
			t.Logf("RESULT text seed %d: %d different words, %d with an angle bracket; %d searches, %d need a word, %d with an angle bracket in a word, %d match some version, %d answered otherwise", seed, lexemes, angled, queries, needed, angledQueries, matching, wrong)
		})
	}
}

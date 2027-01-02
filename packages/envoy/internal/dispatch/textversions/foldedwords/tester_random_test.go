package foldedwords_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func testerQuoted(word string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(word, `\`, `\\`), "'", "''") + "'"
}

type testerToken struct {
	word   string
	gap    int
	weight string
}

func testerOperatorInAWord(query string) bool {
	for _, word := range []string{"<>", "<->", "a<2>b", "a <-> b", "<12>"} {
		if strings.Contains(query, testerQuoted(word)) {
			return true
		}
	}
	return false
}

func testerPool(random *rand.Rand, odd bool) []string {
	var pool []string
	for i := range 120 {
		pool = append(pool, fmt.Sprintf("w%d", i))
	}
	for _, stem := range []string{"rope", "ropes", "roped", "a", "ab", "abc", "folded", "fold", "é", "éa", "комната", "комнаты", "日本", "日本語", "😀", "Z", "zz", "~", "0", "00", "1.5", "a-b", "a_b", "x/y.go", "https://a.example/b?c=d"} {
		pool = append(pool, stem)
	}
	for _, nasty := range []string{`it's`, `'`, `''`, `\`, `\\`, `a\'b`, `:`, `a:1,2`, `x':A`, `y':*`, `"q"`, `sp ace`, ` lead`, `&`, `a & b`, `!`, `|`, `(`, `T`, `%`, `$1`, `{a,b}`, "tab\tb", "line\nb", strings.Repeat("long", 300)} {
		pool = append(pool, nasty)
	}
	if odd {
		pool = append(pool, `<->`, `a<2>b`, `a <-> b`, `<>`, `<12>`)
	}
	random.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	return pool
}

func testerPick(random *rand.Rand, pool []string) string {
	return pool[min(int(random.ExpFloat64()*float64(len(pool))/5), len(pool)-1)]
}

func testerList(tokens []testerToken) string {
	places := map[string][]string{}
	var order []string
	at := 0
	for _, token := range tokens {
		at += token.gap
		if _, held := places[token.word]; !held {
			order = append(order, token.word)
		}
		if len(places[token.word]) < 255 {
			places[token.word] = append(places[token.word], fmt.Sprintf("%d%s", min(at, 16383), token.weight))
		}
	}
	entries := make([]string, len(order))
	for i, word := range order {
		entries[i] = testerQuoted(word) + ":" + strings.Join(places[word], ",")
	}
	return strings.Join(entries, " ")
}

func testerQuery(random *rand.Rand, pool []string, depth int, plain bool) string {
	if depth == 0 || random.IntN(5) == 0 {
		word := testerPick(random, pool)
		switch random.IntN(12) {
		case 0:
			word = fmt.Sprintf("absent%d", random.IntN(9))
		case 1:
			word = pool[random.IntN(len(pool))]
		}
		if plain {
			return testerQuoted(word)
		}
		return testerQuoted(word) + []string{":*", ":A", ":BC", ":*D", "", "", ""}[random.IntN(7)]
	}
	left := testerQuery(random, pool, depth-1, plain)
	if random.IntN(6) == 0 {
		return "!(" + left + ")"
	}
	right := testerQuery(random, pool, depth-1, plain)
	operator := []string{"&", "&", "|", "|", "<->", "<->", "<2>", fmt.Sprintf("<%d>", random.IntN(40)), "& !"}[random.IntN(9)]
	return "(" + left + ") " + operator + " (" + right + ")"
}

func TestTesterRandomListsAndQueries(t *testing.T) {
	t.Parallel()
	const old, queries = 100, 1200
	for seed := range uint64(24) {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			random := rand.New(rand.NewPCG(seed, 7363))
			odd := seed%8 == 7
			pool := testerPool(random, odd)
			id := seedOldVersions(t, db, fmt.Sprintf("random-%d", seed), old)
			gaps := []int{1, 1, 3, 90}[seed%4]
			token := func() testerToken {
				return testerToken{testerPick(random, pool), 1 + random.IntN(gaps), []string{"", "", "", "", "A", "B", "C"}[random.IntN(7)]}
			}
			tokens := make([]testerToken, 40+random.IntN(600))
			for i := range tokens {
				tokens[i] = token()
			}
			if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
					return err
				}
				for number := 1; number <= old; number++ {
					for range random.IntN(6) {
						at := random.IntN(len(tokens))
						switch random.IntN(4) {
						case 0:
							tokens = slices.Insert(tokens, at, token(), token(), token())
						case 1:
							if len(tokens) > 20 {
								tokens = slices.Delete(tokens, at, min(at+random.IntN(9), len(tokens)))
							}
						case 2:
							tokens[at] = token()
						case 3:
							tokens[at].gap = 1 + random.IntN(50)
						}
					}
					list := testerList(tokens)
					if random.IntN(15) == 0 {
						other := make([]testerToken, 1+random.IntN(30))
						for i := range other {
							other[i] = token()
						}
						list = testerList(other)
					}
					if _, err := tx.Exec(t.Context(), `update artifact_versions set search = $3::text::tsvector where artifact_id = $1::uuid and number = $2`, id, number, list); err != nil {
						return fmt.Errorf("store list %d: %w", number, err)
					}
				}
				_, err := tx.Exec(t.Context(), `create table public.tester_before as select number, search from artifact_versions where artifact_id = $1::uuid and number <= $2`, id, old)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			before := wordsRead(t, db, id, "v.search")
			foldToTheEnd(t, db)
			if folded := foldedNumbers(t, db, id); len(folded) != old {
				t.Fatalf("%d versions are folded, want %d", len(folded), old)
			}
			requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))

			ask := func(query, head string) (matches, search, part, joined int) {
				t.Helper()
				if err := db.Pool.QueryRow(t.Context(), `
					with q as materialized (select $2::text::tsquery as tsq)
					select count(*) filter (where w.whole @@ q.tsq),
					       count(*) filter (where w.whole @@ q.tsq is distinct from coalesce(w.search @@ q.tsq, false)
					                           or w.whole @@ q.tsq and ts_rank_cd(w.whole, q.tsq, 32) is distinct from ts_rank_cd(w.search, q.tsq, 32)),
					       count(*) filter (where w.whole @@ q.tsq is distinct from (w.part @@ q.tsq)
					                           or ts_rank_cd(w.whole, q.tsq, 32) is distinct from ts_rank_cd(w.part, q.tsq, 32)),
					       count(*) filter (where (h.head || setweight(w.whole, 'C')) @@ q.tsq is distinct from (h.head || setweight(w.part, 'C')) @@ q.tsq
					                           or ts_rank_cd(h.head || setweight(w.whole, 'C'), q.tsq, 32) is distinct from ts_rank_cd(h.head || setweight(w.part, 'C'), q.tsq, 32))
					  from q cross join (select $3::text::tsvector as head) h
					 cross join artifact_versions v join public.tester_before b on b.number = v.number
					 cross join lateral (select b.search as whole, `+versions.SearchForQuery("v", foldedQuery)+` as search,
					                            `+versions.WordsForQuery("v", foldedQuery)+` as part offset 0) w
					 where v.artifact_id = $1::uuid`, id, query, head).Scan(&matches, &search, &part, &joined); err != nil {
					t.Errorf("ask for %s: %v", query, err)
				}
				return matches, search, part, joined
			}
			var asked, matching, all, wrong, operatorWords int
			heads := []string{"", `'rope':1A 'w3':2A`, `'w1':4A 'w2':9000A 'it''s':16383A`, `'w5':16380A`}
			for range queries {
				query := testerQuery(random, pool, random.IntN(4), random.IntN(3) > 0)
				matches, search, part, joined := ask(query, heads[random.IntN(len(heads))])
				asked++
				if matches > 0 {
					matching++
				}
				if matches == old {
					all++
				}
				if search+part+joined > 0 && testerOperatorInAWord(query) {
					operatorWords++
				} else if search+part+joined > 0 {
					wrong++
					if wrong <= 8 {
						t.Errorf("for %s (%d versions match) SearchForQuery differs in %d, WordsForQuery in %d, beside a head in %d", query, matches, search, part, joined)
					}
				}
			}
			t.Logf("RESULT seed %d odd=%t gap<=%d: %d queries over %d versions, %d match some, %d match all; %d answered otherwise, and %d with an operator inside a word", seed, odd, gaps, asked, old, matching, all, wrong, operatorWords)

			storetest.PastTheTriggers(t, db, "move each place by one", `update artifact_version_sections set places = (select array_agg(case when (p & 16383) between 1 and 16000 then p + 1 + i::int % 2 else p end order by i) from unnest(places) with ordinality x (p, i)) where section = 41`)
			controls := 0
			for range 60 {
				_, search, part, joined := ask(testerQuery(random, pool, 2, true), "")
				if search+part+joined > 0 {
					controls++
				}
			}
			t.Logf("CONTROL seed %d: with the places of one section moved, %d of 60 queries answer otherwise", seed, controls)
			if controls == 0 {
				t.Error("control: with the places of one section moved no query answers otherwise")
			}
		})
	}
}

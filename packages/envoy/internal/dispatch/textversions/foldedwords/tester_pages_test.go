package foldedwords_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/versions/deltatest"
)

// The read of a folded list as the timed run has it: step3_form.go at ab685bd2fabd, word for word, with its table proof.pack_2000
// and its lists pieces_2000 and starts_2000. proof.lexemes and proof.gap are stand-ins that read no table.
const (
	timedLoose  = `(select case when querytree(q.tsq) in ('T', '') then null else regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery end from q)`
	timedListed = `exists (select from public.artifact_version_forms l where l.version_id = o.id and l.pieces_@CUT@ is not null)`
	timedPacked = ` from unnest(@LEX@) x(word)
                       left join lateral (select p.words, p.spans, p.starts, p.at, p.ends from proof.pack_@CUT@ p
                                            where p.artifact_id = a.id and p.section = (o.number - 1) / @FOLD@ * @FOLD@ + 1 and p.word <= x.word collate "C" order by p.word desc limit 1) p on true
                       cross join lateral (select array_position(p.words, x.word collate "C") as i offset 0) f`
	timedSpan = `
                      where case when p.words is null or x.word collate "C" >= p.ends then proof.gap(a.id, o.number)
                                 else (o.number - 1) % @FOLD@ between p.spans[f.i] >> 7 and p.spans[f.i] & 127 end`
	timedHeld = `coalesce(coalesce((select array_to_tsvector(array_agg(x.word))` + timedPacked + timedSpan + `), '') @@ ` + timedLoose + `, true)`
	timedRead = `(select coalesce(string_agg('''' || replace(replace(x.word, '\', '\\'), '''', '''''') || ''':' || t.at, ' '), '')::tsvector` + timedPacked + `
                       cross join lateral (select string_agg(least((e.at & 16383) + u.start, 16383)::text || (array['D', 'C', 'B', 'A'])[1 + ((e.at >> 14) & 3)], ',') as at
                                             from unnest(p.at[p.starts[f.i] + 1 : coalesce(p.starts[f.i + 1], cardinality(p.at))]) e(at)
                                             join (select u.piece, u.start from public.artifact_version_forms l cross join lateral unnest(l.pieces_@CUT@, l.starts_@CUT@) u(piece, start) where l.version_id = o.id) u on u.piece = (e.at >> 16)) t` + timedSpan + ` and t.at is not null)`
	timedStored = `artifact_version_search(o.search)`
)

func timedForm() string {
	return strings.NewReplacer("@CUT@", "2000", "@FOLD@", "20", "@LEX@", `(select proof.lexemes(q.tsq) from q)::text[]`).Replace(
		`case when d.number > 100 and o.number <= (d.number - 1) / 20 * 20 and o.search is not null then case when ` + timedHeld + ` then case when ` + timedListed + ` then ` + timedRead + ` else proof.gap(a.id, o.number)::text::tsvector end end else ` + timedStored + ` end`)
}

type planNode struct {
	Hit  int        `json:"Shared Hit Blocks"`
	Read int        `json:"Shared Read Blocks"`
	Type string     `json:"Node Type"`
	Of   string     `json:"Relation Name"`
	Kids []planNode `json:"Plans"`
}

// byTable adds up the pages that the scans of each table read, its indexes and what is stored aside of its rows among them, and under the empty name all pages.
func (n planNode) byTable(into map[string]int) {
	if n.Of != "" {
		pages := n.Hit + n.Read
		for _, kid := range n.Kids {
			pages -= kid.Hit + kid.Read
		}
		into[n.Of] += pages
	}
	for _, kid := range n.Kids {
		kid.byTable(into)
	}
}

func explained(t *testing.T, conn *pgxpool.Conn, search, id, query string) (pages map[string]int, ms float64) {
	t.Helper()
	var raw []byte
	if err := conn.QueryRow(t.Context(), `explain (analyze, buffers, timing off, format json) `+pagesQuery(search, "count(*) filter (where w.search @@ q.tsq), sum(ts_rank_cd(w.search, q.tsq, 32)), max(d.number)"), id, query).Scan(&raw); err != nil {
		t.Fatalf("explain for %s: %v", query, err)
	}
	var plans []struct {
		Plan planNode
		Time float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatal(err)
	}
	pages = map[string]int{"": plans[0].Plan.Hit + plans[0].Plan.Read}
	plans[0].Plan.byTable(pages)
	return pages, plans[0].Time
}

func pagesQuery(search, columns string) string {
	return `with q as materialized (select $2::text::tsquery as tsq)
		select ` + columns + `
		  from q cross join (select max(number) as number from artifact_versions where artifact_id = $1::uuid) d
		 cross join lateral (select n.id, n.artifact_id, n.number, n.created_at, n.search from artifact_versions n where n.artifact_id = $1::uuid offset 0) o
		 cross join lateral (select o.artifact_id as id) a
		 cross join lateral (select ` + search + ` as search offset 0) w`
}

func TestTesterTheTimedReadAndThisOneReadTheSamePages(t *testing.T) {
	for _, document := range []struct {
		name string
		size int
	}{{"60 KB", 60_000}, {"500 KB", 500_000}} {
		t.Run(document.name, func(t *testing.T) {
			const old = 140
			db := storetest.Open(t)
			random := rand.New(rand.NewPCG(7363, uint64(document.size)))
			draw := func() string { return fmt.Sprintf("word%d", int(random.ExpFloat64()*3000)) }
			id := deltatest.SeedDocument(t, db.Pool, "FLD", "FLD-1", 1, "pages")
			var text []string
			for size := 0; size < document.size; size += len(text[len(text)-1]) + 1 {
				text = append(text, draw())
			}
			for number := 1; number <= old+1; number++ {
				for range 1 + random.IntN(3) {
					text[random.IntN(len(text))] = draw()
				}
				if number%10 == 0 {
					at := random.IntN(len(text) - 50)
					text = append(text[:at:at], text[at+7:]...)
				}
				storetest.PastTheTriggersWithoutTimeout(t, db, `insert into artifact_versions (artifact_id, number, markdown, authors, search)
					select $1::uuid, $2, $3, '[]', document_version_words($3)`, id, number, strings.Join(text, " "))
			}
			storetest.PastTheTriggersWithoutTimeout(t, db, fmt.Sprintf(`insert into artifact_version_counts (artifact_id, version_count) values ('%s', %d) on conflict (artifact_id) do update set version_count = excluded.version_count`, id, old+1))
			foldToTheEnd(t, db)
			if folded := foldedNumbers(t, db, id); len(folded) != old {
				t.Fatalf("%d versions are folded, want %d", len(folded), old)
			}
			for _, statement := range []string{
				`create schema proof`,
				`create function proof.lexemes(query tsquery) returns text[] language sql immutable as $f$ select array(select distinct replace(replace(quoted[1], '''''', ''''), '\\', '\') from regexp_matches(query::text, '''((?:[^'']|'''')+)''', 'g') quoted) $f$`,
				`create function proof.gap(uuid, int) returns boolean language plpgsql as $f$ begin raise exception 'a row is gone'; end $f$`,
				`create table proof.pack_2000 (artifact_id uuid not null, section int not null, word text collate "C" not null, words text[] collate "C" not null, spans smallint[] not null, starts smallint[] not null, at int[] not null, ends text collate "C")`,
				`insert into proof.pack_2000 select artifact_id, section, word, words, spans, starts, places, ends from public.artifact_version_sections order by 1, 2, 3`,
				`alter table proof.pack_2000 add primary key (artifact_id, section, word)`,
				`alter table public.artifact_version_forms add column pieces_2000 smallint[], add column starts_2000 smallint[]`,
				`update public.artifact_version_forms set pieces_2000 = word_pieces, starts_2000 = word_starts`,
				`vacuum (full, analyze) public.artifact_version_forms`, `vacuum (full, analyze) public.artifact_version_sections`, `vacuum (full, analyze) public.artifact_versions`, `vacuum (analyze) proof.pack_2000`,
				`vacuum (analyze) public.artifact_version_forms`, `vacuum (analyze) public.artifact_version_sections`, `vacuum (analyze) public.artifact_versions`,
			} {
				if _, err := db.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%.80s: %v", statement, err)
				}
			}
			var rows, ours, theirs, oursPages, theirsPages int
			if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from proof.pack_2000), (select sum(pg_column_size(s.*)) from public.artifact_version_sections s), (select sum(pg_column_size(p.*)) from proof.pack_2000 p),
				pg_table_size('public.artifact_version_sections') / 8192, pg_table_size('proof.pack_2000') / 8192`).Scan(&rows, &ours, &theirs, &oursPages, &theirsPages); err != nil {
				t.Fatal(err)
			}
			t.Logf("RESULT %s: %d section rows, %d bytes here and %d in the timed form; tables of %d and %d pages", document.name, rows, ours, theirs, oursPages, theirsPages)
			word := func() string { return "'" + text[random.IntN(len(text))] + "'" }
			gone := func() string { return fmt.Sprintf("'word%d'", 90_000+random.IntN(9000)) }
			kinds := []struct {
				name string
				make func() string
			}{
				{"one word", word}, {"a word that is nowhere", gone}, {"three words", func() string { return word() + " & " + word() + " & " + word() }},
				{"a word and one that is nowhere", func() string { return word() + " & " + gone() }}, {"one of three", func() string { return word() + " | " + word() + " | " + gone() }},
				{"a phrase", func() string { at := random.IntN(len(text) - 2); return "'" + text[at] + "' <-> '" + text[at+1] + "'" }},
				{"without a word", func() string { return word() + " & !" + word() }}, {"without one that is nowhere", func() string { return word() + " & !" + gone() }},
			}
			here, timed := versions.SearchForQuery("o", foldedQuery), timedForm()
			conn, err := db.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			if _, err := conn.Exec(t.Context(), `set jit = off`); err != nil {
				t.Fatal(err)
			}
			for _, kind := range kinds {
				var ratios []float64
				var mine, its map[string]int
				other, unlike, pages := 0, 0, [2]int{}
				for range 12 {
					query := kind.make()
					if err := conn.QueryRow(t.Context(), pagesQuery(`(`+here+`) as mine, `+timed,
						`count(*) filter (where w.mine::text is distinct from w.search::text)`), id, query).Scan(&other); err != nil {
						t.Fatalf("compare for %s: %v", query, err)
					}
					if other > 0 {
						t.Errorf("for %s %d versions are read otherwise", query, other)
					}
					var times [2][]float64
					for turn := range 7 {
						for _, which := range []int{turn % 2, 1 - turn%2} {
							read, ms := explained(t, conn, []string{here, timed}[which], id, query)
							times[which] = append(times[which], ms)
							if which == 0 {
								mine = read
							} else {
								its = read
							}
						}
					}
					for which := range times {
						slices.Sort(times[which])
					}
					ratios = append(ratios, times[0][3]/times[1][3])
					pages[0], pages[1] = pages[0]+mine[""], pages[1]+its[""]
					if mine[""] != its[""] {
						unlike++
					}
				}
				slices.Sort(ratios)
				t.Logf("RESULT %s, %s: pages %d here and %d in the timed form over 12 searches of %d versions, %d searches unlike; time here over timed: middle %.3f, least %.3f, most %.3f; last search by table: here %v, timed %v",
					document.name, kind.name, pages[0], pages[1], old+1, unlike, (ratios[5]+ratios[6])/2, ratios[0], ratios[11], mine, its)
			}
		})
	}
}

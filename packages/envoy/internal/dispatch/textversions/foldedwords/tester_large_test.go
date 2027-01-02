package foldedwords_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/versions/deltatest"
)

func TestTesterADocumentAtOneMebibyte(t *testing.T) {
	t.Parallel()
	const old = 120
	for name, draw := range map[string]func(random *rand.Rand) string{
		"usual words":         func(random *rand.Rand) string { return fmt.Sprintf("word%d", int(random.ExpFloat64()*3000)) },
		"nearly all distinct": func(random *rand.Rand) string { return fmt.Sprintf("w%07x", random.IntN(1<<28)) },
		"one letter":          func(random *rand.Rand) string { return string(rune('b' + random.IntN(17))) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			random := rand.New(rand.NewPCG(7363, 1))
			id := deltatest.SeedDocument(t, db.Pool, "FLD", "FLD-1", 1, "large")
			var text []string
			size := 0
			for size < 1<<20 {
				next := draw(random)
				if size+len(next)+1 > 1<<20 {
					break
				}
				text, size = append(text, next), size+len(next)+1
			}
			var kept string
			for number := 1; number <= old+1; number++ {
				for range 1 + random.IntN(3) {
					at := random.IntN(len(text))
					for next := draw(random); ; next = draw(random) {
						if len(next) <= len(text[at]) {
							text[at] = next
							break
						}
					}
				}
				if number%10 == 0 {
					at := random.IntN(len(text) - 50)
					text = append(text[:at:at], text[at+7:]...)
				}
				if number == 50 {
					kept = text[3]
				}
				storetest.PastTheTriggersWithoutTimeout(t, db, `insert into artifact_versions (artifact_id, number, markdown, authors, search)
					select $1::uuid, $2, $3, '[]', document_version_words($3)`, id, number, strings.Join(text, " "))
			}
			for _, statement := range []string{
				fmt.Sprintf(`insert into artifact_version_counts (artifact_id, version_count) values ('%s', %d) on conflict (artifact_id) do update set version_count = excluded.version_count`, id, old+1),
				`create table public.tester_before as select number, search, pg_column_size(search) as bytes from artifact_versions`,
			} {
				storetest.PastTheTriggersWithoutTimeout(t, db, statement)
			}
			var before, places int
			if err := db.Pool.QueryRow(t.Context(), `select sum(bytes), max(length(search)) from tester_before where number <= $1`, old).Scan(&before, &places); err != nil {
				t.Fatal(err)
			}
			var longest time.Duration
			calls := 0
			for range 200 {
				began := time.Now()
				report := foldOnce(t, db, versions.DefaultFoldLimits)
				longest = max(longest, time.Since(began))
				calls++
				if report.Failed > 0 {
					t.Fatalf("a fold failed: %+v", report)
				}
				if report.Left == 0 {
					break
				}
			}
			if folded := foldedNumbers(t, db, id); len(folded) != old {
				t.Fatalf("%d versions are folded, want %d", len(folded), old)
			}
			differ := 0
			var slowest time.Duration
			for number := 1; number <= old+1; number++ {
				var other bool
				began := time.Now()
				if err := db.Pool.QueryRow(t.Context(), `select md5((`+versions.SearchOf("v")+`)::text) is distinct from md5(b.search::text)
					from artifact_versions v join tester_before b on b.number = v.number where v.artifact_id = $1::uuid and v.number = $2`, id, number).Scan(&other); err != nil {
					t.Fatalf("read version %d: %v", number, err)
				}
				slowest = max(slowest, time.Since(began))
				if other {
					differ++
				}
			}
			if differ > 0 {
				t.Errorf("%d versions read other words than were stored", differ)
			}
			var after int
			if err := db.Pool.QueryRow(t.Context(), `select
				(select sum(pg_column_size(v.search)) from artifact_versions v where v.artifact_id = $1::uuid and v.number <= $2)
				+ (select sum(pg_column_size(s.*)) from artifact_version_sections s where s.artifact_id = $1::uuid)
				+ (select sum(pg_column_size(f.word_pieces) + pg_column_size(f.word_starts)) from artifact_version_forms f)`, id, old).Scan(&after); err != nil {
				t.Fatal(err)
			}
			pool := append([]string{kept}, text[:40]...)
			pool = append(pool, text[len(text)-40:]...)
			for i := range pool {
				pool[i] = strings.ToLower(pool[i])
			}
			wrong, matching := 0, 0
			for range 60 {
				query := testerQuery(random, pool, 1+random.IntN(2), true)
				var matches, others int
				if err := db.Pool.QueryRow(t.Context(), `
					with q as materialized (select $2::text::tsquery as tsq)
					select count(*) filter (where b.search @@ q.tsq),
					       count(*) filter (where b.search @@ q.tsq is distinct from coalesce(w.search @@ q.tsq, false)
					                           or b.search @@ q.tsq and ts_rank_cd(b.search, q.tsq, 32) is distinct from ts_rank_cd(w.search, q.tsq, 32)
					                           or ts_rank_cd(b.search, q.tsq, 32) is distinct from ts_rank_cd(w.part, q.tsq, 32))
					  from q cross join artifact_versions v join tester_before b on b.number = v.number
					 cross join lateral (select `+versions.SearchForQuery("v", foldedQuery)+` as search, `+versions.WordsForQuery("v", foldedQuery)+` as part offset 0) w
					 where v.artifact_id = $1::uuid and v.number % 20 = 7`, id, query).Scan(&matches, &others); err != nil {
					t.Errorf("ask for %s: %v", query, err)
					continue
				}
				if matches > 0 {
					matching++
				}
				if others > 0 {
					wrong++
					t.Errorf("for %s %d versions answer otherwise", query, others)
				}
			}
			t.Logf("RESULT %s: %d bytes of text, %d words in the longest list; %d lists took %d bytes and take %d folded (%.1f %%); %d calls, the longest %s; slowest whole read %s; %d lists differ; of 60 queries %d match and %d answer otherwise",
				name, size, places, old, before, after, 100*float64(after)/float64(before), calls, longest.Round(time.Millisecond), slowest.Round(time.Millisecond), differ, matching, wrong)
		})
	}
}

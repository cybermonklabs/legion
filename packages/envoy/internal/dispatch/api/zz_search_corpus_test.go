package api

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func zzBuildSearchCorpus(t *testing.T, database *store.Store, counts asOfSyntheticCounts, memory string, workers int) []string {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	corpus := newAsOfSyntheticCorpus(t, counts)
	corpus.copyEvents(t, database)
	sizing, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{"set statement_timeout = 0", zzSize} {
		if _, err := sizing.Exec(ctx, statement); err != nil {
			t.Fatalf("%.60s: %v", statement, err)
		}
	}
	_ = sizing.Conn().Close(ctx)
	sizing.Release()
	steps := []string{fmt.Sprintf("generation %v (%d events into corpus.events)", time.Since(started).Round(time.Millisecond), len(corpus.events))}

	started = time.Now()
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("derived no present table from corpus.events")
	}
	tag, err := database.Pool.Exec(ctx, `
		update public.events e
		   set published_destinations = array[$1 || (a.author->>'id')]
		  from public.asks a
		 where e.type = 'ask.answered' and e.payload->>'id' = a.id::text and a.author->>'kind' = 'session'`,
		contracts.LegacyAgentSubject(""))
	if err != nil {
		t.Fatalf("record the destinations of the answers: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.events`); err != nil {
		t.Fatalf("vacuum the events: %v", err)
	}
	t.Logf("recorded the topic of the session that opened each ask as the published destination of its answer (%d events)",
		tag.RowsAffected())
	steps = append(steps, fmt.Sprintf("derivation %v", time.Since(started).Round(time.Millisecond)))

	started = time.Now()
	zzVersionTexts(t, database)
	steps = append(steps, fmt.Sprintf("version texts %v", time.Since(started).Round(time.Millisecond)))

	started = time.Now()
	if _, err := database.Pool.Exec(ctx, `drop index public.search_text_versions_search`); err != nil {
		t.Fatalf("drop the keyword index for the fill: %v", err)
	}
	fillOfflineTextVersionsPast(t, database, asof.CutAt(time.UnixMicro(corpus.newest)))
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `create index search_text_versions_search on public.search_text_versions using gin (search) with (fastupdate = off)`); err != nil {
		t.Fatalf("build the keyword index: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.search_text_versions`); err != nil {
		t.Fatalf("vacuum the keyword table: %v", err)
	}
	steps = append(steps, fmt.Sprintf("fill %v", time.Since(started).Round(time.Millisecond)))

	started = time.Now()
	dropAsOfSyntheticVectorIndexes(t, database)
	var windows int
	withMeaningVectorsFilledAfter(t, ctx, database, func() { windows = corpus.loadEmbeddings(t, database) })
	steps = append(steps, fmt.Sprintf("load %v (%d windows)", time.Since(started).Round(time.Millisecond), windows))
	return append(steps, asOfSyntheticFinish(t, database, memory, workers)...)
}

func zzScale(t *testing.T) float64 {
	t.Helper()
	scale, err := strconv.ParseFloat(os.Getenv("ZZ_SCALE"), 64)
	if err != nil {
		t.Fatal(err)
	}
	return scale
}

func zzVector(t *testing.T, database *store.Store, number int) []float32 {
	t.Helper()
	var literal string
	if err := database.Pool.QueryRow(t.Context(), `select embedding::text from public.embeddings where kind = 'message_block' order by id offset $1 limit 1`, 17*number).Scan(&literal); err != nil {
		t.Fatal(err)
	}
	var vector []float32
	if err := json.Unmarshal([]byte(literal), &vector); err != nil {
		t.Fatal(err)
	}
	return vector
}

const zzVersionLength = `(select (l.q[1 + s.step] + (l.q[2 + s.step] - l.q[1 + s.step]) * s.part)::int
	from (values (array[300, 1200, 2400, 3300, 3700, 4151, 4800, 5400, 6100, 6800, 7600, 8900, 10500, 12200, 14100, 16392, 20000, 24500, 32000, 52593, 90000])) l(q),
		(select (hashtext(v.artifact_id::text)::bigint & 1048575) % 20 as step, ((hashtext(v.artifact_id::text || 'x')::bigint & 1048575) % 1000) / 1000.0 as part) s)`

func zzVersionTexts(t *testing.T, database *store.Store) {
	t.Helper()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Errorf("%.80s: %v", statement, err)
		}
	}
	exec(`create table public.zz_words as select row_number() over () - 1 as n, words from (
		select string_agg(body, ' ') as words from (select body, row_number() over (order by id) / 40 as part from public.comments) b group by part) w`)
	exec(`create unique index on public.zz_words (n)`)
	exec(`analyze public.zz_words`)
	exec(`alter table public.artifact_versions disable trigger user`)
	exec(`alter table public.document_search disable trigger user`)
	const workers = 10
	var group sync.WaitGroup
	for worker := range workers {
		group.Go(func() {
			exec(`with total as (select count(*) as n from public.zz_words), texts as materialized (
				select v.id, (select left(string_agg(w.words, ' ' order by at), ` + zzVersionLength + `)
					from generate_series(0, 1 + ` + zzVersionLength + ` / 20000) at
					join public.zz_words w on w.n = ((hashtext(v.artifact_id::text)::bigint & 1048575) + at + case when at = v.number % 3 then v.number else 0 end) % (select n from total)) as words
				from public.artifact_versions v where v.markdown is not null and (hashtext(v.id::text)::bigint & 1048575) % ` + strconv.Itoa(workers) + ` = ` + strconv.Itoa(worker) + `)
				update public.artifact_versions v set markdown = texts.words, search = public.search_vector('', public.search_document_text(texts.words))
				from texts where v.id = texts.id and texts.words is not null`)
		})
	}
	group.Wait()
	exec(`drop index public.document_search_vector`)
	exec(`update public.document_search d set search = v.search from public.artifact_versions v where v.artifact_id = d.artifact_id and v.number = d.number`)
	exec(`create index document_search_vector on public.document_search using gin (search)`)
	exec(`alter table public.artifact_versions enable trigger user`)
	exec(`alter table public.document_search enable trigger user`)
	exec(`drop table public.zz_words`)
	if t.Failed() {
		t.FailNow()
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum analyze public.artifact_versions, public.document_search`); err != nil {
		t.Fatal(err)
	}
	var sizes string
	if err := database.Pool.QueryRow(t.Context(), `select format('%s versions of %s documents, median %s and 95th %s characters, artifact_versions %s, document_search %s', count(*), count(distinct artifact_id),
		percentile_disc(0.5) within group (order by length(markdown)), percentile_disc(0.95) within group (order by length(markdown)),
		pg_size_pretty(pg_total_relation_size('public.artifact_versions')), pg_size_pretty(pg_total_relation_size('public.document_search'))) from public.artifact_versions where markdown is not null`).Scan(&sizes); err != nil {
		t.Fatal(err)
	}
	fmt.Println("ZZTEXTS " + sizes)
}

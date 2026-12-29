package api

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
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

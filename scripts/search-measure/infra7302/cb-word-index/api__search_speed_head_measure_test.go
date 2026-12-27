//go:build measure && speed && speedhead

package api

import (
	"context"
	"math"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// speedBackupEnv names the backup reference the meaning vector fill is started under, which its
// record requires of a database that held vectors before the fill's table.
const speedBackupEnv = "DISPATCH_SPEED_BACKUP_REF"

// speedSmokeEnv names the switch a seed Job's --smoke alone sets (seed/common.sh).
const speedSmokeEnv = "DISPATCH_BENCH_SMOKE"

// speedPrewarmPass bounds one prewarm pass, as RunMeaningVectorPrewarm bounds its own.
const speedPrewarmPass = meaningVectorPrewarmBound

// speedGraphBudget lets four graphs build at once, one on each of the PostgreSQL sidecar's CPUs,
// in its 16Gi beside 4GB of shared_buffers. A worker would take the graph's memory from the
// sidecar's 1Gi /dev/shm, so there is none.
var speedGraphBudget = store.GraphBuildBudget{MemoryBytes: 4 << 30, CPUs: 4}

// speedEmbedBound is how long the head's search waits for its query embedding.
const speedEmbedBound = searchEmbedBudget

// speedArmInput is input with what the head's arm gives its server: a residency where the vector
// arms run, as cmd/dispatch hands one with DISPATCH_MEANING_VECTOR_ARMS on, and second as the
// deployment of the second embedding call where the arm draws that call's delay on its own.
func speedArmInput(t *testing.T, arm string, input DepsInput, second embed.Embedder) DepsInput {
	t.Helper()
	switch arm {
	case speedArmHead:
		input.MeaningVectors = NewMeaningVectorResidency()
	case speedArmTwoDraws:
		input.MeaningVectors = NewMeaningVectorResidency()
		input.HedgeEmbedder = second
	case speedArmOff:
	default:
		t.Fatalf("the head's build measures the arms %s, %s and %s; %s is %q", speedArmHead, speedArmTwoDraws, speedArmOff, speedArmEnv, arm)
	}
	return input
}

func openSpeedSeed(t *testing.T) (context.Context, *store.Store) {
	t.Helper()
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	return context.Background(), benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
}

func speedCount(t *testing.T, ctx context.Context, database *store.Store, what, statement string, args ...any) int64 {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("count %s: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatalf("count %s: %v", what, err)
	}
	var count int64
	if err := tx.QueryRow(ctx, statement, args...).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", what, err)
	}
	t.Logf("%s: %d", what, count)
	return count
}

// TestSearchSpeedRunsTheFillsBothSearchesRead brings the restored seed to where a deployment that
// has run for a while serves from: the fill of the long items' word counts, without which both
// builds score them from their text, and no index that both builds have retired. Both builds take
// for granted that every item has its search_items row and that every vector of a searched item
// carries its project's key, so it fails on a seed that lacks either.
func TestSearchSpeedRunsTheFillsBothSearchesRead(t *testing.T) {
	ctx, database := openSpeedSeed(t)
	t.Log("PHASE rows both builds take for granted")
	for what, missing := range map[string]string{
		"issues with no search_items row":         `select count(*) from issues i where not exists (select from search_items s where s.kind = 'issue' and s.id = i.key)`,
		"comments with no search_items row":       `select count(*) from comments c where not exists (select from search_items s where s.kind = 'comment' and s.id = c.id::text)`,
		"vectors that lack their owner's project": `select count(*) from embeddings e where e.project_key is null and embeddings_owner_project_key(e.kind, e.id) is not null`,
	} {
		if speedCount(t, ctx, database, what, missing) != 0 {
			t.Errorf("the seed holds %s", what)
		}
	}
	t.Log("PHASE word counts of the long items")
	if _, err := database.ReopenStaleBM25CountsFill(ctx); err != nil {
		t.Fatalf("reopen the word counts of another fingerprint: %v", err)
	}
	counted, err := database.FillBM25CountsWhen(ctx, nil)
	if err != nil {
		t.Fatalf("fill the long items' word counts: %v", err)
	}
	t.Log("PHASE retired indexes")
	retired, err := database.RetireIndexes(ctx)
	if err != nil {
		t.Fatalf("drop the retired indexes: %v", err)
	}
	if done, err := database.BM25CountsFillDone(ctx); err != nil || !done {
		t.Errorf("the fill of the long items' word counts, which both builds' searches read, is not done: %v, %v", done, err)
	}
	t.Logf("counted %d long items, dropped the retired indexes %v", counted, retired)
}

// TestSearchSpeedFillsTheMeaningVectors runs the meaning vector fill over every row of embeddings,
// unpaced, and holds it to a copy of every vector of the seed's model that has a readable owner. It
// starts at the first row whatever the fill's record says: a record can read done with vectors
// missing, since a database with no vector yet records done as its table is made.
func TestSearchSpeedFillsTheMeaningVectors(t *testing.T) {
	ctx, database := openSpeedSeed(t)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' partitions: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update public.meaning_vectors_fill
		set kind = '', id = '', done = false, paused = false, backup_ref = $1 where singleton`, os.Getenv(speedBackupEnv)); err != nil {
		t.Fatalf("start the fill at the first row: %v", err)
	}
	t.Log("PHASE copy the vectors")
	var written int64
	for said := time.Now(); ; {
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatalf("fill meaning_vectors after %d rows: %v", written, err)
		}
		written += batch.Written
		if batch.Done {
			break
		}
		if time.Since(said) >= speedProgressEvery {
			said = time.Now()
			t.Logf("PROGRESS wrote %d copies", written)
		}
	}

	t.Log("PHASE hold the copies to the vectors")
	model := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv)).Subjects().EmbeddingModel
	const live = ` from public.embeddings e cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
		where e.model = $1 and e.embedding is not null
		  and e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')`
	vectors := speedCount(t, ctx, database, "vectors of "+model+" with a readable owner", `select count(*)`+live, model)
	missing := speedCount(t, ctx, database, "of them with no copy in their project's partition", `select count(*)`+live+`
		  and not exists (select from public.meaning_vectors v
		                   where v.project_key = o.project_key and v.kind = e.kind and v.id = e.id and v.model = e.model)`, model)
	stray := speedCount(t, ctx, database, "copies in the default partition, which has no graph", `select count(*) from public.meaning_vectors_default`)
	speedCount(t, ctx, database, "owner repairs queued", `select count(*) from public.meaning_vectors_owner_repairs`)

	documents, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", math.MaxInt32)
	if err != nil {
		t.Fatalf("count the documents owed windows: %v", err)
	}
	owed := len(documents)
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
		items, err := refs.ItemsOwedWindows(ctx, database.Pool, kind, "", math.MaxInt32)
		if err != nil {
			t.Fatalf("count the %ss owed windows: %v", kind, err)
		}
		owed += len(items)
	}
	t.Logf("the fill wrote %d copies; items owed windows: %d", written, owed)
	if vectors == 0 || missing != 0 || stray != 0 || owed != 0 {
		t.Errorf("the vector arms would not reach every vector: %d vectors, %d without a copy, %d in the default partition, %d items owed windows", vectors, missing, stray, owed)
	}
}

// TestSearchSpeedBuildsTheMeaningGraphs builds every graph the head's builder wants, and holds each
// project's partition to one valid graph of each kind.
func TestSearchSpeedBuildsTheMeaningGraphs(t *testing.T) {
	ctx, database := openSpeedSeed(t)
	t.Logf("PHASE build, budget %+v", speedGraphBudget)
	built, err := database.BuildMeaningVectorIndexes(ctx, speedGraphBudget)
	if err != nil {
		t.Fatalf("build the meaning graphs after %v: %v", built, err)
	}
	settled, err := database.MeaningVectorWorkSettled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	graphs, wanted := speedGraphs(t, ctx, database)
	t.Logf("built %d graphs; %d of the %d wanted are valid; the builder has no work left: %v", len(built), len(graphs), wanted, settled)
	if !settled || len(graphs) != wanted {
		t.Error("a graph the builder wants is missing or invalid")
	}
}

// speedGraphs is the valid meaning graphs and how many there are to be: one of each kind for each
// project.
func speedGraphs(t *testing.T, ctx context.Context, database *store.Store) ([]store.MeaningVectorIndex, int) {
	t.Helper()
	graphs, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, nil)
	if err != nil {
		t.Fatalf("read the meaning graphs: %v", err)
	}
	return graphs, int(speedCount(t, ctx, database, "projects", `select count(*) from public.projects`)) * len(store.MeaningGraphKinds)
}

// TestSearchSpeedWarmsTheMeaningGraphs reads every graph into shared buffers with the head's
// prewarm, and holds the database's record to every graph warm and to no slice that a search would
// leave out. On the full seed some slice must be walked, or the rounds would time exact reads
// alone; a smoke's slices are all small enough to be read exactly, and it says so.
func TestSearchSpeedWarmsTheMeaningGraphs(t *testing.T) {
	ctx, database := openSpeedSeed(t)
	if err := database.EnsureMeaningVectorPrewarm(ctx); err != nil {
		t.Fatalf("the graphs cannot be prewarmed: %v", err)
	}
	residency := NewMeaningVectorResidency()
	for pass := 1; ; pass++ {
		t.Logf("PHASE prewarm pass %d", pass)
		started := time.Now()
		residency.Prewarm(ctx, database, speedPrewarmPass)
		took := time.Since(started)
		graphs, wanted := speedGraphs(t, ctx, database)
		warm, blocks := 0, int64(0)
		for _, graph := range graphs {
			blocks += graph.Blocks
			if graph.Resident {
				warm++
			}
		}
		t.Logf("PROGRESS %d of %d graphs, %d MB, are recorded warm after a pass of %v", warm, wanted, blocks*8192>>20, took.Round(time.Millisecond))
		if warm == wanted {
			break
		}
		if took < speedPrewarmPass {
			t.Fatalf("a prewarm pass ended before its bound with %d of %d graphs recorded warm; the default logger's file says why", warm, wanted)
		}
	}
	reach, err := store.ReadMeaningReach(ctx, database.Pool, nil, store.MeaningGraphKinds)
	if err != nil {
		t.Fatalf("read how the arms reach the projects: %v", err)
	}
	walked := 0
	for _, kind := range store.MeaningGraphKinds {
		states, most := map[store.MeaningReachState]int{}, int64(0)
		for _, slice := range reach[kind.Key] {
			states[slice.State]++
			most = max(most, slice.Copies)
		}
		walked += states[store.MeaningReachWalked]
		t.Logf("%s slices: %d read exactly, %d walked, %d cold, %d without a graph; the largest holds %d copies, and one of up to %d is read exactly", kind.Key,
			states[store.MeaningReachExact], states[store.MeaningReachWalked], states[store.MeaningReachCold], states[store.MeaningReachMissing], most, kind.ExactBound)
		if states[store.MeaningReachCold]+states[store.MeaningReachMissing] != 0 {
			t.Errorf("a search would leave out %s slices", kind.Key)
		}
	}
	switch {
	case walked != 0:
	case os.Getenv(speedSmokeEnv) == "1":
		t.Log("smoke: the seed holds too few vectors for any slice to be walked, so the arms run and read every slice exactly")
	default:
		t.Error("no slice is large enough to be walked, so the rounds would time no graph")
	}
}

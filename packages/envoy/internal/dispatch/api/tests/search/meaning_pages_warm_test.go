//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pausedClock is a clock whose time passes in the sleeps alone, from midnight after the start of the database on. It calls pause at the start of each.
type pausedClock struct {
	*clocktest.Fake
	pause func()
}

func newPausedClock() *pausedClock {
	return &pausedClock{clocktest.New(time.Now().Add(24 * time.Hour).Truncate(24 * time.Hour)), func() {}}
}

func (c *pausedClock) Sleep(ctx context.Context, d time.Duration) error {
	c.pause()
	c.Advance(d)
	return ctx.Err()
}

// meaningPagesWorld is a world whose slices a search walks, with every graph recorded warm, and the blocks of each relation that a load under the scope rerank reads.
func meaningPagesWorld(t *testing.T, project string) (w *vectorArmWorld, searched, vectors map[string]int64) {
	t.Helper()
	w = newVectorArmWorldWith(t, project, testserver.TestServerOptions{MeaningVectorExactWindows: -1})
	graphs(t, w.database)
	searchkit.NewMeaningVectorResidency().Prewarm(testwait.Context(t), w.database, time.Minute)
	graphs, rows := prewarmScopeSet(t, w.database, searchkit.MeaningPrewarmGraphs)
	_, all := prewarmScopeSet(t, w.database, searchkit.MeaningPrewarmRerank)
	searched, vectors = maps.Clone(graphs), map[string]int64{}
	maps.Copy(searched, rows)
	for name, blocks := range all {
		if _, ok := rows[name]; !ok {
			vectors[name] = blocks
		}
	}
	for _, blocks := range []map[string]int64{searched, vectors} {
		maps.DeleteFunc(blocks, func(_ string, blocks int64) bool { return blocks == 0 })
		if len(blocks) == 0 {
			t.Fatalf("a load would read %v and the vectors %v, want pages of both", searched, vectors)
		}
	}
	return w, searched, vectors
}

// loaded empties the note of the pages read and answers how often each relation that holds a page was read whole, and which calls used another mode than read.
func loaded(t *testing.T, database *store.Store) (blocks map[string]int64, other int64) {
	t.Helper()
	blocks = map[string]int64{}
	rows, err := database.Pool.Query(testwait.Context(t), `delete from noted_reads.calls returning relation::regclass::text, blocks, mode`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, mode string
		var read int64
		if err := rows.Scan(&name, &read, &mode); err != nil {
			t.Fatal(err)
		}
		if blocks[name] += read; mode != "read" {
			other++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return blocks, other
}

// Every page of the graphs, the rows, the keys and the full vectors is read once in each period of 15 minutes, and once more after a start of the database in it, by one process of all, in pg_prewarm's mode read, which leaves shared buffers alone.
// A turn in the same period reads nothing, whichever process takes it. So where the machine has no room for the pages, a period costs one read of them from the disk, and no more.
// The load reads at most 80 MB in a second of its clock.
//
// A function of the same name that the search_path puts first stands in for PostgreSQL's time of the start.
//
// Negative control: a load without a period reads the pages at each turn, one that does not ask for the start reads nothing after it, and one without the rate ends at once.
func TestTheMeaningPagesAreReadOnceInEachPeriod(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	w, searched, vectors := meaningPagesWorld(t, "VPER")
	want := maps.Clone(searched)
	maps.Copy(want, vectors)
	noted := notedPageReads(t, w.database)
	c := newPausedClock()
	log := &logtest.Buffer{}
	turn := func(name string, want map[string]int64) {
		t.Helper()
		began := c.Now()
		read := searchkit.WarmMeaningPagesForTest(ctx, c, slog.New(slog.NewTextHandler(log, nil)), noted, searchkit.DefaultMeaningVectorPrewarm)
		blocks, other := loaded(t, noted)
		for relation, pages := range want {
			if blocks[relation] != pages {
				t.Errorf("%s read %d pages of %s, want %d", name, blocks[relation], relation, pages)
			}
		}
		if total := sumBlocks(blocks); read != total || other != 0 || len(want) == 0 && total != 0 {
			t.Errorf("%s answered %d pages and read %v, %d calls of them in another mode than read; want %v", name, read, blocks, other, want)
		}
		if took, least := c.Now().Sub(began), time.Duration(float64(read*8192)/searchkit.MeaningPagesWarmRateForTest*float64(time.Second)); took < least-time.Millisecond || took > least+time.Millisecond {
			t.Errorf("%s took %s for %d pages, want %s at %d bytes a second", name, took, read, least, searchkit.MeaningPagesWarmRateForTest)
		}
	}
	started := c.Now()
	turn("the first turn", want)
	turn("a second turn in the same period", nil)
	c.Set(started.Add(searchkit.MeaningPagesWarmPeriodForTest - time.Second))
	turn("the last turn of the period", nil)
	c.Set(started.Add(searchkit.MeaningPagesWarmPeriodForTest))
	turn("the first turn of the next period", want)
	restarted := c.Now().Add(time.Second)
	if _, err := noted.Pool.Exec(ctx, fmt.Sprintf(`create function noted_reads.pg_postmaster_start_time() returns timestamptz language sql as $$ select timestamptz '%s' $$`, restarted.Format(time.RFC3339Nano))); err != nil {
		t.Fatal(err)
	}
	noted.Pool.Reset()
	c.Set(restarted.Add(time.Minute))
	turn("a turn after a later start, before the graphs are recorded,", nil)
	searchkit.NewMeaningVectorResidency().Prewarm(ctx, noted, time.Minute)
	loaded(t, noted)
	turn("the first turn after a later start in the same period", want)
	turn("a second turn after that start", nil)
	if lines := strings.Count(log.String(), `complete=true left_out=""`); lines != 3 {
		t.Errorf("three loads wrote %d closing lines that leave nothing out, want 3:\n%s", lines, log)
	}
}

// The limit holds for all pages of one load together. The graphs, the rows and the keys come before the full vectors, so a limit that leaves no room for all of them cuts the vectors alone.
//
// Negative control: a load that gives each relation the whole limit reads every vector, and one that reads the vectors first leaves graphs out.
func TestALoadOfTheMeaningPagesKeepsToItsLimit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	w, searched, vectors := meaningPagesWorld(t, "VLMT")
	noted := notedPageReads(t, w.database)
	everything := searchkit.WarmMeaningPagesForTest(ctx, newPausedClock(), slog.Default(), noted, searchkit.DefaultMeaningVectorPrewarm)
	loaded(t, noted)
	if _, err := w.database.Pool.Exec(ctx, `truncate duty_passes`); err != nil {
		t.Fatal(err)
	}
	prewarm, log := searchkit.DefaultMeaningVectorPrewarm, &logtest.Buffer{}
	room := everything - 1
	prewarm.Room = room * 8192
	read := searchkit.WarmMeaningPagesForTest(ctx, newPausedClock(), slog.New(slog.NewTextHandler(log, nil)), noted, prewarm)
	blocks, _ := loaded(t, noted)
	if total := sumBlocks(blocks); read != room || total != room {
		t.Errorf("with room for %d pages the load answered %d and read %d: %v", room, read, total, blocks)
	}
	for relation, pages := range searched {
		if blocks[relation] != pages {
			t.Errorf("with room for all but one page the load read %d pages of %s, want all %d", blocks[relation], relation, pages)
		}
	}
	var cut int64
	for relation, pages := range vectors {
		cut += pages - blocks[relation]
	}
	if cut != 1 || !strings.Contains(log.String(), "complete=false") || !strings.Contains(log.String(), `left_out="vectors: 8192 of `) {
		t.Errorf("with room for all but one page the load left out %d pages of the vectors, want 1 and a closing line that names them:\n%s", cut, log)
	}
}

// While the pages are read again, a search walks the graphs as before, and no lock of the load stops a migration or the drop of an index: between two reads it holds none.
//
// Negative control: a load that removes the record of the graphs leaves the comment and the document out and marks the answer, and one in a single transaction keeps its locks on what it has read.
func TestALoadOfTheMeaningPagesStopsNoSearchAndNoMigration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	w, _, _ := meaningPagesWorld(t, "VRUN")
	partition := meaningVectorPartitionOf(t, w.database, "VRUN")
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VRUN"}}.Encode()
	c := newPausedClock()
	pauses := 0
	c.pause = func() {
		pauses++
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(ctx, `lock table meaning_vectors, embeddings, artifacts, comments in access exclusive mode nowait`); err != nil {
			t.Errorf("in pause %d of the load a migration finds the tables locked: %v", pauses, err)
		}
		if _, err := tx.Exec(ctx, `drop index `+store.MeaningGraphName(partition, "document")); err != nil {
			t.Errorf("in pause %d of the load the drop of a graph failed: %v", pauses, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		comments, documents, _, degraded := w.meaningMarked(t, target)
		if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) || degraded != "" {
			t.Errorf("in pause %d of the load a search answers the comments %v and the documents %v marked %q, want %s and %s unmarked", pauses, comments, documents, degraded, w.comment, w.document)
		}
	}
	if read := searchkit.WarmMeaningPagesForTest(ctx, c, slog.Default(), w.database, searchkit.DefaultMeaningVectorPrewarm); read == 0 || pauses == 0 {
		t.Errorf("the load read %d pages with %d pauses, want some of both", read, pauses)
	}
}

// A load whose process stops leaves its period to the next process, which reads every page.
//
// Negative control: a load that is recorded before it has read the pages leaves the next process nothing to read.
func TestALoadOfTheMeaningPagesCutShortIsLeftToTheNext(t *testing.T) {
	t.Parallel()
	w, searched, vectors := meaningPagesWorld(t, "VCUT")
	stopping, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	c := newPausedClock()
	c.pause = stop
	all := sumBlocks(searched, vectors)
	if read := searchkit.WarmMeaningPagesForTest(stopping, c, slog.Default(), w.database, searchkit.DefaultMeaningVectorPrewarm); read == 0 || read >= all {
		t.Fatalf("the load that was stopped in its first pause read %d pages, want some of %d", read, all)
	}
	next := newPausedClock()
	if read := testwait.Until(t, "the next load to run once the stopped one has freed the lease", func() (int64, bool) {
		read := searchkit.WarmMeaningPagesForTest(testwait.Context(t), next, slog.Default(), w.database, searchkit.DefaultMeaningVectorPrewarm)
		return read, read > 0
	}); read < all {
		t.Errorf("the load after the one that was stopped read %d pages, want all %d", read, all)
	}
}

// As long as a graph is not recorded warm, as after a start of the database, no load begins: the pass that records the graphs has the disk to itself.
//
// Negative control: a load that does not ask for the record begins at once.
func TestTheMeaningPagesWaitUntilTheGraphsAreRecorded(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	w, _, _ := meaningPagesWorld(t, "VWAI")
	if _, err := w.database.Pool.Exec(ctx, `delete from meaning_vectors_residency where graph_oid = $1::regclass`, store.MeaningGraphName(meaningVectorPartitionOf(t, w.database, "VWAI"), "comment")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{false, true} {
		if read := searchkit.WarmMeaningPagesForTest(ctx, newPausedClock(), slog.Default(), w.database, searchkit.DefaultMeaningVectorPrewarm); read > 0 != want {
			t.Errorf("with every graph recorded %t the turn read %d pages", want, read)
		}
		searchkit.NewMeaningVectorResidency().Prewarm(ctx, w.database, time.Minute)
	}
}

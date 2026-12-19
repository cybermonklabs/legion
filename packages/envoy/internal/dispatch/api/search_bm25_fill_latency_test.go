package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The search items worker keeps its latency while the BM25 counts fill runs: INFRA-7142's RT2,
// each write of an item's text or name, and each deletion, in search_items within 2 s at p95, also
// while a fill runs. The BM25 counts fill (store.FillBM25CountsWhen) takes the worker's lock
// (lockSearchItemsQuery) for each of its batches, so a worker batch waits behind a whole fill
// batch. The fill sizes its batches to hold that lock for SearchItemsFillBatchTarget, but a batch
// of one 1 MiB text holds it for as long as counting that text takes, about 0.5 s at production's
// rate; and the count triggers count each long text the worker writes inside the worker's own
// batch.
//
// With the real worker loop running, it seeds 6,000 comment rows straight into search_items,
// about 185 MiB of made-up words, with no counts, so the fill owes every one. Their sizes hold
// production's long texts' mix and tail (fillLatencySeedMix): 30 are 1 MiB. It measures twice:
// first at the rate this machine counts these words, then at production's counting rate, 0.52 ms
// a KB (cmd/dispatch/README.md), with search_items_bm25_terms_of, which the fill's batches and the
// count triggers both call, made to take at least that long (padFillLatencyCounting). These words
// count faster than production's text: 1 MiB of them counted in 0.11 s on a loaded dev box, where
// production counts 1 MiB in about 0.55 s; and the time a count takes is time the fill's batch, or
// the worker's own, holds the lock.
//
// Each measurement restarts the fill's record and makes the same writes in two phases: a baseline
// of three rounds with no fill running, then rounds while the fill runs, from its start until it
// finishes. A round is followWritesWithinTheLatency's run of 210 writes, an insert, a change of
// text and a deletion of 70 items, the five kinds in turn, each write timed from its commit to the
// first read of the table every 10 ms that shows it. In each round 14 comments and documents carry
// a body of 8 KiB to 1 MiB in their insert and their change, 28 of the 210 writes, so the worker's
// batch counts them too (fillLatencyWriteSize). Every write made must be shown; each phase must
// hold at least 40 writes, as INFRA-7142's check of RT2 requires, or the test fails as UNKNOWN; and
// in each phase the 95th percentile, nearest rank, is at most 2 s. The fill phase counts only the
// writes committed before the fill finished. It logs each phase's p50, p95, max and count, the
// long-text writes' own p95, the fill's rows, batches and duration, the seeded bytes, how long
// counting one seeded 1 MiB text takes at each rate, and every line the code logged.
//
// Control: the same writes beside the same fill, each of whose batches holds the lock 5 s more (a
// trigger on the fill's record, search_items_bm25_terms_fill, that sleeps when the batch moves the
// cursor, inside the batch's transaction), must fail the bound (explaintest.RequireControlFails).
//
// It runs only with DISPATCH_BM25_WRITE_MEASURE=1: seeding and filling 185 MiB twice takes minutes,
// and its bound is 2 s of wall clock, which a shared, loaded machine's latencies measure the
// machine against. INFRA-8556 runs it as a build Job on a machine of its own.
func TestTheSearchWorkerKeepsItsLatencyWhileTheBM25CountsFillRuns(t *testing.T) {
	// Not parallel: the bound is wall clock, which a parallel test's load would be in, and it swaps
	// the default logger (logtest.SetDefault) to read the fill's lines.
	if os.Getenv("DISPATCH_BM25_WRITE_MEASURE") != "1" {
		t.Skip("set DISPATCH_BM25_WRITE_MEASURE=1 to measure the search items worker's latency while the BM25 counts fill runs")
	}
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	startSearchItemsWorker(t, database)
	prose := newFillLatencyProse()

	seeded := seedFillLatencyItems(t, database, prose)
	t.Logf("seeded %d items, %d bytes (%.1f MiB), %d of them 1 MiB",
		seeded.items, seeded.bytes, float64(seeded.bytes)/(1<<20), len(seeded.mib))
	t.Logf("at this machine's counting rate, counting one seeded 1 MiB text (search_items_bm25_terms_of) took %v, the median of three",
		fillLatencyCountingTime(t, database, seeded.mib[0]))
	measureFillLatency(t, database, recorder, prose, seeded, "at this machine's counting rate", 0)

	padFillLatencyCounting(t, database)
	t.Logf("at production's counting rate, %v ms a KB, counting one seeded 1 MiB text took %v, the median of three",
		fillLatencyProductionMsPerKB, fillLatencyCountingTime(t, database, seeded.mib[0]))
	measureFillLatency(t, database, recorder, prose, seeded, "at production's counting rate", fillLatencyProductionRound)

	// The control: the same fill again, each of its batches holding the lock fillLatencyControlHold
	// past its own work.
	if owed := restartFillLatencyFill(t, database); owed != seeded.items {
		t.Fatalf("the control's fill owes counts for %d of the %d seeded items, want every one", owed, seeded.items)
	}
	searchItemsCommit(t, database, "hold each batch of the fill", []searchItemsStatement{
		searchItemsSQL(fmt.Sprintf(`create function fill_latency_control_hold() returns trigger language plpgsql as $$
			begin perform pg_sleep(%g); return new; end $$`, fillLatencyControlHold.Seconds())),
		searchItemsSQL(`create trigger fill_latency_control_hold before update on search_items_bm25_terms_fill
			for each row execute function fill_latency_control_hold()`),
	})
	logged := len(recorder.Records())
	control := startFillLatencyFill(t, database)
	controlWrites := followFillLatencyPhase(t, database, prose, fillLatencyControlRound, 2, control.running)
	control.cancel()
	testwait.Receive(t, "the control's fill to stop", control.done)
	controlDuring, _ := control.split(controlWrites)
	t.Logf("the control's fill wrote %d rows before the test stopped it (%v)", control.written, control.err)
	logFillLatencyRecords(t, recorder, logged)
	if len(controlDuring) < fillLatencyFewest {
		t.Fatalf("the control made %d writes while its fill ran, fewer than %d, so it cannot show the bound failing",
			len(controlDuring), fillLatencyFewest)
	}
	controlSummary := summarizeFillLatency(controlDuring)
	logFillLatency(t, fmt.Sprintf("the control, each fill batch holding the lock %v more", fillLatencyControlHold), controlSummary)
	plan, err := json.Marshal(map[string]any{
		"hold": fillLatencyControlHold.String(), "writes": controlSummary.writes,
		"p50": controlSummary.p50.String(), "p95": controlSummary.p95.String(), "max": controlSummary.max.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	explaintest.RequireControlFails(t,
		fmt.Sprintf("the writes beside a fill whose every batch holds the search items lock %v more", fillLatencyControlHold),
		"the control", "a fill that holds the worker's batches past the bound from one that does not", plan,
		func(tb testing.TB) { holdFillLatencyBound(tb, "beside the control's fill", controlSummary) })
}

// measureFillLatency makes one measurement, at the counting rate rate names: it restarts the
// fill's record, makes the baseline's three rounds of writes, numbered from first, with no fill
// running, then rounds while the fill runs until it finishes, and holds each phase to
// fillLatencyFewest writes and to fillLatencyBound.
func measureFillLatency(t *testing.T, database *store.Store, recorder *logtest.Recorder, prose *fillLatencyProse, seeded fillLatencySeeded, rate string, first int) {
	t.Helper()
	if owed := restartFillLatencyFill(t, database); owed != seeded.items {
		t.Fatalf("%s, the fill owes counts for %d of the %d seeded items, want every one", rate, owed, seeded.items)
	}
	baseline := followFillLatencyPhase(t, database, prose, first, 3, func() bool { return true })
	requireFillLatencyWrites(t, fmt.Sprintf("%s, the baseline, with no fill running,", rate), len(baseline))
	baselineSummary := summarizeFillLatency(baseline)
	logFillLatency(t, rate+", the baseline, with no fill running", baselineSummary)

	logged := len(recorder.Records())
	fill := startFillLatencyFill(t, database)
	writes := followFillLatencyPhase(t, database, prose, first+3, fillLatencyMostRounds, fill.running)
	testwait.Receive(t, "the BM25 counts fill to finish", fill.done)
	if fill.err != nil {
		t.Fatalf("%s, the BM25 counts fill failed after writing %d rows: %v", rate, fill.written, fill.err)
	}
	during, after := fill.split(writes)
	t.Logf("%s, the fill wrote %d rows in %v; %d writes were committed while it ran, and %d after it finished, which no phase counts",
		rate, fill.written, fill.finished.Sub(fill.started).Round(time.Millisecond), len(during), len(after))
	logFillLatencyRecords(t, recorder, logged)
	if owed := fillLatencyOwed(t, database); owed != 0 {
		t.Errorf("%s, the finished fill left %d seeded items without counts, want none", rate, owed)
	}
	requireFillLatencyWrites(t, fmt.Sprintf("%s, the writes made while the fill ran", rate), len(during))
	duringSummary := summarizeFillLatency(during)
	logFillLatency(t, rate+", while the BM25 counts fill runs", duringSummary)

	holdFillLatencyBound(t, rate+", with no fill running", baselineSummary)
	holdFillLatencyBound(t, rate+", while the BM25 counts fill runs", duringSummary)
	t.Logf("%s: p95 %v over %d writes while the fill ran, %v over %d with no fill running; the bound is %v",
		rate, duringSummary.p95.Round(time.Millisecond), duringSummary.writes,
		baselineSummary.p95.Round(time.Millisecond), baselineSummary.writes, fillLatencyBound)
}

// fillLatencyProductionMsPerKB is production's counting rate: 0.52 ms a KB (1,000 bytes) for the
// whole counting statement over a sample of 1,500 of its long texts, 53.0 MB in 27.6 s
// (cmd/dispatch/README.md, dispatch://INFRA-8556/artifact/infra8556-sizing-production-txt).
const fillLatencyProductionMsPerKB = 0.52

// padFillLatencyCounting makes search_items_bm25_terms_of take at least fillLatencyProductionMsPerKB
// a KB of its text: the migration's function, renamed, counts the text, and a function of the old
// name answers its counts once pg_sleep has made up the rest of that time. The fill's batches and
// the count triggers name the function at each call, so both then count at production's rate; the
// rename invalidates every plan that held the old function, so no session keeps calling it unpadded.
func padFillLatencyCounting(t *testing.T, database *store.Store) {
	t.Helper()
	searchItemsCommit(t, database, "count at production's rate", []searchItemsStatement{
		searchItemsSQL(`alter function public.search_items_bm25_terms_of(text) rename to search_items_bm25_terms_of_unpadded`),
		searchItemsSQL(fmt.Sprintf(`create function public.search_items_bm25_terms_of(t text, out lexemes text[], out counts int[], out length int)
			language plpgsql stable parallel safe set search_path = pg_catalog as $$
			declare
			  started timestamptz := clock_timestamp();
			  owed float8;
			begin
			  select c.lexemes, c.counts, c.length into lexemes, counts, length from public.search_items_bm25_terms_of_unpadded(t) c;
			  owed := octet_length(t) * %g / 1e6 - extract(epoch from clock_timestamp() - started);
			  if owed > 0 then
			    perform pg_sleep(owed);
			  end if;
			end $$`, fillLatencyProductionMsPerKB)),
	})
}

// fillLatencyBound is the latency each phase is held to: INFRA-7142's RT2, 2 s from a write's
// commit to search_items at the 95th percentile, nearest rank.
const fillLatencyBound = 2 * time.Second

// fillLatencyFewest is the fewest writes a phase must hold for its p95 to say anything, as
// INFRA-7142's check of RT2 requires.
const fillLatencyFewest = 40

// fillLatencyItems is the items of one round of writes, as followWritesWithinTheLatency's run.
const fillLatencyItems = 70

// fillLatencyMostRounds is the most rounds of writes made while the fill runs: a guard against a
// fill that never finishes, which the seeded size leaves far off (a round takes seconds, and the
// fill minutes). Once it is reached the test makes no more writes and waits for the fill.
const fillLatencyMostRounds = 400

// fillLatencyProductionRound is the first round number of the measurement at production's
// counting rate, and fillLatencyControlRound the control's: each past every round the
// measurements before it can reach (3 + fillLatencyMostRounds), so no item shares a key with one
// before it.
const (
	fillLatencyProductionRound = 500
	fillLatencyControlRound    = 1000
)

// fillLatencyControlHold is how much longer the control's fill holds the lock in each batch.
const fillLatencyControlHold = 5 * time.Second

// fillLatencySeedMix is the sizes of each thousand seeded items. Their mean, 31.5 KiB, is
// production's long texts' (4,679,862,475 bytes over 145,483, 31.4 KiB); 21 in a thousand are
// over 262,144 bytes, as 3,049 of production's are (2.1%); and 5 are 1 MiB, production's largest
// being 1,048,627 bytes (dispatch://INFRA-8556/artifact/infra8556-sizing-production-txt).
var fillLatencySeedMix = [...]struct{ size, count int }{
	{5 << 10, 400}, {10 << 10, 250}, {20 << 10, 150}, {40 << 10, 100}, {80 << 10, 50},
	{160 << 10, 29}, {320 << 10, 10}, {512 << 10, 6}, {1 << 20, 5},
}

// fillLatencySeedThousands is how many thousands of items are seeded: about 185 MiB, which at
// production's counting rate, 0.47 to 0.52 ms a KB, is about 95 s of the fill's own work, and
// about twice that with the rest it takes after each batch.
const fillLatencySeedThousands = 6

// fillLatencyWriteSizes is the body sizes of a round's 14 long items, turned by one place each
// round (fillLatencyWriteSize). The first place is the round's tail, fillLatencyTails; the rest
// lean to the short end, as production's long texts do.
var fillLatencyWriteSizes = [14]int{
	0, 8 << 10, 8 << 10, 12 << 10, 16 << 10, 8 << 10, 24 << 10,
	8 << 10, 32 << 10, 12 << 10, 64 << 10, 8 << 10, 16 << 10, 128 << 10,
}

// fillLatencyTails is the size of each round's largest body, in turn: every round holds one of
// 256 KiB or more, and every third round one of 1 MiB.
var fillLatencyTails = [3]int{1 << 20, 256 << 10, 512 << 10}

// fillLatencyWriteSize is the body size of the round's item i where it carries long text: the
// comments at i%10 == 2 and the documents at i%10 == 6, 14 of the 70. Their insert and their change
// carry it, 28 of the round's 210 writes (13%; 13.7% of production's items are long).
func fillLatencyWriteSize(round, i int) (int, bool) {
	var k int
	switch i % 10 {
	case 2:
		k = i / 10 * 2
	case 6:
		k = i/10*2 + 1
	default:
		return 0, false
	}
	slot := (k + round) % len(fillLatencyWriteSizes)
	if slot == 0 {
		return fillLatencyTails[round%len(fillLatencyTails)], true
	}
	return fillLatencyWriteSizes[slot], true
}

// fillLatencyProse makes text of made-up words, the seeded items' and the long writes' bodies.
type fillLatencyProse struct {
	random *rand.Rand
	zipf   *rand.Zipf
	words  []string
}

// newFillLatencyProse is a vocabulary of 50,000 made-up words of letters alone, so the english
// configuration's parser reads each as a word and its stemmer reads it, as they read prose, drawn
// with Zipf's law, as the words of prose are.
func newFillLatencyProse() *fillLatencyProse {
	random := rand.New(rand.NewPCG(8556, 7142))
	onsets := []string{"b", "c", "d", "f", "g", "h", "j", "k", "l", "m", "n", "p", "r", "s", "t", "v", "w", "br", "ch", "cl", "gr", "pl", "sh", "st", "tr"}
	vowels := []string{"a", "e", "i", "o", "u", "ai", "ea", "io", "ou"}
	codas := []string{"", "", "l", "m", "n", "r", "s", "t", "nd", "rk", "st"}
	suffixes := []string{"", "", "", "s", "ed", "er", "ing", "ly", "ment", "ness", "tion", "able", "ies"}
	words := make([]string, 50000)
	for i := range words {
		var word strings.Builder
		for range 1 + random.IntN(4) {
			word.WriteString(onsets[random.IntN(len(onsets))])
			word.WriteString(vowels[random.IntN(len(vowels))])
			word.WriteString(codas[random.IntN(len(codas))])
		}
		word.WriteString(suffixes[random.IntN(len(suffixes))])
		words[i] = word.String()
	}
	return &fillLatencyProse{random: random, zipf: rand.NewZipf(random, 1.1, 2, uint64(len(words)-1)), words: words}
}

// text is size bytes of sentences of 6 to 18 words, a paragraph every five sentences, padded with
// spaces after the last word that fits.
func (p *fillLatencyProse) text(size int) string {
	var text strings.Builder
	text.Grow(size)
	for sentence := 0; ; sentence++ {
		n := 6 + p.random.IntN(13)
		for w := range n {
			word, end := p.words[p.zipf.Uint64()], " "
			if w == n-1 {
				end = ". "
				if sentence%5 == 4 {
					end = ".\n\n"
				}
			}
			if text.Len()+len(word)+len(end) > size {
				text.WriteString(strings.Repeat(" ", size-text.Len()))
				return text.String()
			}
			text.WriteString(word)
			text.WriteString(end)
		}
	}
}

// fillLatencySeeded is what seedFillLatencyItems seeded: how many items, their bytes, and the ids
// of those of 1 MiB.
type fillLatencySeeded struct {
	items int
	bytes int64
	mib   []string
}

// seedFillLatencyItems inserts fillLatencySeedThousands thousand comment rows straight into
// search_items, as insertBM25Comment does, each thousand of fillLatencySeedMix's sizes in a shuffled
// order, so the long ones are spread through the fill's key order. The inserts run with
// session_replication_role = replica, which fires no count trigger: the counts are the fill's to
// write, and counting them here would only double the seeding. Then it vacuums and analyzes the
// table, as production's settled table is.
func seedFillLatencyItems(t *testing.T, database *store.Store, prose *fillLatencyProse) fillLatencySeeded {
	t.Helper()
	ctx := context.Background()
	var seeded fillLatencySeeded
	var ids, texts []string
	held := 0
	flush := func() {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
				select 'comment', s.id, now(), 'comment', s.id, s.text, ''::tsvector from unnest($1::text[], $2::text[]) s (id, text)`,
				ids, texts)
			return err
		}); err != nil {
			t.Fatalf("seed %d search items: %v", len(ids), err)
		}
		ids, texts, held = ids[:0], texts[:0], 0
	}
	for thousand := range fillLatencySeedThousands {
		var sizes []int
		for _, class := range fillLatencySeedMix {
			for range class.count {
				sizes = append(sizes, class.size)
			}
		}
		prose.random.Shuffle(len(sizes), func(a, b int) { sizes[a], sizes[b] = sizes[b], sizes[a] })
		for i, size := range sizes {
			id := fmt.Sprintf("seed-%d-%03d", thousand, i)
			ids, texts = append(ids, id), append(texts, prose.text(size))
			held += size
			seeded.items++
			seeded.bytes += int64(size)
			if size == 1<<20 {
				seeded.mib = append(seeded.mib, id)
			}
			if held >= 8<<20 {
				flush()
			}
		}
	}
	if len(ids) > 0 {
		flush()
	}
	if _, err := database.Pool.Exec(ctx, `vacuum (analyze) search_items, search_items_bm25_terms`); err != nil {
		t.Fatalf("vacuum and analyze the seeded table: %v", err)
	}
	return seeded
}

// restartFillLatencyFill deletes the seeded items' counts and sets the fill's record back to its
// first key and not done, as restartBM25CountsFill does, and answers how many seeded items the fill
// then owes counts for.
func restartFillLatencyFill(t *testing.T, database *store.Store) int {
	t.Helper()
	searchItemsCommit(t, database, "restart the BM25 counts fill", []searchItemsStatement{
		searchItemsSQL(`delete from search_items_bm25_terms where kind = 'comment' and id like 'seed-%'`),
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = false, completed_at = null`),
	})
	return fillLatencyOwed(t, database)
}

// fillLatencyOwed is how many seeded items have long text and no counts.
func fillLatencyOwed(t *testing.T, database *store.Store) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from search_items s
		where s.kind = 'comment' and s.id like 'seed-%' and octet_length(s.text) > search_items_bm25_min_bytes()
		  and not exists (select from search_items_bm25_terms c where (c.kind, c.id) = (s.kind, s.id))`).Scan(&owed); err != nil {
		t.Fatalf("count the seeded items without counts: %v", err)
	}
	return owed
}

// fillLatencyCountingTime is how long counting the seeded item id's text takes, as the fill's batch
// counts it (search_items_bm25_terms_of): the median of three.
func fillLatencyCountingTime(t *testing.T, database *store.Store, id string) time.Duration {
	t.Helper()
	times := make([]time.Duration, 0, 3)
	for range 3 {
		started := time.Now()
		var length int
		if err := database.Pool.QueryRow(context.Background(), `select t.length from search_items s
			cross join lateral search_items_bm25_terms_of(s.text) t where s.kind = 'comment' and s.id = $1`, id).Scan(&length); err != nil {
			t.Fatalf("count the text of %s: %v", id, err)
		}
		times = append(times, time.Since(started))
	}
	slices.Sort(times)
	return times[1]
}

// fillLatencyFill is one pass of the BM25 counts fill, run in a goroutine of its own. finished,
// written and err are read once done is closed.
type fillLatencyFill struct {
	started, finished time.Time
	written           int64
	err               error
	done              chan struct{}
	cancel            context.CancelFunc
}

// startFillLatencyFill starts the fill's pass with no pause, as a boot whose process is not busy
// makes it, and stops it when the test ends.
func startFillLatencyFill(t *testing.T, database *store.Store) *fillLatencyFill {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	fill := &fillLatencyFill{started: time.Now(), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(fill.done)
		fill.written, fill.err = database.FillBM25CountsWhen(ctx, nil)
		fill.finished = time.Now()
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-fill.done
	})
	return fill
}

// running is whether the fill's pass has not returned.
func (f *fillLatencyFill) running() bool {
	select {
	case <-f.done:
		return false
	default:
		return true
	}
}

// split is the writes committed while the fill ran, from its start until it returned, and those
// committed after; it is called once the fill has returned.
func (f *fillLatencyFill) split(writes []fillLatencyWrite) (during, after []fillLatencyWrite) {
	for _, write := range writes {
		switch {
		case write.committed.Before(f.started):
		case write.committed.Before(f.finished):
			during = append(during, write)
		default:
			after = append(after, write)
		}
	}
	return during, after
}

// fillLatencyItem is one item of a round of writes, and whether its insert and change carry long
// text.
type fillLatencyItem struct {
	searchItemsLatencyItem
	long bool
}

// fillLatencyRoundItems is the round's items, as searchItemsLatencyItems makes them: the five kinds
// in turn, each insert and change leaving a word of its own near the start of the item's text, with
// a body of fillLatencyWriteSize's size after it where the item carries long text. Issue numbers,
// slugs and words carry the round, so no two rounds share an item.
func fillLatencyRoundItems(round int, prose *fillLatencyProse) []fillLatencyItem {
	items := make([]fillLatencyItem, 0, fillLatencyItems)
	for i := range fillLatencyItems {
		item := fillLatencyItem{searchItemsLatencyItem: searchItemsLatencyItem{
			inserted: fmt.Sprintf("r%dinserted%03d", round, i), changed: fmt.Sprintf("r%dchanged%03d", round, i)}}
		size, long := fillLatencyWriteSize(round, i)
		item.long = long
		body := func(words string) string {
			if !long {
				return words
			}
			return words + " " + prose.text(size-len(words)-1)
		}
		switch i % 5 {
		case 0:
			number := 100000 + 100*round + i
			item.key = searchItemKey{"issue", fmt.Sprintf("SRCH-%d", number)}
			item.insert = []searchItemsStatement{insertSearchIssue(item.key.id, number, "Issue "+item.inserted)}
			item.change = []searchItemsStatement{searchItemsSQL(`update issues set title = $2 where key = $1`, item.key.id, "Issue "+item.changed)}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from issues where key = $1`, item.key.id)}
		case 1:
			item.key = searchItemKey{"document", uuid.NewString()}
			slug := fmt.Sprintf("fill-latency-%d-%03d", round, i)
			item.insert = insertSearchDocument(item.key.id, "", slug, slug+".md", body("Notes, "+item.inserted+"."))
			item.change = []searchItemsStatement{insertSearchVersion(item.key.id, 2, body("Notes, "+item.changed+"."))}
			item.deletion = deleteSearchDocument(item.key.id)
		case 2:
			item.key = searchItemKey{"comment", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchComment(item.key.id, body("A comment, "+item.inserted+"."))}
			item.change = []searchItemsStatement{searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, item.key.id, body("A comment, "+item.changed+"."))}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from comments where id = $1`, item.key.id)}
		case 3:
			item.key = searchItemKey{"ask", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchAsk(item.key.id, "An ask, "+item.inserted+"?")}
			item.change = []searchItemsStatement{settleSearchAsk(item.key.id, "An answer, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from asks where id = $1`, item.key.id)}
		case 4:
			item.key = searchItemKey{"message", uuid.NewString()}
			item.insert = []searchItemsStatement{insertSearchMessage(item.key.id, "A message, "+item.inserted+".")}
			item.change = []searchItemsStatement{searchItemsSQL(`update messages set body = $2, edited_at = now() where id = $1`, item.key.id, "A message, "+item.changed+".")}
			item.deletion = []searchItemsStatement{searchItemsSQL(`delete from messages where id = $1`, item.key.id)}
		}
		items = append(items, item)
	}
	return items
}

// fillLatencyWrite is one timed write: when it committed, how long until a read of the table showed
// it, and whether it carried long text.
type fillLatencyWrite struct {
	committed time.Time
	latency   time.Duration
	long      bool
}

// followFillLatencyPhase makes up to rounds rounds of writes, numbered from first, while issue
// says so (followFillLatencyRound), and answers every write it made.
func followFillLatencyPhase(t *testing.T, database *store.Store, prose *fillLatencyProse, first, rounds int, issue func() bool) []fillLatencyWrite {
	t.Helper()
	var writes []fillLatencyWrite
	for round := first; round < first+rounds; round++ {
		made, stopped := followFillLatencyRound(t, database, fillLatencyRoundItems(round, prose), issue)
		writes = append(writes, made...)
		if stopped {
			break
		}
	}
	return writes
}

// followFillLatencyRound makes one round of writes as followWritesWithinTheLatency makes its run:
// every item's insert, then every item's change, then every item's deletion, one write after
// another with a read of the table every 10 ms between them, each write timed from its commit to
// the first read that shows it. Before each write it asks issue, and once issue says no it makes no
// more and answers stopped; it waits for every write it made, and a write the table has not shown
// once the moment every testwait wait gives up has passed fails the test. The read takes the first
// 1,024 characters of each text (fillLatencyStored).
func followFillLatencyRound(t *testing.T, database *store.Store, items []fillLatencyItem, issue func() bool) (writes []fillLatencyWrite, stopped bool) {
	t.Helper()
	const poll = 10 * time.Millisecond
	giveUpAt, bounded := testwait.GiveUpAt(t)
	kinds, ids := make([]string, 0, len(items)), make([]string, 0, len(items))
	for _, item := range items {
		kinds, ids = append(kinds, item.key.kind), append(ids, item.key.id)
	}
	type pending struct {
		item      fillLatencyItem
		committed time.Time
	}
	made := 0
	for _, stage := range []struct {
		name  string
		long  bool
		write func(fillLatencyItem) []searchItemsStatement
		shows func(item fillLatencyItem, start string, held bool) bool
	}{
		{"insert", true, func(item fillLatencyItem) []searchItemsStatement { return item.insert },
			func(item fillLatencyItem, start string, held bool) bool {
				return held && strings.Contains(start, item.inserted)
			}},
		{"change", true, func(item fillLatencyItem) []searchItemsStatement { return item.change },
			func(item fillLatencyItem, start string, held bool) bool {
				return held && strings.Contains(start, item.changed)
			}},
		{"deletion", false, func(item fillLatencyItem) []searchItemsStatement { return item.deletion },
			func(_ fillLatencyItem, _ string, held bool) bool { return !held }},
	} {
		var waiting []pending
		for next := 0; (next < len(items) && !stopped) || len(waiting) > 0; {
			if next < len(items) && !stopped {
				if issue() {
					item := items[next]
					next++
					searchItemsCommit(t, database, fmt.Sprintf("the %s of %s %s", stage.name, item.key.kind, item.key.id), stage.write(item))
					waiting = append(waiting, pending{item: item, committed: time.Now()})
					made++
				} else {
					stopped = true
				}
			}
			time.Sleep(poll)
			stored := fillLatencyStored(t, database, kinds, ids)
			read := time.Now()
			kept := waiting[:0]
			for _, write := range waiting {
				start, held := stored[write.item.key]
				switch {
				case stage.shows(write.item, start, held):
					writes = append(writes, fillLatencyWrite{committed: write.committed, latency: read.Sub(write.committed), long: stage.long && write.item.long})
				case bounded && read.After(giveUpAt):
					t.Fatalf("the %s of %s %s is not in search_items %v after its commit, and the test binary's deadline is near",
						stage.name, write.item.key.kind, write.item.key.id, read.Sub(write.committed).Round(time.Millisecond))
				default:
					kept = append(kept, write)
				}
			}
			waiting = kept
		}
		if stopped {
			break
		}
	}
	if len(writes) != made {
		t.Fatalf("timed %d writes of the %d made", len(writes), made)
	}
	return writes, stopped
}

// fillLatencyStored is the first 1,024 characters of the text of each item search_items holds
// among those keyed by kinds and ids: enough for the word each write leaves near its text's start,
// where reading whole texts of up to 1 MiB every 10 ms would load the server it measures.
func fillLatencyStored(t *testing.T, database *store.Store, kinds, ids []string) map[searchItemKey]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select s.kind, s.id, left(s.text, 1024) from search_items s
		join unnest($1::text[], $2::text[]) k (kind, id) on (s.kind, s.id) = (k.kind, k.id)`, kinds, ids)
	if err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	defer rows.Close()
	stored := map[searchItemKey]string{}
	for rows.Next() {
		var key searchItemKey
		var start string
		if err := rows.Scan(&key.kind, &key.id, &start); err != nil {
			t.Fatalf("read a row of search_items: %v", err)
		}
		stored[key] = start
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read search_items: %v", err)
	}
	return stored
}

// fillLatencySummary is a phase's latencies: its writes, their p50, p95 and max, and its long-text
// writes and their own p95 (zero where it has none).
type fillLatencySummary struct {
	writes, long        int
	p50, p95, max, lp95 time.Duration
}

// summarizeFillLatency is the summary of writes, each percentile the nearest rank.
func summarizeFillLatency(writes []fillLatencyWrite) fillLatencySummary {
	rank := func(sorted []time.Duration, p float64) time.Duration {
		if len(sorted) == 0 {
			return 0
		}
		return sorted[int(math.Ceil(p*float64(len(sorted))))-1]
	}
	var all, long []time.Duration
	for _, write := range writes {
		all = append(all, write.latency)
		if write.long {
			long = append(long, write.latency)
		}
	}
	slices.Sort(all)
	slices.Sort(long)
	summary := fillLatencySummary{writes: len(all), long: len(long), p50: rank(all, 0.50), p95: rank(all, 0.95), lp95: rank(long, 0.95)}
	if len(all) > 0 {
		summary.max = all[len(all)-1]
	}
	return summary
}

// logFillLatency logs a phase's summary.
func logFillLatency(t *testing.T, phase string, summary fillLatencySummary) {
	t.Helper()
	t.Logf("%s: %d writes from commit to search_items: p50 %v, p95 %v, max %v; %d of them long-text writes, p95 %v",
		phase, summary.writes, summary.p50.Round(time.Millisecond), summary.p95.Round(time.Millisecond),
		summary.max.Round(time.Millisecond), summary.long, summary.lp95.Round(time.Millisecond))
}

// requireFillLatencyWrites ends the test as UNKNOWN where a phase holds fewer writes than
// fillLatencyFewest: its p95 says nothing either way.
func requireFillLatencyWrites(t *testing.T, phase string, writes int) {
	t.Helper()
	if writes < fillLatencyFewest {
		t.Fatalf("UNKNOWN: %s holds %d writes, fewer than the %d INFRA-7142's check of RT2 requires, so its p95 says nothing",
			phase, writes, fillLatencyFewest)
	}
}

// holdFillLatencyBound holds a phase's p95 to fillLatencyBound.
func holdFillLatencyBound(tb testing.TB, phase string, summary fillLatencySummary) {
	tb.Helper()
	if summary.p95 > fillLatencyBound {
		tb.Errorf("the 95th percentile of a write's way to search_items %s is %v over %d writes, past the bound of %v",
			phase, summary.p95.Round(time.Millisecond), summary.writes, fillLatencyBound)
	}
}

// logFillLatencyRecords logs every record the default logger kept from the from-th on: the fill's
// own lines (its rows, batches and duration among them) and any line of the worker's.
func logFillLatencyRecords(t *testing.T, recorder *logtest.Recorder, from int) {
	t.Helper()
	for _, record := range recorder.Records()[from:] {
		var attrs []string
		record.Attrs(func(attr slog.Attr) bool {
			attrs = append(attrs, attr.Key+"="+attr.Value.String())
			return true
		})
		t.Logf("logged %s %s %q %s", record.Time.UTC().Format(time.RFC3339Nano), record.Level, record.Message, strings.Join(attrs, " "))
	}
}

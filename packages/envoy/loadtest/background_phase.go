package main

// The pre-window phase's own steps in loadgen background: step 0's setup waits, the drain of the
// copy's compaction debt (-phase before -url) and the embedding queue's coming down to its stated
// pending target (-embed-pending), before B is read, and step 1's drain of each loop the phase
// feeds (-phase drain): every loop of backgroundLoops whose class is phase, each by the server's
// own path and within its bound, read back until it owes nothing. A loop still owing work at its
// bound stops the phase, naming it.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
)

// The step 1 phase, and the files of its steps 1 and 2.
const (
	backgroundPhaseDrain = "drain"
	backgroundHeldFile   = "background-held.json"
	backgroundDrainFile  = "background-drain.json"
)

// phaseDrainBound is the most step 1 takes in all: each loop's wait runs beside the others, so
// the step ends by its longest bound.
const phaseDrainBound = 15 * time.Minute

// phaseDrainPoll is how often step 1 reads each loop's count back.
const phaseDrainPoll = 5 * time.Second

// phaseDrainReaders is how many owed documents step 1 reads at once.
const phaseDrainReaders = 16

// phaseDocumentRead is the read step 1 makes of each document the compaction sweep owes: a read
// of its live text, whose cold read queues the document on the reading process's compaction
// queue (internal/dispatch/api's docsCompactionNote), so the queue compacts it within
// compactTail rather than at the hourly sweep.
const phaseDocumentRead = "/api/v1/artifacts/{id}/text"

// phaseDrain is how step 1 drains one loop the phase feeds: what drains it, the most it waits
// for that, from the period of the server's loop that drains it, and whether step 1 first reads
// each document the loop owes. A drain with a mark drains only the rows at or below the mark it
// reads at step 1's start (marked counts them, $1 the mark; since counts the rows past it), for a
// loop that work outside the phase keeps writing to.
type phaseDrain struct {
	how           string
	bound         time.Duration
	readDocuments bool
	mark          string
	marked, since string
}

// phaseDrains are the drains of each phase loop of backgroundLoops, by its name. Each bound is the
// server loop's period, which background_phase_test.go reads from the server's own constant, with
// the time its passes take; none passes phaseDrainBound.
var phaseDrains = map[string]phaseDrain{
	"outbox publisher": {bound: 5 * time.Minute,
		how: "the publisher, woken at each commit, publishes every event past its cursor (outbox's publisher)"},
	"compaction sweep": {bound: 5 * time.Minute, readDocuments: true,
		how: "one read of each owed document's text (" + phaseDocumentRead + ") queues it on the reading process, whose queue compacts it at its first check, compactTail (2 minutes) on, backing off to a minute"},
	"edit notices": {bound: 2 * time.Minute,
		how: "the sweep sends each notice once its quiet time (30 s) has passed, at most 5 s apart (docs' edit notice sweep)"},
	"settlement resumption": {bound: 5 * time.Minute,
		how: "the resumption arms each settlement owed a minute or more, every minute (docs.SettlementResumeInterval)"},
	"term statistics refresh": {bound: 11 * time.Minute,
		how: "the leased refresh takes every queued change every 10 minutes (api.SearchTermStatsInterval)"},
	"Legion facts": {bound: 5 * time.Minute,
		how: "the consumer, woken by each event, reads to the newest event within a minute of it (legionfacts.Freshness)"},
	"deploy fan-out": {bound: 3 * time.Minute,
		how: "the fan-out, woken by each deploy and scanning every minute, fans each recorded deploy out (delivery.DeployFanOutScan)"},
	"merge-group cancel": {bound: 5 * time.Minute,
		how: "the worker, woken by each event, decides each open event (mergewindow/cancel's worker)"},
	"merge window reconcile": {bound: 10 * time.Minute,
		how: "the reconcile reads each owed read every 5 minutes (delivery.WindowReconcileInterval)"},
	"merge window": {bound: 10 * time.Minute,
		how: "the evaluator journals and decides each row at least every 5 minutes (mergewindow.PassInterval)"},
	"search coverage counts": {bound: 2 * time.Minute,
		how: "a fold takes every delta row every 10 s (embedqueue's coverage fold); step 1 drains the rows at or below the largest id at its start, " +
			"since the embedder's standing backlog keeps writing rows, which step 2's stop of the worker ends",
		mark:   `select coalesce(max(id), 0) from search_coverage_deltas`,
		marked: `select count(*) from search_coverage_deltas where id <= $1`,
		since:  `select count(*) from search_coverage_deltas where id > $1`},
	"kept backlink counts": {bound: 5 * time.Minute,
		how: "the worker of every process, woken at each commit that marks, takes up to 1,000 pending changes or 10 marked asks a unit, before any fill, and waits as long as each unit took (refs.KeptCounts)"},
	"maintenance sweep": {bound: 5 * time.Minute,
		how: "the sweep runs every minute (api.MaintenanceSweepInterval) and a spent DPoP proof's record is owed about two minutes after it"},
	"delivery intakes": {bound: 5 * time.Minute,
		how: "the intakes take each message as it comes (delivery.StartIntakes)"},
	"Legion state intake": {bound: 5 * time.Minute,
		how: "the intake takes each message as it comes"},
	"CI verify": {bound: 5 * time.Minute,
		how: "the verify loop answers each request every 5 s (cireconcile.VerifyInterval)"},
	"merge-state reader": {bound: 10 * time.Minute,
		how: "the reader of every process reads each due record, five to a GraphQL query, every 5 s (mergestate.PassInterval); " +
			"a topic's discovery owes its pull request's read at the next pass"},
}

// backgroundEmbedding is the embedding queue's rows when a file's counts were read: pending, its
// owed work, and embedded, the done rows a raise marks owed again.
type backgroundEmbedding struct {
	Pending  int64 `json:"pending"`
	Embedded int64 `json:"embedded"`
}

// backgroundDrained is one loop's drain in step 1: how, its bound, the seconds it waited, what it
// owed when the step began and when it ended, for the compaction sweep the documents read and the
// reads refused, and for a drain with a mark the mark and the rows written past it during step 1.
type backgroundDrained struct {
	Loop          string  `json:"loop"`
	How           string  `json:"how"`
	BoundSeconds  float64 `json:"bound_seconds"`
	WaitedSeconds float64 `json:"waited_seconds"`
	OwedAtStart   int64   `json:"owed_at_start"`
	Left          int64   `json:"left"`
	Read          int     `json:"read,omitempty"`
	ReadFailed    int     `json:"read_failed,omitempty"`
	Mark          *int64  `json:"mark,omitempty"`
	WrittenDuring *int64  `json:"written_during,omitempty"`
}

// backgroundDebt is step 0's setup wait on the copy's compaction debt: the documents owed at its
// start and read through Dispatch, those left after its first minute and the rate that minute
// shows, the bound that rate gives the debt, the api pods that took the reads, and the seconds it
// waited for the debt to reach 0.
type backgroundDebt struct {
	OwedAtStart   int64   `json:"owed_at_start"`
	Read          int     `json:"read"`
	ReadFailed    int     `json:"read_failed,omitempty"`
	AfterMinute   int64   `json:"after_minute"`
	RatePerSecond float64 `json:"rate_per_second"`
	BoundSeconds  float64 `json:"bound_seconds"`
	WaitedSeconds float64 `json:"waited_seconds"`
	Left          int64   `json:"left"`
	APIPods       int     `json:"api_pods"`
}

// embeddingQueueLoop is the re-mark loop whose pending and embedded rows each file records beside
// its count: the raise's done rows, which step 0's target and the multiple-10 run's floor are of.
const embeddingQueueLoop = "embedding queue"

func embeddingQueueIndex() int {
	return slices.IndexFunc(backgroundLoops, func(def backgroundLoopDef) bool { return def.name == embeddingQueueLoop })
}

func embeddingQueueCount() string { return backgroundLoops[embeddingQueueIndex()].count }

// countEmbedding counts the embedding queue's pending rows, as its count reads them, and its done
// rows, as raiseEmbeddings picks them.
func countEmbedding(ctx context.Context, conn *pgx.Conn) (*backgroundEmbedding, error) {
	var e backgroundEmbedding
	if err := conn.QueryRow(ctx, embeddingQueueCount()).Scan(&e.Pending); err != nil {
		return nil, fmt.Errorf("embedding queue: count its pending rows: %w", err)
	}
	if err := conn.QueryRow(ctx, `select count(*) from embeddings where embedded_hash = content_hash and not dead and embedding is not null`).Scan(&e.Embedded); err != nil {
		return nil, fmt.Errorf("embedding queue: count its embedded rows: %w", err)
	}
	return &e, nil
}

// waitEmbeddingPending reads the embedding queue's pending rows every second until they are at
// most target, within wait, so step 0 reads B with the queue at its stated backlog. A queue that
// comes below floor between two reads, or holds fewer than floor from the start, has no backlog
// the raise can multiply and is refused, naming the loop.
func waitEmbeddingPending(ctx context.Context, conn *pgx.Conn, target, floor int64, wait time.Duration, sleep func(context.Context, time.Duration) bool) (int64, error) {
	deadline := time.Now().Add(wait)
	for {
		var pending int64
		if err := conn.QueryRow(ctx, embeddingQueueCount()).Scan(&pending); err != nil {
			return 0, fmt.Errorf("embedding queue: count its pending rows: %w", err)
		}
		if pending < floor {
			return pending, fmt.Errorf("embedding queue: it holds %d pending rows, below the floor of %d its standing backlog needs: the stub embedder drained it past the target %d between two reads, or the copy holds too little to embed", pending, floor, target)
		}
		if pending <= target {
			return pending, nil
		}
		if time.Now().After(deadline) {
			return pending, fmt.Errorf("embedding queue: it still holds %d pending rows after %s, above the target %d: the stub embedder did not embed the seed down to it", pending, wait, target)
		}
		if !sleep(ctx, time.Second) {
			return pending, ctx.Err()
		}
	}
}

// documentReader reads one document by id through the server, answering an error for a read the
// server did not answer 200.
type documentReader func(ctx context.Context, id string) error

// httpDocumentReader reads each document's live text at dispatch with the agent token.
func httpDocumentReader(client *http.Client, dispatch, token string) documentReader {
	return func(ctx context.Context, id string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(dispatch, "/")+strings.Replace(phaseDocumentRead, "{id}", url.PathEscape(id), 1), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answered %d", req.URL.Path, resp.StatusCode)
		}
		return nil
	}
}

// drainPhaseLoops is step 1: for each phase loop of backgroundLoops, its drain of drains
// (phaseDrains), the compaction sweep's documents read first, then every loop's count read back
// each poll until it is 0 or its bound has passed; a drain with a mark counts only its rows at or
// below the mark it read at the start. It answers each loop's drain and an error naming every loop
// that still owed work at its bound, or that has no drain, or whose count does not measure.
func drainPhaseLoops(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, drains map[string]phaseDrain, poll time.Duration, read documentReader, sleep func(context.Context, time.Duration) bool) ([]backgroundDrained, error) {
	type waiting struct {
		def    backgroundLoopDef
		drain  phaseDrain
		result *backgroundDrained
	}
	var loops []waiting
	var refused []string
	for _, def := range backgroundLoops {
		if !def.class.drained() {
			continue
		}
		drain, ok := drains[def.name]
		if !ok {
			refused = append(refused, def.name+" has no drain (phaseDrains)")
			continue
		}
		loops = append(loops, waiting{def: def, drain: drain, result: &backgroundDrained{Loop: def.name, How: drain.how, BoundSeconds: drain.bound.Seconds()}})
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("step 1 cannot drain: %s", strings.Join(refused, "; "))
	}
	owed := func(w waiting) (int64, error) {
		var n int64
		switch {
		case w.result.Mark != nil:
			err := conn.QueryRow(ctx, w.drain.marked, *w.result.Mark).Scan(&n)
			return n, err
		case w.def.count != "":
			err := conn.QueryRow(ctx, w.def.count).Scan(&n)
			return n, err
		case js == nil:
			return 0, fmt.Errorf("its owed work is on the copy's NATS, and no -nats was given")
		}
		n, _, err := countNATSLoop(ctx, js, w.def)
		return n, err
	}
	start := time.Now()
	for _, w := range loops {
		if w.drain.mark != "" {
			var mark int64
			if err := conn.QueryRow(ctx, w.drain.mark).Scan(&mark); err != nil {
				return nil, fmt.Errorf("%s: read its mark at step 1's start: %w", w.def.name, err)
			}
			w.result.Mark = &mark
		}
		n, err := owed(w)
		if err != nil {
			return nil, fmt.Errorf("%s: count its owed %s: %w", w.def.name, w.def.unit, err)
		}
		w.result.OwedAtStart, w.result.Left = n, n
		if !w.drain.readDocuments || n == 0 {
			continue
		}
		ids, err := owedDocuments(ctx, conn, w.def)
		if err != nil {
			return nil, err
		}
		w.result.Read, w.result.ReadFailed = readDocuments(ctx, ids, read)
	}
	for {
		pending := 0
		for _, w := range loops {
			if w.result.Left == 0 || time.Since(start) > w.drain.bound {
				continue
			}
			n, err := owed(w)
			if err != nil {
				return nil, fmt.Errorf("%s: count its owed %s: %w", w.def.name, w.def.unit, err)
			}
			w.result.Left, w.result.WaitedSeconds = n, time.Since(start).Seconds()
			if n > 0 {
				pending++
			}
		}
		if pending == 0 {
			break
		}
		if !sleep(ctx, poll) {
			return nil, ctx.Err()
		}
	}
	out := make([]backgroundDrained, 0, len(loops))
	var left []string
	for _, w := range loops {
		if w.result.Mark != nil {
			var since int64
			if err := conn.QueryRow(ctx, w.drain.since, *w.result.Mark).Scan(&since); err != nil {
				return nil, fmt.Errorf("%s: count the rows written past its mark during step 1: %w", w.def.name, err)
			}
			w.result.WrittenDuring = &since
		}
		out = append(out, *w.result)
		if w.result.Left > 0 {
			left = append(left, fmt.Sprintf("%s (%d %s left after %s; %s)", w.def.name, w.result.Left, w.def.unit, w.drain.bound, w.drain.how))
		}
	}
	if len(left) > 0 {
		return out, fmt.Errorf("step 1 left work owed by its bound, so the phase stops: %s", strings.Join(left, "; "))
	}
	return out, nil
}

// owedDocuments are the ids of the documents def owes a compaction.
func owedDocuments(ctx context.Context, conn *pgx.Conn, def backgroundLoopDef) ([]string, error) {
	rows, err := conn.Query(ctx, `select artifact_id::text from doc_compaction_owed order by artifact_id`)
	if err != nil {
		return nil, fmt.Errorf("%s: list its owed documents: %w", def.name, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("%s: list its owed documents: %w", def.name, err)
	}
	return ids, nil
}

// compactionDebtMinute is the first part of step 0's setup wait on the compaction debt, whose
// drained documents give the rate the wait's bound is read at.
const compactionDebtMinute = time.Minute

// compactionDebtMargin is how many times the time the first minute's rate gives the whole debt the
// wait allows: the reads are made at the start, so a rate that eases off as the queue empties
// still meets its bound.
const compactionDebtMargin = 2

// drainCompactionDebt is step 0's setup wait on the copy's compaction debt: one read of each owed
// document through Dispatch, as step 1 drains it, then the owed count read back each poll until it
// is 0. The documents the first minute drains give the rate; the bound is compactionDebtMargin
// times the time that rate gives the debt owed at the start. A first minute that drains none, or a
// debt not at 0 by its bound, is an error naming the numbers. apiPods, the api pods that take the
// reads, is recorded beside them.
func drainCompactionDebt(ctx context.Context, conn *pgx.Conn, read documentReader, apiPods int, poll time.Duration, now func() time.Time, sleep func(context.Context, time.Duration) bool) (*backgroundDebt, error) {
	def := backgroundLoops[slices.IndexFunc(backgroundLoops, func(d backgroundLoopDef) bool { return d.name == "compaction sweep" })]
	count := func() (int64, error) {
		var n int64
		if err := conn.QueryRow(ctx, def.count).Scan(&n); err != nil {
			return 0, fmt.Errorf("compaction debt: count its owed documents: %w", err)
		}
		return n, nil
	}
	debt := &backgroundDebt{APIPods: apiPods}
	owed, err := count()
	if err != nil {
		return nil, err
	}
	debt.OwedAtStart, debt.AfterMinute, debt.Left = owed, owed, owed
	if owed == 0 {
		return debt, nil
	}
	ids, err := owedDocuments(ctx, conn, def)
	if err != nil {
		return nil, err
	}
	start := now()
	debt.Read, debt.ReadFailed = readDocuments(ctx, ids, read)
	for {
		if debt.Left, err = count(); err != nil {
			return nil, err
		}
		waited := now().Sub(start)
		debt.WaitedSeconds = waited.Seconds()
		if debt.BoundSeconds == 0 && (waited >= compactionDebtMinute || debt.Left == 0) {
			debt.AfterMinute = debt.Left
			drained := owed - debt.Left
			if drained <= 0 {
				return debt, fmt.Errorf("compaction debt: its first minute drained none of the %d documents owed at its start, so no rate gives it a bound", owed)
			}
			debt.RatePerSecond = float64(drained) / waited.Seconds()
			debt.BoundSeconds = compactionDebtMargin * float64(owed) / debt.RatePerSecond
		}
		if debt.Left == 0 {
			return debt, nil
		}
		if debt.BoundSeconds > 0 && debt.WaitedSeconds > debt.BoundSeconds {
			return debt, fmt.Errorf("compaction debt: %d of the %d documents owed at its start left after %.0f s, past its bound of %.0f s (%d times the time the first minute's %.2f documents a second gives the debt)",
				debt.Left, owed, debt.WaitedSeconds, debt.BoundSeconds, compactionDebtMargin, debt.RatePerSecond)
		}
		if !sleep(ctx, poll) {
			return debt, ctx.Err()
		}
	}
}

// readDocuments reads each document of ids once, phaseDrainReaders at a time, and answers the
// reads made and those refused.
func readDocuments(ctx context.Context, ids []string, read documentReader) (done, failed int) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan string)
	for range min(phaseDrainReaders, len(ids)) {
		wg.Go(func() {
			for id := range next {
				err := read(ctx, id)
				mu.Lock()
				done++
				if err != nil {
					failed++
				}
				mu.Unlock()
			}
		})
	}
	for _, id := range ids {
		next <- id
	}
	close(next)
	wg.Wait()
	return done, failed
}

// phaseLoops are the names of the loops step 1 drains, in backgroundLoops' order.
func phaseLoops() []string {
	var names []string
	for _, def := range backgroundLoops {
		if def.class.drained() {
			names = append(names, def.name)
		}
	}
	return slices.Clip(names)
}

// sleepFor waits d or until ctx ends, answering whether it waited.
func sleepFor(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

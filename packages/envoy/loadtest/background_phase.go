package main

// The pre-window phase's own steps in loadgen background: step 0's setup waits, the drain of the
// work the copy or the setup left owed in each loop step 1 drains (-phase before -url) and the
// embedding queue's coming down to its stated pending target (-embed-pending), before B is read,
// and step 1's drain of each loop the phase feeds (-phase drain): every loop of backgroundLoops
// whose class is phase, each by the server's own path and within its bound, read back until it
// owes nothing. A loop still owing work at its bound stops the phase, naming it.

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

// phaseDocumentRead is the read step 1 makes of each live document the compaction sweep owes: a read
// of its live text, whose cold read queues the document on the reading process's compaction
// queue (internal/dispatch/api's docsCompactionNote), so the queue compacts it within
// compactTail rather than at the hourly sweep.
const phaseDocumentRead = "/api/v1/artifacts/{id}/text"

// phaseDrain is how step 1 drains one loop the phase feeds: what drains it, the most it waits
// for that, from the period of the server's loop that drains it, and whether step 1 first reads
// each document the loop owes. A drain with a mark drains only the rows at or below the mark it
// reads at step 1's start (marked counts them, $1 the mark; since counts the rows past it), for a
// loop that work outside the phase keeps writing to. A drain with drained counts, in place of the
// loop's count, only the owed work its path can drain, and apart counts the owed documents it sets
// apart, as deleted and as having no artifacts row, whose reads queue no compaction.
type phaseDrain struct {
	how            string
	bound          time.Duration
	readDocuments  bool
	mark           string
	marked, since  string
	drained, apart string
}

// liveOwedDocuments are the owed documents whose artifact is live: its artifacts row is there and
// no delete's mark is set on it. Dispatch answers a read of any other 410 or 404, which queues no
// compaction: only the server's hourly sweep, which compacts by room id, takes those.
const liveOwedDocuments = `from doc_compaction_owed o join artifacts a on a.id = o.artifact_id
	where not exists (select 1 from artifact_deletions d where d.artifact_id = o.artifact_id and d.deleted_at is not null)`

// phaseDrains are the drains of each phase loop of backgroundLoops, by its name. Each bound is the
// server loop's period, which background_phase_test.go reads from the server's own constant, with
// the time its passes take; none passes phaseDrainBound.
var phaseDrains = map[string]phaseDrain{
	"outbox publisher": {bound: 5 * time.Minute,
		how: "the publisher, woken at each commit, publishes every event past its cursor (outbox's publisher)"},
	"compaction sweep": {bound: 5 * time.Minute, readDocuments: true,
		how: "one read of each live owed document's text (" + phaseDocumentRead + ") queues it on the reading process, whose queue compacts it at its first check, compactTail (2 minutes) on, backing off to a minute; " +
			"an owed document deleted or with no document row is counted apart and left to the hourly sweep, since Dispatch answers its read 410 or 404, which queues nothing",
		drained: `select count(*) ` + liveOwedDocuments,
		apart: `select count(*) filter (where d.deleted_at is not null), count(*) filter (where a.id is null)
			from doc_compaction_owed o left join artifacts a on a.id = o.artifact_id left join artifact_deletions d on d.artifact_id = o.artifact_id`},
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
// owed when the step began and when it ended, for the compaction sweep the documents read, the
// reads refused and the owed documents set apart, and for a drain with a mark the mark and the rows
// written past it during step 1.
type backgroundDrained struct {
	Loop          string  `json:"loop"`
	How           string  `json:"how"`
	BoundSeconds  float64 `json:"bound_seconds"`
	WaitedSeconds float64 `json:"waited_seconds"`
	OwedAtStart   int64   `json:"owed_at_start"`
	Left          int64   `json:"left"`
	Read          int     `json:"read,omitempty"`
	ReadFailed    int     `json:"read_failed,omitempty"`
	// Refused is the first refusedKept reads Dispatch refused, each "<id>: <answer or error>": a
	// refused read queues no compaction, so these say why documents are left owed.
	Refused []string `json:"refused,omitempty"`
	// OwedDeleted and OwedNoRow are the owed documents, at the drain's start, whose artifact is
	// deleted or has no artifacts row: Dispatch answers a read of either 410 or 404, which queues
	// no compaction, so the drain counts and reads neither and leaves them to the server's hourly
	// sweep.
	OwedDeleted   *int64 `json:"owed_deleted,omitempty"`
	OwedNoRow     *int64 `json:"owed_no_row,omitempty"`
	Mark          *int64 `json:"mark,omitempty"`
	WrittenDuring *int64 `json:"written_during,omitempty"`
}

// backgroundSetup is step 0's setup wait: the api pods that took its document reads, and each
// loop step 1 drains that owed work at the wait's start.
type backgroundSetup struct {
	APIPods int              `json:"api_pods"`
	Drained []backgroundDebt `json:"drained"`
}

// backgroundDebt is one loop's owed work in step 0's setup wait: its unit, what it owed at the
// wait's start (below its mark for a drain with one), for the compaction sweep the documents read
// through Dispatch, the reads refused and the owed documents set apart (as backgroundDrained's), the
// seconds until it began draining, what was left a minute after and the rate that minute shows, the
// bound that rate gives the work, and the seconds the wait took and what it left.
type backgroundDebt struct {
	Loop              string   `json:"loop"`
	Unit              string   `json:"unit"`
	OwedAtStart       int64    `json:"owed_at_start"`
	Read              int      `json:"read,omitempty"`
	ReadFailed        int      `json:"read_failed,omitempty"`
	Refused           []string `json:"refused,omitempty"`
	OwedDeleted       *int64   `json:"owed_deleted,omitempty"`
	OwedNoRow         *int64   `json:"owed_no_row,omitempty"`
	Mark              *int64   `json:"mark,omitempty"`
	DrainStartSeconds float64  `json:"drain_start_seconds"`
	AfterMinute       int64    `json:"after_minute"`
	RatePerSecond     float64  `json:"rate_per_second"`
	BoundSeconds      float64  `json:"bound_seconds"`
	WaitedSeconds     float64  `json:"waited_seconds"`
	Left              int64    `json:"left"`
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
			return fmt.Errorf("answered %d", resp.StatusCode)
		}
		return nil
	}
}

// phaseLoop is one phase loop of backgroundLoops with its drain.
type phaseLoop struct {
	def   backgroundLoopDef
	drain phaseDrain
}

// drainedLoops are the phase loops of backgroundLoops, each with its drain of drains, and an error
// naming each one that has none, for step.
func drainedLoops(drains map[string]phaseDrain, step string) ([]phaseLoop, error) {
	var loops []phaseLoop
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
		loops = append(loops, phaseLoop{def: def, drain: drain})
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("%s cannot drain: %s", step, strings.Join(refused, "; "))
	}
	return loops, nil
}

// startMark reads l's mark at a drain's start, or answers nil where its drain has none.
func (l phaseLoop) startMark(ctx context.Context, conn *pgx.Conn) (*int64, error) {
	if l.drain.mark == "" {
		return nil, nil
	}
	var mark int64
	if err := conn.QueryRow(ctx, l.drain.mark).Scan(&mark); err != nil {
		return nil, fmt.Errorf("%s: read its mark: %w", l.def.name, err)
	}
	return &mark, nil
}

// owed counts l's owed work: its rows at or below mark where mark is set, else the work its drain
// counts where the drain has its own count, else the loop's count, in the copy's database or on its
// NATS.
func (l phaseLoop) owed(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, mark *int64) (int64, error) {
	var n int64
	var err error
	switch {
	case mark != nil:
		err = conn.QueryRow(ctx, l.drain.marked, *mark).Scan(&n)
	case l.drain.drained != "":
		err = conn.QueryRow(ctx, l.drain.drained).Scan(&n)
	case l.def.count != "":
		err = conn.QueryRow(ctx, l.def.count).Scan(&n)
	case js == nil:
		err = fmt.Errorf("its owed work is on the copy's NATS, and no -nats was given")
	default:
		n, _, err = countNATSLoop(ctx, js, l.def)
	}
	if err != nil {
		return 0, fmt.Errorf("%s: count its owed %s: %w", l.def.name, l.def.unit, err)
	}
	return n, nil
}

// setApart counts the owed documents l's drain sets apart, deleted and with no artifacts row, or
// answers nil for each where its drain sets none apart.
func (l phaseLoop) setApart(ctx context.Context, conn *pgx.Conn) (deleted, noRow *int64, err error) {
	if l.drain.apart == "" {
		return nil, nil, nil
	}
	var d, n int64
	if err := conn.QueryRow(ctx, l.drain.apart).Scan(&d, &n); err != nil {
		return nil, nil, fmt.Errorf("%s: count the owed documents it sets apart: %w", l.def.name, err)
	}
	return &d, &n, nil
}

// drainPhaseLoops is step 1: for each phase loop of backgroundLoops, its drain of drains
// (phaseDrains), the compaction sweep's live documents read first, then every loop's count read
// back each poll until it is 0 or its bound has passed; a drain with a mark counts only its rows at
// or below the mark it read at the start, and the compaction sweep's only its live documents, those
// it sets apart counted at the start. It answers each loop's drain and an error naming every loop
// that still owed work at its bound, with the reads Dispatch refused, or that has no drain, or whose
// count does not measure.
func drainPhaseLoops(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, drains map[string]phaseDrain, poll time.Duration, read documentReader, sleep func(context.Context, time.Duration) bool) ([]backgroundDrained, error) {
	type waiting struct {
		phaseLoop
		result *backgroundDrained
	}
	phase, err := drainedLoops(drains, "step 1")
	if err != nil {
		return nil, err
	}
	loops := make([]waiting, 0, len(phase))
	for _, l := range phase {
		loops = append(loops, waiting{phaseLoop: l, result: &backgroundDrained{Loop: l.def.name, How: l.drain.how, BoundSeconds: l.drain.bound.Seconds()}})
	}
	start := time.Now()
	for _, w := range loops {
		if w.result.Mark, err = w.startMark(ctx, conn); err != nil {
			return nil, err
		}
		n, err := w.owed(ctx, conn, js, w.result.Mark)
		if err != nil {
			return nil, err
		}
		w.result.OwedAtStart, w.result.Left = n, n
		if w.result.OwedDeleted, w.result.OwedNoRow, err = w.setApart(ctx, conn); err != nil {
			return nil, err
		}
		if !w.drain.readDocuments || n == 0 {
			continue
		}
		ids, err := owedDocuments(ctx, conn, w.def)
		if err != nil {
			return nil, err
		}
		w.result.Read, w.result.ReadFailed, w.result.Refused = readDocuments(ctx, ids, read)
	}
	for {
		pending := 0
		for _, w := range loops {
			if w.result.Left == 0 || time.Since(start) > w.drain.bound {
				continue
			}
			n, err := w.owed(ctx, conn, js, w.result.Mark)
			if err != nil {
				return nil, err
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
			left = append(left, fmt.Sprintf("%s (%d %s left after %s; %s%s)", w.def.name, w.result.Left, w.def.unit, w.drain.bound, w.drain.how,
				refusedReads(w.result.ReadFailed, w.result.Refused)))
		}
	}
	if len(left) > 0 {
		return out, fmt.Errorf("step 1 left work owed by its bound, so the phase stops: %s", strings.Join(left, "; "))
	}
	return out, nil
}

// owedDocuments are the ids of the live documents def owes a compaction, the ones a read through
// Dispatch queues.
func owedDocuments(ctx context.Context, conn *pgx.Conn, def backgroundLoopDef) ([]string, error) {
	rows, err := conn.Query(ctx, `select o.artifact_id::text `+liveOwedDocuments+` order by o.artifact_id`)
	if err != nil {
		return nil, fmt.Errorf("%s: list its owed documents: %w", def.name, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("%s: list its owed documents: %w", def.name, err)
	}
	return ids, nil
}

// setupDebtMinute is how long step 0's setup wait reads each loop's draining before it takes the
// loop's rate from it.
const setupDebtMinute = time.Minute

// setupDebtMargin is how many times the time the first minute's rate gives a loop's whole owed
// work the wait allows: the compaction sweep's reads are made at the start, so a rate that eases
// off as the queue empties still meets its bound.
const setupDebtMargin = 2

// drainSetupDebts is step 0's setup wait, which takes out of step 1's timed bounds the work the
// copy or the setup left: every loop step 1 drains (drains) that owes work at the wait's start,
// below the mark it reads then for a drain with one, the compaction sweep's live documents each
// read once through Dispatch as step 1 reads them, then every such loop's count read back each poll
// until it is 0. A loop begins draining after a delay of its own (a read document is compacted
// compactTail after its read, a periodic loop at its next pass), which its step 1 bound covers.
// The minute from the last poll before its count first fell gives its rate, and its bound is that
// delay and setupDebtMargin times the time the rate gives the work then owed, or its step 1 bound
// where that is longer. It answers each loop it found owing work or setting owed documents apart,
// and an error naming each one that did not begin draining within its step 1 bound or was not at 0
// by its bound, with its numbers and the reads Dispatch refused.
func drainSetupDebts(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, drains map[string]phaseDrain, read documentReader, poll time.Duration, now func() time.Time, sleep func(context.Context, time.Duration) bool) ([]backgroundDebt, error) {
	loops, err := drainedLoops(drains, "step 0's setup wait")
	if err != nil {
		return nil, err
	}
	// quietAt and quietLeft are the last poll before the loop's count first fell, and its count
	// then; draining says the count has fallen.
	type owing struct {
		phaseLoop
		debt      *backgroundDebt
		done      bool
		draining  bool
		quietAt   time.Duration
		quietLeft int64
	}
	var debts []*owing
	for _, l := range loops {
		mark, err := l.startMark(ctx, conn)
		if err != nil {
			return nil, err
		}
		n, err := l.owed(ctx, conn, js, mark)
		if err != nil {
			return nil, err
		}
		deleted, noRow, err := l.setApart(ctx, conn)
		if err != nil {
			return nil, err
		}
		if n > 0 || (deleted != nil && *deleted+*noRow > 0) {
			debts = append(debts, &owing{phaseLoop: l, quietLeft: n, debt: &backgroundDebt{Loop: l.def.name, Unit: l.def.unit, OwedAtStart: n,
				OwedDeleted: deleted, OwedNoRow: noRow, Mark: mark, AfterMinute: n, Left: n}})
		}
	}
	answer := func() []backgroundDebt {
		out := make([]backgroundDebt, 0, len(debts))
		for _, o := range debts {
			out = append(out, *o.debt)
		}
		return out
	}
	if len(debts) == 0 {
		return answer(), nil
	}
	start := now()
	for _, o := range debts {
		if !o.drain.readDocuments || o.debt.OwedAtStart == 0 {
			continue
		}
		ids, err := owedDocuments(ctx, conn, o.def)
		if err != nil {
			return nil, err
		}
		o.debt.Read, o.debt.ReadFailed, o.debt.Refused = readDocuments(ctx, ids, read)
	}
	var left []string
	for {
		pending := 0
		for _, o := range debts {
			if o.done {
				continue
			}
			d := o.debt
			n, err := o.owed(ctx, conn, js, d.Mark)
			if err != nil {
				return answer(), err
			}
			waited := now().Sub(start)
			d.Left, d.WaitedSeconds = n, waited.Seconds()
			switch {
			case !o.draining && n >= o.quietLeft:
				o.quietAt, o.quietLeft = waited, n
			case !o.draining:
				o.draining, d.DrainStartSeconds = true, o.quietAt.Seconds()
			}
			if o.draining && d.BoundSeconds == 0 && (waited-o.quietAt >= setupDebtMinute || n == 0) {
				d.AfterMinute, d.BoundSeconds = n, o.drain.bound.Seconds()
				if span := waited - o.quietAt; span > 0 && n < o.quietLeft {
					d.RatePerSecond = float64(o.quietLeft-n) / span.Seconds()
					d.BoundSeconds = max(d.BoundSeconds, d.DrainStartSeconds+setupDebtMargin*float64(o.quietLeft)/d.RatePerSecond)
				}
			}
			switch {
			case n == 0:
				o.done = true
			case !o.draining && waited > o.drain.bound:
				o.done = true
				left = append(left, fmt.Sprintf("%s: none of the %d %s owed at its start drained within its step 1 bound, %s%s",
					d.Loop, d.OwedAtStart, d.Unit, o.drain.bound, refusedReads(d.ReadFailed, d.Refused)))
			case d.BoundSeconds > 0 && d.WaitedSeconds > d.BoundSeconds:
				o.done = true
				left = append(left, fmt.Sprintf("%s: %d of the %d %s owed at its start left after %.0f s, past its bound of %.0f s (%s)%s",
					d.Loop, n, d.OwedAtStart, d.Unit, d.WaitedSeconds, d.BoundSeconds, setupBoundWhy(*d, o.drain), refusedReads(d.ReadFailed, d.Refused)))
			default:
				pending++
			}
		}
		if pending == 0 {
			break
		}
		if !sleep(ctx, poll) {
			return answer(), ctx.Err()
		}
	}
	if len(left) > 0 {
		return answer(), fmt.Errorf("step 0's setup wait left work owed past its bound, so the run stops: %s", strings.Join(left, "; "))
	}
	return answer(), nil
}

// setupBoundWhy says where a loop's bound in step 0's setup wait came from.
func setupBoundWhy(d backgroundDebt, drain phaseDrain) string {
	if d.BoundSeconds > drain.bound.Seconds() {
		return fmt.Sprintf("%.0f s before it began draining, then %d times the time its first minute's %.2f %s a second gives the work", d.DrainStartSeconds, setupDebtMargin, d.RatePerSecond, d.Unit)
	}
	return fmt.Sprintf("its step 1 bound, %s, longer than the %.0f s before it began draining and %d times the time its first minute's %.2f %s a second gives the work",
		drain.bound, d.DrainStartSeconds, setupDebtMargin, d.RatePerSecond, d.Unit)
}

// refusedKept is how many of a drain's refused reads its record names: enough to show what Dispatch
// answered, with no list of every id when it refuses them all.
const refusedKept = 10

// readDocuments reads each document of ids once, phaseDrainReaders at a time, and answers the
// reads made, those refused and the first refusedKept of those, each "<id>: <its error>".
func readDocuments(ctx context.Context, ids []string, read documentReader) (done, failed int, refused []string) {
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
					if len(refused) < refusedKept {
						refused = append(refused, id+": "+err.Error())
					}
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
	return done, failed, refused
}

// refusals says how many of a drain's reads Dispatch refused, and each it kept by id and answer.
func refusals(failed int, refused []string) string {
	if failed > len(refused) {
		return fmt.Sprintf("%d refused, the first %d: %s", failed, len(refused), strings.Join(refused, ", "))
	}
	return fmt.Sprintf("%d refused: %s", failed, strings.Join(refused, ", "))
}

// refusedReads is the part of a stop's error that names the drain's refused reads, "" where none
// was refused: a refused read queues no compaction, so its document is left owed.
func refusedReads(failed int, refused []string) string {
	if failed == 0 {
		return ""
	}
	return "; of its reads, " + refusals(failed, refused)
}

// logLine is the runner log's line of a loop the setup wait drained on apiPods api pods.
func (d backgroundDebt) logLine(apiPods int) string {
	return fmt.Sprintf("setup wait: %s: %d %s owed at the start, %d read (%d refused), %d left after the first minute (%.2f a second on %d api pods), 0 after %.0f s of its %.0f s bound%s",
		d.Loop, d.OwedAtStart, d.Unit, d.Read, d.ReadFailed, d.AfterMinute, d.RatePerSecond, apiPods, d.WaitedSeconds, d.BoundSeconds, apartClause(d.OwedDeleted, d.OwedNoRow))
}

// logLine is the runner log's line of a step 1 drain.
func (d backgroundDrained) logLine() string {
	return fmt.Sprintf("%s: %d owed at the drain's start, %d left after %.0f s of its %.0f s bound (%s)%s",
		d.Loop, d.OwedAtStart, d.Left, d.WaitedSeconds, d.BoundSeconds, d.How, apartClause(d.OwedDeleted, d.OwedNoRow))
}

// apartClause gives a log line the owed documents its drain set apart, "" for a drain that sets
// none apart, so the runner log alone says why the compaction sweep finished with rows owed.
func apartClause(deleted, noRow *int64) string {
	if deleted == nil || noRow == nil {
		return ""
	}
	return fmt.Sprintf("; set apart for the hourly sweep: %d deleted, %d with no document row", *deleted, *noRow)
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

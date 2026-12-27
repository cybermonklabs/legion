package main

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

const (
	backgroundPhaseDrain = "drain"
	backgroundHeldFile   = "background-held.json"
	backgroundDrainFile  = "background-drain.json"
)

const phaseDrainBound = 15 * time.Minute

const phaseDrainPoll = 5 * time.Second

const phaseDrainReaders = 16

const phaseDocumentRead = "/api/v1/artifacts/{id}/text"

type phaseDrain struct {
	how            string
	bound          time.Duration
	period         string
	begin          time.Duration
	beginPeriod    string
	readDocuments  bool
	last           bool
	mark           string
	marked, since  string
	drained, apart string
	recordOnly     bool
	rebuilds       string
}

const liveOwedDocuments = `from doc_compaction_owed o join artifacts a on a.id = o.artifact_id
	where not exists (select 1 from artifact_deletions d where d.artifact_id = o.artifact_id and d.deleted_at is not null)`

type backgroundEmbedding struct {
	Pending  int64 `json:"pending"`
	Embedded int64 `json:"embedded"`
}

type backgroundDrained struct {
	Loop             string         `json:"loop"`
	How              string         `json:"how"`
	BoundSeconds     float64        `json:"bound_seconds"`
	WaitedSeconds    float64        `json:"waited_seconds"`
	OwedAtStart      int64          `json:"owed_at_start"`
	Left             int64          `json:"left"`
	FinalUnconfirmed bool           `json:"final_unconfirmed,omitempty"`
	Read             int            `json:"read,omitempty"`
	ReadFailed       int            `json:"read_failed,omitempty"`
	Unread           int            `json:"unread,omitempty"`
	Refused          []string       `json:"refused,omitempty"`
	OwedDeleted      *int64         `json:"owed_deleted,omitempty"`
	OwedNoRow        *int64         `json:"owed_no_row,omitempty"`
	SetApartCount    int            `json:"set_apart_count,omitempty"`
	SetApart         []setApartRead `json:"set_apart,omitempty"`
	Mark             *int64         `json:"mark,omitempty"`
	WrittenDuring    *int64         `json:"written_during,omitempty"`
	Skipped          string         `json:"skipped,omitempty"`
	RebuildsStarted  *int64         `json:"rebuilds_started,omitempty"`
	StatementsEnded  *int64         `json:"statements_ended,omitempty"`
}

type setApartRead struct {
	ID      string `json:"id"`
	Answer  int    `json:"answer"`
	Project string `json:"project"`
}

type backgroundSetup struct {
	APIPods int              `json:"api_pods"`
	Drained []backgroundDebt `json:"drained"`
}

type backgroundDebt struct {
	Loop              string         `json:"loop"`
	Unit              string         `json:"unit"`
	OwedAtStart       int64          `json:"owed_at_start"`
	Read              int            `json:"read,omitempty"`
	ReadFailed        int            `json:"read_failed,omitempty"`
	Refused           []string       `json:"refused,omitempty"`
	OwedDeleted       *int64         `json:"owed_deleted,omitempty"`
	OwedNoRow         *int64         `json:"owed_no_row,omitempty"`
	SetApartCount     int            `json:"set_apart_count,omitempty"`
	SetApart          []setApartRead `json:"set_apart,omitempty"`
	Mark              *int64         `json:"mark,omitempty"`
	DrainStartSeconds float64        `json:"drain_start_seconds"`
	AfterMinute       int64          `json:"after_minute"`
	RatePerSecond     float64        `json:"rate_per_second"`
	BoundSeconds      float64        `json:"bound_seconds"`
	WaitedSeconds     float64        `json:"waited_seconds"`
	Left              int64          `json:"left"`
	Skipped           string         `json:"skipped,omitempty"`
}

func runBackgroundDrain(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, multiple float64, dispatch, token string) (backgroundFile, error) {
	client := &http.Client{Timeout: time.Minute}
	file := backgroundFile{Phase: backgroundPhaseDrain, Multiple: multiple, At: time.Now().UTC()}
	wait := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	var err error
	file.Drained, err = drainPhaseLoops(ctx, conn, js, backgroundLoops, phaseDrainBound, phaseDrainPoll,
		httpDocumentReader(client, dispatch, token), httpProjectsSeen(client, dispatch, token), wait)
	return file, err
}

func runBackgroundSetup(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, dispatch, token string, apiPods int, pending, floor int64, wait time.Duration) (*backgroundSetup, error) {
	sleep := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	var setup *backgroundSetup
	if dispatch != "" {
		client := &http.Client{Timeout: time.Minute}
		setup = &backgroundSetup{APIPods: apiPods}
		var err error
		setup.Drained, err = drainSetupDebts(ctx, conn, js, backgroundLoops,
			httpDocumentReader(client, dispatch, token), httpProjectsSeen(client, dispatch, token), phaseDrainPoll, time.Now, sleep)
		if err != nil {
			return nil, err
		}
		for _, d := range setup.Drained {
			newLogger("background").Print(d.logLine(setup.APIPods))
		}
	}
	if pending > 0 {
		if _, err := waitEmbeddingPending(ctx, conn, pending, floor, wait, sleep); err != nil {
			return nil, err
		}
	}
	return setup, nil
}

const embeddingQueueLoop = "embedding queue"

func embeddingQueueIndex() int {
	return slices.IndexFunc(backgroundLoops, func(def backgroundLoopDef) bool { return def.name == embeddingQueueLoop })
}

func embeddingQueueCount() string { return backgroundLoops[embeddingQueueIndex()].count }

func setupBegins() string {
	var out []string
	for _, def := range backgroundLoops {
		if def.drain != nil && def.drain.begin > 0 {
			out = append(out, fmt.Sprintf("%s: %s", def.name, def.drain.begin))
		}
	}
	return strings.Join(out, ", ")
}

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

type documentReader func(ctx context.Context, id string) (int, error)

func httpDocumentReader(client *http.Client, dispatch, token string) documentReader {
	return func(ctx context.Context, id string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(dispatch, "/")+strings.Replace(phaseDocumentRead, "{id}", url.PathEscape(id), 1), nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}
}

type projectsSeen func(ctx context.Context, projects []string) (map[string]bool, error)

const phaseProjectProbe = "/api/v2/projects/{key}/controller"

const projectNotFoundCode = "PROJECT_NOT_FOUND"

func httpProjectsSeen(client *http.Client, dispatch, token string) projectsSeen {
	return func(ctx context.Context, projects []string) (map[string]bool, error) {
		seen := make(map[string]bool, len(projects))
		for _, project := range projects {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(dispatch, "/")+strings.Replace(phaseProjectProbe, "{key}", url.PathEscape(project), 1), nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
			_ = resp.Body.Close()
			if err != nil {
				return nil, fmt.Errorf("GET %s: %w", req.URL.Path, err)
			}
			switch code := errorCode(body); {
			case resp.StatusCode == http.StatusOK:
				seen[project] = true
			case resp.StatusCode == http.StatusNotFound && code == projectNotFoundCode:
				seen[project] = false
			default:
				return nil, fmt.Errorf("GET %s answered %s", req.URL.Path, strings.TrimSpace(fmt.Sprintf("%d %s", resp.StatusCode, code)))
			}
		}
		return seen, nil
	}
}

type phaseLoop struct {
	def   backgroundLoopDef
	drain phaseDrain
}

func drainedLoops(defs []backgroundLoopDef, step string) ([]phaseLoop, error) {
	var loops []phaseLoop
	var refused []string
	for _, def := range defs {
		switch {
		case !def.class.drained():
		case def.drain == nil:
			refused = append(refused, def.name+" has no drain")
		default:
			loops = append(loops, phaseLoop{def: def, drain: *def.drain})
		}
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("%s cannot drain: %s", step, strings.Join(refused, "; "))
	}
	return loops, nil
}

func lastLoops(defs []backgroundLoopDef) []phaseLoop {
	var loops []phaseLoop
	for _, def := range defs {
		if def.drain != nil && def.drain.last {
			loops = append(loops, phaseLoop{def: def, drain: *def.drain})
		}
	}
	return loops
}

func ciLaneServes(ctx context.Context, conn *pgx.Conn) (bool, error) {
	reading, err := queryCILane(ctx, conn)
	if err != nil {
		return false, err
	}
	return reading.serves()
}

func servedLoops(ctx context.Context, conn *pgx.Conn, loops []phaseLoop) (kept, skipped []phaseLoop, err error) {
	if !slices.ContainsFunc(loops, func(l phaseLoop) bool { return l.def.lane != nil }) {
		return loops, nil, nil
	}
	serving, err := ciLaneServes(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range loops {
		if l.def.inactive(serving) != "" {
			skipped = append(skipped, l)
		} else {
			kept = append(kept, l)
		}
	}
	return kept, skipped, nil
}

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

func (l phaseLoop) owed(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, mark *int64, apart []string) (int64, error) {
	var n int64
	var err error
	switch {
	case mark != nil:
		err = conn.QueryRow(ctx, l.drain.marked, *mark).Scan(&n)
	case l.drain.drained != "" && l.drain.readDocuments:
		err = conn.QueryRow(ctx, l.drain.drained, apart).Scan(&n)
	case l.drain.drained != "":
		err = conn.QueryRow(ctx, l.drain.drained).Scan(&n)
	case l.def.count != "":
		n, _, err = countBackgroundParts(ctx, conn, l.def)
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

func (l phaseLoop) owedReads(ctx context.Context, conn *pgx.Conn, seen projectsSeen) ([]owedDocument, map[string]bool, error) {
	docs, err := owedDocuments(ctx, conn, l.def)
	if err != nil {
		return nil, nil, err
	}
	visible, err := seen(ctx, projectsOf(docs))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: read which projects the reader sees: %w", l.def.name, err)
	}
	return docs, visible, nil
}

func drainPhaseLoops(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, defs []backgroundLoopDef, total, poll time.Duration, read documentReader, seen projectsSeen, sleep func(context.Context, time.Duration) bool) ([]backgroundDrained, error) {
	type readResult struct {
		documentReads
		err error
	}
	type waiting struct {
		phaseLoop
		result      *backgroundDrained
		docs        []owedDocument
		apart       []string
		reads       <-chan readResult
		cancelReads context.CancelFunc
		done        bool
	}
	phase, err := drainedLoops(defs, "step 1")
	if err != nil {
		return nil, err
	}
	phase, skipped, err := servedLoops(ctx, conn, phase)
	if err != nil {
		return nil, err
	}
	var waited, records []phaseLoop
	for _, l := range phase {
		if l.drain.recordOnly {
			records = append(records, l)
		} else {
			waited = append(waited, l)
		}
	}
	loops := make([]waiting, 0, len(waited))
	for _, l := range waited {
		loops = append(loops, waiting{phaseLoop: l, result: &backgroundDrained{Loop: l.def.name, How: l.drain.how, BoundSeconds: l.drain.bound.Seconds()}})
	}
	start := time.Now()
	ctx, cancel := context.WithDeadline(ctx, start.Add(total))
	defer cancel()
	past := func(err error) error {
		if ctx.Err() != nil {
			return fmt.Errorf("step 1 passed its bound of %s, so the phase stops: %w", total, err)
		}
		return err
	}
	recorded := make([]backgroundDrained, len(records))
	var stepStart time.Time
	if len(records) > 0 {
		if err := conn.QueryRow(ctx, `select clock_timestamp()`).Scan(&stepStart); err != nil {
			return nil, past(fmt.Errorf("read the database's clock at step 1's start: %w", err))
		}
	}
	for i, l := range records {
		n, err := l.owed(ctx, conn, js, nil, nil)
		if err != nil {
			return nil, past(err)
		}
		recorded[i] = backgroundDrained{Loop: l.def.name, How: l.drain.how, BoundSeconds: l.drain.bound.Seconds(), OwedAtStart: n, Left: n}
	}
	for i := range loops {
		w := &loops[i]
		if w.result.Mark, err = w.startMark(ctx, conn); err != nil {
			return nil, past(err)
		}
		n, err := w.owed(ctx, conn, js, w.result.Mark, nil)
		if err != nil {
			return nil, past(err)
		}
		w.result.OwedAtStart, w.result.Left = n, n
		w.result.WaitedSeconds = time.Since(start).Seconds()
	}
	for i := range loops {
		w := &loops[i]
		if w.result.OwedDeleted, w.result.OwedNoRow, err = w.setApart(ctx, conn); err != nil {
			return nil, past(err)
		}
		if w.drain.readDocuments && w.result.OwedAtStart > 0 {
			if w.docs, err = owedDocuments(ctx, conn, w.def); err != nil {
				return nil, past(err)
			}
		}
	}
	defer func() {
		for _, w := range loops {
			if w.cancelReads != nil {
				w.cancelReads()
			}
		}
		for _, w := range loops {
			if w.reads != nil {
				<-w.reads
			}
		}
	}()
	for i := range loops {
		w := &loops[i]
		if !w.drain.readDocuments || w.result.OwedAtStart == 0 {
			continue
		}
		bounded, cancelReads := context.WithDeadline(ctx, start.Add(w.drain.bound))
		w.cancelReads = cancelReads
		done := make(chan readResult, 1)
		w.reads = done
		go func() {
			visible, err := seen(bounded, projectsOf(w.docs))
			if err != nil {
				done <- readResult{err: fmt.Errorf("%s: read which projects the reader sees: %w", w.def.name, err)}
				return
			}
			done <- readResult{documentReads: readDocuments(bounded, w.docs, visible, read)}
		}()
	}
	collectReads := func(w *waiting, block bool) error {
		if w.reads == nil {
			return nil
		}
		var reads readResult
		select {
		case reads = <-w.reads:
		default:
			if !block {
				return nil
			}
			reads = <-w.reads
		}
		w.reads = nil
		w.cancelReads()
		w.apart = reads.apart
		w.result.Read, w.result.ReadFailed, w.result.Refused, w.result.Unread = reads.done, reads.failed, reads.refused, reads.unread
		w.result.SetApartCount, w.result.SetApart = len(reads.apart), reads.setApart
		return reads.err
	}
polling:
	for {
		pending := 0
		wait := poll
		for i := range loops {
			w := &loops[i]
			if w.done {
				continue
			}
			expired := !time.Now().Before(start.Add(w.drain.bound))
			if err := collectReads(w, expired); err != nil {
				if ctx.Err() != nil {
					break polling
				}
				return nil, err
			}
			n, err := w.owed(ctx, conn, js, w.result.Mark, w.apart)
			switch {
			case ctx.Err() != nil:
				break polling
			case err != nil:
				return nil, err
			}
			w.result.Left, w.result.WaitedSeconds = n, time.Since(start).Seconds()
			w.done = w.reads == nil && (n == 0 || expired)
			if !w.done {
				pending++
				wait = min(wait, max(0, time.Until(start.Add(w.drain.bound))))
			}
		}
		if pending == 0 || !sleep(ctx, wait) {
			break
		}
	}
	for i := range loops {
		w := &loops[i]
		if w.cancelReads != nil {
			w.cancelReads()
		}
		if err := collectReads(w, true); err != nil && ctx.Err() == nil {
			return nil, err
		}
	}
	after := lastLoops(defs)
	out := make([]backgroundDrained, 0, len(skipped)+len(loops)+len(after)+len(records))
	for _, l := range skipped {
		out = append(out, backgroundDrained{Loop: l.def.name, How: l.drain.how, BoundSeconds: l.drain.bound.Seconds(), Skipped: l.def.lane.why})
	}
	var left []string
	for _, w := range loops {
		w.result.FinalUnconfirmed = !w.done
		if w.result.Mark != nil && ctx.Err() == nil {
			var since int64
			if err := conn.QueryRow(ctx, w.drain.since, *w.result.Mark).Scan(&since); err != nil {
				return nil, past(fmt.Errorf("%s: count the rows written past its mark during step 1: %w", w.def.name, err))
			}
			w.result.WrittenDuring = &since
		}
		out = append(out, *w.result)
		switch {
		case w.result.FinalUnconfirmed:
			left = append(left, fmt.Sprintf("%s (final count unconfirmed: step 1's total bound left no final read; last read %d %s at %.3f s; %s%s%s)",
				w.def.name, w.result.Left, w.def.unit, w.result.WaitedSeconds, w.drain.how,
				refusedReads(w.result.ReadFailed, w.result.Refused), unreadDocuments(w.result.Unread)))
		case w.result.Left > 0:
			left = append(left, fmt.Sprintf("%s (%d %s left after %s; %s%s%s)", w.def.name, w.result.Left, w.def.unit, min(w.drain.bound, total), w.drain.how,
				refusedReads(w.result.ReadFailed, w.result.Refused), unreadDocuments(w.result.Unread)))
		}
	}
	for _, l := range after {
		if ctx.Err() != nil {
			left = append(left, fmt.Sprintf("%s (not drained: step 1's bound passed before the drains it follows ended; %s)", l.def.name, l.drain.how))
			continue
		}
		d, readBack, err := drainLast(ctx, conn, js, l, poll, sleep)
		if err != nil {
			return nil, past(err)
		}
		out = append(out, d)
		switch {
		case d.FinalUnconfirmed:
			left = append(left, fmt.Sprintf("%s (final count unconfirmed: step 1's total bound left no final read; last read %d %s at %.3f s; %s)",
				l.def.name, d.Left, l.def.unit, d.WaitedSeconds, l.drain.how))
		case d.Left > 0:
			left = append(left, fmt.Sprintf("%s (%d %s left after %s; %s)", l.def.name, d.Left, l.def.unit, l.drain.bound, l.drain.how))
		case !readBack:
			left = append(left, fmt.Sprintf("%s (0 %s at its last read, which step 1's bound left no time to read back; %s)", l.def.name, l.def.unit, l.drain.how))
		}
	}
	for i, l := range records {
		d := recorded[i]
		if err := l.record(ctx, conn, js, stepStart, &d); err != nil {
			if ctx.Err() == nil {
				return nil, err
			}
			d.FinalUnconfirmed = true
		}
		d.WaitedSeconds = time.Since(start).Seconds()
		out = append(out, d)
	}
	switch {
	case len(left) == 0:
		return out, nil
	case ctx.Err() != nil:
		return out, fmt.Errorf("step 1 passed its bound of %s before every drain was confirmed, so the phase stops: %s", total, strings.Join(left, "; "))
	}
	return out, fmt.Errorf("step 1 left work owed by its bound, so the phase stops: %s", strings.Join(left, "; "))
}

func (l phaseLoop) record(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, stepStart time.Time, d *backgroundDrained) error {
	n, err := l.owed(ctx, conn, js, nil, nil)
	if err != nil {
		return err
	}
	var started, ended int64
	if err := conn.QueryRow(ctx, l.drain.rebuilds, stepStart).Scan(&started, &ended); err != nil {
		return fmt.Errorf("%s: count the rebuilds started and the statements ended during step 1: %w", l.def.name, err)
	}
	d.Left, d.RebuildsStarted, d.StatementsEnded = n, &started, &ended
	return nil
}

func drainLast(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, l phaseLoop, poll time.Duration, sleep func(context.Context, time.Duration) bool) (backgroundDrained, bool, error) {
	d := backgroundDrained{Loop: l.def.name, How: l.drain.how, BoundSeconds: l.drain.bound.Seconds()}
	start := time.Now()
	n, err := l.owed(ctx, conn, js, nil, nil)
	if err != nil {
		return d, false, err
	}
	d.OwedAtStart, d.Left = n, n
	d.WaitedSeconds = time.Since(start).Seconds()
	zeros := 0
	if d.Left == 0 {
		zeros = 1
	}
	for zeros < 2 && (zeros == 1 || time.Since(start) <= l.drain.bound) && sleep(ctx, poll) {
		n, err = l.owed(ctx, conn, js, nil, nil)
		switch {
		case ctx.Err() != nil:
			d.FinalUnconfirmed = true
			return d, false, nil
		case err != nil:
			return d, false, err
		}
		d.Left, d.WaitedSeconds = n, time.Since(start).Seconds()
		if n > 0 {
			zeros = 0
		} else {
			zeros++
		}
	}
	d.FinalUnconfirmed = ctx.Err() != nil && zeros < 2
	return d, zeros == 2, nil
}

type owedDocument struct {
	id, project string
}

func owedDocuments(ctx context.Context, conn *pgx.Conn, def backgroundLoopDef) ([]owedDocument, error) {
	rows, err := conn.Query(ctx, `select o.artifact_id::text, coalesce(a.project_key, '') `+liveOwedDocuments+` order by o.artifact_id`)
	if err != nil {
		return nil, fmt.Errorf("%s: list its owed documents: %w", def.name, err)
	}
	docs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedDocument, error) {
		var d owedDocument
		err := row.Scan(&d.id, &d.project)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: list its owed documents: %w", def.name, err)
	}
	return docs, nil
}

func projectsOf(docs []owedDocument) []string {
	var projects []string
	for _, d := range docs {
		if d.project != "" {
			projects = append(projects, d.project)
		}
	}
	slices.Sort(projects)
	return slices.Compact(projects)
}

const setupDebtMinute = time.Minute

const setupDebtMargin = 2

func drainSetupDebts(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, defs []backgroundLoopDef, read documentReader, seen projectsSeen, poll time.Duration, now func() time.Time, sleep func(context.Context, time.Duration) bool) ([]backgroundDebt, error) {
	loops, err := drainedLoops(defs, "step 0's setup wait")
	if err != nil {
		return nil, err
	}
	loops, skipped, err := servedLoops(ctx, conn, loops)
	if err != nil {
		return nil, err
	}
	type owing struct {
		phaseLoop
		debt      *backgroundDebt
		done      bool
		draining  bool
		quietAt   time.Duration
		quietLeft int64
		apart     []string
	}
	var debts []*owing
	for _, l := range skipped {
		debts = append(debts, &owing{phaseLoop: l, done: true, debt: &backgroundDebt{Loop: l.def.name, Unit: l.def.unit, Skipped: l.def.lane.why}})
	}
	for _, l := range loops {
		if l.drain.recordOnly {
			continue
		}
		mark, err := l.startMark(ctx, conn)
		if err != nil {
			return nil, err
		}
		n, err := l.owed(ctx, conn, js, mark, nil)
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
	if !slices.ContainsFunc(debts, func(o *owing) bool { return !o.done }) {
		return answer(), nil
	}
	start := now()
	for _, o := range debts {
		if !o.drain.readDocuments || o.debt.OwedAtStart == 0 {
			continue
		}
		docs, visible, err := o.owedReads(ctx, conn, seen)
		if err != nil {
			return nil, err
		}
		reads := readDocuments(ctx, docs, visible, read)
		o.apart = reads.apart
		o.debt.Read, o.debt.ReadFailed, o.debt.Refused = reads.done, reads.failed, reads.refused
		o.debt.SetApartCount, o.debt.SetApart = len(reads.apart), reads.setApart
		o.quietLeft -= int64(len(reads.apart))
	}
	var left []string
	for {
		pending := 0
		for _, o := range debts {
			if o.done {
				continue
			}
			d := o.debt
			n, err := o.owed(ctx, conn, js, d.Mark, o.apart)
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
			case !o.draining && waited > o.drain.beganWithin():
				o.done = true
				left = append(left, fmt.Sprintf("%s: none of the %d %s owed at its start drained within %s%s",
					d.Loop, d.OwedAtStart, d.Unit, o.drain.beganWhy(), refusedReads(d.ReadFailed, d.Refused)))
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

func (d phaseDrain) beganWithin() time.Duration {
	return max(d.begin, d.bound)
}

func (d phaseDrain) beganWhy() string {
	if d.begin > d.bound {
		return fmt.Sprintf("its begin bound, %s, which covers the server's %s", d.begin, d.beginPeriod)
	}
	return fmt.Sprintf("its step 1 bound, %s", d.bound)
}

func setupBoundWhy(d backgroundDebt, drain phaseDrain) string {
	if d.BoundSeconds > drain.bound.Seconds() {
		return fmt.Sprintf("%.0f s before it began draining, then %d times the time its first minute's %.2f %s a second gives the work", d.DrainStartSeconds, setupDebtMargin, d.RatePerSecond, d.Unit)
	}
	return fmt.Sprintf("its step 1 bound, %s, longer than the %.0f s before it began draining and %d times the time its first minute's %.2f %s a second gives the work",
		drain.bound, d.DrainStartSeconds, setupDebtMargin, d.RatePerSecond, d.Unit)
}

const refusedKept = 10

type documentReads struct {
	done, failed int
	refused      []string
	apart        []string
	setApart     []setApartRead
	unread       int
}

func readDocuments(ctx context.Context, docs []owedDocument, seen map[string]bool, read documentReader) documentReads {
	var mu sync.Mutex
	var wg sync.WaitGroup
	var r documentReads
	next := make(chan owedDocument)
	for range min(phaseDrainReaders, len(docs)) {
		wg.Go(func() {
			for doc := range next {
				status, err := read(ctx, doc.id)
				visible, known := seen[doc.project]
				mu.Lock()
				r.done++
				switch {
				case err != nil:
					r.refuse(doc.id + ": " + err.Error())
				case status == http.StatusOK:
				case status == http.StatusGone || (status == http.StatusNotFound && known && !visible):
					r.apart = append(r.apart, doc.id)
					if len(r.setApart) < refusedKept {
						r.setApart = append(r.setApart, setApartRead{ID: doc.id, Answer: status, Project: doc.project})
					}
				case status == http.StatusNotFound && known:
					r.refuse(fmt.Sprintf("%s: answered 404 in project %s, which the reader sees", doc.id, doc.project))
				default:
					r.refuse(fmt.Sprintf("%s: answered %d", doc.id, status))
				}
				mu.Unlock()
			}
		})
	}
	handed := 0
	for _, doc := range docs {
		if ctx.Err() != nil {
			break
		}
		select {
		case next <- doc:
			handed++
		case <-ctx.Done():
		}
	}
	close(next)
	wg.Wait()
	r.unread = len(docs) - handed
	return r
}

func (r *documentReads) refuse(refusal string) {
	r.failed++
	if len(r.refused) < refusedKept {
		r.refused = append(r.refused, refusal)
	}
}

func refusals(failed int, refused []string) string {
	if failed > len(refused) {
		return fmt.Sprintf("%d refused, the first %d: %s", failed, len(refused), strings.Join(refused, ", "))
	}
	return fmt.Sprintf("%d refused: %s", failed, strings.Join(refused, ", "))
}

func refusedReads(failed int, refused []string) string {
	if failed == 0 {
		return ""
	}
	return "; of its reads, " + refusals(failed, refused)
}

func unreadDocuments(unread int) string {
	if unread == 0 {
		return ""
	}
	return fmt.Sprintf("; %d of its owed documents were not read by its bound", unread)
}

func (d backgroundDebt) logLine(apiPods int) string {
	if d.Skipped != "" {
		return fmt.Sprintf("setup wait: %s: not drained: %s", d.Loop, d.Skipped)
	}
	return fmt.Sprintf("setup wait: %s: %d %s owed at the start, %d read (%d refused), %d left after the first minute (%.2f a second on %d api pods), 0 after %.0f s of its %.0f s bound%s",
		d.Loop, d.OwedAtStart, d.Unit, d.Read, d.ReadFailed, d.AfterMinute, d.RatePerSecond, apiPods, d.WaitedSeconds, d.BoundSeconds, apartClause(d.OwedDeleted, d.OwedNoRow, d.SetApartCount))
}

func (d backgroundDrained) logLine() string {
	if d.Skipped != "" {
		return fmt.Sprintf("%s: not drained: %s", d.Loop, d.Skipped)
	}
	if d.FinalUnconfirmed {
		return fmt.Sprintf("%s: %d owed at the drain's start, final count unconfirmed: step 1's total bound left no final read; last read %d at %.3f s of its %.0f s bound (%s)%s",
			d.Loop, d.OwedAtStart, d.Left, d.WaitedSeconds, d.BoundSeconds, d.How, apartClause(d.OwedDeleted, d.OwedNoRow, d.SetApartCount))
	}
	if d.RebuildsStarted != nil && d.StatementsEnded != nil {
		return fmt.Sprintf("%s: %d owed at step 1's start, %d at its end, recorded and not waited for: %d graph rebuilds started during it and still running, %d tables whose last rebuild or cleanup ended during it (%s)",
			d.Loop, d.OwedAtStart, d.Left, *d.RebuildsStarted, *d.StatementsEnded, d.How)
	}
	return fmt.Sprintf("%s: %d owed at the drain's start, %d left after %.0f s of its %.0f s bound (%s)%s",
		d.Loop, d.OwedAtStart, d.Left, d.WaitedSeconds, d.BoundSeconds, d.How, apartClause(d.OwedDeleted, d.OwedNoRow, d.SetApartCount))
}

func apartClause(deleted, noRow *int64, byReads int) string {
	if deleted == nil || noRow == nil {
		return ""
	}
	return fmt.Sprintf("; set apart for the hourly sweep: %d deleted, %d with no document row, %d by a read (410, or 404 hidden from the reader)", *deleted, *noRow, byReads)
}

func phaseLoops() []string {
	var names []string
	for _, def := range backgroundLoops {
		if def.class.drained() {
			names = append(names, def.name)
		}
	}
	for _, l := range lastLoops(backgroundLoops) {
		names = append(names, l.def.name)
	}
	return slices.Clip(names)
}

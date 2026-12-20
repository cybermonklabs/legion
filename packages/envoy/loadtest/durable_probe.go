package main

// The editors' durable probe (README "Editors"): it times each marker an editor sends from its send
// to the commit of the doc_updates row that holds it.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// durableProbeQuery finds a marker's row and the commit time of the transaction that stored it:
// $1 the document, $2 the version floor, $3 the marker. The time is pg_xact_commit_timestamp
// (track_commit_timestamp on) of the row's copy in public.loadtest_doc_update_commits, which
// commit-trigger.sql's trigger inserts in the storing transaction and nothing rewrites. The
// doc_updates row's own xmin is no store time: Dispatch rewrites the row in place when a guarded
// landing moves parked bytes out of it (landedGuardRewrites) or a refusal cuts bytes out of it
// (RefuseGuarded), which gives it the rewrite's xmin, and compaction folds it after compactTail.
// A marker row with no copy matches nothing, so its marker stays pending and is counted not found.
const durableProbeQuery = `select d.version, pg_xact_commit_timestamp(c.xmin) from doc_updates d join public.loadtest_doc_update_commits c on c.artifact_id = d.artifact_id and c.version = d.version where d.artifact_id = $1::text::uuid and d.version > $2 and position($3 in d.update) > 0`

// durableGiveUp is how long the probe looks for a marker before it counts it not found.
const durableGiveUp = 60 * time.Second

// durableProbe finds each marker's row in doc_updates, every 10 ms, over its own direct
// connection, on the documents that have a marker pending only. A marker's store time is its row's
// commit time, not the time the look that found it answers, which can come long after the commit.
// A marker's floor is the highest version the probe has seen on its document before the marker
// was sent: a row that committed before the send cannot hold it.
type durableProbe struct {
	conn *pgx.Conn

	mu      sync.Mutex
	floors  map[string]int64
	pending []pendingMarker
	found   []float64
	// foundByMarker is each in-window marker's send-to-commit time, by the marker's number.
	foundByMarker map[int64]float64
}

type pendingMarker struct {
	doc      string
	marker   []byte
	number   int64
	sent     time.Time
	inWindow bool
	floor    int64
}

// newDurableProbe connects over url, the direct Postgres URL, checks that the server keeps commit
// times (track_commit_timestamp on) and that commit-trigger.sql's doc_updates trigger is installed,
// and reads each document's highest version, before any editor sends.
func newDurableProbe(ctx context.Context, url string, docs []string) (*durableProbe, error) {
	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := connectAs(connectCtx, url, "loadgen-durable-probe")
	if err != nil {
		return nil, err
	}
	// fail closes the connection and answers err: the probe keeps it only once every check passes.
	fail := func(err error) (*durableProbe, error) {
		conn.Close(context.Background())
		return nil, err
	}
	var commitTimes string
	if err := conn.QueryRow(connectCtx, `select current_setting('track_commit_timestamp')`).Scan(&commitTimes); err != nil {
		return fail(fmt.Errorf("read track_commit_timestamp: %w", err))
	}
	if commitTimes != "on" {
		return fail(fmt.Errorf("track_commit_timestamp is %s on this Postgres: the probe times each marker to its row's commit (pg_xact_commit_timestamp)", commitTimes))
	}
	var copies bool
	if err := conn.QueryRow(connectCtx, `select exists (select 1 from pg_trigger where tgname = 'loadtest_doc_update_commits' and tgrelid = 'public.doc_updates'::regclass and tgenabled <> 'D') and to_regclass('public.loadtest_doc_update_commits') is not null`).Scan(&copies); err != nil {
		return fail(fmt.Errorf("read whether commit-trigger.sql's doc_updates trigger is installed: %w", err))
	}
	if !copies {
		return fail(fmt.Errorf("this Postgres has no public.loadtest_doc_update_commits trigger on doc_updates (commit-trigger.sql, which loadgen seed-finish installs and loadgen trigger-sql prints): the probe reads each marker's store commit from it, since a rewrite of a doc_updates row moves the row's own xmin"))
	}
	p := &durableProbe{conn: conn, floors: map[string]int64{}, foundByMarker: map[int64]float64{}}
	rows, err := conn.Query(connectCtx, `select artifact_id::text, max(version) from doc_updates where artifact_id = any($1::text[]::uuid[]) group by artifact_id`, docs)
	if err != nil {
		return fail(err)
	}
	for rows.Next() {
		var doc string
		var version int64
		if err := rows.Scan(&doc, &version); err != nil {
			rows.Close()
			return fail(err)
		}
		p.floors[doc] = version
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return p, nil
}

// add registers marker, the marker number, sent at sent on doc.
func (p *durableProbe) add(doc, marker string, number int64, sent time.Time, inWindow bool) {
	p.mu.Lock()
	p.pending = append(p.pending, pendingMarker{doc: doc, marker: []byte(marker), number: number, sent: sent, inWindow: inWindow, floor: p.floors[doc]})
	p.mu.Unlock()
}

// loop looks for the pending markers every 10 ms, one pipelined batch of durableProbeQuery per
// look, until ctx ends.
func (p *durableProbe) loop(ctx context.Context) {
	defer p.conn.Close(context.Background())
	t := time.NewTicker(10 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		p.mu.Lock()
		look := slices.Clone(p.pending)
		p.mu.Unlock()
		if len(look) == 0 {
			continue
		}
		batch := &pgx.Batch{}
		for _, m := range look {
			batch.Queue(durableProbeQuery, m.doc, m.floor, m.marker)
		}
		results := p.conn.SendBatch(ctx, batch)
		answers := make([]probeAnswer, len(look))
		for i := range look {
			if err := results.QueryRow().Scan(&answers[i].version, &answers[i].committed); err != nil {
				answers[i].version = -1
			}
		}
		_ = results.Close()
		if ctx.Err() != nil {
			return
		}
		p.settle(answers, time.Now())
	}
}

// probeAnswer is one look's answer for one pending marker: the version of the row that holds it,
// -1 when no row does yet, and that row's commit time.
type probeAnswer struct {
	version   int64
	committed time.Time
}

// settle takes one look's answers, which answer p.pending's first len(answers) markers in order,
// at now: a marker found records its store wait, from its send to its row's commit, and leaves
// pending, as does a marker sent more than durableGiveUp before now.
func (p *durableProbe) settle(answers []probeAnswer, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// p.pending may have grown since the look was taken; its first len(answers) entries are the look.
	kept := p.pending[:0]
	for i, m := range p.pending {
		if i < len(answers) && answers[i].version >= 0 {
			if m.inWindow {
				ms := float64(answers[i].committed.Sub(m.sent)) / 1e6
				p.found = append(p.found, ms)
				p.foundByMarker[m.number] = ms
			}
			p.floors[m.doc] = max(p.floors[m.doc], answers[i].version)
			continue
		}
		if now.Sub(m.sent) > durableGiveUp {
			continue
		}
		kept = append(kept, m)
	}
	p.pending = kept
}

func (p *durableProbe) foundMs() []float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.found)
}

func (p *durableProbe) foundByMarkerMs() map[int64]float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.foundByMarker)
}

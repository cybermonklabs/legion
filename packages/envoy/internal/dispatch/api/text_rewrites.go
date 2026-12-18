package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// text_rewrites.go reads the `rewrite` every read of an ask carries (model.TextRewrite). It is
// read beside the rest of what a read attaches, never by a write, never into an event payload,
// and never at a cut (queueAskReadDetails, loadAskEditsAndRewrite):
//
//   - A rewritten ask's comes from its newest ask.edited, where that edit is a rewrite; an edit
//     after the rewrite that is no rewrite of its own leaves the wording the agent's again, and
//     the ask carries no rewrite. Its original is the wording the edit replaced, or, for a refine,
//     the wording before the run's first rewrite, which the refine's record holds. Its
//     instructions are the edit's reason, and its reason the sentences of the rules it kept
//     against them (keptSentences).
//   - A person's Rewrite that runs, or failed after the wording was last written, reads from
//     ask_rewrites: rewriting until its run stopped (stoppedRun), failed after.

// askRewriteBound is how long a person's Rewrite may run before a read takes it for one that
// stopped, and a new request replaces it, where its row has no heartbeat, as a run of the build
// before the heartbeat has none: twice a model call's bound (reviewer.DefaultTimeout, its wait for
// the pacer included) and a minute more. A run is rewriting only until its first rewrite is
// written or fails; its wait for the side question's answer, and its refine, come after. It is
// also the bound of the run's draft stream.
func askRewriteBound() time.Duration {
	return 2*reviewer.DefaultTimeout + time.Minute
}

// askRewriteStopped is the reason a run a stopped process left reads with.
const askRewriteStopped = "the rewrite did not finish"

// runHeartbeat is how often a running Rewrite writes its row's heartbeat (modelrun.Beat), and
// runHeartbeatLapse how long a heartbeat may go unwritten, three beats, before the run is taken for
// one whose process stopped.
const (
	runHeartbeat      = 5 * time.Second
	runHeartbeatLapse = 15 * time.Second
)

// stoppedRun is the one condition that says the run of the row alias names stopped, which every
// place that asks reads: it has not finished, and its heartbeat lapsed, or, for a row with no
// heartbeat of its run, it started bound or longer ago. A heartbeat is the run's only at or after
// its start: this build sets both in the statement that starts a run, while the build before the
// heartbeat writes none and its upsert leaves the one an earlier run of the row wrote, which
// would read its run as stopped at once during a rolling deploy.
func stoppedRun(alias string, bound time.Duration) string {
	return fmt.Sprintf("(%[1]s.finished_at is null and coalesce(case when %[1]s.heartbeat_at >= %[1]s.started_at "+
		"then %[1]s.heartbeat_at < now() - interval '%[2]s' end, %[1]s.started_at <= now() - interval '%[3]s'))",
		alias, intervalOf(runHeartbeatLapse), intervalOf(bound))
}

// stoppedAt is when the run of a row read as stopped stopped: its heartbeat's lapse, or, for a row
// with no heartbeat of its run (stoppedRun), the end of its bound after its start.
func stoppedAt(startedAt time.Time, heartbeatAt *time.Time, bound time.Duration) time.Time {
	if heartbeatAt != nil && !heartbeatAt.Before(startedAt) {
		return heartbeatAt.Add(runHeartbeatLapse)
	}
	return startedAt.Add(bound)
}

// askRewritesStatement reads, $1 the ask ids, each ask's newest ask.edited and its ask_rewrites
// row, for the asks that have a rewrite's edit or a row, and whether the row's run still runs
// (stoppedRun). The edits are read by ask id in a materialized step of their own, as the other
// present ask reads do: its type and its payload->>'id' are the predicate and the key of the
// partial index events_ask_payload_id, so the read seeks that index by ask id rather than scanning
// events in id order for each ask.
var askRewritesStatement = `
	with edits as materialized (
		select e.id, e.created_at, e.payload
		from events e
		where e.type = 'ask.edited' and e.payload->>'id' = any($1::uuid[]::text[])
	),
	newest as (
		select distinct on (payload->>'id') payload->>'id' as ask_id, created_at, payload
		from edits
		order by payload->>'id', id desc
	)
	select k.id::text, e.created_at, e.payload->'previous', e.payload->'rewrite',
		r.state, r.started_at, r.finished_at, r.heartbeat_at, r.original, coalesce(r.reason, ''), coalesce(r.instructions, ''),
		coalesce(r.state = 'rewriting' and not ` + stoppedRun("r", askRewriteBound()) + `, false)
	from unnest($1::uuid[]) as k(id)
	left join newest e on e.ask_id = k.id::text
	left join ask_rewrites r on r.ask_id = k.id
	where e.payload ? 'rewrite' or r.ask_id is not null`

// queueAskRewrites queues the read of the asks' rewrites in b, into into by ask id.
func queueAskRewrites(b *pgx.Batch, askIDs []string, into map[string]model.TextRewrite) {
	if len(askIDs) == 0 {
		return
	}
	bound := askRewriteBound()
	b.Queue(askRewritesStatement, askIDs).Query(func(rows pgx.Rows) error {
		return scanAskRewrites(rows, bound, into)
	})
}

// askEditsAndRewriteStatement reads, $1 one ask's id, every ask.edited of that ask, oldest first,
// each beside the ask's ask_rewrites row and whether its run still runs: the edits of the
// single-ask read and its rewrite in one statement (loadAskEditsAndRewrite). The edits are read
// by ask id in a materialized step, through events_ask_payload_id, as askRewritesStatement's are.
// An ask never edited answers one row, which holds no edit.
var askEditsAndRewriteStatement = `
	with edits as materialized (
		select e.id, e.created_at, e.payload
		from events e
		where e.type = 'ask.edited' and e.payload->>'id' = $1::text
	)
	select e.payload->'previous', e.payload->'edited_by', e.created_at, e.payload->'rewrite',
		r.state, r.started_at, r.finished_at, r.heartbeat_at, r.original, coalesce(r.reason, ''), coalesce(r.instructions, ''),
		coalesce(r.state = 'rewriting' and not ` + stoppedRun("r", askRewriteBound()) + `, false)
	from (select $1::text::uuid as id) k
	left join edits e on true
	left join ask_rewrites r on r.ask_id = k.id
	order by e.id`

// loadAskEditsAndRewrite reads every rewording of ask, oldest first, as loadAskEdits does, and
// stamps ask with its rewrite, where it has one, from the same statement
// (askEditsAndRewriteStatement): the single-ask read already reads the ask's ask.edited events for
// its edits, and the newest of them is the one a rewrite reads, so the rewrite costs that read no
// statement of its own (TestExpertPressStatementCounts). A read at a cut reads the edits alone,
// from the cut's own events (askEventsSource), and no rewrite.
func (s *server) loadAskEditsAndRewrite(ctx context.Context, q queryer, ask *model.Ask) ([]model.AskEdit, error) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return s.loadAskEdits(ctx, q, ask.ID)
	}
	bound := askRewriteBound()
	rows, err := q.Query(ctx, askEditsAndRewriteStatement, ask.ID)
	if err != nil {
		return nil, fmt.Errorf("load ask edits: %w", err)
	}
	defer rows.Close()
	edits := []model.AskEdit{}
	var rewrite *model.TextRewrite
	for rows.Next() {
		row := askRewriteRow{id: ask.ID}
		var editedBy []byte
		if err := rows.Scan(&row.previous, &editedBy, &row.editedAt, &row.rewrite, &row.state, &row.startedAt,
			&row.finishedAt, &row.heartbeatAt, &row.runOriginal, &row.reason, &row.instructions, &row.running); err != nil {
			return nil, fmt.Errorf("scan ask edit: %w", err)
		}
		if row.editedAt != nil {
			edit, err := askEditOf(row.previous, editedBy, *row.editedAt)
			if err != nil {
				return nil, err
			}
			edits = append(edits, edit)
		}
		// The rows come oldest first, so the last row's is the rewrite: the newest edit's, or the
		// run's.
		if rewrite, err = row.textRewrite(bound); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load ask edits: %w", err)
	}
	ask.Rewrite = rewrite
	return edits, nil
}

// readAskRewrites reads the rewrites of the asks ids names in one query on q, by ask id: an ask
// that carries none has no entry, and no ids cost no query. A Define of one ask reads its own
// rewrite so (the server's defineSubject), with no ask read to stamp.
func readAskRewrites(ctx context.Context, q queryer, ids []string) (map[string]model.TextRewrite, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	bound := askRewriteBound()
	rows, err := q.Query(ctx, askRewritesStatement, ids)
	if err != nil {
		return nil, err
	}
	rewrites := map[string]model.TextRewrite{}
	if err := scanAskRewrites(rows, bound, rewrites); err != nil {
		return nil, err
	}
	return rewrites, nil
}

// applyAskRewrites stamps each ask with its rewrite, where it has one.
func applyAskRewrites(asks []*model.Ask, rewrites map[string]model.TextRewrite) {
	for _, ask := range asks {
		if rewrite, held := rewrites[ask.ID]; held {
			ask.Rewrite = &rewrite
		}
	}
}

// scanAskRewrites reads askRewritesStatement's rows, whose bound was bound, into into by ask id.
func scanAskRewrites(rows pgx.Rows, bound time.Duration, into map[string]model.TextRewrite) error {
	defer rows.Close()
	for rows.Next() {
		var row askRewriteRow
		if err := rows.Scan(&row.id, &row.editedAt, &row.previous, &row.rewrite, &row.state, &row.startedAt,
			&row.finishedAt, &row.heartbeatAt, &row.runOriginal, &row.reason, &row.instructions, &row.running); err != nil {
			return err
		}
		rewrite, err := row.textRewrite(bound)
		if err != nil {
			return err
		}
		if rewrite != nil {
			into[row.id] = *rewrite
		}
	}
	return rows.Err()
}

// askRewriteRow is one row of askRewritesStatement: running is whether its run still runs.
type askRewriteRow struct {
	id                                 string
	editedAt                           *time.Time
	previous, rewrite                  []byte
	state                              *string
	startedAt, finishedAt, heartbeatAt *time.Time
	runOriginal                        []byte
	reason, instructions               string
	running                            bool
}

// textRewrite is the ask's rewrite as its two sources give it, nil for none: its newest
// ask.edited, where that edit is a rewrite, whose reason is the instructions the person gave it,
// and its ask_rewrites row, whose run is taken for one that stopped once the row says it no longer
// runs (stoppedRun, which bound is the age bound of).
func (row askRewriteRow) textRewrite(bound time.Duration) (*model.TextRewrite, error) {
	var (
		rewritten *model.TextRewrite
		// wordingAt is when an edit last wrote the ask's wording, zero where none did.
		wordingAt time.Time
	)
	if row.editedAt != nil {
		wordingAt = *row.editedAt
		if len(row.rewrite) > 0 && string(row.rewrite) != "null" {
			var (
				record   model.AskRewriteEdit
				previous model.AskEditPrevious
			)
			if err := json.Unmarshal(row.rewrite, &record); err != nil {
				return nil, fmt.Errorf("read the rewrite of ask %s: %w", row.id, err)
			}
			if err := json.Unmarshal(row.previous, &previous); err != nil {
				return nil, fmt.Errorf("read the original of ask %s: %w", row.id, err)
			}
			rewritten = &model.TextRewrite{
				State: model.RewriteRewritten, By: record.By, At: row.editedAt.UTC(), Instructions: record.Reason,
				Reason:   keptSentences(record.Kept),
				Original: model.TextWording{Body: previous.Question, Options: previous.Options, Multiple: previous.Multiple},
			}
			if record.Original != nil {
				rewritten.Original = *record.Original
			}
		}
	}
	if row.state == nil || row.startedAt == nil {
		return rewritten, nil
	}
	run := model.TextRewrite{By: model.RewriteByPerson, Instructions: row.instructions}
	if err := json.Unmarshal(row.runOriginal, &run.Original); err != nil {
		return nil, fmt.Errorf("read the original of ask %s's rewrite: %w", row.id, err)
	}
	switch {
	case *row.state == model.RewriteRewriting && row.running:
		run.State, run.At = model.RewriteRewriting, row.startedAt.UTC()
		return &run, nil
	case *row.state == model.RewriteRewriting && row.startedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, stoppedAt(*row.startedAt, row.heartbeatAt, bound).UTC(), askRewriteStopped
		return &run, nil
	case *row.state == model.RewriteFailed && row.finishedAt != nil && row.finishedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, row.finishedAt.UTC(), row.reason
		return &run, nil
	}
	return rewritten, nil
}

// keptSentences is the sentence of each rule of what a rewrite keeps that kept names, in its
// order and joined by a space (reviewer.Keep.Sentence), "" for none; a name of no rule tells
// nothing.
func keptSentences(kept []string) string {
	sentences := make([]string, 0, len(kept))
	for _, name := range kept {
		if sentence := reviewer.Keep(name).Sentence(); sentence != "" {
			sentences = append(sentences, sentence)
		}
	}
	return strings.Join(sentences, " ")
}

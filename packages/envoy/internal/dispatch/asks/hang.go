package asks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Beside is what a read carries of asks beside their rows. What is nil was not read.
type Beside struct {
	// Opened is the event that opened each ask, and Mentions how many things that the reader may see
	// refer to it.
	Opened   map[string]int64
	Mentions map[string]int
	// Parts gives the ids of the parts of an ask.
	Parts    func(model.Ask) refs.AskIDs
	Reworded map[string]model.TextRewrite
}

// Give gives each ask what was read of it. An ask that no event opened is an error.
func (b *Beside) Give(asks []*Ask) error {
	for _, ask := range asks {
		event, ok := b.Opened[ask.ID]
		if !ok {
			return missingOpening(ask.ID)
		}
		ask.OpenedEventID = &event
		if b.Mentions != nil {
			count := b.Mentions[ask.ID]
			ask.ReferencedByCount = &count
		}
		if b.Parts != nil {
			nameParts(ask, b.Parts(ask.Wire()))
		}
		if rewording, held := b.Reworded[ask.ID]; held {
			ask.Rewrite = &rewording
		}
	}
	return nil
}

// Describe gives the asks of a write or of an event what a read of them carries beside their rows,
// but for a rewording by a model.
func (r *Reads) Describe(ctx context.Context, who model.Actor, asks []*Ask) error {
	return r.beside(ctx, who, asks, parted)
}

// opened gives each ask the event that opened it.
func (r *Reads) opened(ctx context.Context, asks []*Ask) error {
	return r.beside(ctx, model.Actor{}, asks, opening)
}

func (r *Reads) beside(ctx context.Context, who model.Actor, asks []*Ask, hangs hanging) error {
	batch := &pgx.Batch{}
	give := r.hang(ctx, batch, who, distinctIDs(asks), hangs, false)
	if err := r.Send(ctx, batch); err != nil {
		return err
	}
	return give(asks)
}

func (r *Reads) hang(ctx context.Context, b *pgx.Batch, who model.Actor, ids []string, hangs hanging, planned bool) func(asks []*Ask) error {
	beside := &Beside{Opened: make(map[string]int64, len(ids))}
	if len(ids) == 0 {
		return beside.Give
	}
	refused := r.queueAsOwner(ctx, b, store.OwnerReadsAskOpenings, func(b *pgx.Batch) error {
		events.QueueOpenedEventIDs(ctx, b, ids, beside.Opened)
		return nil
	})
	give := func(asks []*Ask) error {
		if refused != nil {
			return refused
		}
		return beside.Give(asks)
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		return give
	}
	if hangs >= reworded {
		beside.Reworded = map[string]model.TextRewrite{}
		r.queueRewordings(b, ids, beside.Reworded)
	}
	restoreMode := func() {}
	if planned {
		restoreMode = store.QueuePlanCacheMode(b, "force_generic_plan")
	}
	if hangs >= mentioned {
		beside.Mentions = make(map[string]int, len(ids))
		refused = errors.Join(refused, r.queueMentions(ctx, b, who, ids, beside.Mentions))
	}
	if hangs >= parted {
		beside.Parts = refs.QueueAskPartRows(b, ids)
	}
	restoreMode()
	return give
}

func (r *Reads) queueMentions(ctx context.Context, b *pgx.Batch, who model.Actor, ids []string, mentions map[string]int) error {
	if who.Viewer == nil {
		viewer, err := r.Viewer(ctx)
		if err != nil {
			return err
		}
		who.Viewer = &viewer
	}
	return r.queueAsOwner(ctx, b, store.OwnerCountsAskMentions, func(b *pgx.Batch) error {
		return refs.QueueAskBacklinkCounts(ctx, b, who, ids, mentions)
	})
}

func (r *Reads) queueAsOwner(ctx context.Context, b *pgx.Batch, rule store.OwnerRule, queue func(b *pgx.Batch) error) error {
	if !store.RunsAsRequest(r.tx) {
		return queue(b)
	}
	var refused error
	err := store.QueueReadAsOwner(ctx, r.tx, b, rule, func(b *pgx.Batch) { refused = queue(b) })
	return errors.Join(err, refused)
}

func distinctIDs(asks []*Ask) []string {
	ids, seen := make([]string, 0, len(asks)), make(map[string]struct{}, len(asks))
	for _, ask := range asks {
		if _, found := seen[ask.ID]; !found {
			seen[ask.ID] = struct{}{}
			ids = append(ids, ask.ID)
		}
	}
	return ids
}

func nameParts(ask *Ask, ids refs.AskIDs) {
	ask.Revision = ids.Revision
	for option := range ask.Options {
		ask.Options[option].ID = ids.Options[option]
	}
	if ask.Answer != nil {
		ask.Answer.ID = ids.Answer
	}
}

func (r *Reads) queueRewordings(batch *pgx.Batch, ids []string, into map[string]model.TextRewrite) {
	batch.Queue(rows.RewordingsUnchecked, ids, r.RewriteBound).Query(func(found pgx.Rows) error {
		for found.Next() {
			if err := r.ScanRewording(found, into); err != nil {
				return err
			}
		}
		return found.Err()
	})
}

// RewordingsUnchecked are the newest rewordings by a model of the asks with the ids, for each that has one.
func (r *Reads) RewordingsUnchecked(ctx context.Context, ids []string) (map[string]model.TextRewrite, error) {
	batch := &pgx.Batch{}
	reworded := map[string]model.TextRewrite{}
	r.queueRewordings(batch, ids, reworded)
	return reworded, r.Send(ctx, batch)
}

// ScanRewording reads a row of rows.RewordingsUnchecked, and puts the rewording that it tells of into into.
func (r *Reads) ScanRewording(found pgx.Row, into map[string]model.TextRewrite) error {
	var row rewordingRow
	if err := found.Scan(&row.id, &row.editedAt, &row.previous, &row.rewrite, &row.state, &row.startedAt,
		&row.finishedAt, &row.heartbeatAt, &row.runOriginal, &row.reason, &row.instructions, &row.running); err != nil {
		return err
	}
	rewording, err := r.rewordingOf(row)
	if err == nil && rewording != nil {
		into[row.id] = *rewording
	}
	return err
}

const rewordingStopped = "the rewrite did not finish"

func (r *Reads) stoppedAt(startedAt time.Time, heartbeatAt *time.Time) time.Time {
	if heartbeatAt != nil && !heartbeatAt.Before(startedAt) {
		return heartbeatAt.Add(rows.RewriteHeartbeatLapse)
	}
	return startedAt.Add(r.RewriteBound)
}

type rewordingRow struct {
	id                                 string
	editedAt                           *time.Time
	previous, rewrite                  []byte
	state                              *string
	startedAt, finishedAt, heartbeatAt *time.Time
	runOriginal                        []byte
	reason, instructions               string
	running                            bool
}

func (r *Reads) rewordingOf(row rewordingRow) (*model.TextRewrite, error) {
	var (
		rewritten *model.TextRewrite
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
				Reason:       r.Kept(record.Kept),
				Original:     model.TextWording{Body: previous.Question, Options: previous.Options, Multiple: previous.Multiple},
				BlockReceipt: record.BlockReceipt,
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
		run.State, run.At, run.Reason = model.RewriteFailed, r.stoppedAt(*row.startedAt, row.heartbeatAt).UTC(), rewordingStopped
		return &run, nil
	case *row.state == model.RewriteFailed && row.finishedAt != nil && row.finishedAt.After(wordingAt):
		run.State, run.At, run.Reason = model.RewriteFailed, row.finishedAt.UTC(), row.reason
		return &run, nil
	}
	return rewritten, nil
}

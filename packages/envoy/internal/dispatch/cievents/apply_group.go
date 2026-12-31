package cievents

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The reasons a batch goes back to its savepoint and is applied one message at a time: the database
// refused one of its statements (BackRefused), or another transaction stored a row or a claim
// between the batch's read of it and its write (BackOvertaken).
const (
	BackRefused   = "refused"
	BackOvertaken = "overtaken"
)

type step interface {
	name() string
	keys() []string
	queueReads(b *pgx.Batch)
	decide() decided
}

type decided struct {
	applied Applied
	hold    *write
	writes  []write
}

type write struct {
	what   string
	sql    string
	args   []any
	stores bool
}

func queueHeld(b *pgx.Batch, found *bool, what string, into []any, sql string, args ...any) {
	*found = false
	b.Queue(sql, args...).QueryRow(func(row pgx.Row) error {
		err := row.Scan(into...)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cievents: %s: %w", what, err)
		}
		*found = true
		return nil
	})
}

func unreadable(msg Message, err error) error {
	return fmt.Errorf("%w: %s %d: %w", ErrPoison, msg.Subject, msg.StreamSeq, err)
}

func applyPlanned(plan func(msg Message) (step, error)) func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	return func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
		planned, err := plan(msg)
		if err != nil {
			return Applied{}, err
		}
		return applyStep(ctx, tx, planned)
	}
}

func applyStep(ctx context.Context, tx pgx.Tx, s step) (Applied, error) {
	for range 2 {
		var reads pgx.Batch
		s.queueReads(&reads)
		if reads.Len() > 0 {
			if err := tx.SendBatch(ctx, &reads).Close(); err != nil {
				return Applied{}, err
			}
		}
		next := s.decide()
		stored, err := next.store(ctx, tx)
		if err != nil {
			return Applied{}, err
		}
		if stored {
			return next.applied, nil
		}
	}
	return Applied{}, fmt.Errorf("cievents: %s was inserted under its apply twice", s.name())
}

func (d decided) store(ctx context.Context, tx pgx.Tx) (bool, error) {
	writes := d.writes
	if d.hold != nil {
		writes = append([]write{*d.hold}, writes...)
	}
	for _, w := range writes {
		tag, err := tx.Exec(ctx, w.sql, w.args...)
		if err != nil {
			return false, fmt.Errorf("cievents: %s: %w", w.what, err)
		}
		if w.stores && tag.RowsAffected() != 1 {
			return false, nil
		}
	}
	return true, nil
}

type grouped struct {
	at      int
	msg     Message
	effect  string
	step    step
	claimed bool
	pending bool
	next    decided
	applied []Applied
}

func (g *grouped) refused() bool { return g.claimed && !g.pending }

func (g *grouped) result() Result {
	result := Result{Kind: g.msg.Kind, Replay: g.msg.Replayed, Repair: g.msg.Repair}
	if g.refused() {
		result.Refused, result.Err = RefusedDuplicate, &Refusal{Reason: RefusedDuplicate, Err: errApplied}
		return result
	}
	result.Applied = g.applied
	return result
}

func groupedOf(registry *Registry, at int, d decoded) *grouped {
	if d.err != nil || d.msg.Receipt != nil {
		return nil
	}
	handlers := registry.Handlers(d.msg.Kind)
	if len(handlers) != 1 || handlers[0].Plan == nil {
		return nil
	}
	planned, err := handlers[0].Plan(d.msg)
	if err != nil {
		return nil
	}
	return &grouped{at: at, msg: d.msg, effect: handlers[0].Effect, step: planned}
}

type goneBack struct {
	reason string
	err    error
}

func (g *goneBack) Error() string { return g.err.Error() }

func (g *goneBack) Unwrap() error { return g.err }

var errOvertaken = errors.New("cievents: another transaction stored a row of the batch between its read and its write")

const (
	saveBatch    = `savepoint ci_batch`
	restoreBatch = `rollback to savepoint ci_batch`
)

type batchApply struct {
	pool     *store.Pool
	tx       pgx.Tx
	registry *Registry
	messages []decoded
	results  []Result

	saved     int
	open      bool
	stretch   []*grouped
	rounds    [][]*grouped
	after     map[string]int
	overtaken bool
	held      []func()
}

func (b *batchApply) inGroups(ctx context.Context) error {
	for at := 0; at < len(b.messages); at++ {
		d := b.messages[at]
		if next := groupedOf(b.registry, at, d); next != nil {
			b.add(next)
			continue
		}
		if err := b.sendStretch(ctx); err != nil {
			return err
		}
		if receipts := receiptsFrom(b.messages[at:]); len(receipts) > 0 {
			if err := b.storeReceipts(ctx, at, receipts); err != nil {
				return err
			}
			at += len(receipts) - 1
			continue
		}
		if err := b.alone(ctx, at, d); err != nil {
			return err
		}
	}
	if err := b.sendStretch(ctx); err != nil {
		return err
	}
	for _, hold := range b.held {
		hold()
	}
	return nil
}

func (b *batchApply) add(next *grouped) {
	round := 0
	keys := append(next.step.keys(), "delivery:"+next.msg.ID)
	for _, key := range keys {
		round = max(round, b.after[key])
	}
	for _, key := range keys {
		b.after[key] = round + 1
	}
	if round == len(b.rounds) {
		b.rounds = append(b.rounds, nil)
	}
	b.rounds[round] = append(b.rounds[round], next)
	b.stretch = append(b.stretch, next)
}

func receiptsFrom(messages []decoded) []Message {
	var receipts []Message
	for _, d := range messages {
		if d.err != nil || d.msg.Receipt == nil {
			break
		}
		receipts = append(receipts, d.msg)
	}
	return receipts
}

func (b *batchApply) storeReceipts(ctx context.Context, at int, receipts []Message) error {
	applied, err := applyReceipts(ctx, b.tx, receipts)
	if err != nil {
		return err
	}
	for i, msg := range receipts {
		b.results[at+i] = Result{Kind: msg.Kind, Replay: msg.Replayed, Repair: msg.Repair}
		if applied[i].Changed {
			b.results[at+i].Applied = applied[i : i+1 : i+1]
		}
	}
	return nil
}

func (b *batchApply) alone(ctx context.Context, at int, d decoded) error {
	if hold := d.raw.Hold; b.open && hold != nil {
		d.raw.Hold = func(id, effect string, work func(HeldMessage)) {
			b.held = append(b.held, func() { hold(id, effect, work) })
		}
	}
	var err error
	b.results[at], err = applyOne(ctx, b.tx, b.registry, d, false)
	return err
}

func (b *batchApply) sendStretch(ctx context.Context) error {
	if len(b.stretch) == 0 {
		return nil
	}
	var group pgx.Batch
	if !b.open {
		b.open, b.saved = true, b.stretch[0].at
		group.Queue(saveBatch)
	}
	for i, round := range b.rounds {
		queueRoundReads(&group, round)
		if err := b.send(ctx, &group); err != nil {
			return err
		}
		group = pgx.Batch{}
		for _, g := range round {
			if !g.refused() {
				g.next = g.step.decide()
				g.applied = []Applied{g.next.applied}
			}
		}
		b.queueRoundWrites(&group, round)
		if i == len(b.rounds)-1 {
			for _, g := range b.stretch {
				if g.next.hold != nil {
					b.queueWrite(&group, *g.next.hold)
				}
			}
		}
	}
	if err := b.send(ctx, &group); err != nil {
		return err
	}
	for _, g := range b.stretch {
		b.results[g.at] = g.result()
	}
	b.stretch, b.rounds = nil, nil
	clear(b.after)
	return nil
}

func (b *batchApply) send(ctx context.Context, group *pgx.Batch) error {
	if group.Len() == 0 {
		return nil
	}
	if err := b.pool.SendTxBatchInOneTrip(ctx, b.tx, group).Close(); err != nil {
		return &goneBack{reason: BackRefused, err: err}
	}
	if b.overtaken {
		return &goneBack{reason: BackOvertaken, err: errOvertaken}
	}
	return nil
}

const readClaims = `select a.delivery_id is not null, h.delivery_id is not null
	from unnest($1::text[], $2::text[]) with ordinality m (delivery_id, effect, n)
	left join lateral (select delivery_id from applied_deliveries
		where delivery_id = m.delivery_id and effect = m.effect offset 0) a on true
	left join lateral (select delivery_id from ci_event_held
		where delivery_id = m.delivery_id and effect = m.effect offset 0) h on true
	order by m.n`

const claimEffects = `insert into applied_deliveries (delivery_id, effect)
	select delivery_id, effect from unnest($1::text[], $2::text[]) m (delivery_id, effect)
	on conflict (delivery_id, effect) do nothing`

func queueRoundReads(group *pgx.Batch, round []*grouped) {
	ids, effects := make([]string, len(round)), make([]string, len(round))
	for i, g := range round {
		ids[i], effects[i] = g.msg.ID, g.effect
	}
	group.Queue(readClaims, ids, effects).Query(func(rows pgx.Rows) error {
		for i := 0; rows.Next(); i++ {
			var claimed, held bool
			if err := rows.Scan(&claimed, &held); err != nil {
				return err
			}
			round[i].claimed, round[i].pending = claimed, claimed && held
		}
		return rows.Err()
	})
	for _, g := range round {
		g.step.queueReads(group)
	}
}

func (b *batchApply) queueRoundWrites(group *pgx.Batch, round []*grouped) {
	var ids, effects []string
	for _, g := range round {
		if !g.claimed {
			ids, effects = append(ids, g.msg.ID), append(effects, g.effect)
		}
	}
	if len(ids) > 0 {
		group.Queue(claimEffects, ids, effects).Exec(func(tag pgconn.CommandTag) error {
			b.overtaken = b.overtaken || tag.RowsAffected() != int64(len(ids))
			return nil
		})
	}
	for _, g := range round {
		if g.refused() {
			continue
		}
		for _, w := range g.next.writes {
			b.queueWrite(group, w)
		}
		if g.pending {
			group.Queue(dropHeldClaim, g.msg.ID, g.effect)
		}
		if readsDebt(g.msg, g.effect, g.applied[0]) {
			group.Queue(readDebt, g.msg.ID, g.msg.Kind).QueryRow(func(row pgx.Row) error {
				return row.Scan(&g.applied[0].Changed)
			})
		}
		if i, answer := receiptAnswer(g.msg, g.applied); answer != nil {
			group.Queue(answer.sql, answer.args...).Exec(func(tag pgconn.CommandTag) error {
				g.applied[i].Changed = g.applied[i].Changed || tag.RowsAffected() > 0
				return nil
			})
		}
	}
}

func (b *batchApply) queueWrite(group *pgx.Batch, w write) {
	group.Queue(w.sql, w.args...).Exec(func(tag pgconn.CommandTag) error {
		b.overtaken = b.overtaken || w.stores && tag.RowsAffected() != 1
		return nil
	})
}

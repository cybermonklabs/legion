package cievents

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const statusBeforeGap = 12

const presentPosition = ` from ci_event_positions p
	where p.durable in ('dispatch-ci-copies', 'dispatch-ci') and p.worker = 0
	order by (p.durable = 'dispatch-ci-copies') desc limit 1`

const presentEpoch = `(select p.stream_epoch` + presentPosition + `)`

const gapCanGrow = `exists (select 1 from ci_event_gaps g where g.closed_at is null and g.stream_epoch = ` + presentEpoch + `)`

const receiptsUnmatched = `exists (select 1 from ci_loss_recovery l where l.phase = 'waiting' and l.stream_epoch = ` + presentEpoch + `)`

var gapReads = `with newest as materialized (
	select g.id, g.gap_to from ci_event_gaps g where not ` + gapCanGrow + ` order by g.gap_to desc, g.id desc limit 1
), held as materialized (
	select o.repo, o.head_sha, c.context from newest
	cross join (select distinct lower(h.repo) as repo, h.head_sha from pull_request_heads h where h.state = 'open') o
	join ci_commit_statuses c on lower(c.repo) = o.repo and c.head_sha = o.head_sha
	where c.state is not null
		and coalesce(ci_status_proved_at(c.newer_at, c.status_read_at, true) < newest.gap_to, true)
), owed as materialized (
	select h.context from held h
	where exists (select 1 from ci_repair_needs n
			where n.need = 12 and lower(n.repo) = h.repo and n.head_sha = h.head_sha and n.object_name = h.context
				and (n.gave_up_at is null or n.gave_up_at > $1::timestamptz))
		or exists (select 1 from ci_receipt_debts u
			join ci_event_positions p on p.durable = $2 and p.worker = 0 and p.stream_epoch = u.stream_epoch
			where u.repo = h.repo and u.head_sha = h.head_sha and u.kind = 'status' and u.context = h.context
				and u.raw_stream = $3 and ` + uncoveredReceipt + `
				and (u.raw_seq > p.last_applied_seq
					or ` + recoveryOwes("$4", "$5") + `))
), unproved as materialized (
	select u.repo, u.head_sha, u.asked_at, u.ended_at from newest cross join (` + unprovedOpenHeads + `) u
), started as (
	update ci_event_gaps g set reads_started_at = $1::timestamptz, reads_ended_at = null
	where g.id = (select id from newest)
		and (g.reads_started_at is null and (exists (select 1 from held) or exists (select 1 from unproved))
			or g.reads_ended_at is not null and (exists (select 1 from owed) or exists (select 1 from unproved where ended_at is null)))
	returning g.id
), ended as (
	update ci_event_gaps g set reads_ended_at = $1::timestamptz
	where g.reads_started_at is not null and g.reads_ended_at is null and exists (select 1 from newest)
		and not exists (select 1 from started) and not exists (select 1 from owed) and not ` + receiptsUnmatched + `
		and not exists (select 1 from unproved where ended_at is null)
	returning g.id
)
select exists (select 1 from started), exists (select 1 from ended),
	(select count(*) from (select repo, head_sha from held
		union select repo, head_sha from unproved where ended_at is null or asked_at is not null) heads)`

func (s *RepairStep) endGaps(ctx context.Context) error {
	return s.underNeedsLimit(ctx, readOfGapEnds, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update ci_event_gaps g set closed_at = $1::timestamptz
			from (select p.stream_epoch, p.last_applied_published_at`+presentPosition+`) applied
			where g.closed_at is null and g.stream_epoch = applied.stream_epoch
				and g.gap_to < applied.last_applied_published_at`, s.now())
		return err
	})
}

func (s *RepairStep) noteGapReads(ctx context.Context, answersThrough, now time.Time) error {
	var started, ended bool
	var heads int
	stream := s.Publisher.CopyStream()
	if err := s.underNeedsLimit(ctx, readOfGapReads, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, gapReads, now, copyPositionKey(stream), stream, s.Waits.W.Microseconds(), answersThrough).
			Scan(&started, &ended, &heads)
	}); err != nil {
		return err
	}
	const endLine = "dispatch ci repair: the reads after a gap ended"
	switch {
	case started:
		s.log().Info("dispatch ci repair: the reads after a gap started", "heads", heads)
	case ended && heads > 0:
		s.log().Error(endLine, "heads", heads)
	case ended:
		s.log().Info(endLine, "heads", heads)
	}
	return nil
}

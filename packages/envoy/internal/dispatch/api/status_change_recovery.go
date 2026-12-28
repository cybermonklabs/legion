package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	pointChanged   = "changed"
	pointEvents    = "events"
	pointWithdrawn = "withdrawn"
	pointMoved     = "moved"
	pointFinished  = "finished"
	pointIssue     = "issue"
)

// above, so every json.Unmarshal of the point (resumedStatusChange, refuseStatusChangeKey,
type statusChangeRecovery struct {
	Changed   []statusChangeEntry `json:"changed"`
	Events    []int64             `json:"events"`
	Withdrawn []string            `json:"withdrawn"`
	Moved     []statusChangeMove  `json:"moved"`
	Finished  bool                `json:"finished"`
	Issue     *model.Issue        `json:"issue,omitempty"`
}

// UnmarshalJSON reads a recovery point for resumedStatusChange, refuseStatusChangeKey and
func (point *statusChangeRecovery) UnmarshalJSON(data []byte) error {
	type stored statusChangeRecovery
	if err := json.Unmarshal(data, (*stored)(point)); err != nil {
		return err
	}
	if point.Issue != nil {
		model.NormalizeIssueDependencies(&point.Issue.BlockedBy, &point.Issue.Needs)
	}
	for _, entry := range point.Changed {
		if entry.Issue != nil {
			model.NormalizeIssueDependencies(&entry.Issue.BlockedBy, &entry.Issue.Needs)
		}
	}
	return nil
}

func (point *statusChangeRecovery) holds(key string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry statusChangeEntry) bool { return entry.Key == key })
}

func (point *statusChangeRecovery) closes(named string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry statusChangeEntry) bool {
		return entry.Key == named && entry.Status == "done"
	})
}

func (point *statusChangeRecovery) fence(sequence int64) *issueWriteFence {
	own := map[int64]bool{}
	if point != nil {
		for _, id := range point.Events {
			own[id] = true
		}
	}
	return &issueWriteFence{sequence: sequence, own: own}
}

func (s *server) resumedStatusChange(ctx context.Context) (*statusChangeRecovery, error) {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed || claim.attempt == 1 {
		return nil, nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	var recovery json.RawMessage
	err = store.AsOwnerIn(ctx, pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select `+recoveryPointRead+` from request_keys where login = $1 and idempotency_key = $2 and attempt = $3
		`, claim.login, claim.key, claim.attempt).Scan(&recovery)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errRequestKeyTakenOver
	}
	if err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	if recovery == nil {
		return nil, nil
	}
	var point statusChangeRecovery
	if err := json.Unmarshal(recovery, &point); err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	return &point, nil
}

func markStatusChangeFinished(ctx context.Context, tx pgx.Tx, issue model.Issue) error {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed {
		return nil
	}
	encoded, err := json.Marshal(issue)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	var tag pgconn.CommandTag
	err = store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) error {
		var err error
		tag, err = tx.Exec(ctx, `
			update request_keys set recovery = recovery || jsonb_build_object('`+pointFinished+`', true, '`+pointIssue+`', $4::jsonb)
			where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
		`, claim.login, claim.key, claim.attempt, encoded)
		return err
	})
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRequestKeyTakenOver
	}
	return nil
}

func queueStatusChangeStep(
	b *store.WriteBatch, step *issueWriteCallStep, entries []statusChangeEntry, moved *statusChangeMove, namedLastSeq int,
	holdsNamed bool, withdrawn []string, events *[]int64,
) error {
	encoded, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	var encodedMove any
	if moved != nil {
		if encodedMove, err = json.Marshal(*moved); err != nil {
			return err
		}
	}
	claim := step.claim
	store.QueueAsOwner(b, store.OwnerMaintainsRequestKeys, func(b *store.WriteBatch) {
		b.Queue("write the recovery point of a status change", `
			with named as (
				select coalesce(array_agg(id order by id), '{}') as ids from events
				where $4 and issue_key = $5 and seq > $6
			), head as (
				update request_keys set recovery = jsonb_build_object(
					'`+pointEvents+`', coalesce(recovery -> '`+pointEvents+`', '[]') || to_jsonb(named.ids),
					'`+pointWithdrawn+`', coalesce(recovery -> '`+pointWithdrawn+`', '[]') || coalesce(to_jsonb($8::text[]), '[]'))
				from named
				where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
				returning named.ids
			), step as (
				insert into request_key_steps (login, idempotency_key, entry, moved)
				select $1, $2, e.entry, case when e.ord = 1 then $9::jsonb end
				from head, jsonb_array_elements($7::jsonb) with ordinality as e(entry, ord)
				order by e.ord
			)
			select ids from head
		`, claim.login, claim.key, claim.attempt, holdsNamed, step.named, namedLastSeq, encoded, withdrawn, encodedMove,
		).QueryRow(func(row pgx.Row) error {
			err := row.Scan(events)
			if errors.Is(err, pgx.ErrNoRows) {
				return errRequestKeyTakenOver
			}
			return err
		})
	})
	return nil
}

func (s *server) replayStatusChange(w http.ResponseWriter, r *http.Request, point statusChangeRecovery, _ []byte) {
	if point.Issue == nil {
		s.writeStatusChangeRefusal(w, r, errors.New("the recovery point of a finished status change holds no answer's issue"), point.Changed)
		return
	}
	s.writeStatusChangeAnswer(w, r, statusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}

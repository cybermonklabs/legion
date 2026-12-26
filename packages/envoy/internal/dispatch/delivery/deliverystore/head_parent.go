package deliverystore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var dueParentPullRequestsStatement = store.NewStatement("delivery.dueParentPullRequests", `
	select repo, number, head_sha, state from pull_request_heads
	where read_via is not null
	  and ((state = 'open' and (checked_at is null or checked_at <= $1))
	    or (state = 'merged' and checked_at is null))
	order by checked_at nulls first, repo, number limit $2`, store.Read)
var owedParentMovesStatement = store.NewStatement("delivery.owedParentMoves", `
	select o.repo, o.number, o.revision, pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via)
	from pull_request_moves_owed o
	left join pull_request_heads h on h.repo = o.repo and h.number = o.number
	order by o.repo, o.number`, store.Read)
var settleParentMoveStatement = store.NewStatement("delivery.settleParentMove", `delete from pull_request_moves_owed where repo = $1 and number = $2 and revision = $3`, store.Write)
var parentMoveDestinationStatement = store.NewStatement("delivery.parentMoveDestination", `select pull_request_heads_moves_to(repo, number, url, read_via) from pull_request_heads where repo = $1 and number = $2`, store.Read)
var parentMoveSurvivorStatement = store.NewStatement("delivery.parentMoveSurvivor", `select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`, store.Read)
var moveParentHeadStatement = store.NewStatement("delivery.moveParentHead", `update pull_request_heads set repo = $3, read_via = $1 where repo = $1 and number = $2`, store.Write)
var setParentReadViaStatement = store.NewStatement("delivery.setParentReadVia", `update pull_request_heads set read_via = $3 where repo = $1 and number = $2 and read_via is null`, store.Write)

// ParentRowCandidate identifies one queued parent-row move and its observed generation.
type ParentRowCandidate struct {
	Repo     string
	Number   int
	URLRepo  string
	Revision int64
}

// DueParentPullRequests lists the parent's open or unread merged heads that need refreshing.
func DueParentPullRequests(ctx context.Context, db any, readBefore time.Time, limit int) ([]deliverydata.HeadRecord, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.HeadRecord, error) {
		rows, err := dueParentPullRequestsStatement.Query(ctx, tx, readBefore, limit)
		if err != nil {
			return nil, fmt.Errorf("list the parent pull requests due a read: %w", err)
		}
		heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.HeadRecord, error) {
			var head deliverydata.HeadRecord
			err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.State)
			return head, err
		})
		if err != nil {
			return nil, fmt.Errorf("list the parent pull requests due a read: %w", err)
		}
		return heads, nil
	})
}

// OwedParentMoves reads queued row moves before orchestration checks GitHub installations.
func OwedParentMoves(ctx context.Context, db any) ([]ParentRowCandidate, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]ParentRowCandidate, error) {
		rows, err := owedParentMovesStatement.Query(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("list the rows owed a check of their move: %w", err)
		}
		owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ParentRowCandidate, error) {
			var candidate ParentRowCandidate
			var urlRepo *string
			err := row.Scan(&candidate.Repo, &candidate.Number, &candidate.Revision, &urlRepo)
			if urlRepo != nil {
				candidate.URLRepo = *urlRepo
			}
			return candidate, err
		})
		if err != nil {
			return nil, fmt.Errorf("list the rows owed a check of their move: %w", err)
		}
		return owed, nil
	})
}

// SettleParentMove removes only the generation whose destination was checked.
func SettleParentMove(ctx context.Context, db any, repo string, number int, revision int64) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := settleParentMoveStatement.Exec(ctx, tx, repo, number, revision)
		return err
	})
}

// ParentMoveDestination rechecks the current destination under the caller's head locks.
func ParentMoveDestination(ctx context.Context, tx pgx.Tx, repo string, number int) (*string, error) {
	var destination *string
	err := parentMoveDestinationStatement.QueryRow(ctx, tx, repo, number).Scan(&destination)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return destination, err
}

// ParentMoveSurvivor returns the existing destination spelling, if any.
func ParentMoveSurvivor(ctx context.Context, tx pgx.Tx, repo string, number int) (string, error) {
	var survivor string
	err := parentMoveSurvivorStatement.QueryRow(ctx, tx, repo, number).Scan(&survivor)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return survivor, err
}

// MoveParentHead changes the row key and retains the installation repository.
func MoveParentHead(ctx context.Context, tx pgx.Tx, from string, number int, to string) error {
	_, err := moveParentHeadStatement.Exec(ctx, tx, from, number, to)
	return err
}

// SetParentReadVia fills a missing installation repository on the surviving row.
func SetParentReadVia(ctx context.Context, tx pgx.Tx, survivor string, number int, readVia string) error {
	_, err := setParentReadViaStatement.Exec(ctx, tx, survivor, number, readVia)
	return err
}

package goingrun

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The approval modes of a run and of a person's setting.
const (
	ModeAsk        = "ask"
	ModeAutoReview = "auto_review"
)

// Modes lists every approval mode, in the order a reader shows them.
var Modes = []string{ModeAsk, ModeAutoReview}

// KnownMode reports whether mode is one of Modes.
func KnownMode(mode string) bool { return slices.Contains(Modes, mode) }

// shapeOf is the persisted shape of a run in mode: AutoReviewShape in Auto-review, else AskShape.
func shapeOf(mode string) int {
	if mode == ModeAutoReview {
		return AutoReviewShape
	}
	return AskShape
}

// SavedMode is the approval mode login saved for new conversations, ModeAsk where they saved none.
func SavedMode(ctx context.Context, q store.Queryer, login string) (string, error) {
	var mode string
	err := q.QueryRow(ctx, `select mode from user_going_settings where login = $1`, login).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModeAsk, nil
	}
	return mode, err
}

// SaveMode stores mode as login's approval mode for new conversations. It changes no run.
func SaveMode(ctx context.Context, tx pgx.Tx, login, mode string) error {
	if !KnownMode(mode) {
		return errors.New("unknown approval mode")
	}
	_, err := tx.Exec(ctx, `insert into user_going_settings (login, mode) values ($1, $2)
		on conflict (login) do update set mode = excluded.mode, updated_at = now()`, login, mode)
	return err
}

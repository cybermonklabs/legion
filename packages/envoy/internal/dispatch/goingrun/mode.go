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

func shapeOf(mode string) int {
	if mode == ModeAutoReview {
		return AutoReviewShape
	}
	return AskShape
}

// SavedMode is the approval mode login saved for new conversations, ModeAsk where they saved none.
func SavedMode(ctx context.Context, q store.Queryer, login string) (string, error) {
	var mode string
	err := q.QueryRow(ctx, `select `+savedModeSQL("$1"), login).Scan(&mode)
	return mode, err
}

func savedModeSQL(loginParam string) string {
	return `coalesce((select going_mode from people where email = ` + loginParam + `), '` + ModeAsk + `')`
}

// SaveMode stores mode as login's approval mode for new conversations. It changes no run.
func SaveMode(ctx context.Context, tx pgx.Tx, login, mode string) error {
	if !KnownMode(mode) {
		return errors.New("unknown approval mode")
	}
	saved, err := store.ExecLockWaitTag(ctx, tx, `update people set going_mode = $2 where email = $1`, login, mode)
	if err == nil && saved.RowsAffected() != 1 {
		err = errors.New("no person has this sign-in name")
	}
	return err
}

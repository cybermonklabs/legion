package indexupkeep

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The actions and outcomes of an option change, as its line names them.
const (
	optionOff   = "off"
	optionReset = "reset"

	optionDone          = "done"
	optionLockNotTaken  = "lock_not_taken"
	optionChangeFailure = "error"
)

// optionIsOff reports whether vacuum_index_cleanup, as the catalog holds it, skips the index pass:
// PostgreSQL takes the boolean's spellings for off.
func optionIsOff(value string) bool {
	switch strings.ToLower(value) {
	case "off", "false", "no", "0":
		return true
	}
	return false
}

// optionWait is an option change's lock wait: the configuration's OptionWait, or the constant.
func (u *Upkeep) optionWait() time.Duration {
	if u.config.OptionWait > 0 {
		return u.config.OptionWait
	}
	return OptionWait
}

// changeOption sets table's vacuum_index_cleanup off, or resets it to its default, in a transaction
// whose lock wait is the option wait, and logs the change: done, lock_not_taken when the table's
// lock did not come within the wait, so the next pass tries again, or error. It answers whether the
// change was made.
func (u *Upkeep) changeOption(ctx context.Context, table *catalogTable, action string) bool {
	outcome, err := u.alterOption(ctx, table, action)
	fields := []any{"table", table.qualified(), "action", action, "outcome", outcome}
	if err != nil {
		fields = append(fields, "error", err.Error())
	}
	u.log().Info(LineOption, fields...)
	return outcome == optionDone
}

func (u *Upkeep) alterOption(ctx context.Context, table *catalogTable, action string) (string, error) {
	statement := `alter table ` + pgx.Identifier{table.schema, table.name}.Sanitize()
	if action == optionOff {
		statement += ` set (vacuum_index_cleanup = off)`
	} else {
		statement += ` reset (vacuum_index_cleanup)`
	}
	tx, err := u.store.Pool.Begin(ctx)
	if err != nil {
		return optionChangeFailure, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, strconv.FormatInt(u.optionWait().Milliseconds(), 10)+"ms"); err != nil {
		return optionChangeFailure, err
	}
	if _, err := tx.Exec(ctx, statement); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return optionLockNotTaken, err
		}
		return optionChangeFailure, err
	}
	if err := tx.Commit(ctx); err != nil {
		return optionChangeFailure, err
	}
	return optionDone, nil
}

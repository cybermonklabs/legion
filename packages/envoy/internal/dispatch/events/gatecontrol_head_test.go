//go:build !gatecontrol

package events

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestTheAppendFailsOnTheControlSchema holds the append of the build without the gatecontrol tag
// to the schema it needs: its insert reads issue_resolved's ancestors and upserts issue_last_event,
// so on the control's schema (openControlSchema), which has neither, the appends fail and store no
// event. It is the negative control of the gatecontrol build's
// TestTheControlAppendWritesTheBaseRowOnTheControlSchema, whose appends succeed on that schema.
func TestTheAppendFailsOnTheControlSchema(t *testing.T) {
	t.Parallel()
	database := openControlSchema(t)
	_, err := appendInOneTransaction(t, database, NewBroker(), false, controlAppendPaths())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || (pgErr.Code != "42703" && pgErr.Code != "42P01") {
		t.Fatalf("append on the control's schema: %v, want an undefined column (42703) or table (42P01)", err)
	}
	var stored int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("the failed appends stored %d events, want none", stored)
	}
}

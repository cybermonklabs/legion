package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestOnlyAnEarlyStatementCancellationIsABackgroundGiveWay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		err     error
		gaveWay bool
	}{
		{"migration cancellation", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}, true},
		{"statement bound", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}, false},
		{"lock timeout", &pgconn.PgError{Code: pgerrcode.LockNotAvailable}, false},
		{"connection failure", errors.New("the test's broken connection"), false},
		{"successful statement", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := backgroundGiveWay(row.err)
			if errors.Is(got, ErrIndexBuildGaveWay) != row.gaveWay {
				t.Fatalf("give-way = %v, want marked %t", got, row.gaveWay)
			}
			if row.err != nil && !errors.Is(got, row.err) {
				t.Fatalf("the outcome lost its statement error: %v", got)
			}
		})
	}
}

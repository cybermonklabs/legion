//go:build testhooks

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
		{"unproven cancellation", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}, false},
		{"unproven localized timeout", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "annulation de la requête à cause du délai maximal"}, false},
		{"unproven localized cancellation", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "cancelando consulta devido a pedido do usuário"}, false},
		{"unproven statement bound", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}, false},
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
	marked := gaveWayError{&pgconn.PgError{Code: pgerrcode.QueryCanceled}}
	if got := backgroundGiveWay(marked); got != marked {
		t.Fatalf("an already classified give-way was wrapped again: %v", got)
	}
}

package legion

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestRefusedForGoodKeepsClasses22And23(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		code string
		keep bool
	}{
		{"invalid text representation", pgerrcode.InvalidTextRepresentation, true},
		{"datum version mismatch", pgerrcode.DataException[:2] + "P07", true},
		{"unique violation", pgerrcode.UniqueViolation, true},
		{"unlisted integrity constraint violation", pgerrcode.IntegrityConstraintViolation[:2] + "ZZZ", true},
		{"query canceled, regardless of caller", pgerrcode.QueryCanceled, false},
		{"serialization failure", pgerrcode.SerializationFailure, false},
		{"lock not available", pgerrcode.LockNotAvailable, false},
		{"context canceled", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pgErr := &pgconn.PgError{Code: tt.code}
			var err error = pgErr
			if tt.code == "" {
				err = context.Canceled
			}
			var want *pgconn.PgError
			if tt.keep {
				want = pgErr
			}
			if got := refusedForGood(fmt.Errorf("apply: %w", err)); got != want {
				t.Errorf("refusedForGood(%v) = %v, want %v", err, got, want)
			}
		})
	}
}

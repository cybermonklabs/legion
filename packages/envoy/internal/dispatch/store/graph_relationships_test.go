package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func graphRelationshipExec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, statement string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

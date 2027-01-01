//go:build testhooks

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestNoRequestReadsOrChangesThePauseOfTheKeyFill(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	request, err := openRequestPoolAtItsShare(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	ctx := WithViewer(t.Context(), Viewer{Person: "dave", Open: true})
	for _, statement := range []string{
		`select paused from public.key_fill_control`,
		`insert into public.key_fill_control (paused) values (false)`,
		`update public.key_fill_control set paused = false`,
		`delete from public.key_fill_control`,
	} {
		if _, err := request.Exec(ctx, statement); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s in a request: %v, want SQLSTATE 42501", statement, err)
		}
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var owner, granted int
	if err := tx.QueryRow(t.Context(), `select count(*) from public.key_fill_control`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `grant select on public.key_fill_control to dispatch_app; set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select count(*) from public.key_fill_control`).Scan(&granted); err != nil {
		t.Fatal(err)
	}
	if owner != 1 || granted != 0 {
		t.Errorf("the owner reads %d rows, and a request role with a grant %d; want 1, 0", owner, granted)
	}
}

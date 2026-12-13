package lockstep

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.MainEager(m))
}

func TestInsertionProofDistinguishesLookupAndWriteLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.OpenCopiesOff(t)
	if _, err := database.Pool.Exec(ctx, `
		create table lockstep_projection (id integer primary key, value text);
		insert into lockstep_projection values (1, 'held')
	`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, statement string
		write           bool
	}{
		{"access share", "lock table lockstep_projection in access share mode", false},
		{"row share", "lock table lockstep_projection in row share mode", false},
		{"row exclusive", "lock table lockstep_projection in row exclusive mode", true},
		{"share update exclusive", "lock table lockstep_projection in share update exclusive mode", true},
		{"share", "lock table lockstep_projection in share mode", true},
		{"share row exclusive", "lock table lockstep_projection in share row exclusive mode", true},
		{"exclusive", "lock table lockstep_projection in exclusive mode", true},
		{"access exclusive", "lock table lockstep_projection in access exclusive mode", true},
		{"plain read", "select id from lockstep_projection", false},
		{"source lookup", "select id from lockstep_projection for key share skip locked", false},
		{"share lookup", "select id from lockstep_projection for share skip locked", false},
		{"no key update lookup", "select id from lockstep_projection for no key update skip locked", false},
		{"cascade lookup", "select id from lockstep_projection for update skip locked", false},
		{"insert", "insert into lockstep_projection values (2, 'new')", true},
		{"update", "update lockstep_projection set value = 'new' where id = 1", true},
		{"delete", "delete from lockstep_projection where id = 1", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, row.statement); err != nil {
				t.Fatal(err)
			}
			var pid int64
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			insertion := &lockProofTB{TB: t}
			RequireStoppedAt(insertion, ctx, database, uint32(pid), row.name, &Hold{
				Name: "the node row", Step: StepNode, Unwritten: []string{"lockstep_projection"},
			})
			if got := len(insertion.errors) > 0; got != row.write {
				t.Errorf("insertion proof rejected %s = %t, want %t: %v", row.name, got, row.write, insertion.errors)
			}
			strict := &lockProofTB{TB: t}
			RequireStoppedAt(strict, ctx, database, uint32(pid), row.name, &Hold{
				Name: "the node row", Step: StepNode, Unlocked: []string{"lockstep_projection"},
			})
			if len(strict.errors) != 1 || !strings.Contains(strict.errors[0], "already holds a lock on lockstep_projection") {
				t.Errorf("the original no-lock proof admitted %s: %v", row.name, strict.errors)
			}
		})
	}

	t.Run("pending insert request", func(t *testing.T) {
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(ctx)
		if _, err := holder.Exec(ctx, `lock table lockstep_projection in share mode`); err != nil {
			t.Fatal(err)
		}
		writer := storetest.SingleConnection(t, database)
		var pid int64
		if err := writer.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := writer.Pool.Exec(ctx, `insert into lockstep_projection values (3, 'pending')`)
			done <- err
		}()
		if err, answered := storetest.WaitForQueuedBehind(t, holder, uint32(pid), done); answered {
			t.Fatalf("pending insert did not wait behind share lock: %v", err)
		}
		insertion := &lockProofTB{TB: t}
		RequireStoppedAt(insertion, ctx, database, uint32(pid), "pending insert", &Hold{
			Name: "the node row", Step: StepNode, Unwritten: []string{"lockstep_projection"},
		})
		if len(insertion.errors) != 1 || !strings.Contains(insertion.errors[0], "lockstep_projection") {
			t.Errorf("insertion proof did not reject ungranted insert lock: %v", insertion.errors)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the pending insert after the share lock releases", done); err != nil {
			t.Fatalf("pending insert after holder release: %v", err)
		}
	})
}

type lockProofTB struct {
	testing.TB
	errors []string
}

func (t *lockProofTB) Errorf(format string, args ...any) {
	t.errors = append(t.errors, fmt.Sprintf(format, args...))
}

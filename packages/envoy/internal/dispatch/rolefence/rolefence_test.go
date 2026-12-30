package rolefence_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/rolefence"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

func begin(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the effect's transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(t.Context()) })
	return tx
}

func commit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the effect: %v", err)
	}
}

func raise(t *testing.T, database *store.Store, role string, epoch uint64) error {
	t.Helper()
	tx := begin(t, database)
	if err := rolefence.Raise(t.Context(), tx, role, epoch); err != nil {
		if rollback := tx.Rollback(t.Context()); rollback != nil {
			t.Fatalf("roll the effect back: %v", rollback)
		}
		return err
	}
	commit(t, tx)
	return nil
}

func storedEpochs(t *testing.T, database *store.Store) map[string]uint64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select role, holder_epoch from role_epochs`)
	if err != nil {
		t.Fatalf("read the roles' epochs: %v", err)
	}
	epochs := map[string]uint64{}
	var role string
	var epoch uint64
	if _, err := pgx.ForEachRow(rows, []any{&role, &epoch}, func() error {
		epochs[role] = epoch
		return nil
	}); err != nil {
		t.Fatalf("read the roles' epochs: %v", err)
	}
	return epochs
}

func requireEpoch(t *testing.T, database *store.Store, role string, want uint64) {
	t.Helper()
	if got := storedEpochs(t, database)[role]; got != want {
		t.Errorf("the stored epoch of %s is %d, want %d", role, got, want)
	}
}

func TestRaiseKeepsTheHighestEpoch(t *testing.T) {
	t.Parallel()

	t.Run("higher, equal and lower", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		for _, step := range []struct {
			what       string
			epoch      uint64
			superseded bool
			stored     uint64
		}{
			{"the first epoch", 5, false, 5},
			{"a higher one", 7, false, 7},
			{"an equal one", 7, false, 7},
			{"a lower one", 6, true, 7},
			{"the highest again", 7, false, 7},
		} {
			before := storedEpochs(t, database)
			if err := rolefence.Check(t.Context(), database.Pool, "_.reviewer", step.epoch); errors.Is(err, rolefence.ErrSuperseded) != step.superseded || err != nil && !step.superseded {
				t.Errorf("the check of %s, %d, answers %v, want it superseded: %t", step.what, step.epoch, err, step.superseded)
			}
			if after := storedEpochs(t, database); !maps.Equal(before, after) {
				t.Errorf("the check of %s changed the stored epochs from %v to %v", step.what, before, after)
			}
			err := raise(t, database, "reviewer", step.epoch)
			if superseded := errors.Is(err, rolefence.ErrSuperseded); superseded != step.superseded || (err != nil && !superseded) {
				t.Errorf("%s, %d, answers %v, want it superseded: %t", step.what, step.epoch, err, step.superseded)
			}
			requireEpoch(t, database, "reviewer", step.stored)
		}
	})

	for _, second := range []struct {
		name       string
		epoch      uint64
		firstFails bool
		superseded bool
		stored     uint64
	}{
		{name: "a lower one waits for a higher one", epoch: 8, superseded: true, stored: 9},
		{name: "a higher one waits for a lower one", epoch: 10, stored: 10},
		{name: "a lower one waits for a higher one that is rolled back", epoch: 8, firstFails: true, stored: 8},
	} {
		t.Run(second.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if err := raise(t, database, "reviewer", 7); err != nil {
				t.Fatalf("raise the role before the two effects: %v", err)
			}
			first, other := begin(t, database), begin(t, database)
			if err := rolefence.Raise(t.Context(), first, "reviewer", 9); err != nil {
				t.Fatalf("the first effect: %v", err)
			}
			answered := make(chan error, 1)
			go func() { answered <- rolefence.Raise(t.Context(), other, "reviewer", second.epoch) }()
			if err, early := storetest.WaitForQueuedBehind(t, first, other.Conn().PgConn().PID(), answered); early {
				t.Fatalf("the second effect of the role answers %v while the first is open, want it to wait", err)
			}
			if second.firstFails {
				if err := first.Rollback(t.Context()); err != nil {
					t.Fatalf("roll the first effect back: %v", err)
				}
			} else {
				commit(t, first)
			}
			err := <-answered
			if superseded := errors.Is(err, rolefence.ErrSuperseded); superseded != second.superseded || (err != nil && !superseded) {
				t.Errorf("the second effect answers %v, want it superseded: %t", err, second.superseded)
			}
			if err == nil {
				commit(t, other)
			}
			requireEpoch(t, database, "reviewer", second.stored)
		})
	}

	t.Run("the longest name of a role", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		var name strings.Builder
		for index := 0; name.Len() < native.RoleMaxBytes; index++ {
			fmt.Fprintf(&name, "%x", sha256.Sum256([]byte{byte(index)}))
		}
		role := name.String()[:native.RoleMaxBytes]
		if err := raise(t, database, role, 7); err != nil {
			t.Fatalf("raise a role whose name has %d bytes: %v", len(role), err)
		}
		if err := raise(t, database, role, 6); !errors.Is(err, rolefence.ErrSuperseded) {
			t.Errorf("a lower epoch answers %v, want it superseded", err)
		}
		requireEpoch(t, database, role, 7)
	})

	t.Run("two forms of one role's name", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		if err := raise(t, database, "_.reviewer", 7); err != nil {
			t.Fatalf("raise the role under its form with a project: %v", err)
		}
		if err := raise(t, database, "reviewer", 6); !errors.Is(err, rolefence.ErrSuperseded) {
			t.Errorf("a lower epoch under the role's other form answers %v, want it superseded", err)
		}
		if err := raise(t, database, "INFRA.reviewer", 6); err != nil {
			t.Errorf("a lower epoch for the role of that name in a project answers %v, want it stored: it is another role", err)
		}
		if got := storedEpochs(t, database); len(got) != 2 || got["reviewer"] != 7 || got["INFRA.reviewer"] != 6 {
			t.Errorf("the stored epochs are %v, want reviewer at 7 and INFRA.reviewer at 6", got)
		}
	})
}

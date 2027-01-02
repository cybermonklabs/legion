//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestASnapshotOnASeparatePoolKeepsItsBoundsAndRefusals(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trips
		config.ConnConfig.RuntimeParams[idleTransactionSetting] = "400"
	})
	for _, idle := range []time.Duration{0, time.Minute} {
		rooms, err := database.Pool.Rooms()
		if err != nil {
			t.Fatal(err)
		}
		trips.take()
		tx, err := rooms.Snapshot(t.Context(), idle)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		sent := trips.take()
		want := "query: " + beginText(snapshotOptions)
		if idle != 0 {
			want += "; " + AllowIdleSetting(idle)
		}
		if len(sent) != 1 || sent[0] != want {
			t.Errorf("begin sent %q, want [%q]", sent, want)
		}
		var bound int64
		var level, readOnly string
		if err := tx.QueryRow(t.Context(), "select (extract(epoch from current_setting('idle_in_transaction_session_timeout')::interval) * 1000)::bigint, current_setting('transaction_isolation'), current_setting('transaction_read_only')").Scan(&bound, &level, &readOnly); err != nil {
			t.Fatal(err)
		}
		wantBound := int64(400)
		if idle != 0 {
			wantBound = (idle + IdleTransactionTimeout).Milliseconds()
		}
		if bound != wantBound || level != "repeatable read" || readOnly != "on" {
			t.Errorf("settings %d, %q, %q; want %d, repeatable read, on", bound, level, readOnly, wantBound)
		}
		var refused *SnapshotError
		if _, err := tx.Exec(t.Context(), "delete from projects where false"); !errors.As(err, &refused) {
			t.Errorf("separate write: %v, want SnapshotError", err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestADedicatedSnapshotConnectionOwnsItsJudgedStatements(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
	config := database.Pool.Config().ConnConfig
	conn, err := ConnectSnapshots(t.Context(), config.ConnString(), "snapshot-test")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for range 2 {
		tx, err := conn.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var one int
		if err := tx.QueryRow(t.Context(), "select 1").Scan(&one); err != nil || one != 1 {
			t.Fatalf("read %d, %v", one, err)
		}
		var refused *SnapshotError
		if _, err := tx.Exec(t.Context(), "select pg_advisory_xact_lock(7304)"); !errors.As(err, &refused) {
			t.Errorf("lock: %v, want SnapshotError", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInSnapshotCommitsAndCleansUpBothCallbackResults(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.ConnConfig.Tracer = trips
	})
	refused := errors.New("the read's own error")
	for _, answer := range []error{nil, refused} {
		trips.take()
		err := database.Pool.InSnapshot(t.Context(), func(tx pgx.Tx) error {
			var one int
			if err := tx.QueryRow(t.Context(), "select 1").Scan(&one); err != nil {
				return err
			}
			return answer
		})
		if !errors.Is(err, answer) {
			t.Errorf("callback answered %v, got %v", answer, err)
		}
		sent := trips.take()
		end := "query: commit"
		if answer != nil {
			end = "query: rollback"
		}
		if len(sent) == 0 || sent[len(sent)-1] != end {
			t.Errorf("callback answered %v and sent %q, want it to end with %q", answer, sent, end)
		}
		if acquired := database.Pool.Stat().AcquiredConns(); acquired != 0 {
			t.Fatalf("callback kept %d connections", acquired)
		}
	}
}

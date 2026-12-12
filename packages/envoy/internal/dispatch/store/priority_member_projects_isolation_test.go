package store_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func pmSourceIsolationCases(t *testing.T) {
	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		for _, operation := range []struct {
			name, sql string
			key       bool
		}{
			{"project", `update issues set project_key='ACME',number=9 where key='BETA-1'`, false},
			{"key", `update issues set key='RENAMED-1' where key='GAMMA-1'`, true},
			{"delete", `delete from issues where key='GAMMA-1'`, false},
		} {
			t.Run(string(level)+"/"+operation.name, func(t *testing.T) {
				base := store.OpenBeforePriorityMemberProjectsForTest(t)
				pmSeed(t, base)
				head := store.OpenMigratedForTest(t)
				pmSeed(t, head)
				pmDrain(t, head)
				var baseErr error
				for i, db := range []*store.Store{base, head} {
					if operation.key {
						pmExec(t, db.Pool, `delete from issue_resolved where issue_key='GAMMA-1'`)
					}
					tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
					if err != nil {
						t.Fatal(err)
					}
					_, err = tx.Exec(t.Context(), operation.sql)
					if err == nil {
						err = tx.Commit(t.Context())
					}
					_ = tx.Rollback(context.Background())
					if i == 0 {
						baseErr = err
					} else if (baseErr == nil) != (err == nil) || (baseErr != nil && !isPGCode(err, "55000")) {
						t.Fatalf("copies-off outcome differs: base=%v head=%v", baseErr, err)
					}
				}
				if operation.key {
					if baseErr != nil {
						t.Fatal(baseErr)
					}
					pmDrain(t, head)
					pmWant(t, head, "GAMMA-1")
				} else if !isPGCode(baseErr, "55000") {
					t.Fatalf("the current base's deferred writer changed its fixed-snapshot refusal: %v", baseErr)
				}
				on := pmOpen(t)
				if operation.key {
					pmExec(t, on.Pool, `delete from issue_resolved where issue_key='GAMMA-1'`)
				}
				tx, err := on.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(t.Context(), operation.sql)
				if err == nil {
					err = tx.Commit(t.Context())
				}
				_ = tx.Rollback(context.Background())
				if !isPGCode(err, "40001") {
					t.Fatalf("acting R1 source upkeep must refuse a fixed snapshot with 40001: %v", err)
				}
				if pmPending(t, on) != 0 {
					t.Fatal("refused source change committed priority debt")
				}
			})
		}
	}
	t.Run("truncate_levels", func(t *testing.T) {
		for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
			for _, acting := range []bool{false, true} {
				db := store.OpenMigratedForTest(t)
				pmSeed(t, db)
				pmDrain(t, db)
				if acting {
					storetest.CopiesActing(t, db)
				}
				tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(t.Context(), `truncate issues cascade`)
				if err == nil {
					err = tx.Commit(t.Context())
				}
				_ = tx.Rollback(context.Background())
				if acting {
					if !isPGCode(err, "40001") {
						t.Fatalf("acting truncate at %s=%v", level, err)
					}
					if pmPending(t, db) != 0 {
						t.Fatal("refused truncate left debt")
					}
				} else if err != nil {
					t.Fatalf("copies-off truncate at %s=%v", level, err)
				}
			}
		}
	})
}

package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admin := adminDatabaseURL(t)
	databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_copy_policy")
	for _, row := range []struct {
		name      string
		configure func(*pgxpool.Config)
		ordinary  bool
	}{
		{name: "copy policy", configure: PingEveryAcquireForTest},
		{name: "nil policy"},
		{name: "ordinary opener", ordinary: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var database *Store
			var err error
			if row.ordinary {
				database, err = Open(ctx, databaseURL)
			} else {
				database, err = OpenConfiguredForTest(ctx, databaseURL, row.configure)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer database.Pool.Close()
			config := database.Pool.Config()
			if row.configure == nil {
				if config.ShouldPing != nil {
					t.Fatal("without a copy policy ShouldPing is not nil")
				}
			} else {
				if config.ShouldPing == nil {
					t.Fatal("the copy policy did not reach the pool")
				}
				bounded, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				for _, acquire := range []context.Context{ctx, bounded} {
					if !config.ShouldPing(acquire, pgxpool.ShouldPingParams{IdleDuration: 0}) {
						t.Fatal("the copy policy refuses a fresh or bounded acquire")
					}
				}
				if _, err := database.Pool.Exec(bounded, "select 1"); err != nil {
					t.Fatalf("bounded acquire: %v", err)
				}
			}
		})
	}
}

func TestTheCopyPolicyIsSetOnceBeforeTheHarnessStarts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		configure func(*pgxpool.Config)
	}{
		{"nil policy", nil},
		{"copy policy", PingEveryAcquireForTest},
	} {
		t.Run(row.name, func(t *testing.T) {
			var harness storeTestHarness
			if err := harness.setCopyPolicy(row.configure); err != nil {
				t.Fatalf("first policy: %v", err)
			}
			if err := harness.setCopyPolicy(PingEveryAcquireForTest); err == nil {
				t.Fatal("a second policy was accepted")
			}
			if (harness.pools == nil) != (row.configure == nil) {
				t.Fatal("the refused setter changed the original policy")
			}
		})
	}
	var initialized storeTestHarness
	if code := initialized.run(func() int {
		if err := initialized.setCopyPolicy(PingEveryAcquireForTest); err == nil {
			t.Error("a policy was accepted after the harness started")
		}
		return 0
	}); code != 0 {
		t.Fatalf("harness returned %d, want 0", code)
	}
	if initialized.pools != nil {
		t.Fatal("the late setter changed the initialized harness's policy")
	}
}

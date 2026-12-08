package testpool

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	t.Parallel()
	const dsn = "postgres://copy_policy@127.0.0.1:1/postgres?sslmode=disable"
	copyPolicy := func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return true }
	}
	for _, row := range []struct {
		name      string
		configure func(*pgxpool.Config)
		ordinary  bool
	}{
		{name: "copy policy", configure: copyPolicy},
		{name: "nil policy"},
		{name: "ordinary opener", ordinary: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var pool *pgxpool.Pool
			var err error
			if row.ordinary {
				pool, err = NewPool(context.Background(), dsn)
			} else {
				pool, err = NewPoolConfiguredForTest(context.Background(), dsn, row.configure)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			config := pool.Config()
			if row.configure == nil {
				if config.ShouldPing != nil {
					t.Fatal("without a copy policy ShouldPing is not nil")
				}
				return
			}
			if config.ShouldPing == nil {
				t.Fatal("the copy policy did not reach the pool")
			}
			bounded, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			for _, acquire := range []context.Context{context.Background(), bounded} {
				if !config.ShouldPing(acquire, pgxpool.ShouldPingParams{IdleDuration: 0}) {
					t.Fatal("the copy policy refuses a fresh or bounded acquire")
				}
			}
		})
	}
}

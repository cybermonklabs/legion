package testdb

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	t.Parallel()
	const adminURL = "postgres://copy_policy@127.0.0.1:1/postgres?sslmode=disable"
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
			var admin *AdminPool
			var err error
			if row.ordinary {
				admin, err = OpenAdminPool(adminURL)
			} else {
				admin, err = OpenAdminPoolConfiguredForTest(adminURL, row.configure)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer admin.Close()
			config := admin.Pool().Config()
			if row.configure == nil {
				if config.ShouldPing != nil {
					t.Fatal("without a copy policy ShouldPing is not nil")
				}
				return
			}
			if config.ShouldPing == nil {
				t.Fatal("the copy policy did not reach the admin pool")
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

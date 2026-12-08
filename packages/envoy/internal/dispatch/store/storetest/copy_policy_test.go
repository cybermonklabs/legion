package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheCopyPolicyIsSetOnceBeforeTheHarnessStarts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		configure func(*pgxpool.Config)
	}{
		{"nil policy", nil},
		{"copy policy", store.PingEveryAcquireForTest},
	} {
		t.Run(row.name, func(t *testing.T) {
			var fixture harness
			if err := fixture.setCopyPolicy(row.configure); err != nil {
				t.Fatalf("first policy: %v", err)
			}
			if err := fixture.setCopyPolicy(store.PingEveryAcquireForTest); err == nil {
				t.Fatal("a second policy was accepted")
			}
			if (fixture.pools == nil) != (row.configure == nil) {
				t.Fatal("the refused setter changed the original policy")
			}
		})
	}
	t.Run("runPackage has initialized the harness", func(t *testing.T) {
		fixture := harness{main: true}
		if err := fixture.setCopyPolicy(store.PingEveryAcquireForTest); err == nil {
			t.Fatal("a policy was accepted after runPackage initialized the harness")
		}
		if fixture.pools != nil {
			t.Fatal("the late setter changed the initialized harness's policy")
		}
	})
	t.Run("the admin pool has initialized", func(t *testing.T) {
		admin, err := pgxpool.New(context.Background(), "postgres://copy_policy@127.0.0.1:1/postgres?sslmode=disable")
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		fixture := harness{admin: admin}
		if err := fixture.setCopyPolicy(store.PingEveryAcquireForTest); err == nil {
			t.Fatal("a policy was accepted after the admin pool initialized")
		}
		if fixture.pools != nil {
			t.Fatal("the late setter changed the initialized admin pool's policy")
		}
	})
}

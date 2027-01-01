//go:build testhooks

package store

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestEveryPoolKeepsAConnectionForHoursNotOne(t *testing.T) {
	t.Parallel()
	p := openTestStore(t).Pool
	request, err := openRequestPoolAtItsShare(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	for _, pc := range roleTestPools(p) {
		openTestPool(t, pc.open)
	}
	openTestPool(t, p.listenerPool)
	for _, bulk := range []bool{true, false} {
		openTestPool(t, func() (*pgxpool.Pool, error) { return p.githubGraphQLPool(bulk) })
	}
	if err := p.OpenRelay(); err != nil {
		t.Fatal(err)
	}
	registry, err := p.RegistryConfig()
	if err != nil {
		t.Fatal(err)
	}
	configs := map[string]*pgxpool.Config{"request": request.pool.Config(), "relay": p.relay.Load().Config(), "registry": registry}
	for field, value := range reflect.ValueOf(p).Elem().Fields() {
		if field.Type != reflect.TypeFor[*pgxpool.Pool]() {
			continue
		}
		if value.IsNil() {
			t.Errorf("this test opens no pool for the field %s", field.Name)
			continue
		}
		configs[field.Name] = (*pgxpool.Pool)(value.UnsafePointer()).Config()
	}
	for name, config := range configs {
		if config.MaxConnLifetime != 8*time.Hour || config.MaxConnLifetimeJitter != 2*time.Hour {
			t.Errorf("the %s pool keeps a connection %v and up to %v more, want 8h and up to 2h", name, config.MaxConnLifetime, config.MaxConnLifetimeJitter)
		}
	}
}

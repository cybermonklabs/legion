package topology_test

import (
	"testing"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

func TestACapLowersNoByteLimitThatAStoreHas(t *testing.T) {
	t.Parallel()
	const atCreate = 0
	for _, row := range []struct {
		name                          string
		declared, limit, stands, want int64
	}{
		{"made under a cap below the declared limit", 100, 64, atCreate, 64},
		{"made under a cap above the declared limit", 50, 64, atCreate, 50},
		{"made without a cap", 100, 0, atCreate, 100},
		{"made with no declared limit", -1, 64, atCreate, -1},
		{"stands at the cap", 100, 64, 64, 64},
		{"stands between the cap and the declared limit", 100, 64, 80, 80},
		{"stands at the declared limit", 100, 64, 100, 100},
		{"stands below the cap", 100, 64, 32, 64},
		{"stands above the declared limit", 100, 64, 200, 100},
		{"stands with no limit", 100, 64, -1, 64},
		{"stands with no limit, without a cap", 100, 0, -1, 100},
		{"stands below the declared limit, without a cap", 100, 0, 64, 100},
	} {
		if got := reconcile.CappedBytes(row.declared, row.limit, row.stands); got != row.want {
			t.Errorf("%s: the store's limit is %d, want %d", row.name, got, row.want)
		}
	}
}

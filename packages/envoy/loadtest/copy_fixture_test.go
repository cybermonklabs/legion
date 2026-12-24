package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var copyFixtureKinds = []string{
	copyKindIssues,
	copyKindDocuments,
	copyKindDocumentVersions,
	copyKindComments,
	copyKindEvents,
	copyKindAsks,
	copyKindResults,
	copyKindSessionTitles,
	copyKindSessionOwners,
	"embeddings",
}

func openCopyFixture(t testing.TB) *store.Store {
	t.Helper()
	seedBin := cmdtest.BuildCommand(t, cmdtest.Command{
		Name:   "dispatch-seed",
		Target: "../cmd/dispatch-seed",
	})
	return storetest.OpenFrom(t, copyFixtureTemplateKey, func(databaseURL string) error {
		return populateCopyFixtureTemplate(seedBin, databaseURL)
	})
}

func verifyCopyFixtureKinds(ctx context.Context, pool *store.Pool) (map[string]int64, error) {
	counts := make(map[string]int64, len(copyFixtureKinds))
	var missing []string
	for _, kind := range copyFixtureKinds {
		var n int64
		if err := pool.QueryRow(ctx, `select count(*)::bigint from `+quoteIdent(kind)).Scan(&n); err != nil {
			return nil, fmt.Errorf("count fixture kind %s: %w", kind, err)
		}
		counts[kind] = n
		if n == 0 {
			missing = append(missing, kind)
		}
	}
	if len(missing) > 0 {
		return counts, fmt.Errorf("copy fixture is missing R1 kind(s) with 0 rows: %s", strings.Join(missing, ", "))
	}
	return counts, nil
}

// TestCopyFixtureHoldsEveryKind builds the shared Part B fixture (`cmd/dispatch-seed --scale
// copyFixtureScale`, which populate holds to the issues the seed planned, plus check_results
// through POST /api/v1/issues/{key}/results and stored sessions), verifies every kind of R1 is
// non-empty, and confirms verifyCopyFixtureKinds refuses a fixture missing a kind of R1 (negative
// control).
func TestCopyFixtureHoldsEveryKind(t *testing.T) {
	t.Parallel()
	started := time.Now()
	database := openCopyFixture(t)
	t.Logf("openCopyFixture ready in %s", time.Since(started).Round(time.Millisecond))

	ctx := context.Background()
	counts, err := verifyCopyFixtureKinds(ctx, database.Pool)
	if err != nil {
		t.Fatalf("shared copy fixture failed R1 check: %v", err)
	}
	t.Logf("fixture R1 counts: %v", counts)

	if _, err := database.Pool.Exec(ctx, `delete from check_results`); err != nil {
		t.Fatalf("delete check_results for negative control: %v", err)
	}
	if _, err := verifyCopyFixtureKinds(ctx, database.Pool); err == nil || !strings.Contains(err.Error(), copyKindResults) {
		t.Fatalf("verifyCopyFixtureKinds with empty check_results = %v, want error naming %s", err, copyKindResults)
	}
}

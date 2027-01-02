package docs

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *Service) indexedRead(ctx context.Context, artifactID string) (markdown string, blocks []pmdoc.BlockOffset, hasState bool, err error) {
	rendered, hasState, err := s.indexedDocument(ctx, artifactID)
	return rendered.markdown, rendered.offsets, hasState, err
}

type storedRefRow struct {
	SourceSeq *int64
}

func readStoredRefs(t *testing.T, database *store.Store, artifactID string) map[refs.Target]storedRefRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_kind, to_id, source_seq
		from refs
		where from_kind = 'artifact' and from_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read refs of %s: %v", artifactID, err)
	}
	defer rows.Close()
	out := map[refs.Target]storedRefRow{}
	for rows.Next() {
		var target refs.Target
		var row storedRefRow
		if err := rows.Scan(&target.Kind, &target.ID, &row.SourceSeq); err != nil {
			t.Fatalf("scan ref of %s: %v", artifactID, err)
		}
		out[target] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs of %s: %v", artifactID, err)
	}
	return out
}

func largeListSuffix(items int) string {
	var b strings.Builder
	for i := 1; i <= items; i++ {
		fmt.Fprintf(&b, "- item %d\n", i)
	}
	return b.String()
}

func signingKeyFingerprints(t *testing.T) []string {
	t.Helper()
	keys, err := auth.ParseSigningKeys(processestest.MainProcessSigningKey)
	if err != nil {
		t.Fatalf("parse signing key %q: %v", processestest.MainProcessSigningKey, err)
	}
	return keys.Fingerprints()
}

type staleFirstLoad struct {
	VersionedStore
	document string
	stale    LoadedDocument

	loads atomic.Int64
}

func (s *staleFirstLoad) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if room == s.document && s.loads.Add(1) == 1 {
		return s.stale, nil
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

func (s *staleFirstLoad) documentLoads() int {
	return int(s.loads.Load())
}

func testLeases(t *testing.T, database *store.Store) *store.LeasePool {
	t.Helper()
	return storetest.Leases(t, database.Pool)
}

func countLeaseLines(logged, message, lease string) int {
	count := 0
	for line := range strings.Lines(logged) {
		if strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, "lease="+lease) {
			count++
		}
	}
	return count
}

func runUntilTheTestEnds(t *testing.T, run func(ctx context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the reconciliation to return once its context ended", done)
	})
}

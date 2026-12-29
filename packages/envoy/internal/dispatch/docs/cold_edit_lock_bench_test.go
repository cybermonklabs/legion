package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const lockHoldSetupEdits = 5

const roomLockStatement = "select pg_advisory_xact_lock(hashtext($1))"

var lockHoldAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

func BenchmarkColdAgentEditLockHold(b *testing.B) {
	for _, prose := range []struct {
		name string
		most int
	}{
		{"prose=100KiB", 100 << 10},
		{"prose=1MiB", pmdoc.MaxDocumentBytes},
	} {
		b.Run(prose.name, func(b *testing.B) {
			fixture := newLockHoldFixture(b, prose.most)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				fixture.edit(b)
			}
			b.StopTimer()
			holds, held := fixture.holds.taken()
			if holds != b.N {
				b.Fatalf("the tracer saw %d holds of the room lock end at a commit, want %d", holds, b.N)
			}
			b.ReportMetric(float64(held.Nanoseconds())/float64(holds), "ns/hold")
			b.ReportMetric(float64(fixture.rows), "rows")
			b.ReportMetric(float64(fixture.bytes), "markdown-bytes")
		})
	}
}

type lockHoldFixture struct {
	service    *Service
	artifactID string
	holds      *roomLockHolds
	word       string
	rows       int
	bytes      int
}

func newLockHoldFixture(b *testing.B, most int) *lockHoldFixture {
	b.Helper()
	database := storetest.Open(b)
	artifactID := createIssueDocument(b, database, 1, "# First")
	holds := &roomLockHolds{room: artifactID}
	deps := testServiceDeps(storetest.TracedStore(b, database, holds))
	deps.Settle = time.Hour
	service := New(deps)
	testcleanup.Add(b, func() {
		drainToGiveUp(b, service)
		if err := docstest.Shutdown(b, context.Background(), service); err != nil {
			b.Errorf("shut down the lock-hold benchmark's service: %v", err)
		}
	})
	prose := lockHoldProse(most)
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SeedText(ctx, artifactID, prose, model.Actor{Kind: "user", ID: "seed"})
		return err
	}); err != nil {
		b.Fatalf("seed %d bytes of prose: %v", len(prose), err)
	}
	if live := service.srv.GetDoc(artifactID); live != nil {
		evictRoomLoadRoom(b, service, artifactID)
	}
	fixture := &lockHoldFixture{service: service, artifactID: artifactID, holds: holds, word: "Kestrel", bytes: len(prose)}
	for range lockHoldSetupEdits {
		fixture.edit(b)
	}
	if live := service.srv.GetDoc(artifactID); live != nil {
		b.Fatal("the document's room is resident, so its edits are not cold")
	}
	fixture.rows = storedUpdateCount(b, database, artifactID)
	holds.taken()
	return fixture
}

func lockHoldProse(most int) string {
	var prose strings.Builder
	prose.WriteString("# Lock hold\n\nEach edit replaces the one word Kestrel.\n\n")
	sentences := strings.TrimSpace(strings.Repeat("The quick brown fox jumps over the lazy dog. ", 12))
	for paragraph := 0; ; paragraph++ {
		next := fmt.Sprintf("Paragraph %d is plain prose. %s\n\n", paragraph, sentences)
		if prose.Len()+len(next) > most {
			return prose.String()
		}
		prose.WriteString(next)
	}
}

func (fixture *lockHoldFixture) edit(b *testing.B) {
	b.Helper()
	next := "Harrier"
	if fixture.word == next {
		next = "Kestrel"
	}
	ctx := context.Background()
	if loader, ok := any(fixture.service).(interface {
		LoadBeforeLock(context.Context, string) (context.Context, error)
	}); ok {
		loaded, err := loader.LoadBeforeLock(ctx, fixture.artifactID)
		if err != nil {
			b.Fatalf("the load before the lock: %v", err)
		}
		ctx = loaded
	}
	ctx = context.WithValue(ctx, lockHoldEdit{}, true)
	if err := fixture.write(ctx, []model.EditOp{{Op: "replace", Find: fixture.word, With: next}}); err != nil {
		b.Fatalf("replace %s with %s: %v", fixture.word, next, err)
	}
	fixture.word = next
}

func (fixture *lockHoldFixture) write(ctx context.Context, ops []model.EditOp) error {
	tx, err := fixture.service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the edit's transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := fixture.service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := fixture.service.ApplyOps(joined, fixture.artifactID, ops, lockHoldAgent, nil); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

type lockHoldEdit struct{}

type lockHoldCommit struct{}

type roomLockHolds struct {
	room   string
	mu     sync.Mutex
	edit   *pgx.Conn
	locked time.Time
	holds  int
	held   time.Duration
}

func (h *roomLockHolds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.edit == nil && ctx.Value(lockHoldEdit{}) != nil && strings.HasPrefix(data.SQL, "begin"):
		h.edit = conn
	case conn == h.edit && data.SQL == "commit":
		return context.WithValue(ctx, lockHoldCommit{}, true)
	}
	return ctx
}

func (h *roomLockHolds) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(lockHoldCommit{}) == nil || data.Err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.locked.IsZero() {
		h.holds++
		h.held += time.Since(h.locked)
	}
	h.edit, h.locked = nil, time.Time{}
}

func (h *roomLockHolds) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (h *roomLockHolds) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if data.Err != nil || data.SQL != roomLockStatement || len(data.Args) != 1 || data.Args[0] != h.room {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if conn == h.edit && h.locked.IsZero() {
		h.locked = time.Now()
	}
}

func (h *roomLockHolds) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (h *roomLockHolds) taken() (int, time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	holds, held := h.holds, h.held
	h.holds, h.held = 0, 0
	return holds, held
}

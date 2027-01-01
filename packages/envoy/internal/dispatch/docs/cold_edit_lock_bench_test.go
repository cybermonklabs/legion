package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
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
		for _, shape := range []string{"agent-edit-rows", "keystroke-rows"} {
			b.Run(prose.name+"/"+shape, func(b *testing.B) {
				fixture := newLockHoldFixture(b, prose.most, shape)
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
				b.ReportMetric(float64(fixture.historyBytes), "history-bytes")
			})
		}
	}
}

type lockHoldFixture struct {
	service      *Service
	artifactID   string
	holds        *roomLockHolds
	word         string
	rows         int
	bytes        int
	historyBytes int64
}

func newLockHoldFixture(b *testing.B, most int, shape string) *lockHoldFixture {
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
	if shape == "keystroke-rows" {
		prose = lockHoldProse(most - 256)
	}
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
	if shape == "keystroke-rows" {
		appendLockHoldKeystrokes(b, service, artifactID)
		fixture.bytes += 256
	}
	for range lockHoldSetupEdits {
		fixture.edit(b)
	}
	if live := service.srv.GetDoc(artifactID); live != nil {
		b.Fatal("the document's room is resident, so its edits are not cold")
	}
	fixture.rows = storedUpdateCount(b, database, artifactID)
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(sum(octet_length(update)), 0)::bigint from doc_updates where artifact_id = $1`, artifactID).Scan(&fixture.historyBytes); err != nil {
		b.Fatalf("count the stored history's bytes: %v", err)
	}
	holds.taken()
	return fixture
}

func appendLockHoldKeystrokes(b *testing.B, service *Service, artifactID string) {
	b.Helper()
	loaded, err := service.persistence.LoadRoom(context.Background(), artifactID)
	if err != nil {
		b.Fatal(err)
	}
	writer, err := buildFork(crdt.NewClientID(), loaded.Update)
	if err != nil {
		b.Fatal(err)
	}
	children := writer.GetXmlFragment(fragmentName).Children()
	last, ok := children[len(children)-1].(*crdt.YXmlElement)
	if !ok {
		b.Fatal("the benchmark's last block is not a paragraph")
	}
	parts := last.Children()
	text, ok := parts[len(parts)-1].(*crdt.YXmlText)
	if !ok {
		b.Fatal("the benchmark's last paragraph has no text run")
	}
	for range 256 {
		before := writer.StateVector()
		writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "x", nil) })
		if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, crdt.EncodeStateAsUpdateV1(writer, before)); err != nil {
			b.Fatalf("store a page keystroke: %v", err)
		}
	}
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
	ctx, err := loadEdit(context.Background(), fixture.service, fixture.artifactID)
	if err != nil {
		b.Fatalf("the load before the lock: %v", err)
	}
	ctx = context.WithValue(ctx, lockHoldEdit{}, true)
	if err := fixture.write(ctx, []model.EditOp{{Op: "replace", Find: fixture.word, With: next}}); err != nil {
		b.Fatalf("replace %s with %s: %v", fixture.word, next, err)
	}
	fixture.word = next
}

func (fixture *lockHoldFixture) write(ctx context.Context, ops []model.EditOp) error {
	return joinedWriteContext(ctx, fixture.service, func(joined context.Context) error {
		_, err := fixture.service.ApplyOps(joined, fixture.artifactID, ops, lockHoldAgent, nil)
		return err
	})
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

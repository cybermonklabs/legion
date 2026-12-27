package docs

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type speculationSQLTracer struct {
	match  string
	during atomic.Pointer[func()]
}

func (t *speculationSQLTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, t.match) {
		if during := t.during.Swap(nil); during != nil {
			(*during)()
		}
	}
	return ctx
}

func (*speculationSQLTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestABrowserCommitLandsWhileAnAskStateWriteReadsItsAsks: while an issue's ask-state write runs
// the query that reads its document's ask rows, a browser commits into the document's room. The
// commit lands within the bound, since no speculation of the write holds the room's write lock
// across that query, and the write then commits beside it.
func TestABrowserCommitLandsWhileAnAskStateWriteReadsItsAsks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	tracer := &speculationSQLTracer{match: "from asks a where a.block_artifact_id = $1 and a.block_id is not null"}
	linked, _ := storetest.LinkedStore(t, database, tracer)
	service := newTestServiceOnTo(t, linked, nil)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
	settleCurrentGeneration(t, service, artifactID)
	region := blockAskOn(t, service, artifactID, "region")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident once it was loaded")
	}
	_, update, err := peerEditUpdate(room, replaceRun("Context", "Context the browser typed"))
	if err != nil {
		t.Fatalf("make the browser's commit: %v", err)
	}
	var queried, landed atomic.Bool
	during := func() {
		queried.Store(true)
		done := make(chan error, 1)
		go func() { done <- crdt.ApplyUpdateV1(room, update, "peer") }()
		applied, within := testwait.Within(done, 10*time.Second)
		landed.Store(within && applied == nil)
	}
	tracer.during.Store(&during)

	closer := model.Actor{Kind: "user", ID: "carol"}
	err = joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
			return fmt.Errorf("lock the issue: %w", err)
		}
		_, err := service.WriteIssueAskStates(ctx, "DOC-1", []model.Ask{withdrawnAsk(region, closer)}, closer, true)
		return err
	})
	if !queried.Load() {
		t.Fatal("the ask-state write never read its document's ask rows")
	}
	if !landed.Load() {
		t.Fatal("the browser's commit did not land while the ask-state write read its ask rows: a speculation held the room's write lock across the query")
	}
	if err != nil {
		t.Fatalf("the ask-state write beside the browser's commit: %v", err)
	}
	if text := documentText(t, service, artifactID); !strings.Contains(text, "Context the browser typed") {
		t.Errorf("the document renders\n%s\nwant the browser's commit in it", text)
	}
}

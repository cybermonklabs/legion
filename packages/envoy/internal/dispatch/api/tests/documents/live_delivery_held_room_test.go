//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAWriteIsTimedFromItsCommitWhileItsRoomIsHeldBack(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(*oneVersionReadFixture, textReadDocument) *httptest.ResponseRecorder{
		"an edit": func(f *oneVersionReadFixture, document textReadDocument) *httptest.ResponseRecorder {
			return f.Edit(document.artifactID)
		},
		"an answer of an ask in the document": func(f *oneVersionReadFixture, document textReadDocument) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/asks/"+document.askID+"/answer", map[string]any{
				"selected": []string{"REST"}, "expected_edited_at": nil,
			}, "bob")
		},
		"a close that withdraws the document's ask": func(f *oneVersionReadFixture, document textReadDocument) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodPut, apitest.IssueStatePath(document.issueKey), map[string]any{
				"state": "done", "reason": "The transport no longer matters.",
			}, "bob")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireTimedFromItsCommit(t, write)
		})
	}
}

func requireTimedFromItsCommit(t *testing.T, write func(*oneVersionReadFixture, textReadDocument) *httptest.ResponseRecorder) {
	t.Helper()
	f := newOneVersionReadFixture(t)
	document := f.Document(t, readDocumentSpec{inItsRoom: true, ask: true})
	artifactID := document.artifactID
	var before int64
	if err := f.database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&before); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	committed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fake := clocktest.New(committed)
	delivery := events.NewLiveDelivery(metrics.New(), fake)
	f.events.TimeDeliveries(delivery)

	if err := f.documents.ArmLiveWritePause(artifactID, docs.PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause after the commit: %v", err)
	}
	testcleanup.Add(t, func() { _, _ = f.documents.ReleaseLiveWritePause(artifactID, docs.PauseAfterCommit) })
	written := make(chan *httptest.ResponseRecorder, 1)
	go func() { written <- write(f, document) }()
	if err := f.documents.AwaitLiveWriteParked(testwait.Context(t), artifactID, docs.PauseAfterCommit); err != nil {
		t.Fatalf("the write never parked between its commit and its room's update: %v", err)
	}
	fake.Advance(7 * time.Second)
	if released, err := f.documents.ReleaseLiveWritePause(artifactID, docs.PauseAfterCommit); err != nil || !released {
		t.Fatalf("release the parked write = %t, %v", released, err)
	}
	if response := testwait.Receive(t, "the write to finish once released", written); response.Code != http.StatusOK {
		t.Fatalf("the write: status=%d body=%s", response.Code, response.Body.String())
	}
	const later = int64(1) << 40
	f.events.Publish(model.Event{ID: later, Type: "issue.updated"})

	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	if got := times[later]; !got.Equal(committed.Add(7 * time.Second)) {
		t.Fatalf("an event committed after the wait is timed at %v, want %v", got, committed.Add(7*time.Second))
	}
	delete(times, later)
	if len(times) == 0 {
		t.Fatal("the write sent no commit time, so nothing here is tested")
	}
	for id, at := range times {
		if id <= before || !at.Equal(committed) {
			t.Errorf("the write's event %d is timed at %v, want its commit at %v", id, at, committed)
		}
	}
}

//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func TestEditArtifactRollbackNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	f.connectPlainSocket(t)
	responses := f.startFailingEdit(t)
	waitForBeforeApply(t, f.failure)
	peer := f.connectPeer(t)
	for _, text := range []string{"before!", "before"} {
		peer.Edit(t, func(tree *pmdoc.Node) error {
			tree.Children[0].Children[0].Text = text
			return nil
		})
	}
	waitForDocumentUpdate(t, f.persistence)
	peer.Barrier(t)
	joinSettlement := f.startArmedSettlement(t)
	f.waitForLockWaiter(t)
	f.docs.ScheduleSettlement(f.issue.PrimaryArtifactID)
	apitest.CloseTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	waitForDocumentUpdate(t, f.persistence)
	f.assertLiveText(t, "before\n")
	f.assertVersionCount(t, 1)
	apitest.CloseTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	joinSettlement(t)
	f.assertLiveText(t, "before\n")
	f.assertVersionCount(t, 1)
	f.assertDurableText(t, "before\n")
}

func TestBrowserTypingDuringAHeldEditKeepsOnlyItsOwnText(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	peer := f.connectPeer(t)
	responses := f.startFailingEdit(t)
	apitest.CloseTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	peer.Barrier(t)
	const typed = "Typed while the edit was open."
	peer.AppendParagraph(t, typed)
	f.waitForLiveText(t, typed)
	f.assertLiveTextLacks(t, "after")
	apitest.CloseTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before\n\n"+typed+"\n")
	peer.AssertTextLacks(t, "after")
	f.waitForVersionHolding(t, typed)
}

func TestBrowserTypingNextToAHeldEditKeepsItsText(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	peer := f.connectPeer(t)
	responses := f.startFailingEdit(t)
	apitest.CloseTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	peer.Barrier(t)
	peer.AppendToFirstParagraph(t, " more")
	f.waitForLiveText(t, " more")
	apitest.CloseTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before more\n")
}

func TestReconnectingBrowserCannotBringBackAHeldEdit(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	peer := f.connectPeer(t)
	responses := f.startFailingEdit(t)
	apitest.CloseTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	peer.Barrier(t)
	apitest.CloseTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	peer.Reconnect(t)
	peer.Barrier(t)
	f.assertLiveTextLacks(t, "after")
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before\n")
	peer.AssertTextLacks(t, "after")
}

func TestCommentQueuedBehindAHeldEditAnchorsOnlyCommittedText(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, time.Hour)
	f.connectPlainSocket(t)
	responses := f.startFailingEdit(t)
	apitest.CloseTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	comments := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		comments <- apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
			"body": "on the edit", "anchor": map[string]any{"artifact": "spec", "quote": "after"}, "actor": apitest.SessionActor(),
		})
	}()
	if response, early := storetest.AwaitWriterInMemory(t, f.database, "the comment behind the held edit", comments); early {
		t.Fatalf("the comment answered while the edit was held: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.CloseTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	comment := apitest.AwaitResponse(t, comments)
	if comment.Code == http.StatusCreated {
		t.Fatalf("comment anchored on a rolled-back edit: status=%d body=%s", comment.Code, comment.Body.String())
	}
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before\n")
}

func TestSuggestionAcceptRollbackNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	f.connectPlainSocket(t)
	earlierResponse := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
		"body": "earlier", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "actor": apitest.SessionActor(),
	})
	if earlierResponse.Code != http.StatusCreated {
		t.Fatalf("create earlier anchored comment: status=%d body=%s", earlierResponse.Code, earlierResponse.Body.String())
	}
	earlier := apitest.DecodeBody[model.Comment](t, earlierResponse)
	suggestion := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
		"body":       "replace it",
		"anchor":     map[string]any{"artifact": "spec", "quote": "before"},
		"suggestion": map[string]string{"replace_with": "after"},
		"actor":      apitest.SessionActor(),
	})
	if suggestion.Code != http.StatusCreated {
		t.Fatalf("create suggestion: status=%d body=%s", suggestion.Code, suggestion.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, suggestion)
	drainDocumentUpdates(f.persistence)
	apitest.CloseTestGate(f.failure.releaseBeforeApply)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
	}()
	waitForPostApply(t, f.failure)
	waitForDocumentUpdate(t, f.persistence)
	f.assertLiveText(t, "before\n")
	apitest.CloseTestGate(f.failure.release)
	if response := apitest.AwaitResponse(t, responses); response.Code != http.StatusInternalServerError {
		t.Fatalf("accept with forced post-apply failure: status=%d body=%s", response.Code, response.Body.String())
	}
	reloaded := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/comments/"+earlier.ID, nil, "alice")
	if reloaded.Code != http.StatusOK {
		t.Fatalf("read earlier comment after rollback: status=%d body=%s", reloaded.Code, reloaded.Body.String())
	}
	if comment := apitest.DecodeBody[struct {
		Comment model.Comment `json:"comment"`
	}](t, reloaded).Comment; comment.Anchor == nil || comment.Anchor.Orphaned {
		t.Fatalf("earlier comment after rollback = %#v, want its original anchor", comment)
	}
	events := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+f.issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || strings.Contains(events.Body.String(), `"type":"comment.anchor_refreshed"`) {
		t.Fatalf("rollback anchor events = status=%d body=%s, want no committed cascade event", events.Code, events.Body.String())
	}
	f.assertLiveText(t, "before\n")
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before\n")
}

func TestCommentProjectionFailureNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"reply", "resolve"} {
		t.Run(action, func(t *testing.T) {
			f := newHeldWriteFixture(t, time.Hour, func(failure *postApplyFailureDocs) {
				failure.failProjectMark = true
				failure.projectMarkPasses = 1
			})
			peer := f.connectPeer(t)
			rootResponse := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
				"body": "root", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "actor": apitest.SessionActor(),
			})
			if rootResponse.Code != http.StatusCreated {
				t.Fatalf("create anchored root: status=%d body=%s", rootResponse.Code, rootResponse.Body.String())
			}
			root := apitest.DecodeBody[model.Comment](t, rootResponse)
			projected := apitest.LoadMarkProjection(t, f.database, f.issue.PrimaryArtifactID, root.ID)
			apitest.CloseTestGate(f.failure.releaseBeforeApply)
			responses := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				if action == "reply" {
					responses <- apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
						"body": "reply", "reply_to": root.ID,
					}, "alice")
					return
				}
				responses <- apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+root.ID+"/resolve", map[string]any{"actor": apitest.SessionActor()})
			}()
			waitForPostApply(t, f.failure)
			peer.Barrier(t)
			peer.AssertProjection(t, root.ID, projected)
			apitest.CloseTestGate(f.failure.release)
			if response := apitest.AwaitResponse(t, responses); response.Code != http.StatusInternalServerError {
				t.Fatalf("%s projection failure: status=%d body=%s", action, response.Code, response.Body.String())
			}
			peer.Barrier(t)
			peer.AssertProjection(t, root.ID, projected)
			if durable, _ := apitest.FindMarkProjection(t, f.database, f.issue.PrimaryArtifactID, root.ID); !reflect.DeepEqual(durable, projected) {
				t.Fatalf("durable projection of %s = %#v, want %#v", root.ID, durable, projected)
			}
			f.assertLiveText(t, "before\n")
		})
	}
}

func TestDocumentUploadRollbackNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, time.Hour)
	f.connectPlainSocket(t)
	apitest.CloseTestGate(f.failure.releaseBeforeApply)
	responses := make(chan *httptest.ResponseRecorder, 1)
	base := apitest.UploadBaseField(t, f.handler, f.issue.PrimaryArtifactID)
	go func() {
		responses <- apitest.MultipartRequest(t, f.handler, "/api/v1/issues/"+f.issue.Key+"/artifacts", map[string]string{
			"name": "spec.md", "precondition": base,
		}, "spec.md", "text/markdown", []byte("after"), "alice")
	}()
	waitForPostApply(t, f.failure)
	f.assertLiveText(t, "before\n")
	apitest.CloseTestGate(f.failure.release)
	if response := apitest.AwaitResponse(t, responses); response.Code != http.StatusInternalServerError {
		t.Fatalf("upload with forced post-replace failure: status=%d body=%s", response.Code, response.Body.String())
	}
	f.assertLiveText(t, "before\n")
	f.assertDurableText(t, "before\n")
}

type heldWriteFixture struct {
	settles     *clocktest.Fake
	handler     http.Handler
	docs        *docs.Service
	failure     *postApplyFailureDocs
	persistence *recordingVersionedStore
	database    *store.Store
	probe       *pgx.Conn
	wsURL       string
	sockets     *apitest.ServedSockets
	headers     http.Header
	issue       struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
}

func newHeldWriteFixture(t *testing.T, settle time.Duration, configure ...func(*postApplyFailureDocs)) *heldWriteFixture {
	t.Helper()
	f := &heldWriteFixture{settles: clocktest.New(time.Now()), headers: http.Header{"X-Dispatch-User": []string{"alice"}}}
	f.handler, f.database = testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		f.persistence = &recordingVersionedStore{
			PgVersioned: docs.NewPgVersioned(database),
			updates:     make(chan struct{}, 8),
		}
		f.docs = docs.New(docs.Deps{
			Store:       database,
			Persistence: f.persistence,
			Identity:    apitest.HeaderIdentity(database),
			Settle:      settle,
			Clock:       f.settles,
		})
		testcleanup.Add(t, func() {
			if err := docstest.Shutdown(t, testwait.Context(t), f.docs); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		})
		f.failure = &postApplyFailureDocs{
			API:                f.docs,
			beforeApply:        make(chan struct{}),
			releaseBeforeApply: make(chan struct{}),
			applied:            make(chan struct{}),
			release:            make(chan struct{}),
		}
		for _, change := range configure {
			change(f.failure)
		}
		testcleanup.Add(t, func() {
			apitest.CloseTestGate(f.failure.releaseBeforeApply)
			apitest.CloseTestGate(f.failure.release)
		})
		return f.failure
	})
	f.issue = apitest.CreateInteractionIssue(t, f.handler, "TEST", "Held edit", "before")
	f.sockets = &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	documentServer := httptest.NewServer(f.sockets.Serve(f.docs.ServeHTTP))
	testcleanup.Add(t, documentServer.Close)
	f.wsURL = "ws" + strings.TrimPrefix(documentServer.URL, "http") + "/ws/doc/" + f.issue.PrimaryArtifactID
	probe, err := pgx.ConnectConfig(context.Background(), f.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect database probe: %v", err)
	}
	testcleanup.Add(t, func() { _ = probe.Close(context.Background()) })
	f.probe = probe
	return f
}

func (f *heldWriteFixture) connectPlainSocket(t *testing.T) {
	t.Helper()
	connection, response, err := apitest.DialLive(t, gws.DefaultDialer, f.wsURL, f.headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	drainDocumentUpdates(f.persistence)
}

func (f *heldWriteFixture) connectPeer(t *testing.T) *apitest.SyncedPeer {
	t.Helper()
	peer := &apitest.SyncedPeer{WsURL: f.wsURL, Sockets: f.sockets, Headers: f.headers, ArtifactID: f.issue.PrimaryArtifactID, Doc: crdt.New()}
	peer.Connect(t)
	testcleanup.Add(t, peer.Close)
	drainDocumentUpdates(f.persistence)
	return peer
}

func (f *heldWriteFixture) startFailingEdit(t *testing.T) <-chan *httptest.ResponseRecorder {
	t.Helper()
	responses := make(chan *httptest.ResponseRecorder, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		responses <- apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}, "actor": apitest.SessionActor(),
		})
	}()
	testcleanup.Add(t, func() {
		apitest.CloseTestGate(f.failure.releaseBeforeApply)
		apitest.CloseTestGate(f.failure.release)
		testwait.Receive(t, "the transactional edit's exit once the test gates were released", done)
	})
	return responses
}

func (f *heldWriteFixture) expectFailedResponse(t *testing.T, responses <-chan *httptest.ResponseRecorder) {
	t.Helper()
	response := apitest.AwaitResponse(t, responses)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("edit with forced post-apply failure: status=%d body=%s", response.Code, response.Body.String())
	}
}

func (f *heldWriteFixture) liveText(t *testing.T) string {
	t.Helper()
	text, err := f.docs.Text(context.Background(), f.issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("read live document: %v", err)
	}
	return text
}

func (f *heldWriteFixture) assertLiveText(t *testing.T, want string) {
	t.Helper()
	if got := f.liveText(t); got != want {
		t.Fatalf("live document = %q, want %q", got, want)
	}
}

func (f *heldWriteFixture) assertLiveTextLacks(t *testing.T, text string) {
	t.Helper()
	if got := f.liveText(t); strings.Contains(got, text) {
		t.Fatalf("live document = %q, holds %q", got, text)
	}
}

func (f *heldWriteFixture) waitForLiveText(t *testing.T, want string) {
	t.Helper()
	apitest.WaitForLiveText(t, f.docs, f.issue.PrimaryArtifactID, want)
}

const heldWriteSettleReach = 500 * time.Millisecond

type heldSettleReading[T any] struct {
	Read  T
	Ahead []time.Duration
}

func awaitHeldSettlements[T any](t *testing.T, what string, read func() (T, bool), settles *clocktest.Fake) T {
	t.Helper()
	last := testwait.Until(t, what+", with no settlement left within reach on the document service's clock",
		func() (heldSettleReading[T], bool) {
			value, holds := read()
			reading := heldSettleReading[T]{Read: value}
			_, moved := settles.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				for _, at := range armed {
					reading.Ahead = append(reading.Ahead, at.Sub(now))
				}
				if len(armed) == 0 || armed[0].Sub(now) >= heldWriteSettleReach {
					return time.Time{}, false
				}
				return armed[0], true
			})
			return reading, !moved && holds
		})
	return last.Read
}

func (f *heldWriteFixture) waitOutSettlement(t *testing.T) []string {
	t.Helper()
	return awaitHeldSettlements(t, "every settlement armed on the held edit's document to have run",
		func() ([]string, bool) { return f.versions(t), true }, f.settles)
}

func (f *heldWriteFixture) startArmedSettlement(t *testing.T) (join func(testing.TB)) {
	t.Helper()
	armed := f.settles.AwaitArmed(t, "the settlement the room armed", 1)
	if ahead := armed[0].Sub(f.settles.Now()); ahead >= heldWriteSettleReach {
		t.Fatalf("the first deadline armed on the document service's clock stands %s ahead, past a settlement's reach of %s (every deadline armed: %v)",
			ahead, heldWriteSettleReach, armed)
	}
	return f.settles.StartMove("the move that ran the settlement armed at "+armed[0].Format(time.RFC3339Nano)+", queued behind the held edit's transaction", armed[0])
}

func (f *heldWriteFixture) versions(t *testing.T) []string {
	t.Helper()
	rows, err := f.probe.Query(context.Background(), `
		select number, coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number
	`, f.issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("read document versions: %v", err)
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var number int
		var markdown string
		if err := rows.Scan(&number, &markdown); err != nil {
			t.Fatalf("scan document version: %v", err)
		}
		versions = append(versions, strconv.Itoa(number)+": "+strconv.Quote(markdown))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read document versions: %v", err)
	}
	return versions
}

func (f *heldWriteFixture) waitForVersionHolding(t *testing.T, text string) {
	t.Helper()
	awaitHeldSettlements(t, fmt.Sprintf("a version holding %q", text), func() ([]string, bool) {
		versions := f.versions(t)
		return versions, slices.ContainsFunc(versions, func(version string) bool { return strings.Contains(version, text) })
	}, f.settles)
}

func (f *heldWriteFixture) assertVersionCount(t *testing.T, want int) {
	t.Helper()
	if versions := f.waitOutSettlement(t); len(versions) != want {
		t.Fatalf("document versions = %q, want %d", versions, want)
	}
}

func (f *heldWriteFixture) assertNoVersionHolds(t *testing.T, text string) {
	t.Helper()
	for _, version := range f.waitOutSettlement(t) {
		if strings.Contains(version, text) {
			t.Fatalf("version %s holds the rolled-back %q", version, text)
		}
	}
}

func (f *heldWriteFixture) assertDurableText(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, "the durable document to be "+strconv.Quote(want)+" (the durable text last read)", func() (string, bool) {
		got := f.durableText(t)
		return got, got == want
	})
}

func (f *heldWriteFixture) durableText(t *testing.T) string {
	t.Helper()
	rows, err := f.probe.Query(context.Background(), `
		select update from doc_updates where artifact_id = $1 order by version
	`, f.issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("read durable document updates: %v", err)
	}
	defer rows.Close()
	document := crdt.New()
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			t.Fatalf("scan durable document update: %v", err)
		}
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("apply durable document update: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read durable document updates: %v", err)
	}
	return apitest.RenderDocument(t, document)
}

func (f *heldWriteFixture) waitForLockWaiter(t *testing.T) {
	t.Helper()
	testwait.Until(t, "a request queued behind the held transaction (the sessions of this database last read waiting on a lock)", func() (int, bool) {
		var waiting int
		if err := f.probe.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+`
		`).Scan(&waiting); err != nil {
			t.Fatalf("inspect database locks: %v", err)
		}
		return waiting, waiting > 0
	})
}

type recordingVersionedStore struct {
	*docs.PgVersioned
	updates chan struct{}
}

func (s *recordingVersionedStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []docs.BrowserUpdate) (persistence.Version, error) {
	version, err := s.PgVersioned.AppendUpdatesWithCredit(ctx, room, updates)
	if err == nil {
		s.signal()
	}
	return version, err
}

func (s *recordingVersionedStore) AppendRoomFlush(ctx context.Context, room string, flush *docs.RoomFlush, through uint64, credit *docs.UpdateCredit) (persistence.Version, error) {
	version, err := s.PgVersioned.AppendRoomFlush(ctx, room, flush, through, credit)
	if err == nil {
		s.signal()
	}
	return version, err
}

func (s *recordingVersionedStore) AppendUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	version, err := s.PgVersioned.AppendUpdate(ctx, room, update)
	if err == nil {
		s.signal()
	}
	return version, err
}

func (s *recordingVersionedStore) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	version, err := s.PgVersioned.AppendUpdateTx(ctx, tx, room, update, contentChanged)
	if err == nil {
		s.signal()
	}
	return version, err
}

func (s *recordingVersionedStore) signal() {
	select {
	case s.updates <- struct{}{}:
	default:
	}
}

func drainDocumentUpdates(store *recordingVersionedStore) {
	for {
		select {
		case <-store.updates:
		default:
			return
		}
	}
}

func waitForDocumentUpdate(t *testing.T, store *recordingVersionedStore) {
	t.Helper()
	testwait.Receive(t, "a document mutation to reach persistence", store.updates)
}

type postApplyFailureDocs struct {
	docs.API
	beforeApply        chan struct{}
	releaseBeforeApply chan struct{}
	applied            chan struct{}
	release            chan struct{}
	failProjectMark    bool
	projectMarkPasses  int
}

func (d *postApplyFailureDocs) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	d.waitBeforeApply()
	applied, err := d.API.ApplyOps(ctx, artifactID, ops, actor, precondition)
	if err != nil {
		return docs.EditOutcome{}, err
	}
	close(d.applied)
	<-d.release
	return applied, errors.New("forced post-apply failure")
}

func (d *postApplyFailureDocs) AcceptSuggestion(ctx context.Context, artifactID, commentID, markID, replacement string, actor model.Actor) error {
	d.waitBeforeApply()
	if err := d.API.AcceptSuggestion(ctx, artifactID, commentID, markID, replacement, actor); err != nil {
		return err
	}
	close(d.applied)
	<-d.release
	return errors.New("forced post-apply failure")
}

func (d *postApplyFailureDocs) ProjectMark(ctx context.Context, artifactID, markID string, record docs.MarkRecord, actor model.Actor) error {
	if !d.failProjectMark {
		return d.API.ProjectMark(ctx, artifactID, markID, record, actor)
	}
	if d.projectMarkPasses > 0 {
		d.projectMarkPasses--
		return d.API.ProjectMark(ctx, artifactID, markID, record, actor)
	}
	d.waitBeforeApply()
	if err := d.API.ProjectMark(ctx, artifactID, markID, record, actor); err != nil {
		return err
	}
	close(d.applied)
	<-d.release
	return errors.New("forced post-projection failure")
}

func (d *postApplyFailureDocs) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (docs.Stored, error) {
	d.waitBeforeApply()
	_, err := d.API.ReplaceText(ctx, artifactID, markdown, actor, precondition)
	if err != nil {
		return docs.Stored{}, err
	}
	close(d.applied)
	<-d.release
	return docs.Stored{}, errors.New("forced post-apply failure")
}

func (d *postApplyFailureDocs) waitBeforeApply() {
	if d.beforeApply == nil {
		return
	}
	close(d.beforeApply)
	<-d.releaseBeforeApply
}

func waitForBeforeApply(t *testing.T, docs *postApplyFailureDocs) {
	t.Helper()
	testwait.Receive(t, "a document mutation to reach the pre-apply gate", docs.beforeApply)
}

func waitForPostApply(t *testing.T, docs *postApplyFailureDocs) {
	t.Helper()
	testwait.Receive(t, "a document mutation's write to complete", docs.applied)
}

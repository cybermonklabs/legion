//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// createProofLiveTour is a server whose documents settle only when a test waits for them.
func createProofLiveTour(t *testing.T) *testserver.RouteTour {
	t.Helper()
	return createProofLiveTourOn(t, nil)
}

func createProofLiveTourOn(t *testing.T, persistence func(*store.Store) docs.VersionedStore) *testserver.RouteTour {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		TestHooks: true, DocumentTestHooks: true, DocumentClock: clocktest.New(time.Now()), BrowserPeers: true,
		BrokerTokens: apitest.StubBrokerTokens(t, broker), Persistence: persistence,
	})
	return &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
}

// createProofHeldRoom keeps the next text of a browser in its document's room until a request stores it.
type createProofHeldRoom struct {
	*docs.PgVersioned
	holds          atomic.Bool
	held, released chan struct{}
	release        func()
}

func (s *createProofHeldRoom) AppendRoomFlush(ctx context.Context, room string, flush *docs.RoomFlush, through uint64, credit *docs.UpdateCredit) (persistence.Version, error) {
	if s.holds.CompareAndSwap(true, false) {
		close(s.held)
		<-s.released
	}
	return s.PgVersioned.AppendRoomFlush(ctx, room, flush, through, credit)
}

func (s *createProofHeldRoom) AppendRoomUpdatesTx(ctx context.Context, tx pgx.Tx, room string, flush *docs.RoomFlush, updates []docs.BrowserUpdate) (persistence.Version, []docs.BrowserUpdate, error) {
	defer s.release()
	return s.PgVersioned.AppendRoomUpdatesTx(ctx, tx, room, flush, updates)
}

func createProofHeldRoomTour(t *testing.T) (*testserver.RouteTour, *createProofHeldRoom) {
	t.Helper()
	held := &createProofHeldRoom{held: make(chan struct{}), released: make(chan struct{})}
	held.release = sync.OnceFunc(func() { close(held.released) })
	tour := createProofLiveTourOn(t, func(database *store.Store) docs.VersionedStore {
		held.PgVersioned = docs.NewPgVersioned(database)
		return held
	})
	testcleanup.Add(t, held.release)
	return tour, held
}

func createProofPeer(t *testing.T, tour *testserver.RouteTour, document string) *apitest.SyncedPeer {
	t.Helper()
	service, ok := testserver.DocumentServiceOf(api.ServerDepsForTest(tour.Served).Docs)
	if !ok {
		t.Fatalf("a browser's text needs a document service, got %T", api.ServerDepsForTest(tour.Served).Docs)
	}
	peer := apitest.ConnectBrowserPeer(t, service, document)
	testcleanup.Add(t, peer.Close)
	return peer
}

func createProofTypes(t *testing.T, tour *testserver.RouteTour, document string, change func(*pmdoc.Node) error) {
	t.Helper()
	peer := createProofPeer(t, tour, document)
	stored := apitest.StoredUpdateCount(t, tour.Database, document)
	peer.Edit(t, change)
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, tour.Database, document, stored+1)
	apitest.AwaitOwedSettlement(t, tour.Database, document)
}

func liveTextCreateProofFixtures() []createProofFixture {
	return slices.Concat(quotedLiveTextCreateProofFixtures(), closedLiveTextCreateProofFixtures())
}

// A quote of text that no version holds yet makes the request store that version.
func quotedLiveTextCreateProofFixtures() []createProofFixture {
	const restored = "The service ships behind a flag."
	var fixtures []createProofFixture
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, create := range []struct {
			path, table string
			project     bool
			updates     int
			body        map[string]any
		}{
			{"/issues/{key}/comments", "comments", false, 2, map[string]any{"body": "Say where this passage comes from."}},
			{"/artifacts/{id}/comments", "comments", true, 2, map[string]any{"body": "Say where this passage comes from."}},
			{"/issues/{key}/asks", "asks", false, 1, map[string]any{"question": "Is this passage right?"}},
			{"/artifacts/{id}/asks", "asks", true, 1, map[string]any{"question": "Is this passage right?"}},
		} {
			held := &createProofDocument{}
			base := createProofFixture{
				Route: "POST " + version + create.path, Variant: "quotes-text-that-no-version-holds", Status: http.StatusCreated,
				Stores: map[string]int{create.table: 1, "doc_updates": create.updates, "artifact_versions": 1, "artifact_reviews": 1},
				Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					tour, body := createProofLiveTour(t), map[string]any{}
					*held = *createProofUploaded(t, tour, create.project)
					held.Approve(t, tour)
					held.change(t, tour)
					maps.Copy(body, create.body)
					body["anchor"] = map[string]any{"artifact": held.id, "quote": restored}
					request := testserver.TourRequest{Path: map[string]string{"key": held.key}, Body: body, As: testserver.TourPerson("alice")}
					if create.project {
						request.Path = map[string]string{"id": held.id}
					}
					return tour, request
				},
				Typed: func(t *testing.T, tour *testserver.RouteTour) {
					createProofTypes(t, tour, held.id, createProofReplacesText("The service ships behind a canary.", restored))
				},
			}
			createProofEventContract(&base)
			build := base.ExpectEvents
			base.ExpectEvents = func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
				created, number := build(t, tour, request), apitest.LatestVersion(t, tour.Database, held.id).Number+1
				return func(t *testing.T, first *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
					return append([]createProofExpectedEvent{
						createProofCarriedEvent(held, number, createProofTextRestored),
						createProofEventFields("artifact.version", held.owner, map[string]any{
							"artifact_id": held.id, "name": "rollout.md", "version.number": number, "version.named": false,
						}),
					}, created(t, first, rows)...)
				}
			}
			fixtures = append(fixtures, base)
		}
	}
	return fixtures
}

func createProofReplacesText(from, to string) func(*pmdoc.Node) error {
	return func(tree *pmdoc.Node) error {
		index := slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool {
			return len(block.Children) == 1 && block.Children[0].Text == from
		})
		if index < 0 {
			return fmt.Errorf("the document holds no block of the one text run %q", from)
		}
		tree.Children[index].Children[0].Text = to
		return nil
	}
}

// createProofUnsettledQuestion writes a question block that no request has settled yet.
func createProofUnsettledQuestion(t *testing.T, tour *testserver.RouteTour, document string, bySession bool) {
	t.Helper()
	if bySession {
		apitest.OutsideSession(apitest.TourSession).Must(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits",
			map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": apitest.TourQuestionBlock}}}, http.StatusOK)
		apitest.AwaitOwedSettlement(t, tour.Database, document)
		return
	}
	asked, err := pmdoc.Parse(apitest.TourQuestionBlock)
	if err != nil {
		t.Fatal(err)
	}
	createProofTypes(t, tour, document, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, asked.Children...)
		return nil
	})
}

// A close first settles the text that its issue's documents still owe, and that text may ask a question.
// TestARefusedStatusWriteStoresAnUnsettledQuestionOnce has the two status-writes routes.
func closedLiveTextCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range []string{"PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}", "POST /api/v1/issues/{key}/status-change", createProofStateRoute} {
		for _, bySession := range []bool{false, true} {
			variant, stores := "closed-over-an-unsettled-question", map[string]int{"asks": 1, "artifact_versions": 2, "doc_updates": 1}
			if bySession {
				variant, stores = variant+"-of-a-session", map[string]int{"asks": 1, "ask_followers": 1, "artifact_versions": 1, "doc_updates": 1}
			}
			var issue apitest.TourIssue
			body, arm := createProofStatusBody(route, "done")
			fixtures = append(fixtures, createProofFixture{
				Route: route, Variant: variant, Arm: arm, Status: http.StatusOK, Stores: stores,
				Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					tour := createProofLiveTour(t)
					issue = tour.Issue(t)
					return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: testserver.TourPerson("alice")}
				},
				Typed: func(t *testing.T, tour *testserver.RouteTour) {
					createProofUnsettledQuestion(t, tour, issue.Document, bySession)
				},
				ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) createProofEventBuilder {
					return createProofClosedOverQuestion(t, tour, issue, bySession, true)
				},
			})
		}
	}
	return fixtures
}

func createProofClosedOverQuestion(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, bySession, byPerson bool) createProofEventBuilder {
	t.Helper()
	document := createProofCaptureDocument(t, tour, issue.Document, "", "")
	return func(_ *testing.T, _ *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
		var expected []createProofExpectedEvent
		closed, fields := document, map[string]any{"key": issue.Key, "status": "done"}
		if !bySession {
			expected = append(expected, createProofVersionEvent(document, false, nil))
			closed.Version++
		}
		if byPerson {
			fields["closed_by_person"] = true
		}
		return append(expected,
			createProofBlockAskEvent(rows, document.Owner, issue.Document),
			createProofEventFields("ask.resolved", document.Owner, map[string]any{
				"id": createProofCreatedID(rows, "asks"), "state": "resolved", "resolution.kind": "withdrawn",
				"resolution.reason": "Withdrawn by the close of " + issue.Key + ".",
			}),
			createProofEventFields("issue.closed", document.Owner, fields),
			createProofVersionEvent(closed, false, nil),
		)
	}
}

// The question that the close settles gets an event, so the sequence that the body names is no longer the last one.
func TestARefusedStatusWriteStoresAnUnsettledQuestionOnce(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		route, author string
		settled       map[string]int
	}{
		{"POST /api/v1/issues/{key}/status-writes", "a person", map[string]int{"asks": 1, "artifact_versions": 1}},
		{"POST /api/v2/issues/{key}/status-writes", "a person", map[string]int{"asks": 1, "artifact_versions": 1}},
		{"POST /api/v1/issues/{key}/status-writes", "a session", map[string]int{"asks": 1, "ask_followers": 1}},
		{"POST /api/v2/issues/{key}/status-writes", "a session", map[string]int{"asks": 1, "ask_followers": 1}},
	} {
		t.Run(write.route+" over the question of "+write.author, func(t *testing.T) {
			t.Parallel()
			tour := createProofLiveTour(t)
			issue, route := tour.Issue(t), createProofRoute(t, tour, write.route)
			closing := func() testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.TourPerson("alice"), Body: map[string]any{
					"status": "done", "expected_sequence": apitest.IssueLastSeq(t, tour.Database, issue.Key), "write_id": uuid.NewString(),
				}}
			}
			send := func(what, key string, request testserver.TourRequest, status int, stores map[string]int) {
				t.Helper()
				sources := createProofSources(t, tour, nil, stores)
				before := createProofRows(t, sources)
				if answer := tour.Send(t, route, request, key); answer.Code != status {
					t.Fatalf("%s: %d %s, want %d", what, answer.Code, answer.Body.String(), status)
				}
				createProofQuiet(t, tour)
				_, problems, _, _ := createProofStored(stores, before, createProofRows(t, sources))
				for _, problem := range problems {
					t.Errorf("%s: %s", what, problem)
				}
			}
			createProofQuiet(t, tour)
			createProofUnsettledQuestion(t, tour, issue.Document, write.author == "a session")
			refused, key := closing(), uuid.NewString()
			send("the close over an unsettled question", key, refused, http.StatusConflict, write.settled)
			send("its repeat", key, refused, http.StatusConflict, nil)
			send("a new close with the new sequence", uuid.NewString(), closing(), http.StatusOK, map[string]int{"event_write_ids": 1, "artifact_versions": 1, "doc_updates": 1})
			closed, err := api.ServerLoadIssueForTest(tour.Served, t.Context(), tour.Database.Pool, issue.Key)
			if err != nil || closed.Status != "done" {
				t.Fatalf("the issue after the new close: %q, %v, want done", closed.Status, err)
			}
		})
	}
}

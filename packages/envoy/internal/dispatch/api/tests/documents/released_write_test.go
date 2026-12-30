//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const releasedWriteProse = "# Read point\n\n" +
	"Alpha paragraph holds enough words to edit without touching its neighbours.\n\n" +
	"Bravo paragraph holds enough words to edit without touching its neighbours.\n\n" +
	"Charlie paragraph holds enough words to edit without touching its neighbours.\n\n" +
	"Delta paragraph holds enough words to edit without touching its neighbours.\n"

const releasedWriteBoundary = "controlled two-call service-to-API proof; not an unmodified production two-text route"

const releasedWriteLog = "dispatch: release a live write's operation"

// TestAReleasedWriteAnswersServiceUnavailable drives the edit route through a docs.API wrapper
// whose ApplyOps makes two real document operations in the route's one transaction, with a real
// browser commit between them. No production route makes two guarded text operations in one
// transaction (route_inventory_test.go), so the wrapper stands in for one; the document service,
// its guard and the route's error mapping are the production ones.
func TestAReleasedWriteAnswersServiceUnavailable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, cause, peerParagraph, peerText string
		second                               model.EditOp
	}{
		{
			name:          "block-second-target",
			cause:         "a commit of the target block",
			peerParagraph: "Bravo paragraph holds",
			peerText:      " The browser changed Bravo's tail.",
			second:        model.EditOp{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"},
		},
		{
			name:          "block-earlier-target",
			cause:         "a commit of the target block",
			peerParagraph: "Alpha paragraph holds",
			peerText:      " The browser changed Alpha's tail.",
			second:        model.EditOp{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"},
		},
		{
			name:     "fragment",
			cause:    "a structural commit",
			peerText: "Echo paragraph the browser typed between the operations.",
			second:   model.EditOp{Op: "insert", After: "end", Markdown: "Foxtrot paragraph the agent inserted.\n"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture := newReleasedWriteFixture(t)
			artifactID := fixture.artifactID
			peer := apitest.ConnectBrowserPeer(t, fixture.service, artifactID)
			testcleanup.Add(t, peer.Close)
			fixture.idle(t)
			before := fixture.state(t)
			versions := storedVersionCount(t, fixture.database, artifactID)
			if text := releasedWriteLiveText(t, fixture.service, artifactID); text != releasedWriteProse {
				t.Fatalf("fixture renders %q, want %q", text, releasedWriteProse)
			}

			wantPeer := releasedWriteProse
			if row.peerParagraph == "" {
				wantPeer += "\n" + row.peerText + "\n"
			} else {
				paragraph := row.peerParagraph + " enough words to edit without touching its neighbours."
				wantPeer = strings.Replace(wantPeer, paragraph, paragraph+row.peerText, 1)
			}
			var peerOnly releasedWriteState
			fixture.decorator.first = []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			fixture.decorator.between = func(ctx context.Context) {
				if during := fixture.state(t); !bytes.Equal(during.Live, before.Live) {
					t.Fatal("the first uncommitted operation changed the live room")
				}
				joined, err := fixture.service.Text(ctx, artifactID)
				wantJoined := strings.Replace(releasedWriteProse, "Alpha paragraph holds", "Alpha paragraph now holds", 1)
				if err != nil || joined != wantJoined {
					t.Fatalf("the handler's joined context reads %q, %v; want the first operation's state %q", joined, err, wantJoined)
				}
				if row.peerParagraph == "" {
					peer.AppendParagraph(t, row.peerText)
				} else {
					releasedWritePeerTail(t, peer, row.peerParagraph, row.peerText)
				}
				apitest.WaitForLiveText(t, fixture.service, artifactID, row.peerText)
				peerOnly = fixture.state(t)
				if peerOnly.LiveText != wantPeer || !maps.Equal(peerOnly.LiveVector, peer.Doc.StateVector()) {
					t.Fatalf("room after browser commit renders %q (vector_match=%t), want only the browser's edit %q",
						peerOnly.LiveText, maps.Equal(peerOnly.LiveVector, peer.Doc.StateVector()), wantPeer)
				}
			}

			body := map[string]any{"ops": []model.EditOp{row.second}, "actor": apitest.SessionActor()}
			response := apitest.SessionRequest(t, fixture.handler, http.MethodPost,
				"/api/v1/artifacts/"+artifactID+"/edits", body)
			fixture.idle(t)
			after := fixture.state(t)
			afterVersions := storedVersionCount(t, fixture.database, artifactID)
			secondErr := fixture.decorator.lastError
			guardCount := fixture.guardCount(row.cause)
			t.Logf("%s: row=%s status=%d body=%s second_error=%v service_unavailable=%t guard_cause=%q guard_count=%d boundary_calls=%d underlying_calls=%d first_changed=%t versions=%d->%d live=%q stored=%q",
				releasedWriteBoundary, row.name, response.Code, response.Body.String(), secondErr,
				errors.Is(secondErr, docs.ErrServiceUnavailable), row.cause, guardCount,
				fixture.decorator.calls, fixture.decorator.underlying, fixture.decorator.firstChanged,
				versions, afterVersions, after.LiveText, after.StoredText)
			if secondErr == nil {
				t.Fatalf("%s/%s: the second operation was taken; status=%d versions=%d->%d live=%q stored=%q; want its release and HTTP 503",
					releasedWriteBoundary, row.name, response.Code, versions, afterVersions, after.LiveText, after.StoredText)
			}
			if !errors.Is(secondErr, docs.ErrServiceUnavailable) {
				t.Fatalf("the second operation returned %v, want an error wrapping docs.ErrServiceUnavailable", secondErr)
			}
			if !fixture.decorator.firstChanged || fixture.decorator.calls != 1 || fixture.decorator.underlying != 2 || fixture.decorator.peerCommits != 1 {
				t.Fatalf("request made %d boundary calls, %d underlying calls (first_changed=%t) and %d peer commits; want 1, 2 (true) and 1",
					fixture.decorator.calls, fixture.decorator.underlying, fixture.decorator.firstChanged, fixture.decorator.peerCommits)
			}
			if guardCount != 1 || fixture.guardCount("") != 1 {
				t.Errorf("the guard logged %d releases for %q and %d in all, want exactly the one", guardCount, row.cause, fixture.guardCount(""))
			}
			if response.Code != http.StatusServiceUnavailable {
				t.Errorf("released request answered %d, want 503: %s", response.Code, response.Body.String())
			}
			refusal := apitest.DecodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if refusal.Code != "DOC_SERVICE_UNAVAILABLE" {
				t.Errorf("released request answered code %q, want DOC_SERVICE_UNAVAILABLE", refusal.Code)
			}
			if afterVersions != versions {
				t.Errorf("released request left %d versions, want %d", afterVersions, versions)
			}
			actorID := apitest.SessionActor()["id"].(string)
			var credited int
			if err := fixture.database.Pool.QueryRow(testwait.Context(t), `
				select count(*) from doc_pending_authors
				where artifact_id = $1 and actor_kind = 'session' and actor_id = $2
			`, artifactID, actorID).Scan(&credited); err != nil {
				t.Fatalf("read pending credit for the released agent: %v", err)
			}
			if credited != 0 {
				t.Errorf("released agent %s has %d pending credit rows, want none", actorID, credited)
			}
			if after.LiveText != wantPeer || after.StoredText != wantPeer ||
				!bytes.Equal(after.Live, peerOnly.Live) ||
				!maps.Equal(after.LiveVector, peerOnly.LiveVector) ||
				!maps.Equal(after.StoredVector, peerOnly.LiveVector) {
				t.Errorf("released request left live=%q stored=%q (live_bytes_match=%t live_vector_match=%t stored_vector_match=%t); want the browser-only state %q",
					after.LiveText, after.StoredText, bytes.Equal(after.Live, peerOnly.Live),
					maps.Equal(after.LiveVector, peerOnly.LiveVector), maps.Equal(after.StoredVector, peerOnly.LiveVector), wantPeer)
			}
			peer.Barrier(t)
			if text := apitest.RenderDocument(t, peer.Doc); text != wantPeer {
				t.Errorf("browser after the release renders %q, want %q", text, wantPeer)
			}
			if t.Failed() {
				return
			}

			requestCtx := fixture.decorator.lastContext
			retry := apitest.SessionRequest(t, fixture.handler, http.MethodPost,
				"/api/v1/artifacts/"+artifactID+"/edits", body)
			fixture.idle(t)
			retried := fixture.state(t)
			retryVersions := storedVersionCount(t, fixture.database, artifactID)
			wantRetry := strings.Replace(wantPeer, "Alpha paragraph holds", "Alpha paragraph now holds", 1)
			if row.second.Op == "insert" {
				wantRetry += "\nFoxtrot paragraph the agent inserted.\n"
			} else {
				wantRetry = strings.Replace(wantRetry, "Bravo paragraph holds", "Bravo paragraph now holds", 1)
			}
			t.Logf("%s: fresh-request retry row=%s status=%d body=%s error=%v versions=%d->%d live=%q stored=%q",
				releasedWriteBoundary, row.name, retry.Code, retry.Body.String(), fixture.decorator.lastError,
				afterVersions, retryVersions, retried.LiveText, retried.StoredText)
			if retry.Code != http.StatusOK || fixture.decorator.lastError != nil {
				t.Fatalf("the retry answered %d, error=%v: %s", retry.Code, fixture.decorator.lastError, retry.Body.String())
			}
			if fixture.decorator.lastContext == requestCtx || fixture.decorator.calls != 2 || fixture.decorator.underlying != 4 || fixture.decorator.peerCommits != 1 {
				t.Errorf("the retry did not run as one fresh request of two operations with no second browser commit: calls=%d underlying=%d peer_commits=%d same_context=%t",
					fixture.decorator.calls, fixture.decorator.underlying, fixture.decorator.peerCommits, fixture.decorator.lastContext == requestCtx)
			}
			if retryVersions != versions+1 {
				t.Errorf("one retry left %d versions, want %d", retryVersions, versions+1)
			}
			if retried.LiveText != wantRetry || retried.StoredText != wantRetry || !maps.Equal(retried.LiveVector, retried.StoredVector) {
				t.Errorf("the retry left live=%q stored=%q (vector_match=%t), want both writers' text once, %q",
					retried.LiveText, retried.StoredText, maps.Equal(retried.LiveVector, retried.StoredVector), wantRetry)
			}
			if version := testserver.VersionMarkdown(t, fixture.handler, artifactID, versions+1); version != wantRetry {
				t.Errorf("the retry's version = %q, want %q", version, wantRetry)
			}
			if fixture.guardCount("") != 1 {
				t.Errorf("the retry caused another release; %d in all, want 1", fixture.guardCount(""))
			}
		})
	}

	t.Run("normal-one-call-route", func(t *testing.T) {
		t.Parallel()
		fixture := newReleasedWriteFixture(t)
		peer := apitest.ConnectBrowserPeer(t, fixture.service, fixture.artifactID)
		testcleanup.Add(t, peer.Close)
		fixture.idle(t)
		versions := storedVersionCount(t, fixture.database, fixture.artifactID)
		response := apitest.SessionRequest(t, fixture.handler, http.MethodPost,
			"/api/v1/artifacts/"+fixture.artifactID+"/edits", map[string]any{
				"actor": apitest.SessionActor(),
				"ops": []model.EditOp{
					{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"},
					{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"},
				},
			})
		fixture.idle(t)
		after := fixture.state(t)
		want := strings.Replace(releasedWriteProse, "Alpha paragraph holds", "Alpha paragraph now holds", 1)
		want = strings.Replace(want, "Bravo paragraph holds", "Bravo paragraph now holds", 1)
		t.Logf("the unmodified route, one document operation per request: status=%d body=%s boundary_calls=%d underlying_calls=%d live=%q stored=%q",
			response.Code, response.Body.String(), fixture.decorator.calls, fixture.decorator.underlying, after.LiveText, after.StoredText)
		if response.Code != http.StatusOK || fixture.decorator.calls != 1 || fixture.decorator.underlying != 1 {
			t.Fatalf("the one-call request answered %d with %d boundary and %d underlying calls; want 200, 1 and 1: %s",
				response.Code, fixture.decorator.calls, fixture.decorator.underlying, response.Body.String())
		}
		if after.LiveText != want || after.StoredText != want || storedVersionCount(t, fixture.database, fixture.artifactID) != versions+1 {
			t.Errorf("the one-call request left live=%q stored=%q; want %q and exactly one new version", after.LiveText, after.StoredText, want)
		}
		if fixture.guardCount("") != 0 {
			t.Errorf("the one-call request logged %d releases, want none", fixture.guardCount(""))
		}
	})
}

type releasedWriteDocs struct {
	docs.API
	first        []model.EditOp
	between      func(context.Context)
	calls        int
	underlying   int
	peerCommits  int
	firstChanged bool
	lastError    error
	lastContext  context.Context
}

func (d *releasedWriteDocs) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	d.calls++
	d.lastContext = ctx
	if len(d.first) > 0 {
		d.underlying++
		outcome, err := d.API.ApplyOps(ctx, artifactID, d.first, actor, precondition)
		d.firstChanged = outcome.Changed
		if err != nil {
			d.lastError = err
			return outcome, err
		}
		if between := d.between; between != nil {
			d.between = nil
			between(ctx)
			d.peerCommits++
		}
	}
	d.underlying++
	outcome, err := d.API.ApplyOps(ctx, artifactID, ops, actor, precondition)
	d.lastError = err
	return outcome, err
}

type releasedWriteFixture struct {
	handler    http.Handler
	database   *store.Store
	service    *docs.Service
	decorator  *releasedWriteDocs
	artifactID string
	logged     *logtest.Recorder
}

func newReleasedWriteFixture(t *testing.T) *releasedWriteFixture {
	t.Helper()
	fixture := &releasedWriteFixture{logged: &logtest.Recorder{}}
	fixture.handler, fixture.database = testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		fixture.service = docs.New(docs.Deps{
			Store:           database,
			Identity:        apitest.HeaderIdentity(database),
			Settle:          apitest.PastTheRun,
			RoomIdleTimeout: apitest.PastTheRun,
			TestHooks:       true,
			Logger:          slog.New(fixture.logged),
		})
		apitest.ShutDownAtEnd(t, fixture.service)
		fixture.decorator = &releasedWriteDocs{API: fixture.service}
		return fixture.decorator
	})
	issue := apitest.CreateInteractionIssue(t, fixture.handler, "TEST", "Real released write", releasedWriteProse)
	fixture.artifactID = issue.PrimaryArtifactID
	return fixture
}

func (f *releasedWriteFixture) idle(t *testing.T) {
	t.Helper()
	if err := f.service.IdleForTest(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the request's document work: %v", err)
	}
}

type releasedWriteState struct {
	Live, Stored             []byte
	LiveText, StoredText     string
	LiveVector, StoredVector crdt.StateVector
}

func (f *releasedWriteFixture) state(t *testing.T) releasedWriteState {
	t.Helper()
	state, err := f.service.YjsState(testwait.Context(t), f.artifactID)
	if err != nil {
		t.Fatalf("read live and stored state: %v", err)
	}
	if state.Live == nil || state.Stored == nil {
		t.Fatalf("document lacks live or stored state: live=%t stored=%t", state.Live != nil, state.Stored != nil)
	}
	liveText, liveVector := releasedWriteStateView(t, *state.Live)
	storedText, storedVector := releasedWriteStateView(t, *state.Stored)
	return releasedWriteState{
		Live:         *state.Live,
		Stored:       *state.Stored,
		LiveText:     liveText,
		StoredText:   storedText,
		LiveVector:   liveVector,
		StoredVector: storedVector,
	}
}

func releasedWriteStateView(t *testing.T, state []byte) (string, crdt.StateVector) {
	t.Helper()
	document := crdt.New(crdt.WithFormatCleanup(false))
	if err := crdt.ApplyUpdateV1(document, state, nil); err != nil {
		t.Fatalf("decode document state: %v", err)
	}
	return apitest.RenderDocument(t, document), document.StateVector()
}

func (f *releasedWriteFixture) guardCount(cause string) int {
	count := 0
	for _, record := range f.logged.Records() {
		if record.Message != releasedWriteLog {
			continue
		}
		var room, reason string
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "room":
				room = attr.Value.String()
			case "cause":
				reason = attr.Value.String()
			}
			return true
		})
		if room == f.artifactID && (cause == "" || reason == cause) {
			count++
		}
	}
	return count
}

func releasedWritePeerTail(t *testing.T, peer *apitest.SyncedPeer, paragraph, tail string) {
	t.Helper()
	peer.Transact(t, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		for _, child := range fragment.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok || element.NodeName != "paragraph" {
				continue
			}
			for _, child := range element.Children() {
				run, ok := child.(*crdt.YXmlText)
				if !ok {
					continue
				}
				text := pmdoc.TextInTransaction(run)
				if strings.HasPrefix(text, paragraph) {
					run.Insert(txn, len(text), tail, nil)
					return nil
				}
			}
		}
		return fmt.Errorf("browser document has no paragraph opening with %q", paragraph)
	})
}

func releasedWriteLiveText(t *testing.T, documentService *docs.Service, artifactID string) string {
	t.Helper()
	text, err := documentService.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the live document: %v", err)
	}
	return text
}

func storedVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the document's versions: %v", err)
	}
	return count
}

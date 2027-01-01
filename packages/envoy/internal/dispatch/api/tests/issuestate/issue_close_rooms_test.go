//go:build testhooks

package issuestate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
)

func TestClosingAnIssueClosesItsRoomsFromItsCommit(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store:    database,
			Identity: apitest.HeaderIdentity(database),
			Settle:   apitest.PastTheRun,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	apitest.RunDocumentRoomSync(t, database, documentService)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closing issue", "A spec")
	documentServer := httptest.NewServer(http.HandlerFunc(documentService.ServeHTTP))
	testcleanup.Add(t, documentServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(documentServer.URL, "http") + "/ws/doc/" + issue.PrimaryArtifactID
	connection, wsResponse, err := apitest.DialLive(t, gws.DefaultDialer, wsURL, headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	body, err := json.Marshal(map[string]string{"status": "done"})
	if err != nil {
		t.Fatalf("encode close request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+issue.Key, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", response.Code, response.Body.String())
	}

	apitest.WaitForDocumentConnectionClose(t, connection)
	if _, err := apitest.ReplaceDocumentText(
		database, documentService, issue.PrimaryArtifactID, "after", model.Actor{Kind: "user", ID: "alice"},
	); !errors.Is(err, docs.ErrIssueClosed) {
		t.Fatalf("write to the closed issue's document = %v, want ErrIssueClosed", err)
	}
}

//nolint:paralleltest // the browser append pool has a 200 ms default that parallel tests' load could exceed.
func TestAKeystrokeWaitingOnASlowClosesDocumentLockIsStored(t *testing.T) {
	ctx := testwait.ReadingContext(t)
	const margin = 50 * time.Millisecond
	wrapper := &peerInsertDocs{}
	settles, otherClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	rooms := docstest.NewSignalWire()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Clock: settles, Rooms: rooms})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		wrapper.API = documentService
		return wrapper
	})
	apitest.RunDocumentRoomSync(t, database, documentService)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A slow close", apitest.CloseDecision)
	apitest.SettleNow(t, documentService, database, issue.PrimaryArtifactID, settles)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")

	var appendApplication string
	second := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		appendApplication = config.ConnConfig.RuntimeParams["application_name"]
		if appendApplication != "" {
			appendApplication += "/"
		}
		appendApplication += "dispatch-room-appends"
		before := config.BeforeConnect
		config.BeforeConnect = func(ctx context.Context, connection *pgx.ConnConfig) error {
			if before != nil {
				if err := before(ctx, connection); err != nil {
					return err
				}
			}
			if connection.RuntimeParams["application_name"] == appendApplication {
				connection.RuntimeParams["statement_timeout"] = strconv.FormatInt(storetest.LockWaitRoleDefault.Milliseconds(), 10)
			}
			return nil
		}
	})
	appends, err := second.Pool.RoomAppends()
	if err != nil {
		t.Fatalf("open the browser append pool: %v", err)
	}
	if before := storetest.StatementTimeoutIn(t, appends, "on the browser append pool before the close"); before != storetest.LockWaitRoleDefault {
		t.Fatalf("the browser append pool starts at statement_timeout %s, want the session's default %s", before, storetest.LockWaitRoleDefault)
	}
	other := docs.New(docs.Deps{Store: second, Identity: apitest.HeaderIdentity(second), Settle: apitest.PastTheRun, CloseMargin: margin, Clock: otherClock, Rooms: rooms})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, ctx, other) })
	apitest.RunDocumentRoomSync(t, second, other)
	rooms.AwaitReceiver(t, other.ProcessID())
	peer := apitest.ConnectBrowserPeer(t, other, issue.PrimaryArtifactID)
	var appendPID uint32
	wrapper.insert = func() {
		apitest.WaitPastOnTheDatabasesClock(t, database, margin)
		peer.AppendToFirstParagraph(t, " typed during the close")
		appendPID = waitForDocumentLockWaiter(t, database, issue.PrimaryArtifactID, appendApplication)
		storetest.HoldPastTheDefault(t)
	}
	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}

	testwait.Receive(t, "the close to end the browser's room on the other process", peer.Connection().Ended)
	stored := testwait.Until(t, "the keystroke typed while the close's write held the document's lock to be stored (the store's text)", func() (string, bool) {
		var appending bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity
			where datname = current_database() and pid = $1 and state <> 'idle')
		`, appendPID).Scan(&appending); err != nil {
			t.Fatalf("read whether the browser append is still running: %v", err)
		}
		stored := apitest.StoredDocumentText(t, database, issue.PrimaryArtifactID)
		return stored, strings.Contains(stored, "typed during the close") || !appending
	})
	if !strings.Contains(stored, "typed during the close") {
		t.Fatalf("the browser append ended without storing the keystroke typed while the close held the document's lock: %q", stored)
	}
	peer.Reconnect(t)
	scope, err := peer.Connection().AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
	if err != nil {
		t.Fatalf("authenticate the reconnected browser: %v", err)
	}
	if scope != "readonly" {
		t.Fatalf("the browser reconnected to the closed issue's document with scope %q, want readonly", scope)
	}
}

func waitForDocumentLockWaiter(t *testing.T, database *store.Store, artifactID, application string) uint32 {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	return testwait.Until(t, "the browser append to wait on the closing document's lock (the waiting backend)", func() (uint32, bool) {
		var pid uint32
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(min(a.pid), 0) from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.application_name = $2
			  and a.query like '%pg_advisory_xact_lock(hashtext($1))%'
			  and l.locktype = 'advisory' and not l.granted and l.objsubid = 1
			  and l.classid::bigint = ((hashtext($1)::bigint >> 32) & 4294967295)
			  and l.objid::bigint = (hashtext($1)::bigint & 4294967295)
		`, artifactID, application).Scan(&pid); err != nil {
			t.Fatalf("read the browser append waiting on the closing document's lock: %v", err)
		}
		return pid, pid != 0
	})
}

//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type accessMove struct {
	changes atomic.Pointer[store.AccessChanges]
	armed   atomic.Bool
}

func (move *accessMove) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select coalesce(a.project_key, ''), coalesce(p.visibility") && move.armed.CompareAndSwap(true, false) {
		move.changes.Load().Invalidate()
	}
	return ctx
}

func (*accessMove) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type refusedWaits struct {
	nth      atomic.Int64
	refusals chan *connwait.RefusedWait
}

func (waits *refusedWaits) serve(t *testing.T, handler http.Handler) (address string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, refusal := connwait.RefuseWait(r.Context(), int(waits.nth.Load()))
		waits.refusals <- refusal
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	testcleanup.Add(t, server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

func (waits *refusedWaits) opens(t *testing.T, url string, nth int) bool {
	t.Helper()
	waits.nth.Store(int64(nth))
	conn, response, err := apitest.DialLive(t, gws.DefaultDialer, url, apitest.AsUser("alice"))
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		t.Fatalf("dial %s: %v, with no response", url, err)
	}
	refused := testwait.Receive(t, "the upgrade's request", waits.refusals).Reached()
	switch {
	case refused && err == nil:
		t.Fatalf("the socket opened, though wait %d of its upgrade was refused", nth)
	case !refused && err != nil:
		t.Fatalf("the upgrade answered %s before it came to wait %d: %v", response.Status, nth, err)
	case refused:
		apitest.RequireTryAgain(t, fmt.Sprintf("the upgrade whose wait %d was refused", nth), response, apitest.TryAgainCode(nth))
	}
	return !refused
}

func TestASocketWhoseUpgradeIsRefusedAConnectionSaysToComeBack(t *testing.T) {
	t.Parallel()
	move := &accessMove{}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, move)
	})
	logged := &storetest.LockedLog{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, DocumentSocket: true, IdentityCacheOff: true, CredentialCheck: time.Hour, Settle: time.Hour,
		Logger: logger, DocumentLogger: logger,
	})
	move.changes.Store(api.ServerSocketAccessForTest(served))
	document := testserver.CreateIssueDocument(t, handler, testserver.CreatePlainIssue(t, handler, "OPEN"), "notes", "# Notes\n").ID
	const entry = "/assets/index-live.js"
	apitest.PublishBuild(t, database, "build-live", entry)
	apitest.RegisterProcess(t, database, "build-live", 0)
	apitest.SeedHubSettings(t, database)

	waits := &refusedWaits{refusals: make(chan *connwait.RefusedWait, 1)}
	address := waits.serve(t, handler)
	earlierPage := address + "/ws/doc/" + document + "?" + apitest.BrowserPageQuery()
	page := earlierPage + "&" + contracts.WebCapabilitiesParam + "=" + contracts.WebCapabilityDocumentDelete
	useDocument := func(t *testing.T, url string) {
		t.Helper()
		peer := docstest.Dial(t, url, apitest.AsUser("alice"), document, crdt.New())
		if _, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
			t.Fatalf("authenticate the document socket: %v", err)
		}
		apitest.RequireRoomOpen(t, "the document socket", peer)
	}
	useLive := func(t *testing.T, url string) {
		t.Helper()
		client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, url, apitest.AsUser("alice")).Read()
		client.Send(t, testserver.DeliverySubscribe("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
		client.Snapshot(t, "t")
	}

	openedAt := map[string]int{}
	for _, row := range []struct {
		name, url string
		moves     bool
		use       func(*testing.T, string)
	}{
		{"a document, by an earlier page", earlierPage, false, useDocument},
		{"a document", page, false, useDocument},
		{"a document, as its reader's access changes", page, true, useDocument},
		{"the live socket", address + "/ws/live?" + contracts.LiveSocketWebBuildParam + "=" + entry, false, useLive},
	} {
		t.Run(row.name, func(t *testing.T) {
			nth := 0
			for opened := false; !opened; {
				nth++
				move.armed.Store(row.moves)
				opened = waits.opens(t, row.url, nth)
			}
			if nth == 1 {
				t.Fatal("the upgrade waited for no connection, so no wait of it was refused")
			}
			openedAt[row.name] = nth

			move.armed.Store(row.moves)
			row.use(t, row.url)
			if testwait.Receive(t, "the used socket's request", waits.refusals).Reached() {
				t.Errorf("the open socket's reads came to wait %d, want no bound on them", nth)
			}
		})
	}
	if still, moved := openedAt["a document"], openedAt["a document, as its reader's access changes"]; still != 0 && moved != 0 && moved <= still {
		t.Errorf("the upgrade opened at wait %d as the access changed and at %d without, so it did not read its reader again", moved, still)
	}
	if lines := logged.String(); strings.Contains(lines, "level=ERROR") {
		t.Errorf("the refused waits wrote an error line:\n%s", lines)
	}
}

func TestAPageLoginRefusedAConnectionSaysToComeBack(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{IdentityCacheOff: true})
	for nth := 1; ; nth++ {
		ctx, refusal := connwait.RefuseWait(t.Context(), nth)
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/auth/whoami", nil)
		request.Header = apitest.AsUser("alice")
		var login string
		var ok bool
		response := httptest.NewRecorder()
		accesslog.HandlerFuncOn("/auth/whoami", func(w http.ResponseWriter, r *http.Request) {
			login, _, ok = (&access.Server{Server: served.Server}).PageLogin(w, r, nil)
		}, nil, slog.New(slog.DiscardHandler), nil)(response, request)
		if !refusal.Reached() {
			if nth == 1 || !ok || login != "alice" {
				t.Fatalf("the page's login with no wait refused of %d = %q, %t; want alice, after at least one wait", nth, login, ok)
			}
			return
		}
		if ok {
			t.Fatalf("the page's login was %q though its wait %d was refused", login, nth)
		}
		apitest.RequireTryAgain(t, fmt.Sprintf("the page's login whose wait %d was refused", nth), response.Result(), apitest.TryAgainCode(nth))
	}
}

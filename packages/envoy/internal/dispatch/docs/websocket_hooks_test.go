//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestDocumentSocketRefusesARoomOutsideTheSchema(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		corrupt func(*testing.T, *Service, string)
	}{
		{"a resident room the reader refuses", writeSchemaInvalidElement},
		{"a stored history only the renderer refuses", func(t *testing.T, service *Service, artifactID string) {
			if err := AppendRenderOnlySchemaViolationForTest(context.Background(), service.store, artifactID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.srv.CloseFrameTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)), 0)
			seedServiceText(t, service, artifactID, "before")
			test.corrupt(t, service, artifactID)
			httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
			testcleanup.Add(t, httpServer.Close)
			headers := http.Header{"X-Dispatch-User": []string{"alice"}}
			wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
			connection, response, err := documentDialer(t).Dial(wsURL, headers)
			if err != nil {
				t.Fatalf("connect outside-schema document: response=%#v err=%v, want an upgrade the server closes", response, err)
			}
			testcleanup.Add(t, func() { _ = connection.Close() })
			connection.SetReadDeadline(socketDeadline(t))
			_, message, err := connection.ReadMessage()
			var closed *gws.CloseError
			if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
				t.Fatalf("first frame = %q (%v), want close %d before any sync", message, err, documentSchemaCloseCode)
			}
			if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) {
				t.Fatalf("read after refused socket: %v, want ErrDocOutsideSchema", err)
			}
		})
	}
}

func TestTheStoreJudgesAnUpdateByItsHeader(t *testing.T) {
	t.Parallel()
	overTheCap := encoding.NewEncoder()
	overTheCap.WriteVarUint(1)
	overTheCap.WriteVarUint(maxUpdateItems + 1)
	malformed := encoding.NewEncoder()
	malformed.WriteVarUint(1)
	malformed.WriteVarUint(1)
	malformed.WriteRaw([]byte{0xff, 0xff, 0xff})
	for _, test := range []struct {
		name     string
		update   []byte
		appended func(*testing.T, error)
		loaded   func(*testing.T, error)
	}{
		{
			name:   "a header declaring more items than one update may hold",
			update: overTheCap.Bytes(),
			appended: func(t *testing.T, err error) {
				refusedForTheItemCap(t, "a transaction's append of an update over the cap", err, maxUpdateItems+1)
			},
			loaded: func(t *testing.T, err error) {
				refusedForTheItemCap(t, "a room's load of a history over the cap", err, maxUpdateItems+1)
			},
		},
		{
			name:   "a header that reads over a body that does not",
			update: malformed.Bytes(),
			appended: func(t *testing.T, err error) {
				if err != nil {
					t.Fatalf("a transaction's append of a malformed update: %v, want it taken: its header is all this check reads", err)
				}
			},
			loaded: func(t *testing.T, err error) {
				if err == nil {
					t.Fatal("a room took a history ygo cannot decode, want its load refused")
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "")
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the append: %v", err)
			}
			defer tx.Rollback(ctx)
			_, appended := NewPgVersioned(database).AppendUpdateTx(ctx, tx, artifactID, test.update, true)
			test.appended(t, appended)

			service := New(Deps{
				Store:       database,
				Persistence: failingVersionedStore{VersionedStore: NewPgVersioned(database), loadUpdate: test.update},
				Events:      events.NewBroker(),
				Identity:    headerIdentity(database),
				Settle:      time.Hour,
			})
			testcleanup.Add(t, func() {
				drainToGiveUp(t, service)
				_ = docstest.Shutdown(t, context.Background(), service)
			})
			hold := make(chan struct{})
			defer close(hold)
			service.beforeFailedEviction = func(room string) {
				if room == artifactID {
					<-hold
				}
			}

			test.loaded(t, service.warmLiveDocument(ctx, artifactID))
			if failure := service.roomFailure(artifactID); failure == nil {
				t.Error("the refused load left the room healthy, so nothing reloads the document")
			}
			if _, kept := service.roomLoads.Load(artifactID); kept {
				t.Error("the refused load left its record behind, which no instance will take")
			}
		})
	}
}

func TestALoadThatPanicsFailsItsRoomWhereThePanicIsMet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		callerGone bool
	}{
		{name: "a caller still waiting for the load"},
		{name: "a caller whose context ended while the load ran", callerGone: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "")
			panicking := &panickingRoomLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID}
			service := New(Deps{
				Store:       database,
				Persistence: panicking,
				Events:      events.NewBroker(),
				Identity:    headerIdentity(database),
				Settle:      time.Hour,
			})
			testcleanup.Add(t, func() {
				drainToGiveUp(t, service)
				_ = docstest.Shutdown(t, context.Background(), service)
			})
			evicting := make(chan struct{})
			releaseEviction := sync.OnceFunc(func() { close(evicting) })
			defer releaseEviction()
			service.beforeFailedEviction = func(room string) {
				if room == artifactID {
					<-evicting
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if row.callerGone {
				panicking.cancel = cancel
			}

			if err := service.warmLiveDocument(ctx, artifactID); err == nil {
				t.Fatal("the load's read panicked, want the load refused")
			}
			if failure := service.roomFailure(artifactID); failure == nil {
				t.Error("the panicking load left the room healthy, so nothing reloads the document")
			}
			if _, kept := service.roomLoads.Load(artifactID); kept {
				t.Error("the panicking load left its record behind, which no instance will take")
			}

			releaseEviction()
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("the load after the one that panicked: %v, want the document loaded", err)
			}
			if _, kept := service.roomLoads.Load(artifactID); !kept {
				t.Error("the load after the one that panicked kept no record, so an append while it ran reaches no cursor")
			}
			if failure := service.roomFailure(artifactID); failure != nil {
				t.Errorf("the load after the one that panicked met a failed room: %v", failure)
			}
		})
	}
}

func TestASocketsPreloadIsServedOnlyWhileTheHistoryHasNotMoved(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	var mu sync.Mutex
	var recording bool
	var decoded [][]byte
	service.bootstrapping = func(room string, state []byte) {
		mu.Lock()
		defer mu.Unlock()
		if recording && room == artifactID {
			decoded = append(decoded, state)
		}
	}
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	preload := func(t *testing.T) []byte {
		t.Helper()
		_, loaded, err := service.loadTree(context.Background(), artifactID)
		if err != nil || loaded == nil || len(loaded.Update) == 0 {
			t.Fatalf("load cold document: loaded=%v err=%v, want its durable history", loaded, err)
		}
		service.preloads.Store(artifactID, &preloadedDocument{loaded: *loaded})
		return loaded.Update
	}
	loadRoom := func(t *testing.T, want string) []byte {
		t.Helper()
		mu.Lock()
		recording, decoded = true, nil
		mu.Unlock()
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, want) {
			t.Fatalf("the loaded room reads %q (%v), want %q", text, err, want)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(decoded) != 1 {
			t.Fatalf("the room's load decoded %d states, want one", len(decoded))
		}
		return decoded[0]
	}

	held := preload(t)
	if served := loadRoom(t, "before"); &served[0] != &held[0] {
		t.Fatalf("the room loaded a %d-byte state, want the preloaded history itself", len(served))
	}
	if _, kept := service.preloads.Load(artifactID); kept {
		t.Fatal("a served preload stayed behind for a later load")
	}
	closeDocumentRoom(t, service, artifactID)

	held = preload(t)
	moved, err := encodeDocumentTree(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
		Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "appended"}},
	}}})
	if err != nil {
		t.Fatalf("encode appended update: %v", err)
	}
	if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, moved); err != nil {
		t.Fatalf("append update after the check: %v", err)
	}
	if served := loadRoom(t, "appended"); &served[0] == &held[0] {
		t.Fatal("the room loaded the stale preload")
	}
}

//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func newerContentDocument(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	if err := service.InjectUnknownElementForTest(context.Background(), artifactID); err != nil {
		t.Fatalf("write an element this build does not know: %v", err)
	}
	return service, artifactID
}

func storedHoldsUnknownElement(t *testing.T, service *Service, artifactID string) (bool, int64) {
	t.Helper()
	loaded, err := NewPgVersioned(service.store).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode the stored document: %v", err)
	}
	for _, child := range doc.GetXmlFragment(fragmentName).Children() {
		if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == UnknownElementForTest {
			return true, int64(loaded.Version)
		}
	}
	return false, int64(loaded.Version)
}

func TestADocumentHoldingAnUnknownElementReadsAsNewerContent(t *testing.T) {
	t.Parallel()
	service, artifactID := newerContentDocument(t)
	reads := []struct {
		name string
		read func() error
	}{
		{"text", func() error {
			_, err := service.Text(context.Background(), artifactID)
			return err
		}},
		{"text with token", func() error {
			_, _, err := service.TextWithToken(context.Background(), artifactID)
			return err
		}},
		{"blocks", func() error {
			_, err := service.Blocks(context.Background(), artifactID)
			return err
		}},
	}
	check := func(t *testing.T, where string) {
		t.Helper()
		for _, read := range reads {
			err := read.read()
			if !errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrDocSchema) || !strings.Contains(err.Error(), UnknownElementForTest) {
				t.Fatalf("%s %s: %v, want ErrDocNewerContent naming %q and not ErrDocSchema", where, read.name, err, UnknownElementForTest)
			}
			var newer *NewerContentError
			if !errors.As(err, &newer) {
				t.Fatalf("%s %s: %v is no *NewerContentError, so it names no element as data", where, read.name, err)
			}
			if !slices.Contains(newer.Elements, UnknownElementForTest) {
				t.Fatalf("%s %s: the refusal names the elements %q, want %q among them", where, read.name, newer.Elements, UnknownElementForTest)
			}
		}
	}
	check(t, "resident")
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the document: %v", err)
	}
	check(t, "stored")
	if cacheHas(service, artifactID) {
		t.Fatal("a document holding newer content was cached")
	}
}

func TestSettlementSkipsADocumentHoldingNewerContent(t *testing.T) {
	t.Parallel()
	service, artifactID := newerContentDocument(t)
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(artifactID, generation)

	var versions int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count document versions: %v", err)
	}
	if versions != 1 {
		t.Fatalf("settlement wrote %d versions for a document holding newer content, want 1", versions)
	}
	if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocNewerContent) {
		t.Fatalf("read after the settlement: %v, want ErrDocNewerContent", err)
	}
	waitForSettlementOwed(t, service, artifactID)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.failed != nil {
		t.Fatalf("settlement failed the live room: %v", state.failed)
	}
	if state.settleFailures != 0 {
		t.Fatalf("settlement recorded %d failures for a document holding newer content", state.settleFailures)
	}
}

func TestAReplacementOverNewerContentIsRefusedAndKeepsTheElement(t *testing.T) {
	t.Parallel()
	service, artifactID := newerContentDocument(t)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the document: %v", err)
	}
	held, head := storedHoldsUnknownElement(t, service, artifactID)
	if !held {
		t.Fatal("the stored document does not hold the element this build does not know")
	}
	replace := func(t *testing.T, service *Service, where string) {
		t.Helper()
		_, err := joinedReplaceText(service, artifactID, "replaced\n", model.Actor{Kind: "user", ID: "alice"})
		if !errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrDocSchema) {
			t.Fatalf("%s replacement: %v, want ErrDocNewerContent and not ErrDocSchema", where, err)
		}
		if held, after := storedHoldsUnknownElement(t, service, artifactID); !held || after != head {
			t.Fatalf("%s replacement left the stored document holding the element %t at head %d, want true at %d", where, held, after, head)
		}
	}
	replace(t, service, "stored")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	replace(t, service, "resident")
	if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocNewerContent) {
		t.Fatalf("read after the refused replacements: %v, want ErrDocNewerContent", err)
	}
	t.Run("declared", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "before\n")
		reads := pmdoc.SchemaVersion()
		number := newestVersionNumber(t, database, artifactID)
		stored := declareVersion(t, database, artifactID, number, backgroundVariant{name: "an unknown element declaring a newer schema version", unknown: true, declares: reads + 1, newer: true})
		service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		replaced := "replaced\n"
		_, _, err := rebuildDocument(t, service, artifactID, &replaced)
		declares := fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", reads+1, reads)
		var newer *NewerContentError
		element, versions := strings.Index(fmt.Sprint(err), UnknownElementForTest), strings.Index(fmt.Sprint(err), declares)
		if !errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrDocSchema) || !errors.As(err, &newer) || !slices.Contains(newer.Elements, UnknownElementForTest) || element < 0 || versions < element {
			t.Fatalf("a replacement over a version declaring schema version %d: %v, want ErrDocNewerContent naming %q as data and in its message, and then %q", reads+1, err, UnknownElementForTest, declares)
		}
		var after string
		if err := service.store.Pool.QueryRow(context.Background(),
			`select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`, artifactID, number).Scan(&after); err != nil || after != stored {
			t.Fatalf("version %d after the refused replacement holds %q (%v), want it as stored: %q", number, after, err, stored)
		}
		if newest := newestVersionNumber(t, service.store, artifactID); newest != number {
			t.Fatalf("the refused replacement left version %d, want %d the newest", newest, number)
		}
	})
}

func TestDocumentSocketClosesARoomHoldingNewerContentWithItsOwnCode(t *testing.T) {
	t.Parallel()
	for _, resident := range []bool{true, false} {
		name := "stored"
		if resident {
			name = "resident"
		}
		t.Run(name, func(t *testing.T) {
			service, artifactID := newerContentDocument(t)
			if !resident {
				if err := service.Evict(context.Background(), artifactID); err != nil {
					t.Fatalf("evict the document: %v", err)
				}
			}
			httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
			testcleanup.Add(t, httpServer.Close)
			headers := http.Header{"X-Dispatch-User": []string{"alice"}}
			wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
			connection, response, err := documentDialer(t).Dial(wsURL, headers)
			if err != nil {
				t.Fatalf("connect a document holding newer content: response=%#v err=%v, want an upgrade the server closes", response, err)
			}
			testcleanup.Add(t, func() { _ = connection.Close() })
			connection.SetReadDeadline(socketDeadline(t))
			_, message, err := connection.ReadMessage()
			var closed *gws.CloseError
			if !errors.As(err, &closed) || closed.Code != documentNewerContentCloseCode {
				t.Fatalf("first frame = %q (%v), want close %d before any sync", message, err, documentNewerContentCloseCode)
			}
			if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocNewerContent) {
				t.Fatalf("read after the refused socket: %v, want ErrDocNewerContent", err)
			}
		})
	}
}

func TestAWriteOfATypedBlockThisBuildDoesNotKnowIsRefused(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	writeCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	_, err = service.SeedText(writeCtx, artifactID, "# Notes\n\n:::nosuch{#n1}\nA block of no declared type.\n:::\n", model.Actor{Kind: "user", ID: "writer"})
	if !errors.Is(err, ErrInvalidMarkdown) || !strings.Contains(err.Error(), `unknown typed block "nosuch"`) {
		t.Fatalf("a write of the typed block nosuch answered %v, want ErrInvalidMarkdown naming the unknown typed block nosuch", err)
	}
}

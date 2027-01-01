//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	gws "github.com/gorilla/websocket"
)

// The room gauges follow what the service holds: two rooms, each with a writable document socket,
// and a third socket on the first, whose page creates what no live process reads, so its token is
// answered read-only, read 2 rooms, 3 document sockets (DocumentSockets, which the API serves as
// envoy_dispatch_sockets{kind="document"}) and 2 editors; a re-check that revokes one writable
// socket takes it out of the editors at once, and out of the sockets once it has closed; closing
// the read-only one takes it out too. A writable socket that its issue's close or its page ended is
// no editor while the service still holds it. A socket held in admission past the connection cap's place
// moves no socket count. A second one, which the cap refuses, and a socket refused as outside the
// schema are upgraded only to be closed: each adds no editor, counts while it waits for its page's
// close reply, and not once it has closed.
func TestRoomGaugesCountRoomsSocketsAndEditors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	first := createIssueDocument(t, database, 1, "# First")
	second := createIssueDocument(t, database, 2, "# Second")
	registry := metrics.New()
	service := newMeteredService(t, database, registry)
	server := newTestServer(t, service)
	seedServiceText(t, service, first, "First.\n")
	seedServiceText(t, service, second, "Second.\n")
	state := func() (rooms, sockets, editors int64) {
		return gauge(t, registry, roomsGauge), service.DocumentSockets(), gauge(t, registry, documentEditorsGauge)
	}
	await := func(what string, rooms, sockets, editors int64) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			gotRooms, gotSockets, gotEditors := state()
			return fmt.Sprintf("rooms %d, document sockets %d, editors %d", gotRooms, gotSockets, gotEditors),
				gotRooms == rooms && gotSockets == sockets && gotEditors == editors
		})
	}
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	current, newer := page(version, creatable), page(version+1, creatable)
	revoked := mustDialPage(t, server.URL, first, current)
	if !tokenWritable(t, revoked, first, current.Get("schema_version")) {
		t.Fatal("a current page was authenticated read-only")
	}
	kept := mustDialPage(t, server.URL, second, newer)
	if !tokenWritable(t, kept, second, newer.Get("schema_version")) {
		t.Fatal("a page one version newer creating what this process creates was authenticated read-only")
	}
	await("two rooms with one writable socket each", 2, 2, 2)
	unreadable := page(version+1, version+1)
	readOnly := mustDialPage(t, server.URL, first, unreadable)
	if tokenWritable(t, readOnly, first, unreadable.Get("schema_version")) {
		t.Fatal("a page creating what no live process reads was authenticated read-write")
	}
	if rooms, sockets, editors := state(); rooms != 2 || sockets != 3 || editors != 2 {
		t.Fatalf("beside a socket answered read-only the gauges read %d rooms, %d document sockets and %d editors, want 2, 3 and 2: the read-only socket counts as a socket and not as an editor", rooms, sockets, editors)
	}

	service.schemaAdmissions.revokeUnless(schemaFleet{minVersion: version, maxCreatable: version + 1})
	if _, sockets, editors := state(); editors != 1 || sockets != 3 {
		t.Fatalf("once the re-check revoked one writable socket the gauges read %d editors and %d sockets, want 1 editor and the socket still counted until it closes", editors, sockets)
	}
	requireRevokedClose(t, revoked, "the revoked socket")
	await("the revoked socket to leave the count once it closed", 2, 2, 1)
	_ = readOnly.Close()
	testwait.Until(t, "the closed read-only socket to leave the count", func() (string, bool) {
		sockets := service.DocumentSockets()
		return fmt.Sprintf("document sockets %d", sockets), sockets == 1
	})

	t.Run("a socket ended by its issue's close or by its page is no editor while it is still held", func(t *testing.T) {
		registry := metrics.New()
		holding := newMeteredService(t, database, registry)
		closed, closeSocket := context.WithCancelCause(context.Background())
		left, leave := context.WithCancel(context.Background())
		for _, end := range []*socketEnd{newSocketEnd(closed, context.Background()), newSocketEnd(context.Background(), left)} {
			admission := &schemaAdmission{end: end}
			holding.schemaAdmissions.admit(admission)
			holding.schemaAdmissions.answered(admission, true)
		}
		if editors := gauge(t, registry, documentEditorsGauge); editors != 2 {
			t.Fatalf("two writable sockets read as %d editors, want 2", editors)
		}
		closeSocket(storeHoldClose{cause: errIssueAdmissionRevoked})
		if editors := gauge(t, registry, documentEditorsGauge); editors != 1 {
			t.Fatalf("once an issue's close ended one of two writable sockets the gauge reads %d editors, want 1", editors)
		}
		leave()
		if editors := gauge(t, registry, documentEditorsGauge); editors != 0 {
			t.Fatalf("once the page of the other left the gauge reads %d editors, want 0", editors)
		}
	})

	t.Run("a socket refused for capacity leaves the count once it closed", func(t *testing.T) {
		registry := metrics.New()
		held, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		capped := newMeteredService(t, database, registry, func(deps *Deps) { deps.MaxDocConnections = 1 })
		capped.afterSocketIssueRead = func(string) {
			once.Do(func() {
				close(held)
				<-release
			})
		}
		cappedServer := newTestServer(t, capped)
		admitted := dialSocketAsync(t, cappedServer.URL, first)
		testwait.Receive(t, "the first socket to hold in its admission, its connection's place taken", held)
		if sockets, editors := capped.DocumentSockets(), gauge(t, registry, documentEditorsGauge); sockets != 0 || editors != 0 {
			t.Fatalf("while a socket holds in admission the gauges read %d sockets and %d editors, want none", sockets, editors)
		}
		refuseSocket(t, cappedServer.URL, first, "a socket past the connection cap")
		testwait.Until(t, "the socket the cap refused to leave the count, having added no editor", func() (string, bool) {
			sockets, editors := capped.DocumentSockets(), gauge(t, registry, documentEditorsGauge)
			return fmt.Sprintf("%d sockets, %d editors", sockets, editors), sockets == 0 && editors == 0
		})
		close(release)
		opened := testwait.Receive(t, "the held socket to open once released", admitted)
		if opened.err != nil {
			t.Fatalf("the held socket: %v", opened.err)
		}
		_ = opened.connection.Close()
	})

	t.Run("a socket refused outside the schema counts until its close reply", func(t *testing.T) {
		outside := createIssueDocument(t, database, 3, "# Outside")
		seedServiceText(t, service, outside, "before")
		if err := AppendRenderOnlySchemaViolationForTest(context.Background(), service.store, outside); err != nil {
			t.Fatal(err)
		}
		refusing := newMeteredService(t, database, metrics.New())
		refusing.srv.CloseFrameTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)), 0)
		refusingServer := newTestServer(t, refusing)
		connection, response, err := dialPage(t, refusingServer.URL, outside, current)
		if err != nil {
			t.Fatalf("connect outside-schema document: response=%#v err=%v, want an upgrade the server closes", response, err)
		}
		defer connection.Close()
		connection.SetCloseHandler(func(int, string) error { return nil })
		_ = connection.SetReadDeadline(socketDeadline(t))
		var closed *gws.CloseError
		if _, _, err := connection.ReadMessage(); !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
			t.Fatalf("the refused socket ended with %v, want its close %d", err, documentSchemaCloseCode)
		}
		if sockets := refusing.DocumentSockets(); sockets != 1 {
			t.Fatalf("while the refused socket waits for its page's close reply the service counts %d document sockets, want 1", sockets)
		}
		_ = connection.Close()
		testwait.Until(t, "the refused socket to leave the count once it closed", func() (string, bool) {
			sockets := refusing.DocumentSockets()
			return fmt.Sprintf("document sockets %d", sockets), sockets == 0
		})
	})
}

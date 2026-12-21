package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// holdRoom is a document holding seed, stored as gateRoom stores it with no read floor, on a
// database of its own, served by a service of its own with the test hooks on, whose settlement
// waits an hour and whose lines are JSON in logs. A page dialed to serverURL is served as a person
// who sees viewer's projects, handed as the api package hands them (WithSocketCaller,
// WithSocketViewer), or, for a nil viewer, with none handed, which shows the page no project.
func holdRoom(t *testing.T, seed string, viewer *model.Viewer) (s *Service, room, serverURL string, logs *landingLines) {
	t.Helper()
	database := storetest.Open(t)
	room = createDocument(t, database, seed)
	tree, err := pmdoc.Parse(seed)
	if err != nil {
		t.Fatal(err)
	}
	update, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, NewPgVersioned(database), room, update)
	logs = &landingLines{}
	deps := testServiceDeps(database)
	deps.Logger, deps.TestHooks = slog.New(slog.NewJSONHandler(logs, nil)), true
	s = New(deps)
	s.SetFormGate(formKept)
	s.settle = time.Hour
	testcleanup.Add(t, func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	handler := http.HandlerFunc(s.ServeHTTP)
	if viewer != nil {
		handler = func(w http.ResponseWriter, r *http.Request) {
			s.ServeHTTP(w, r.WithContext(WithSocketViewer(WithSocketCaller(r.Context(), PersonCaller("alice")), viewer)))
		}
	}
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	return s, room, server.URL, logs
}

// seesD1 is a person who sees the project of the Legion daemon D1, and D2's.
var seesD1 = &model.Viewer{Person: "alice", Sees: []string{"D1", "D2"}}

// allowedWord is the word on creation of a socket admitted while creation is allowed.
var allowedWord = creationWord(creationhold.Hold{}.For(model.Viewer{}))

// contractN is the daemon contract from which a Legion daemon reads lists.
const contractN = creationhold.GateBlocksFromDispatch

// recordDaemon records contract (nil for a request with no header) as the latest declaration of
// project's Legion daemon, renewed at at.
func recordDaemon(t *testing.T, s *Service, project string, contract *int, at time.Time) {
	t.Helper()
	if err := creationhold.Record(context.Background(), s.store.Pool, slog.New(slog.DiscardHandler), "test", project, contract, at); err != nil {
		t.Fatalf("record the declaration of %s's daemon: %v", project, err)
	}
}

// heldRefusalOf is the items and the held of the hold refusal p read, failing t unless p read one
// refusal message whose payload after contracts.DocumentUpdateRefusedMessagePrefix is the object
// {"items": [...], "held": {...}}, and was closed with 4413 DOC_UPDATE_REFUSED.
func heldRefusalOf(t *testing.T, p *statusFramePage) (items [][2]uint64, held string) {
	t.Helper()
	var refusals []string
	for _, message := range p.stateless {
		if payload, refusal := strings.CutPrefix(message, contracts.DocumentUpdateRefusedMessagePrefix); refusal {
			refusals = append(refusals, payload)
		}
	}
	var payload struct {
		Items [][2]uint64     `json:"items"`
		Held  json.RawMessage `json:"held"`
	}
	if len(refusals) != 1 || json.Unmarshal([]byte(refusals[0]), &payload) != nil || payload.Held == nil {
		t.Fatalf("the page read the refusals %q, want one whose payload is {\"items\": [...], \"held\": {...}}", refusals)
	}
	if !closedWith(p, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason) {
		t.Fatalf("the refused page ended with %v, want the close %d %s", p.ended, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason)
	}
	return payload.Items, string(payload.Held)
}

// requireNoListStored fails t unless neither room's resident document on s nor its stored history
// holds a bullet list, and the document has no read floor.
func requireNoListStored(t *testing.T, s *Service, room, when string) {
	t.Helper()
	waitForLandedAppends(t, s, room)
	loaded, err := s.persistence.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	if live := s.srv.GetDoc(room); live != nil && findElement(copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 871).GetXmlFragment(fragmentName), "bullet_list") != nil {
		t.Fatalf("%s: the room holds the list", when)
	}
	if findElement(copyPageDocument(t, loaded.Update, 872).GetXmlFragment(fragmentName), "bullet_list") != nil {
		t.Fatalf("%s: the stored history holds the list", when)
	}
	requireReadFloor(t, s.persistence, room, 0, when)
}

// socketEndWait bounds how long a row of the creation hold waits for the room to end a page's
// socket: the close follows the frame that causes it within milliseconds, so a socket still open
// this long is one the room does not end.
const socketEndWait = 20 * time.Second

// readToTheEndWithin reads the room's messages to p's socket until it ends, failing t, naming
// what it waited for, where the socket is still open after socketEndWait.
func readToTheEndWithin(t *testing.T, p *statusFramePage, what string) {
	t.Helper()
	ended := make(chan struct{})
	timer := time.AfterFunc(socketEndWait, func() {
		select {
		case <-ended:
		default:
			_ = p.connection.SetReadDeadline(time.Now())
		}
	})
	defer timer.Stop()
	defer close(ended)
	for p.ended == nil {
		_, message, err := p.connection.ReadMessage()
		if err != nil {
			var timeout interface{ Timeout() bool }
			if errors.As(err, &timeout) && timeout.Timeout() {
				t.Fatalf("the socket was still open %v after %s, which the room was to end it on", socketEndWait, what)
			}
			p.ended = err
			return
		}
		if _, kind, read, named := documentMessageKind(message); named && kind == hocuspocusStatelessType {
			if payload, err := encoding.NewDecoder(message[read:]).ReadVarString(); err == nil {
				p.stateless = append(p.stateless, payload)
			}
		}
	}
}

// listRefusedFor sends p's list into the first block of type parent and reads to the socket's end,
// and answers the update with the client and first clock it inserts at.
func listRefusedFor(t *testing.T, p *statusFramePage, parent, text string) [2]uint64 {
	t.Helper()
	list := listInto(parent, text)(t, p.doc)
	p.refusing(list)
	p.sendSync(ygsync.EncodeUpdate(list))
	readToTheEndWithin(t, p, "the list")
	return *p.refused
}

// A frame that gives a document holding no widened content its first is judged by the creation
// hold the room's apply check reads for that frame, whatever the hold was when the socket was
// admitted: a page admitted while creation was allowed, after a live process of the release
// before registers, has its list into a requirement refused with the hold (4413, the roll named),
// and nothing of it is stored and no floor is left. A room whose facts are unknown, after its
// commit note failed, reads the hold too, though the document holds a list: its list into a check
// is refused while the roll holds. With creation allowed, the same frame is stored with its floor,
// and its store writes one landing line with the rows and numbers of the read that allowed it.
func TestTheApplyCheckReadsTheHoldForEveryFrameThatGivesFirstWidenedContent(t *testing.T) {
	t.Parallel()
	t.Run("a socket admitted while allowed", func(t *testing.T) {
		t.Parallel()
		s, room, serverURL, logs := holdRoom(t, pageCheckSeed, nil)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		registerTheRoll(t, s.store)
		listRefusedFor(t, p, "requirement", "Listed once the roll began.")
		_, held := heldRefusalOf(t, p)
		if held != `{"state":"held","roll":true,"daemons":[],"hidden":false}` {
			t.Fatalf("the refusal's held is %s, want the roll's", held)
		}
		requireNoListStored(t, s, room, "after the refused list")

		if _, err := s.store.Pool.Exec(context.Background(), `delete from server_processes`); err != nil {
			t.Fatal(err)
		}
		nameDaemons(t, s.store, "D1")
		if err := creationhold.Record(context.Background(), s.store.Pool, slog.New(slog.DiscardHandler), "test", "D1", new(creationhold.GateBlocksFromDispatch), time.Now()); err != nil {
			t.Fatal(err)
		}
		again := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, again, true)
		again.sendSync(ygsync.EncodeUpdate(listInto("requirement", "Listed while allowed.")(t, again.doc)))
		if !again.barrier("the page's barrier after its allowed list") || again.statuses[len(again.statuses)-2] != 1 {
			t.Fatalf("the allowed list was answered %v and the page ended with %v", again.statuses, again.ended)
		}
		waitForLandedAppends(t, s, room)
		requireReadFloor(t, s.persistence, room, listVersion, "after the allowed list")
		landed := logs.read(t)
		if len(landed) != 1 {
			t.Fatalf("the stored list wrote %d landing lines, want one: %v", len(landed), landed)
		}
		rows, _ := json.Marshal(landed[0]["rows"])
		if landed[0]["writer"] != pageFrameWriter || string(rows) != fmt.Sprintf(`[{"contract":%d,"lapsed":false,"project":"D1"}]`, creationhold.GateBlocksFromDispatch) {
			t.Fatalf("the stored list wrote the landing line %v, want one naming the document socket and D1 at %d", landed[0], creationhold.GateBlocksFromDispatch)
		}
	})
	t.Run("a room whose facts are unknown", func(t *testing.T) {
		t.Parallel()
		s, room, serverURL, _ := holdRoom(t, listSeed, nil)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		var panicking atomic.Bool
		hook := func(string) {
			if panicking.CompareAndSwap(true, false) {
				panic("the room's commit note fails for the test")
			}
		}
		s.commitHooks.beforeCommitClass.Store(&hook)
		panicking.Store(true)
		text := firstPageText(t, elementOfType(t, p.doc.GetXmlFragment(fragmentName), "check"))
		p.sendSync(ygsync.EncodeUpdate(docspeer.Transact(p.doc, func(tx *crdt.Transaction) { text.Insert(tx, 0, "Typed ", nil) })))
		p.readUntil("the room's answer to the typing whose note fails", func() bool { return len(p.statuses) == 3 })
		registerTheRoll(t, s.store)
		listRefusedFor(t, p, "check", "Listed while the facts are unknown.")
		if _, held := heldRefusalOf(t, p); held != `{"state":"held","roll":true,"daemons":[],"hidden":false}` {
			t.Fatalf("the refusal's held is %s, want the roll's", held)
		}
	})
}

// A read of the creation hold that fails, in the apply check of a frame that gives its document
// its first widened content, closes the page with the transient DOC_BUSY (4503), whichever of its
// reads fails, and stores nothing and no floor; the page's next try, with the read whole, is stored.
func TestAFailedHoldReadClosesThePageFrameBusyWithNothingStored(t *testing.T) {
	t.Parallel()
	for read, name := range map[CreationHoldRead]string{
		CreationHoldFleetRead: "the fleet read", CreationHoldDeclarationsRead: "the declarations read", CreationHoldSettingsRead: "the legion_settings read",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, room, serverURL, _ := holdRoom(t, pageCheckSeed, nil)
			p := dialPageAt(t, serverURL, room, listVersion, true)
			requireAdmitted(t, p, true)
			if err := s.FailCreationHoldRead(read); err != nil {
				t.Fatal(err)
			}
			p.sendSync(ygsync.EncodeUpdate(listInto("requirement", "Listed while the hold's read fails.")(t, p.doc)))
			if answered := p.barrier("the page's barrier after its list"); answered || !closedWith(p, contracts.DocumentBusyCloseCode, contracts.DocumentBusyCloseReason) {
				t.Fatalf("the page whose hold read failed was answered %t and ended with %v, want the close %d", answered, p.ended, contracts.DocumentBusyCloseCode)
			}
			requireNoListStored(t, s, room, name+" failed")
			again := dialPageAt(t, serverURL, room, listVersion, true)
			requireAdmitted(t, again, true)
			again.sendSync(ygsync.EncodeUpdate(listInto("requirement", "Listed once the read is whole.")(t, again.doc)))
			if !again.barrier("the page's barrier after its list") {
				t.Fatalf("the list once the read was whole ended the page with %v", again.ended)
			}
			waitForLandedAppends(t, s, room)
			requireReadFloor(t, s.persistence, room, listVersion, "after the read was whole")
		})
	}
}

// A frame that still carries a document's first widened content while creation is held is refused
// with the update refusal, 4413, never the busy close a page sends again, and the refusal's
// payload names the items that bring that content and what holds creation, as the socket's person
// is shown it: the roll; a Legion daemon legion_settings names, with each cause - no record and a
// request with no header alike ("none"), a number below the contract ("below", with it), a lapsed
// record ("lapsed") - to a person who sees its project; and to a person who does not, only that a
// daemon they cannot see holds creation, with no key and no number.
func TestAFrameWithFirstWidenedContentWhileHeldIsRefusedNotBusy(t *testing.T) {
	t.Parallel()
	const n = creationhold.GateBlocksFromDispatch
	record := func(contract *int, at time.Time) func(*testing.T, *Service) {
		return func(t *testing.T, s *Service) {
			nameDaemons(t, s.store, "D1")
			if err := creationhold.Record(context.Background(), s.store.Pool, slog.New(slog.DiscardHandler), "test", "D1", contract, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, row := range []struct {
		name   string
		viewer *model.Viewer
		hold   func(*testing.T, *Service)
		held   string
	}{
		{"the roll", seesD1, func(t *testing.T, s *Service) { registerTheRoll(t, s.store) }, `{"state":"held","roll":true,"daemons":[],"hidden":false}`},
		{"D1 with no record", seesD1, func(t *testing.T, s *Service) { nameDaemons(t, s.store, "D1") }, `{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"none"}],"hidden":false}`},
		{"D1 whose request carried no header", seesD1, record(nil, time.Now()), `{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"none"}],"hidden":false}`},
		{"D1 below the contract", seesD1, record(new(n-1), time.Now()), fmt.Sprintf(`{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"below","declared":%d}],"hidden":false}`, n-1)},
		{"D1 lapsed", seesD1, record(new(n), time.Now().Add(-time.Hour)), `{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"lapsed"}],"hidden":false}`},
		{"D1 below the contract, to a person who does not see it", &model.Viewer{Person: "bob"}, record(new(n-1), time.Now()), `{"state":"held","roll":false,"daemons":[],"hidden":true}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, room, serverURL, _ := holdRoom(t, pageCheckSeed, row.viewer)
			p := dialPageAt(t, serverURL, room, listVersion, true)
			requireAdmitted(t, p, true)
			row.hold(t, s)
			refused := listRefusedFor(t, p, "requirement", "Listed while creation is held.")
			items, held := heldRefusalOf(t, p)
			if len(items) != 1 || items[0] != refused {
				t.Fatalf("the refusal names the items %v, want the list's client and first clock %v alone", items, refused)
			}
			if held != row.held {
				t.Fatalf("the refusal's held is %s, want %s", held, row.held)
			}
			if row.viewer.Person == "bob" && (strings.Contains(strings.Join(p.stateless, ""), "D1") || strings.Contains(strings.Join(p.stateless, ""), fmt.Sprint(n-1))) {
				t.Fatalf("the page of a person who does not see D1 read %q, which names D1 or its number", p.stateless)
			}
			requireNoListStored(t, s, room, "after the refused list")
		})
	}
}

// A document that already holds widened content takes more of it while creation is held: a list
// added inside a check of a document whose requirement holds a list is stored, through the page's
// frame, with no hold read and no refusal, while a live process of the release before holds
// creation by the roll.
func TestAFrameIntoADocumentThatHoldsAListIsStoredWhileHeld(t *testing.T) {
	t.Parallel()
	s, room, serverURL, logs := holdRoom(t, listSeed, nil)
	p := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, p, true)
	registerTheRoll(t, s.store)
	list := listInto("check", "Listed in the check while held.")(t, p.doc)
	p.sendSync(ygsync.EncodeUpdate(list))
	if !p.barrier("the page's barrier after its list") || p.statuses[len(p.statuses)-2] != 1 {
		t.Fatalf("the list into the check was answered %v and the page ended with %v", p.statuses, p.ended)
	}
	waitForLandedAppends(t, s, room)
	loaded, err := s.persistence.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	if !pageHolds(t, copyPageDocument(t, loaded.Update, 873), list) {
		t.Fatal("the stored history does not hold the list added inside the check")
	}
	if landed := logs.read(t); len(landed) != 0 {
		t.Fatalf("a list into a document that holds one wrote landing lines %v", landed)
	}
}

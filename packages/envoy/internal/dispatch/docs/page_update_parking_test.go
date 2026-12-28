package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openGuardedPageRoom(t *testing.T, invalid bool) (*Service, string, *statusFramePage, *statusFramePage, guardedHistory, *storetest.LockedLog) {
	t.Helper()
	f := makeGuardedHistory(t, invalid)
	logs, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	appendUpdates(t, NewPgVersioned(database), room, f.base)
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	server := newTestServer(t, service)
	a := dialWritableStatusFramePage(t, server.URL, room)
	a.handshake()
	b := dialWritableStatusFramePage(t, server.URL, room)
	b.handshake()
	return service, room, a, b, f, logs
}

func dialReceiptStatusFramePage(t *testing.T, serverURL, room string) *statusFramePage {
	t.Helper()
	address := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + room + "?" + writableStatusFramePage().Encode()
	headers := http.Header{"X-Dispatch-User": {"alice"}}
	headers.Set("Dispatch-Update-Receipts", "1")
	conn, _, err := documentDialer(t).Dial(address, headers)
	if err != nil {
		t.Fatalf("dial the opted-in document socket: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close() })
	page := &statusFramePage{t: t, connection: conn, artifactID: room, doc: crdt.New()}
	testcleanup.Add(t, page.doc.Destroy)
	page.answerToken()
	page.handshake()
	return page
}

func TestOptedInSocketReceivesItsIntegratedAndParkedRowVersionsBeforeSyncStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := makeGuardedHistory(t, false)
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	appendUpdates(t, NewPgVersioned(database), room, f.base)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	server := newTestServer(t, service)
	opted := dialReceiptStatusFramePage(t, server.URL, room)
	plain := dialWritableStatusFramePage(t, server.URL, room)
	plain.handshake()

	const prefix = "dispatch-stored-update:"
	receipts := func(page *statusFramePage) []int64 {
		var versions []int64
		for _, message := range page.stateless {
			if text, ok := strings.CutPrefix(message, prefix); ok {
				version, err := strconv.ParseInt(text, 10, 64)
				if err != nil || version <= 0 {
					t.Fatalf("bad receipt %q", message)
				}
				versions = append(versions, version)
			}
		}
		slices.Sort(versions)
		return versions
	}
	versionOf := func(text string) int64 {
		t.Helper()
		var version int64
		var count int
		err := database.Pool.QueryRow(ctx, `select coalesce(min(version), 0), count(*)
			from doc_updates where artifact_id = $1 and position(convert_to($2, 'UTF8') in update) > 0`,
			room, text).Scan(&version, &count)
		if err != nil || count != 1 || version <= 0 {
			t.Fatalf("look up the one stored version holding %q: version %d, rows %d, err %v", text, version, count, err)
		}
		return version
	}

	// The plain socket persists its own row but gets no receipt.
	const plainText = "a plain socket wrote this"
	plainWriter := copyPageDocument(t, f.base, 824)
	plainEdit := docspeer.Transact(plainWriter, typeParagraph(plainWriter, plainText))
	plain.sendOwnEdit(plainEdit)
	plain.readUntil("the plain edit's SyncStatus", func() bool { return len(plain.statuses) == 2 })
	if plain.statuses[1] != 1 || len(receipts(plain)) != 0 {
		t.Fatalf("plain edit: statuses %v, receipts %v", plain.statuses, receipts(plain))
	}
	plainVersion := versionOf(plainText)

	// The single opted-in frame produces two database rows, but the normal
	// SyncStatus is still 0 while the part missing its predecessor is parked.
	const independentText = "an opted-in socket wrote this"
	writer := copyPageDocument(t, f.base, 826)
	integrated := docspeer.Transact(writer, typeParagraph(writer, independentText))
	mixed, err := mergeUpdates([][]byte{integrated, f.update})
	if err != nil {
		t.Fatal(err)
	}
	opted.sendOwnEdit(mixed)
	opted.readUntil("the mixed frame's SyncStatus", func() bool { return len(opted.statuses) == 2 })
	if opted.statuses[1] != 0 {
		t.Fatalf("mixed frame's SyncStatus = %d, want 0", opted.statuses[1])
	}
	integratedVersion := versionOf(independentText)
	want := []int64{integratedVersion, versionOf(" landed")}
	slices.Sort(want)
	if want[0] == want[1] || want[0] <= plainVersion || !slices.Equal(receipts(opted), want) {
		t.Fatalf("mixed frame's receipts before SyncStatus = %v, want the two distinct stored rows %v after the plain row %d",
			receipts(opted), want, plainVersion)
	}

	// Replaying the integrated part changes neither the stored rows nor the
	// receipts. The plain peer can still receive edits without their receipts.
	opted.sendSync(ygsync.EncodeUpdate(integrated))
	opted.readUntil("the duplicate frame's SyncStatus", func() bool { return len(opted.statuses) == 3 })
	if opted.statuses[2] != 1 || versionOf(independentText) != integratedVersion || !slices.Equal(receipts(opted), want) {
		t.Fatalf("duplicate frame: statuses %v, receipts %v, want unchanged receipts %v", opted.statuses, receipts(opted), want)
	}
	plain.sendSync(ygsync.EncodeUpdate(plainEdit))
	plain.readUntil("the plain socket to receive the edit and its own following SyncStatus", func() bool {
		return plain.updates >= 1 && len(plain.statuses) == 3
	})
	if got := receipts(plain); len(got) != 0 {
		t.Fatalf("opted-in socket's receipt reached the plain socket: %v", got)
	}

	// A plain peer can relay ordinary Stateless text but cannot impersonate
	// the service by broadcasting a receipt to an opted-in socket.
	for _, text := range []string{prefix + strconv.FormatInt(plainVersion, 10), "ordinary stateless broadcast"} {
		plain.send(encoding.EncodeBytes(func(e *encoding.Encoder) {
			e.WriteVarString(room)
			e.WriteVarUint(6) // Hocuspocus BroadcastStateless
			e.WriteVarString(text)
		}))
	}
	opted.readUntil("the ordinary stateless broadcast", func() bool {
		return slices.Contains(opted.stateless, "ordinary stateless broadcast")
	})
	if got := receipts(opted); !slices.Equal(got, want) {
		t.Fatalf("plain peer's forged receipt reached the opted-in socket: %v, want %v", got, want)
	}
}

func TestOptedInSocketClosesWithoutAReceiptWhenAppendFails(t *testing.T) {
	t.Parallel()
	rig := newStoreHoldRig(t)
	page := dialReceiptStatusFramePage(t, rig.serverURL, rig.artifactID)
	rig.switches.Set(safedeletehooks.Settings{FailNextAppend: rig.artifactID})
	const text = "this append must fail"
	edit := docspeer.Transact(page.doc, typeParagraph(page.doc, text))
	page.sendSync(ygsync.EncodeUpdate(edit))
	page.readToTheEnd("the close after the failed append")
	if close, ok := page.closeFrame(); !ok || close.Code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("failed append ended the socket with %v, want an admission-revoked close", page.ended)
	}
	for _, message := range page.stateless {
		if strings.HasPrefix(message, "dispatch-stored-update:") {
			t.Fatalf("failed append sent receipt %q", message)
		}
	}
	if found, err := rig.storeHolds(text); found || err != nil {
		t.Fatalf("failed append's text found in doc_updates = %v, err %v", found, err)
	}
}

type inflightGuardedRefusal struct {
	database                *store.Store
	room                    string
	service                 *Service
	server                  *httptest.Server
	sender, predecessorPage *statusFramePage
	release                 func()
}

func holdInflightGuardedRefusal(t *testing.T, f guardedHistory, frame []byte) inflightGuardedRefusal {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	lockStore := storetest.SingleConnection(t, database)
	versioned := NewPgVersioned(lockStore)
	logs, logger := testLogger(slog.LevelWarn)
	versioned.logger = logger
	appendUpdates(t, versioned, room, f.base)
	deps := testServiceDeps(database)
	deps.Persistence, deps.Logger, deps.Settle = versioned, logger, time.Hour
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(ctx); err != nil {
			t.Errorf("shutdown the append/refusal service: %v", err)
		}
	})
	server := newTestServer(t, service)
	sender := dialWritableStatusFramePage(t, server.URL, room)
	sender.handshake()
	predecessorPage := dialWritableStatusFramePage(t, server.URL, room)
	predecessorPage.handshake()
	waitForLandedAppends(t, service, room)

	if _, err := lockStore.Pool.Exec(ctx, `select pg_advisory_lock(hashtext($1))`, room); err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			var unlocked bool
			if err := lockStore.Pool.QueryRow(ctx, `select pg_advisory_unlock(hashtext($1))`, room).Scan(&unlocked); err != nil || !unlocked {
				t.Errorf("release the append/refusal room lock: unlocked=%t error=%v", unlocked, err)
			}
		})
	}
	testcleanup.Add(t, release)
	var holderPID int
	if err := lockStore.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	type refusalResult struct {
		won []crdt.ID
		err error
	}
	refused := make(chan refusalResult, 1)
	service.afterGuardedRefusal = func(_ string, won []crdt.ID, err error) {
		refused <- refusalResult{won: won, err: err}
	}

	sender.sendSync(ygsync.EncodeUpdate(frame))
	testwait.Until(t, "U's guarded append to wait inside the durable append path", func() (string, bool) {
		var waiting int
		err := database.Pool.QueryRow(ctx, `
			select count(*)
			from pg_locks waiting
			join pg_locks holder
			  using (locktype, database, classid, objid, objsubid)
			where waiting.locktype = 'advisory'
			  and waiting.database = (select oid from pg_database where datname = current_database())
			  and not waiting.granted and holder.granted and holder.pid = $1
		`, holderPID).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d appends waiting behind the held room lock", waiting), waiting == 1
	})
	if service.srv.GetDoc(room).PendingStats().Guarded == 0 {
		t.Fatal("the append is waiting, but U is not in the live guarded queue")
	}
	if guardedMarkerCount(t, database, room) != 0 {
		t.Fatal("U's held append became durable before the refusal")
	}

	predecessorPage.sendSync(ygsync.EncodeUpdate(f.predecessor))
	result := testwait.Receive(t, "the landing's durable refusal while U's append still waits", refused)
	if result.err != nil || len(result.won) != 1 || result.won[0] != (crdt.ID{Client: f.client, Clock: f.clock}) {
		t.Fatalf("durable landing refusal = %v, %v", result.won, result.err)
	}
	if lines := logs.Lines("dispatch: refuse a parked part"); strings.Count(lines, "dispatch: refuse a parked part") != 1 {
		t.Fatalf("the overlapping landing did not log its one winning refusal: %s", lines)
	}
	return inflightGuardedRefusal{
		database: database, room: room, service: service, server: server,
		sender: sender, predecessorPage: predecessorPage, release: release,
	}
}

func TestAnInflightGuardedAppendReadsARefusalOnlyAfterTheRoomLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := makeGuardedHistory(t, true)
	rig := holdInflightGuardedRefusal(t, f, f.update)
	database, room, service, server := rig.database, rig.room, rig.service, rig.server
	sender, predecessorPage := rig.sender, rig.predecessorPage
	rig.release()
	sender.readToTheEnd("U's sender after its cut append")
	requireRefusedUpdateClose(t, sender, 1)
	predecessorPage.readUntil("P's answer after its append may continue", func() bool { return len(predecessorPage.statuses) == 2 })
	if predecessorPage.statuses[1] != 1 {
		t.Fatalf("predecessor P answers = %v, want ordinary acknowledgement", predecessorPage.statuses)
	}
	again := dialWritableStatusFramePage(t, server.URL, room)
	again.handshake()
	answered := len(again.statuses)
	again.sendSync(ygsync.EncodeUpdate(f.update))
	again.readToTheEnd("U's resend on the page's next connection")
	requireRefusedUpdateClose(t, again, answered)
	requireRefusalMessage(t, again, f.client, f.clock)
	waitForLandedAppends(t, service, room)
	for _, row := range storedRows(t, database, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
	if guardedMarkerCount(t, database, room) != 0 {
		t.Fatal("the append stored the already-refused client with a fresh marker")
	}

	if err := service.srv.CloseRoom(room, true); err != nil {
		t.Fatal(err)
	}
	drainToGiveUp(t, service)
	if err := service.Shutdown(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	restarted := newTestServiceOn(t, storetest.SecondProcess(t, database))
	restarted.settle = time.Hour
	if err := restarted.warmLiveDocument(ctx, room); err != nil {
		t.Fatal(err)
	}
	requireGuardedClient(t, crdt.EncodeStateAsUpdateV1(restarted.srv.GetDoc(room), nil), f.client, f.clock, false)
	checked, err := NewPgVersioned(database).Load(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedClient(t, checked.Update, f.client, f.clock, false)
	rows := storedRows(t, database, room)
	if head := rows[len(rows)-1].version; uint64(checked.Version) != uint64(head) {
		t.Fatalf("the checked load read through version %d and the raw load through %d", checked.Version, head)
	}
	var parts [][]byte
	for _, row := range rows {
		parts = append(parts, row.update)
	}
	raw, err := mergeUpdates(parts)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedClient(t, raw, f.client, f.clock, false)
	legacy := copyPageDocument(t, raw, 952)
	if _, err := renderDocument(legacy); err != nil {
		t.Fatalf("the old-build-style raw load no longer serves the document: %v", err)
	}
	if !sameStoredState(legacy, copyPageDocument(t, checked.Update, 953)) {
		t.Fatal("the checked and old-build-style raw loads disagree after restart")
	}
}

// The frame's guarded part holds U and another client's valid V, both waiting for P. P's landing
// refuses U while the frame's append waits, so the append cuts U and stores V. The frame still
// gets no 1: the page deletes a row on a 1 to a frame that carried it, and that row holds U, which
// Postgres never holds. The appender closes the sender with the refused-update close, and the
// page's next connection's resend of the frame is refused at once with the message, since it
// carries U's refused suffix.
func TestAnInflightGuardedAppendThatARefusalCutsInPartGetsNoOne(t *testing.T) {
	t.Parallel()
	f := makeGuardedHistory(t, true)
	state, err := mergeUpdates([][]byte{f.base, f.predecessor})
	if err != nil {
		t.Fatal(err)
	}
	writer := copyPageDocument(t, state, 74)
	text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "requirement"))
	valid := docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, text.Len(), " landed by V", nil) })
	frame, err := mergeUpdates([][]byte{f.update, valid})
	if err != nil {
		t.Fatal(err)
	}
	rig := holdInflightGuardedRefusal(t, f, frame)
	rig.release()
	rig.sender.readToTheEnd("the sender after its append cut U and stored V")
	requireRefusedUpdateClose(t, rig.sender, 1)
	rig.predecessorPage.readUntil("P's answer after its append may continue", func() bool { return len(rig.predecessorPage.statuses) == 2 })
	if rig.predecessorPage.statuses[1] != 1 {
		t.Fatalf("predecessor P answers = %v, want ordinary acknowledgement", rig.predecessorPage.statuses)
	}
	again := dialWritableStatusFramePage(t, rig.server.URL, rig.room)
	again.handshake()
	answered := len(again.statuses)
	again.sendSync(ygsync.EncodeUpdate(frame))
	again.readToTheEnd("the frame's resend on the page's next connection")
	requireRefusedUpdateClose(t, again, answered)
	requireRefusalMessage(t, again, f.client, f.clock)
	waitForLandedAppends(t, rig.service, rig.room)
	var parts [][]byte
	for _, row := range storedRows(t, rig.database, rig.room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
		parts = append(parts, row.update)
	}
	stored, err := mergeUpdates(parts)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedClient(t, stored, 74, 0, true)
}

// U's frame is answered 0 while U waits for P unjudged, so the page keeps U's row: a 1 would
// delete the row of a part a landing could still refuse. Once P lands U on a room the page is
// still connected to, the room asks the page for its state again, and that SyncStep2's 1 is the
// receipt that deletes the row, with no reconnect. A restart's load lands U in a room the page is
// not connected to, so that row has no resync to read.
func TestAValidParkedPageUpdateIsKeptUntilItsPredecessorArrives(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"page", "catch-up", "restart load"} {
		t.Run(source, func(t *testing.T) {
			s, room, a, b, f, _ := openGuardedPageRoom(t, false)
			a.sendOwnEdit(f.update)
			a.readUntil("parked update's answer", func() bool { return len(a.statuses) == 2 })
			if a.statuses[1] != 0 || s.srv.GetDoc(room).PendingStats().Guarded == 0 {
				t.Fatal("valid missing-predecessor update was not answered 0 and guarded")
			}
			if guardedMarkerCount(t, s.store, room) == 0 {
				t.Fatal("answered parked bytes have no durable marker")
			}
			switch source {
			case "page":
				b.sendSync(ygsync.EncodeUpdate(f.predecessor))
				b.readUntil("predecessor's answer", func() bool { return len(b.statuses) == 2 })
				if b.statuses[1] != 1 {
					t.Fatal("predecessor page refused")
				}
			case "catch-up":
				appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, s.store)), room, f.predecessor)
				if _, e := s.catchUpRoom(context.Background(), s.store.Pool, room, s.srv.GetDoc(room)); e != nil {
					t.Fatal(e)
				}
			case "restart load":
				if e := s.srv.CloseRoom(room, true); e != nil {
					t.Fatal(e)
				}
				appendUpdates(t, NewPgVersioned(s.store), room, f.predecessor)
				s = newTestServiceOn(t, storetest.SecondProcess(t, s.store))
				s.settle = time.Hour
				if e := s.warmLiveDocument(context.Background(), room); e != nil {
					t.Fatal(e)
				}
			}
			if source != "restart load" {
				a.requireResyncedTo1(1, "P's landing of U")
			}
			waitForLandedAppends(t, s, room)
			requireGuardedRead(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil), true)
			loaded, e := s.persistence.Load(context.Background(), room)
			if e != nil {
				t.Fatal(e)
			}
			requireGuardedRead(t, loaded.Update, true)
			if guardedMarkerCount(t, s.store, room) != 0 {
				t.Fatal("accepted landing left a marker")
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAMixedFrameKeepsItsValidPartAndLosesOnlyItsRefusedParkedPart(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"sender-connected", "sender-disconnected-before-P", "restart-between-park-and-P"} {
		t.Run(mode, func(t *testing.T) {
			s, room, a, b, f, logs := openGuardedPageRoom(t, true)
			validWriter := copyPageDocument(t, f.base, 826)
			valid := docspeer.Transact(validWriter, typeParagraph(validWriter, "independent valid part"))
			mixed, e := mergeUpdates([][]byte{valid, f.update})
			if e != nil {
				t.Fatal(e)
			}
			a.sendOwnEdit(mixed)
			a.readUntil("mixed frame's answer", func() bool { return len(a.statuses) == 2 })
			if a.statuses[1] != 0 {
				t.Fatalf("mixed frame was answered %d while its guarded part waits unjudged, want 0", a.statuses[1])
			}
			if got := currentLiveMarkdown(t, s, room); !strings.Contains(got, "independent valid part") {
				t.Fatalf("valid part did not integrate at once: %q", got)
			}
			if mode == "sender-disconnected-before-P" {
				_ = a.connection.Close()
			}
			if mode == "restart-between-park-and-P" {
				waitForLandedAppends(t, s, room)
				if e := s.srv.CloseRoom(room, true); e != nil {
					t.Fatal(e)
				}
				logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
				s = newTestServiceOnTo(t, storetest.SecondProcess(t, s.store), logger)
				s.settle = time.Hour
				server := newTestServer(t, s)
				b = dialWritableStatusFramePage(t, server.URL, room)
				b.handshake()
			}
			done := make(chan error, 1)
			s.afterGuardedRefusal = func(_ string, _ []crdt.ID, e error) { done <- e }
			b.sendSync(ygsync.EncodeUpdate(f.predecessor))
			b.readUntil("predecessor page's answer", func() bool { return len(b.statuses) == 2 })
			if b.statuses[1] != 1 {
				t.Fatal("page supplying predecessor was refused")
			}
			if e := testwait.Receive(t, "durable parked refusal", done); e != nil {
				t.Fatal(e)
			}
			requirePageStillOpen(t, b)
			if mode == "sender-connected" {
				if !a.readUntilEndWithin(resyncWait) {
					t.Fatalf("the mixed frame's sender was still open %s after U's refusal (statuses %v)", resyncWait, a.statuses)
				}
				requireRefusedUpdateClose(t, a, 1)
				requireRefusalMessage(t, a, f.client, f.clock)
			}
			waitForLandedAppends(t, s, room)
			for _, row := range storedRows(t, s.store, room) {
				requireGuardedClient(t, row.update, f.client, f.clock, false)
			}
			lines := logs.Lines("dispatch: refuse a parked part")
			if strings.Count(lines, "dispatch: refuse a parked part") != 1 || !strings.Contains(lines, "client=72") || !strings.Contains(lines, room) || !strings.Contains(lines, "bullet_list") {
				t.Fatalf("parked refusal log = %s", lines)
			}
			loaded, e := s.persistence.Load(context.Background(), room)
			if e != nil {
				t.Fatal(e)
			}
			restarted := copyPageDocument(t, loaded.Update, 827)
			if got, e := renderDocument(restarted); e != nil || !strings.Contains(got, "independent valid part") {
				t.Fatalf("mixed restart = %q %v", got, e)
			}
			other := newTestServiceOn(t, storetest.SecondProcess(t, s.store))
			other.settle = time.Hour
			if e := other.warmLiveDocument(context.Background(), room); e != nil {
				t.Fatal(e)
			}
			if got := currentLiveMarkdown(t, other, room); !strings.Contains(got, "independent valid part") {
				t.Fatal(got)
			}
		})
	}
}

func TestAResentRefusedPartIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	db, _, room, f := storeGuardedHistory(t, true, true)
	s := newTestServiceOn(t, db)
	s.settle = time.Hour
	done := make(chan error, 1)
	s.afterGuardedRefusal = func(_ string, _ []crdt.ID, e error) { done <- e }
	if e := s.warmLiveDocument(context.Background(), room); e != nil {
		t.Fatal(e)
	}
	if e := testwait.Receive(t, "initial durable refusal", done); e != nil {
		t.Fatal(e)
	}
	server := newTestServer(t, s)
	page := dialWritableStatusFramePage(t, server.URL, room)
	page.handshake()
	page.sendSync(encodeSyncStep2Update(f.update))
	page.readToTheEnd("reconnected page's refused SyncStep2")
	var close *gws.CloseError
	if !errors.As(page.ended, &close) || close.Code != contracts.DocumentTooLargeCloseCode || close.Text != contracts.DocumentUpdateRefusedCloseReason {
		t.Fatalf("resent close = %v", page.ended)
	}
}

// A page's later update of a client whose suffix the document refused waits for a refused struct
// and can never integrate, and the page deletes a row on a 1. The room refuses it at once, with
// the refusal message and the refused-update close, as a resent refused part is refused, and the
// page keeps the row as work it cannot send. Nothing is stored and nothing reaches another page
// either way.
func TestTheRefusedClientsLaterUpdateIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, true, true)
	if _, _, e := p.RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); e != nil {
		t.Fatal(e)
	}
	s := newTestServiceOn(t, db)
	s.settle = time.Hour
	server := newTestServer(t, s)
	page := dialWritableStatusFramePage(t, server.URL, room)
	page.handshake()
	answered := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(f.later))
	page.readToTheEnd("the refused client's later update")
	requireRefusedUpdateClose(t, page, answered)
	requireRefusalMessage(t, page, f.client, f.clock)
	waitForLandedAppends(t, s, room)
	for _, row := range storedRows(t, db, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
	if guardedMarkerCount(t, db, room) != 0 {
		t.Fatal("refused suffix was stored with a fresh marker")
	}
}

func requireRefusedUpdateClose(t *testing.T, page *statusFramePage, answered int) {
	t.Helper()
	var closed *gws.CloseError
	if !errors.As(page.ended, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentUpdateRefusedCloseReason {
		t.Fatalf("the refused frame's socket ended with %v, want the refused-update close", page.ended)
	}
	if slices.Contains(page.statuses[answered:], 1) {
		t.Fatalf("the refused frame's socket received SyncStatus %v after its %d earlier ones, want no 1", page.statuses[answered:], answered)
	}
}

func requireRefusalMessage(t *testing.T, page *statusFramePage, client crdt.ClientID, clock uint64) {
	t.Helper()
	want := fmt.Sprintf("%s[[%d,%d]]", contracts.DocumentUpdateRefusedMessagePrefix, uint64(client), clock)
	if !slices.Contains(page.stateless, want) {
		t.Fatalf("the refused frame's socket read the stateless messages %q, want %q", page.stateless, want)
	}
}

func TestAnOutsideSchemaDocumentLoadsAndItsInvalidBlockCanBeDeleted(t *testing.T) {
	t.Parallel()
	checkLegacyPageRepair(t, "delete")
}

func TestAnOutsideSchemaDocumentsInvalidBlockCanBeRepaired(t *testing.T) {
	t.Parallel()
	checkLegacyPageRepair(t, "repair")
}

func TestAnEditBesideLegacyInvalidContentApplies(t *testing.T) {
	t.Parallel()
	checkLegacyPageRepair(t, "beside")
}

func checkLegacyPageRepair(t *testing.T, mode string) {
	t.Helper()
	s, room, page, _, logs := pageCheckRoom(t, "Earlier.\n")
	if e := s.InjectSchemaInvalidForTest(context.Background(), room); e != nil {
		t.Fatal(e)
	}
	before := page.step2s
	page.sendSync(ygsync.EncodeSyncStep1(page.doc))
	page.readUntil("legacy write", func() bool { return page.step2s > before })
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil), 828)
	f := writer.GetXmlFragment(fragmentName)
	bad := elementOfType(t, f, "callout")
	u := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		switch mode {
		case "delete":
			f.Delete(tx, 0, 1)
		case "repair":
			bad.SetAttribute(tx, pmdoc.BlockIDAttr, "repaired-callout")
			p := crdt.NewYXmlElement("paragraph")
			bad.InsertElement(tx, 0, p)
			text := crdt.NewYXmlText()
			p.InsertText(tx, 0, text)
			text.Insert(tx, 0, "repaired", nil)
		case "beside":
			text := crafted.FirstText(f)
			text.Insert(tx, 0, "beside ", nil)
		}
	})
	statuses := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(u))
	page.readUntil("legacy edit's answer", func() bool { return len(page.statuses) > statuses })
	if page.statuses[len(page.statuses)-1] != 1 {
		t.Fatal("legacy deletion, repair or adjacent edit refused")
	}
	waitForLandedAppends(t, s, room)
	if lines := logs.Lines("dispatch: refuse"); lines != "" {
		t.Fatal(lines)
	}
	other := newTestServiceOn(t, storetest.SecondProcess(t, s.store))
	other.settle = time.Hour
	if e := other.warmLiveDocument(context.Background(), room); e != nil {
		t.Fatal(e)
	}
	if !sameStoredState(s.srv.GetDoc(room), other.srv.GetDoc(room)) {
		t.Fatal("legacy load differs from edited room")
	}
}

// If this test fails because it is brittle, delete it.
func TestOrdinaryEditsInEveryTypedBlockKindAreStoredAndRelayed(t *testing.T) {
	t.Parallel()
	var manifest pmdoc.BlockSchema
	if e := json.Unmarshal(pmdoc.SchemaJSON(), &manifest); e != nil {
		t.Fatal(e)
	}
	seeds := map[string]string{
		"ask":         ":::ask{#block}\nBody.\n:::\n",
		"requirement": ":::requirement{#block}\nBody.\n:::\n",
		"check":       ":::check{#block}\nBody.\n:::\n",
		"plan_task":   ":::plan_task{#block}\nBody.\n:::\n",
		"decision":    ":::decision{#block}\nBody.\n:::\n",
		"callout":     ":::callout{#block kind=\"note\"}\nBody.\n:::\n",
		"plan_role":   ":::plan_role{#block}\nBody.\n:::\n",
		"component":   ":::component{#block}\nBody.\n:::\n",
		"conclusion":  ":::conclusion{#block}\nBody.\n:::\n",
		"reading":     "::::decision{#decision}\nWe ship.\n\n:::reading{#block}\nBody.\n:::\n::::\n",
	}
	for _, typ := range manifest.Types {
		seed, ok := seeds[typ.Name]
		if !ok {
			t.Fatalf("typed kind %s has no ordinary-edit inventory row", typ.Name)
		}
		t.Run(typ.Name, func(t *testing.T) {
			s, room, page, other, logs := pageCheckRoom(t, seed)
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 829)
			block := elementOfType(t, writer.GetXmlFragment(fragmentName), typ.Name)
			text := firstPageText(t, block)
			undo := crdt.NewUndoManager(writer, []crdt.SharedType{block})
			testcleanup.Add(t, undo.Destroy)
			addedAt := block.Len()
			for _, step := range []string{"typing", "new block", "deletion", "undo"} {
				sent := writer.StateVector()
				undo.StopCapturing()
				switch step {
				case "typing":
					writer.Transact(func(tx *crdt.Transaction) { text.Insert(tx, 0, "typed ", nil) })
				case "new block":
					writer.Transact(func(tx *crdt.Transaction) {
						added := crdt.NewYXmlElement("paragraph")
						block.InsertElement(tx, addedAt, added)
						run := crdt.NewYXmlText()
						added.InsertText(tx, 0, run)
						run.Insert(tx, 0, "added", nil)
					})
				case "deletion":
					writer.Transact(func(tx *crdt.Transaction) { block.Delete(tx, addedAt, 1) })
				case "undo":
					if !undo.Undo() {
						t.Fatal("the undo manager held nothing to undo")
					}
				}
				u := crdt.EncodeStateAsUpdateV1(writer, sent)
				statuses := len(page.statuses)
				page.sendSync(ygsync.EncodeUpdate(u))
				page.readUntil(step+" answer", func() bool { return len(page.statuses) > statuses })
				if page.statuses[len(page.statuses)-1] != 1 {
					t.Fatalf("%s refused", step)
				}
				waitForLandedAppends(t, s, room)
				before := other.step2s
				other.sendSync(ygsync.EncodeSyncStep1(other.doc))
				other.readUntil(step+" relay barrier", func() bool { return other.step2s > before })
				if !pageHolds(t, other.doc, u) {
					t.Fatalf("%s not relayed", step)
				}
				loaded, e := s.persistence.Load(context.Background(), room)
				if e != nil {
					t.Fatal(e)
				}
				if !pageHolds(t, copyPageDocument(t, loaded.Update, 830), u) {
					t.Fatalf("%s not stored", step)
				}
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatal(lines)
			}
		})
	}
}

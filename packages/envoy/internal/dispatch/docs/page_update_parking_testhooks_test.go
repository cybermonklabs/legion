//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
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

// If this test fails because it is brittle, delete it.
func TestAnInflightGuardedAppendReadsARefusalOnlyAfterTheRoomLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	f := makeGuardedHistory(t, true)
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

	sender.sendSync(ygsync.EncodeUpdate(f.update))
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
	release()
	sender.readUntil("U's answer after its held append continues", func() bool { return len(sender.statuses) == 2 })
	predecessorPage.readUntil("P's answer after its append may continue", func() bool { return len(predecessorPage.statuses) == 2 })
	if sender.statuses[1] != 1 || predecessorPage.statuses[1] != 1 {
		t.Fatalf("parked U and predecessor P answers = %v and %v, want ordinary acknowledgement", sender.statuses, predecessorPage.statuses)
	}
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

<<<<<<< ours
||||||| base
func TestAValidParkedPageUpdateIsKeptUntilItsPredecessorArrives(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"page", "catch-up", "restart load"} {
		t.Run(source, func(t *testing.T) {
			s, room, a, b, f, _ := openGuardedPageRoom(t, false)
			a.sendSync(ygsync.EncodeUpdate(f.update))
			a.readUntil("parked update's acknowledgement", func() bool { return len(a.statuses) == 2 })
			if a.statuses[1] != 1 || s.srv.GetDoc(room).PendingStats().Guarded == 0 {
				t.Fatal("valid missing-predecessor update was not acknowledged and guarded")
			}
			if guardedMarkerCount(t, s.store, room) == 0 {
				t.Fatal("acknowledged parked bytes have no durable marker")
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

=======
func TestAValidParkedPageUpdateIsKeptUntilItsPredecessorArrives(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"page", "catch-up", "restart load"} {
		t.Run(source, func(t *testing.T) {
			s, room, a, b, f, _ := openGuardedPageRoom(t, false)
			a.sendSync(ygsync.EncodeUpdate(f.update))
			a.readUntil("parked update's acknowledgement", func() bool { return len(a.statuses) == 2 })
			if a.statuses[1] != 1 || s.srv.GetDoc(room).PendingStats().Guarded == 0 {
				t.Fatal("valid missing-predecessor update was not acknowledged and guarded")
			}
			if guardedMarkerCount(t, s.store, room) == 0 {
				t.Fatal("acknowledged parked bytes have no durable marker")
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
>>>>>>> theirs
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
			a.sendSync(ygsync.EncodeUpdate(mixed))
			a.readUntil("mixed frame's answer", func() bool { return len(a.statuses) == 2 })
			if a.statuses[1] != 1 {
				t.Fatal("mixed frame was refused before its parked part could land")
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

func TestTheRefusedClientsLaterUpdateParksForGood(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, true, true)
	if _, e := p.RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); e != nil {
		t.Fatal(e)
	}
	s := newTestServiceOn(t, db)
	s.settle = time.Hour
	server := newTestServer(t, s)
	page := dialWritableStatusFramePage(t, server.URL, room)
	page.handshake()
	page.sendSync(ygsync.EncodeUpdate(f.later))
	page.readUntil("dependent suffix's acknowledgement", func() bool { return len(page.statuses) == 2 })
	if page.statuses[1] != 1 {
		t.Fatal("dependent suffix was refused merely for parking")
	}
	if s.srv.GetDoc(room).PendingStats().Guarded == 0 {
		t.Fatal("dependent suffix did not park")
	}
	waitForLandedAppends(t, s, room)
	for _, row := range storedRows(t, db, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
	if guardedMarkerCount(t, db, room) != 0 {
		t.Fatal("refused suffix was stored with a fresh marker")
	}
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

<<<<<<< ours
func TestAValidParkedPageUpdateIsKeptUntilItsPredecessorArrives(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"page", "catch-up", "restart load"} {
		t.Run(source, func(t *testing.T) {
			s, room, a, b, f, _ := openGuardedPageRoom(t, false)
			a.sendSync(ygsync.EncodeUpdate(f.update))
			a.readUntil("parked update's acknowledgement", func() bool { return len(a.statuses) == 2 })
			if a.statuses[1] != 1 || s.srv.GetDoc(room).PendingStats().Guarded == 0 {
				t.Fatal("valid missing-predecessor update was not acknowledged and guarded")
			}
			if guardedMarkerCount(t, s.store, room) == 0 {
				t.Fatal("acknowledged parked bytes have no durable marker")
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

||||||| base
=======
// If this test fails because it is brittle, delete it.
>>>>>>> theirs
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

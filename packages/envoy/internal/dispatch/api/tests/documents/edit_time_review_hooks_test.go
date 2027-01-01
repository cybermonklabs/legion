//go:build !race && testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const (
	situationPageWrite  = "page-and-write"
	situationPageTypes  = "page-types-once"
	situationPageTyping = "page-keeps-typing"
	situationOtherPage  = "page-at-another-server"
	editDeleteRow       = "delete-row"
	typingPause         = 100 * time.Millisecond
)

// timedAround times an edit that meanwhile runs between its load and its lock. What meanwhile takes
// is left out of the request's time.
func (r *editRig) timedAround(t *testing.T, document editedDocument, edit editRequest, meanwhile func()) timedEdit {
	t.Helper()
	if err := r.documents.ArmLiveWritePause(document.id, docs.PauseBeforeLock); err != nil {
		t.Fatalf("arm the pause before the lock: %v", err)
	}
	defer func() { _, _ = r.documents.ReleaseLiveWritePause(document.id, docs.PauseBeforeLock) }()
	answered := r.sends(t, document, edit)
	if err := r.documents.AwaitLiveWriteParked(testwait.Context(t), document.id, docs.PauseBeforeLock); err != nil {
		t.Fatalf("await the edit between its load and its lock: %v", err)
	}
	start := time.Now()
	meanwhile()
	aside := time.Since(start)
	if released, err := r.documents.ReleaseLiveWritePause(document.id, docs.PauseBeforeLock); err != nil || !released {
		t.Fatalf("let the edit take its lock: released=%t, %v", released, err)
	}
	got := testwait.Receive(t, "the answer to the edit", answered)
	if got.err != nil {
		t.Fatalf("the edit: %v", got.err)
	}
	got.edit.request -= aside
	return got.edit
}

// typesOn types one letter after phrase each typingPause until stop, which answers how many.
func typesOn(t *testing.T, page *apitest.SyncedPeer, phrase string) (stop func() int) {
	t.Helper()
	var text *crdt.YXmlText
	index := -1
	for _, candidate := range textsOf(page.Doc.GetXmlFragment("prosemirror")) {
		if at := strings.Index(candidate.ToString(), phrase); at >= 0 {
			text, index = candidate, at+len(phrase)
			break
		}
	}
	if text == nil {
		t.Fatalf("the page's document has no text %q", phrase)
	}
	ended, typed := make(chan struct{}), make(chan int, 1)
	go func() {
		tick := time.NewTicker(typingPause)
		defer tick.Stop()
		keys := 0
		for {
			select {
			case <-ended:
				typed <- keys
				return
			case <-tick.C:
			}
			update := docspeer.Transact(page.Doc, func(transaction *crdt.Transaction) {
				text.Insert(transaction, index+keys, "x", nil)
			})
			if err := page.Connection().Write(ygsync.EncodeUpdate(update)); err != nil {
				t.Errorf("send a typed letter: %v", err)
				typed <- keys
				return
			}
			keys++
		}
	}()
	return func() int {
		close(ended)
		return <-typed
	}
}

// lockSplit is the time under the lock by part, in seconds. The rest is the lock's time less the edit's
// own statements and these parts.
func lockSplit(timed timedEdit) string {
	rest := timed.hold
	for _, statement := range timed.statements {
		if statement.own && statement.phase == underTheLock {
			rest -= statement.took
		}
	}
	line := fmt.Sprintf(" tries=%d", timed.bytes("split-tries", underTheLock))
	for _, part := range []string{"point", "encode", "apply", "copy", "tree-again", "tree-after"} {
		took := time.Duration(timed.bytes("split-"+part, underTheLock)) * time.Microsecond
		rest -= took
		line += fmt.Sprintf(" %s=%.3f", part, took.Seconds())
	}
	return line + fmt.Sprintf(" rest=%.3f", rest.Seconds())
}

func (m *editTimeMeasure) openEdits(t *testing.T, cell editCell, shape editShape, run int) {
	t.Helper()
	signals := docstest.NewSignalWire()
	signals.Transport = roombus.None()
	var url string
	if cell.situation == situationOtherPage {
		_, url = testnats.Start(t)
	}
	connect := func(name string) roombus.Transport {
		rooms, err := envoybus.ConnectRooms(name, []string{url}, func(string) (string, bool) { return "", false }, natscred.Credential{}, apitest.TestSigningKey.Derive(roombus.KeysInfo))
		if err != nil {
			t.Fatalf("connect %s to the room bus: %v", name, err)
		}
		testcleanup.Add(t, func() { _ = rooms.Close() })
		testwait.Eventually(t, name+"'s connection to the room bus", rooms.Connected)
		return roombus.Over(rooms)
	}
	servers := 0
	rig := newEditRig(t, storetest.OpenFilled(t, filledShape(t, shape)), func(options *testserver.TestServerOptions) {
		options.DocumentTestHooks, options.Rooms = true, signals
		if cell.situation == situationOtherPage {
			servers++
			options.Rooms = connect(fmt.Sprintf("server %d", servers))
		}
	})
	warmUp(t, rig, rig.named(t, warmUpDocument))
	document := rig.measured(t, shape)
	places := placesOf(t, rig.stored(t, document))
	if len(places.change) < editPlacesWanted {
		t.Fatalf("the document has %d places, want %d", len(places.change), editPlacesWanted)
	}
	apitest.RunDocumentRoomSync(t, rig.database, rig.documents)
	apitest.RunDocumentRoomSync(t, rig.database, rig.second.documents)
	pageServer := rig.documents
	if cell.situation == situationOtherPage {
		pageServer = rig.second.documents
		asker := roombus.New(connect("asker"), "asker", roombus.Options{})
		for _, process := range []string{rig.documents.ProcessID(), rig.second.documents.ProcessID()} {
			testwait.Eventually(t, "process "+process+" to answer on the room bus", func() bool { return asker.Probe(testwait.Context(t), process) == nil })
		}
	} else {
		signals.AwaitReceiver(t, rig.documents.ProcessID())
	}
	var page *apitest.SyncedPeer
	switch cell.situation {
	case situationNone:
	case situationPage, situationPageWrite:
		defer rig.openPage(t, document)()
	default:
		page = apitest.ConnectBrowserPeer(t, pageServer, document.id)
		testcleanup.Add(t, func() { page.CloseAndWait(t) })
	}
	var copies atomic.Int64
	rig.documents.OnForkPointPositionForTest(func(room string) {
		if room == document.id {
			copies.Add(1)
		}
	})
	testcleanup.Add(t, func() { rig.documents.OnForkPointPositionForTest(nil) })
	control := m.controls[cell.shape].session(t, rig.database)
	runtime.GC()
	for number := 1; number <= editsInACell; number++ {
		var edit editRequest
		if cell.operation == editDeleteRow {
			op := model.EditOp{Op: "delete_row", Block: places.table, Index: json.RawMessage("10")}
			edit = editRequest{ops: []model.EditOp{op}, guard: rig.guardInTable(t, document, op, places.table)}
		} else {
			op, place, ok := places.operation(cell.operation, number)
			if !ok {
				t.Fatalf("the document has no place number %d for the operation %s", number, cell.operation)
			}
			edit = editRequest{ops: []model.EditOp{op}, guard: rig.guard(t, document, place)}
		}
		if page != nil {
			page.Barrier(t)
		}
		other := places.change[len(places.change)-number]
		stored := rig.storedBytes(t, document)
		before, start := control.write(t), control.logPosition(t)
		copies.Store(0)
		var timed timedEdit
		more := ""
		switch cell.situation {
		case situationPageWrite:
			write := places.between(number)
			timed = rig.timedAround(t, document, edit, func() {
				rig.writes(t, document, write)()
				rig.awaitRoomText(t, document, write.With)
				head, err := rig.head(document)
				if err != nil {
					t.Fatalf("read the stored head after the write in between: %v", err)
				}
				testwait.Eventually(t, "the room of the page to apply the write in between", func() bool {
					counters, err := rig.documents.RoomCounters(document.id)
					return err == nil && counters.NotifiedHead >= head
				})
			})
		case situationPageTypes:
			typed := fmt.Sprintf(" typed %d", number)
			timed = rig.timedAround(t, document, edit, func() {
				typesInPage(t, page, other.phrase, typed)
				rig.awaitRoomText(t, document, other.phrase+typed)
			})
		case situationPageTyping, situationOtherPage:
			stop := typesOn(t, page, other.phrase)
			time.Sleep(5 * typingPause)
			watched := m.watch()
			timed = rig.edit(t, document, edit)
			watched()
			more = fmt.Sprintf(" keys=%d edit-server-holds=%t page-server-holds=%t", stop(), slices.Contains(rig.documents.ResidentRooms(), document.id), slices.Contains(rig.second.documents.ResidentRooms(), document.id))
		default:
			watched := m.watch()
			timed = rig.edit(t, document, edit)
			watched()
		}
		logged := control.logPosition(t) - start
		m.note(cell, run, number, stored, controlledEdit{timedEdit: timed, before: before, after: control.write(t), logged: logged},
			fmt.Sprintf("%s copies=%d decode-under=%d render-under=%d%s", more, copies.Load(), timed.bytes(workDecode, underTheLock), timed.bytes(workRender, underTheLock), lockSplit(timed)))
	}
}

//nolint:paralleltest // it counts the work of the whole process and times it, which a test beside it would change.
func TestReviewOpenDocumentTimes(t *testing.T) {
	if servesEditPage(t) {
		return
	}
	measure := &editTimeMeasure{times: make(map[editCell][]editTimes), controls: make(map[string]editControl), runs: 3}
	shapes := builtInShapes()
	for _, name := range []string{"table", "blocks", "prose"} {
		if os.Getenv("WALL_ONLY") != "" && name == "prose" {
			continue
		}
		if !t.Run(name+"/control", func(t *testing.T) { measure.controls[name] = newEditControl(t, shapes[name]) }) {
			return
		}
	}
	cells := []editCell{
		{"blocks", editListBeside, situationOtherPage},
		{"blocks", editChange, situationOtherPage},
		{"table", editChange, situationOtherPage},
		{"table", editRow, situationOtherPage},
		{"prose", editListBeside, situationOtherPage},
		{"prose", editChange, situationOtherPage},
	}
	if os.Getenv("WALL_ONLY") != "" {
		cells = nil
	}
	for run := 1; run <= measure.runs+repeats; run++ {
		for _, cell := range cells {
			if !measure.wants(t, cell, run) {
				continue
			}
			t.Run(fmt.Sprintf("%s/%s/%s/%d", cell.shape, cell.operation, cell.situation, run), func(t *testing.T) {
				if cell.situation == situationSilent {
					measure.edits(t, cell, shapes[cell.shape], run)
					return
				}
				measure.openEdits(t, cell, shapes[cell.shape], run)
			})
		}
	}
	missed, unjudged := measure.printMedians()
	fmt.Printf("REVIEW rows over a limit %d, not judged %d\n", missed, unjudged)
	for _, cell := range []editCell{
		{"blocks", editChange, situationOtherPage},
	} {
		measure.wall = newWallProfile()
		t.Run(fmt.Sprintf("wall/%s/%s/%s", cell.shape, cell.operation, cell.situation), func(t *testing.T) { measure.openEdits(t, cell, shapes[cell.shape], 90) })
		measure.wall.print(cell)
		measure.wall = nil
	}
}

func (m *editTimeMeasure) watch() (stop func()) {
	if m.wall == nil {
		return func() {}
	}
	return m.wall.sample()
}

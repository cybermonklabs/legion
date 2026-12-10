package docs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"weak"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests here hold the reuse of renderings (the room's commit note, roomRendering.note;
// warmFork's forkMarkdown; applyLive's before-rendering) to what rendering would have answered.
// Every expected value comes from a render of its own, never from the code under test: a shadow of
// each room (renderShadow) opens a second update log on the room's document, applies the logged
// base and every logged update in commit order to a copy of its own, and renders that copy after
// each one. Each case also asserts the exact number of times each rendering path ran
// (renderPathCounts), so none of them passes by rendering where it means to reuse, or by reusing
// where it means to render.

// renderReuseDocument is a generated document of about 400 KB, the size of the heaviest documents
// agents edit: headings, paragraphs, bullet and ordered lists, a table, callouts and ask blocks.
// Every section's sentences carry the section's number, so each one is a unique quote.
func renderReuseDocument() string {
	var b strings.Builder
	b.WriteString("# Equivalence specification\n\n")
	b.WriteString("| Area | Owner | State |\n| --- | --- | --- |\n")
	for row := range 12 {
		fmt.Fprintf(&b, "| Area %d | Team %d | open |\n", row, row%4)
	}
	b.WriteString("\n")
	for section := 0; b.Len() < 400<<10; section++ {
		writeRenderReuseSection(&b, section)
	}
	return b.String()
}

// renderReuseSections writes section 0 first, then the other sections each case needs.
// Section 0 gives the warm-up edit its paragraph and the room an ask.
func renderReuseSections(sections ...int) string {
	var b strings.Builder
	b.WriteString("# Equivalence specification\n\n")
	writeRenderReuseSection(&b, 0)
	for _, section := range sections {
		if section != 0 {
			writeRenderReuseSection(&b, section)
		}
	}
	return b.String()
}

func writeRenderReuseSection(b *strings.Builder, section int) {
	fmt.Fprintf(b, "## Section %d\n\n", section)
	fmt.Fprintf(b, "Paragraph %d opens the section with enough words to read like specification prose about the subject at hand.\n\n", section)
	fmt.Fprintf(b, "- Bullet %d alpha names one requirement of the section.\n- Bullet %d beta names another requirement of the section.\n\n", section, section)
	fmt.Fprintf(b, "1. Step %d one is taken first.\n2. Step %d two is taken next.\n\n", section, section)
	if section%5 == 0 {
		fmt.Fprintf(b, ":::callout{#callout-%d kind=\"note\" title=\"\"}\nCallout %d holds a note the readers of the section need.\n:::\n\n", section, section)
	}
	if section%40 == 0 {
		fmt.Fprintf(b, ":::ask{#ask-%d urgency=\"high\" multiple=\"false\"}\nWhich option does section %d take?\n:::\n\n", section, section)
	}
}

// renderPaths is a reading of the service's renderPathCounts.
type renderPaths struct {
	noteReused, noteRendered                        uint64
	noteIncremental, noteUntouched                  uint64
	beforeFromRoom, beforeFromWrite, beforeRendered uint64
}

func readRenderPaths(service *Service) renderPaths {
	counts := &service.renderPaths
	return renderPaths{
		noteReused:      counts.noteReused.Load(),
		noteRendered:    counts.noteRendered.Load(),
		noteIncremental: counts.noteIncremental.Load(),
		noteUntouched:   counts.noteUntouched.Load(),
		beforeFromRoom:  counts.beforeFromRoom.Load(),
		beforeFromWrite: counts.beforeFromWrite.Load(),
		beforeRendered:  counts.beforeRendered.Load(),
	}
}

func (p renderPaths) minus(base renderPaths) renderPaths {
	return renderPaths{
		noteReused:      p.noteReused - base.noteReused,
		noteRendered:    p.noteRendered - base.noteRendered,
		noteIncremental: p.noteIncremental - base.noteIncremental,
		noteUntouched:   p.noteUntouched - base.noteUntouched,
		beforeFromRoom:  p.beforeFromRoom - base.beforeFromRoom,
		beforeFromWrite: p.beforeFromWrite - base.beforeFromWrite,
		beforeRendered:  p.beforeRendered - base.beforeRendered,
	}
}

// observed is how many commits the room's commit notes classified on any of their paths: one each.
func (p renderPaths) observed() int {
	return int(p.noteReused + p.noteRendered + p.noteIncremental + p.noteUntouched)
}

// renderShadow follows every room instance the service loads for one document (watchRenders).
type renderShadow struct {
	service    *Service
	artifactID string

	mu sync.Mutex
	// rooms are the shadows of the room instances loaded since watchRenders, in load order, and
	// byDoc finds the one of a resident document; neither holds the document.
	rooms []*shadowRoom
	byDoc map[weak.Pointer[crdt.Doc]]*shadowRoom
	// failures are what the room observer found, reported by the next check.
	failures []string
	// aligned counts the observer runs after which the room's rendering state and the shadow stood
	// at the same commit and were compared.
	aligned int
	closed  bool

	// opCtx is the transaction of the operation under way (op), reads its fork reads.
	opCtx context.Context
	reads []shadowRead
	// forkMarkdownChecks counts the fork reads whose forkMarkdown was compared with a render of
	// the fork.
	forkMarkdownChecks int
	// onForkRead is the test's own action at a fork read, run after the shadow has copied the fork.
	onForkRead func()

	// ops are the operations of the transaction under way, and lastAfter the render of its fork as
	// its latest operation left it.
	ops       []shadowOp
	lastAfter *string
}

// shadowRoom is the shadow of one room instance: its own copy of the room's document, moved
// through the room's commits in order, and what each commit did to its rendering.
type shadowRoom struct {
	doc      *crdt.Doc
	log      *crdt.UpdateLog
	markdown *string
	updates  []*shadowUpdate
}

type shadowUpdate struct {
	update   []byte
	origin   any
	changed  bool
	observed int
	// classes is how many classes the service recorded for the update, class the last one's
	// contentChanged.
	classes int
	class   bool
	// parkedOnly says the commit only parked what waits for an edit the room lacks: ygo calls no
	// update observer for it, and hands the room's persistence nothing of it.
	parkedOnly bool
}

type shadowRead struct {
	markdown string
	err      error
}

type shadowOp struct {
	changed bool
}

// watchRenders shadows every room service loads for artifactID from now on. Its observer is
// registered after the service's own (onLoadDocument) and before ygo's persistence observer, so it
// runs once the service's observer has classified the update, and while the class it recorded is
// still there to read (queueUpdateClass, consumeUpdateClass).
func watchRenders(t *testing.T, service *Service, artifactID string) *renderShadow {
	t.Helper()
	sh := &renderShadow{service: service, artifactID: artifactID, byDoc: make(map[weak.Pointer[crdt.Doc]]*shadowRoom)}
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if err := load(ctx, room, doc); err != nil {
			return err
		}
		if room != artifactID {
			return nil
		}
		rendering := service.renderingOf(doc)
		log := doc.OpenUpdateLog()
		shadow := &shadowRoom{log: log}
		sh.mu.Lock()
		sh.rooms = append(sh.rooms, shadow)
		sh.byDoc[weak.Make(doc)] = shadow
		sh.mu.Unlock()
		doc.OnUpdate(func(update []byte, origin any) {
			sh.observed(shadow, log, doc, rendering, update, origin)
		})
		// As the service's own after-transaction drain does, only for a transaction that changed
		// no shared type while the log holds an update: a commit that only parked.
		doc.OnAfterTransaction(func(txn *crdt.Transaction) {
			if log.Pending() > 0 && len(txn.ChangedTypes()) == 0 {
				sh.observedWithoutUpdate(shadow, log, doc, rendering)
			}
		})
		return nil
	}
	service.afterForkRead = func(room string) {
		if room != artifactID {
			return
		}
		sh.forkRead()
	}
	testcleanup.Add(t, func() {
		sh.mu.Lock()
		sh.closed = true
		sh.mu.Unlock()
	})
	return sh
}

func (sh *renderShadow) failf(format string, args ...any) {
	sh.failures = append(sh.failures, fmt.Sprintf(format, args...))
}

// shadowRender renders doc as a read of the document would: the markdown, or nil outside the
// schema, and the ask blocks it holds.
func shadowRender(doc *crdt.Doc) (*string, map[string]struct{}, error) {
	tree, err := treeOf(doc)
	if err != nil {
		return nil, nil, err
	}
	markdown, err := documentMarkdown(tree)
	if err != nil {
		return nil, nil, err
	}
	return &markdown, askBlockIDs(tree), nil
}

func sameRendering(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// renderingMarkdown is the markdown of the rendering live's room keeps, or nil for a room that
// keeps none, read inside one read of live, where the note that writes it cannot run. The
// markdown is the room's own string, which no one writes in place.
func renderingMarkdown(live *crdt.Doc, rendering *roomRendering) (markdown *string) {
	live.View(func(*crdt.ApplyView) {
		if rendering.rendering != nil {
			markdown = &rendering.rendering.markdown
		}
	})
	return markdown
}

func describeRendering(markdown *string) string {
	if markdown == nil {
		return "outside the schema"
	}
	return fmt.Sprintf("%d bytes", len(*markdown))
}

// take moves the shadow through what log has logged since its last drain, rendering after each
// update. The caller holds sh.mu.
func (room *shadowRoom) take(sh *renderShadow, log *crdt.UpdateLog) {
	base, updates := log.Drain()
	if base != nil {
		room.doc = newDocumentCopy()
		if err := crdt.ApplyUpdateV1(room.doc, base, nil); err != nil {
			sh.failf("the shadow could not apply the room's base: %v", err)
		}
		room.markdown, _, _ = shadowRender(room.doc)
	}
	for _, logged := range updates {
		if room.doc == nil {
			sh.failf("the room logged an update before any base")
			return
		}
		if err := crdt.ApplyUpdateV1(room.doc, logged.Update, nil); err != nil {
			sh.failf("the shadow could not apply a logged update: %v", err)
		}
		// What the commit parked follows its update, so the shadow holds what the room holds
		// (crdt.LoggedUpdate).
		if len(logged.Parked) > 0 {
			if err := crdt.ApplyUpdateV1(room.doc, logged.Parked, nil); err != nil {
				sh.failf("the shadow could not apply a logged update's parked bytes: %v", err)
			}
		}
		markdown, _, _ := shadowRender(room.doc)
		changed := markdown == nil || room.markdown == nil || *markdown != *room.markdown
		room.markdown = markdown
		room.updates = append(room.updates, &shadowUpdate{
			update: logged.Update, origin: logged.Origin, changed: changed,
			parkedOnly: len(logged.Parked) > 0 && bytes.Equal(logged.Update, emptyUpdateV1),
		})
	}
}

// observed runs after the service's own update observer for each commit of room that changed the
// document.
func (sh *renderShadow) observed(room *shadowRoom, log *crdt.UpdateLog, live *crdt.Doc, rendering *roomRendering, update []byte, origin any) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.closed {
		log.Drain()
		return
	}
	room.take(sh, log)
	var entry *shadowUpdate
	for _, candidate := range room.updates {
		if sameUpdate(candidate.update, update) {
			entry = candidate
		}
	}
	if entry == nil {
		sh.failf("an observer ran for an update the room never logged")
		return
	}
	entry.observed++
	if _, repair := origin.(*identityClosureOrigin); !repair {
		if state := sh.service.lockExistingState(sh.artifactID); state != nil {
			for _, class := range state.updateClasses {
				if bytes.Equal(class.update, update) {
					entry.classes++
					entry.class = class.contentChanged
				}
			}
			sh.service.unlockState(sh.artifactID, state)
		}
	}
	sh.alignLocked(room, log, live, rendering)
}

// observedWithoutUpdate runs after the service's own after-transaction drain for each transaction
// of room that changed no shared type (onLoadDocument). A commit that only parked is logged but
// has no update observer, so this is where it counts as observed - once, by the transaction that
// made it, which is the one that logged it; a transaction that logged nothing compares nothing.
func (sh *renderShadow) observedWithoutUpdate(room *shadowRoom, log *crdt.UpdateLog, live *crdt.Doc, rendering *roomRendering) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.closed {
		log.Drain()
		return
	}
	room.take(sh, log)
	observed := false
	for _, candidate := range room.updates {
		if candidate.parkedOnly && candidate.observed == 0 {
			candidate.observed++
			if state := sh.service.lockExistingState(sh.artifactID); state != nil {
				for _, class := range state.updateClasses {
					if bytes.Equal(class.update, candidate.update) {
						candidate.classes++
						candidate.class = class.contentChanged
					}
				}
				sh.service.unlockState(sh.artifactID, state)
			}
			observed = true
		}
	}
	if observed {
		sh.alignLocked(room, log, live, rendering)
	}
}

func TestTheRenderShadowReadsClassesForAParkedOnlyCommit(t *testing.T) {
	t.Parallel()
	writer := crdt.New(crdt.WithClientID(7))
	text := writer.GetText("pending")
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "base", nil) })
	before := writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 4, " later", nil) })
	roomDoc := newDocumentCopy()
	log := roomDoc.OpenUpdateLog()
	if err := crdt.ApplyUpdateV1(roomDoc, crdt.EncodeStateAsUpdateV1(writer, before), nil); err != nil {
		t.Fatal(err)
	}
	if roomDoc.PendingStats().Items == 0 {
		t.Fatal("the fixture did not park an update")
	}
	service := &Service{srv: newRoomServer(ygws.NewServer())}
	state := newRoomState()
	state.unsettled = true
	state.updateClasses = append(state.updateClasses, &queuedClass{documentUpdateClass: documentUpdateClass{update: emptyUpdateV1}})
	service.rooms.Store("r", state)
	shadow := &renderShadow{service: service, artifactID: "r"}
	room := &shadowRoom{}
	shadow.observedWithoutUpdate(room, log, roomDoc, &roomRendering{})
	if len(room.updates) != 1 || !room.updates[0].parkedOnly {
		t.Fatalf("shadow updates = %+v, want one parked-only commit", room.updates)
	}
	if got := room.updates[0].classes; got != 1 {
		t.Fatalf("shadow observed %d classes, want the deliberately queued class", got)
	}
}

// alignLocked compares the room's rendering as its commit note left it with the shadow at the same
// commit: the shadow takes its log, and the rendering is read inside one read of live in which the
// shadow's log still holds nothing it has not taken, so no commit landed between the two. A
// rendering state no room load made has nothing to compare. The caller holds sh.mu.
func (sh *renderShadow) alignLocked(room *shadowRoom, log *crdt.UpdateLog, live *crdt.Doc, rendering *roomRendering) {
	if rendering.log == nil {
		return
	}
	room.take(sh, log)
	aligned := false
	var markdown *string
	live.View(func(*crdt.ApplyView) {
		if log.Pending() > 0 {
			return
		}
		aligned = true
		if rendering.rendering != nil {
			markdown = &rendering.rendering.markdown
		}
	})
	if !aligned {
		return
	}
	sh.aligned++
	if !sameRendering(markdown, room.markdown) {
		sh.failf("after commit %d the room renders %s and the shadow %s", len(room.updates), describeRendering(markdown), describeRendering(room.markdown))
	}
}

// forkRead is afterForkRead: it renders a copy of the fork the operation under way just read and
// holds what the write knows of that fork without rendering it to that render.
func (sh *renderShadow) forkRead() {
	sh.mu.Lock()
	if sh.closed || sh.opCtx == nil {
		sh.mu.Unlock()
		return
	}
	write := joinedLiveWrite(sh.opCtx, sh.artifactID)
	if write == nil || write.fork == nil {
		sh.failf("a fork read left the write no fork")
		sh.mu.Unlock()
		return
	}
	copied := write.fork.Clone(documentCopyOptions(maxUpdateItems)...)
	markdown, _, renderErr := shadowRender(copied)
	read := shadowRead{err: renderErr}
	if markdown != nil {
		read.markdown = *markdown
	}
	if write.forkMarkdown != nil {
		sh.forkMarkdownChecks++
		if markdown == nil || *write.forkMarkdown != *markdown {
			sh.failf("forkMarkdown (%d bytes) is not the fork's rendering (%s)", len(*write.forkMarkdown), describeRendering(markdown))
		}
	}
	if write.tree != nil && (markdown == nil || write.markdown != *markdown) {
		sh.failf("the write kept a rendering (%d bytes) that is not its fork's (%s)", len(write.markdown), describeRendering(markdown))
	}
	sh.reads = append(sh.reads, read)
	action := sh.onForkRead
	sh.mu.Unlock()
	if action != nil {
		action()
	}
}

// op runs one operation of the transaction joined in ctx and records whether a version written
// from it must be a content change: what a render of the fork before it (its first fork read, or
// the fork as the previous operation left it when the operation read none) and of the fork after
// it say.
func (sh *renderShadow) op(t *testing.T, ctx context.Context, run func(ctx context.Context) error) *liveWrite {
	t.Helper()
	sh.mu.Lock()
	sh.opCtx, sh.reads = ctx, nil
	sh.mu.Unlock()
	err := run(ctx)
	sh.mu.Lock()
	reads := sh.reads
	sh.opCtx, sh.reads = nil, nil
	sh.mu.Unlock()
	if err != nil {
		t.Fatalf("operation: %v", err)
	}
	write := joinedLiveWrite(ctx, sh.artifactID)
	if write == nil || write.fork == nil {
		t.Fatal("the operation left no write with a fork")
	}
	var before shadowRead
	switch {
	case len(reads) > 0:
		before = reads[0]
	case sh.lastAfter != nil:
		before = shadowRead{markdown: *sh.lastAfter}
	default:
		t.Fatal("the operation read no fork")
	}
	copied := write.fork.Clone(documentCopyOptions(maxUpdateItems)...)
	after, _, err := shadowRender(copied)
	if err != nil {
		t.Fatalf("render the fork the operation left: %v", err)
	}
	if write.tree == nil || write.markdown != *after {
		t.Errorf("the write's rendering (%d bytes) is not the fork's (%d bytes)", len(write.markdown), len(*after))
	}
	sh.ops = append(sh.ops, shadowOp{changed: before.err != nil || before.markdown != *after})
	sh.lastAfter = after
	return write
}

// write runs ops as one committed transaction and returns its write.
func (sh *renderShadow) write(t *testing.T, ops ...func(ctx context.Context) error) *liveWrite {
	t.Helper()
	var write *liveWrite
	if err := joinedWrite(sh.service, func(ctx context.Context) error {
		for _, run := range ops {
			write = sh.op(t, ctx, run)
		}
		return nil
	}); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	return write
}

// writeThenLoad runs ops as one transaction, as write does, but loads the document's room between
// the commit and the publish: a cold write's publish loads no room (publishLiveWrite), so a room
// whose load read the head after the commit is how a cold write's updates meet a room that holds
// them already.
func (sh *renderShadow) writeThenLoad(t *testing.T, ops ...func(ctx context.Context) error) *liveWrite {
	t.Helper()
	ctx := context.Background()
	tx, err := sh.service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := sh.service.Join(ctx, tx)
	defer ledger.Discard()
	var write *liveWrite
	for _, run := range ops {
		write = sh.op(t, joined, run)
	}
	if !write.cold {
		t.Fatal("the write forked a room, so nothing here is tested")
	}
	if err := ledger.commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	if err := sh.service.warmLiveDocument(ctx, sh.artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	ledger.publish()
	return write
}

// versions checks the content_changed of every version write appended against the renders of its
// operations' forks, and returns them.
func (sh *renderShadow) versions(t *testing.T, write *liveWrite) []bool {
	t.Helper()
	if len(write.versions) != len(sh.ops) {
		t.Fatalf("the write appended %d versions for %d operations", len(write.versions), len(sh.ops))
	}
	stored := make([]bool, len(write.versions))
	for index, version := range write.versions {
		if err := sh.service.store.Pool.QueryRow(context.Background(), `
			select content_changed from doc_updates where artifact_id = $1 and version = $2
		`, sh.artifactID, int64(version)).Scan(&stored[index]); err != nil {
			t.Fatalf("read version %d: %v", version, err)
		}
		if want := sh.ops[index].changed; stored[index] != want {
			t.Errorf("version %d content_changed = %t, the renders of its fork say %t", version, stored[index], want)
		}
	}
	sh.ops, sh.lastAfter = nil, nil
	return stored
}

// renderMeasure is the service's path counts, the commits shadowed and the rendering comparisons
// made as of one moment (measure).
type renderMeasure struct {
	sh      *renderShadow
	paths   renderPaths
	updates int
	aligned int
}

func (sh *renderShadow) measure() renderMeasure {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return renderMeasure{sh: sh, paths: readRenderPaths(sh.service), updates: sh.loggedLocked(), aligned: sh.aligned}
}

func (sh *renderShadow) loggedLocked() int {
	logged := 0
	for _, room := range sh.rooms {
		logged += len(room.updates)
	}
	return logged
}

// expect asserts that each path ran exactly as often as want says since m, that the rooms' commit
// notes classified every commit logged since m once, and that the room's rendering was compared
// with the shadow after every one.
func (m renderMeasure) expect(t *testing.T, want renderPaths) {
	t.Helper()
	got := m.since()
	if got != want {
		t.Errorf("render paths = %+v, want %+v", got, want)
	}
	m.sh.mu.Lock()
	logged, aligned := m.sh.loggedLocked()-m.updates, m.sh.aligned-m.aligned
	m.sh.mu.Unlock()
	if observed := got.observed(); observed != logged {
		t.Errorf("the notes classified %d commits, of %d logged", observed, logged)
	}
	if aligned != logged {
		t.Errorf("the room's rendering was compared with the shadow after %d of %d commits", aligned, logged)
	}
}

// since is the service's path counts since m.
func (m renderMeasure) since() renderPaths {
	return readRenderPaths(m.sh.service).minus(m.paths)
}

// check compares, for the resident room, its rendering, the shadow's and a render of the room as
// of now, the ask blocks the room records with that render's, every class the drains recorded
// with the shadow's, and asserts every published update's rendering left its origin.
func (sh *renderShadow) check(t *testing.T) {
	t.Helper()
	sh.mu.Lock()
	defer sh.mu.Unlock()
	for _, failure := range sh.failures {
		t.Error(failure)
	}
	sh.failures = nil
	for roomIndex, room := range sh.rooms {
		for index, update := range room.updates {
			if update.observed != 1 {
				t.Errorf("room %d commit %d: observed %d times", roomIndex, index, update.observed)
			}
			if published, ok := update.origin.(*liveWriteOrigin); ok {
				if rendering := published.rendering; rendering.rendered != nil || rendering.forkVector != nil || rendering.forkReadMark != (forkReadMark{}) {
					t.Errorf("room %d commit %d: the published update kept its rendering", roomIndex, index)
				}
			}
			if _, repair := update.origin.(*identityClosureOrigin); repair {
				continue
			}
			// A commit that only parked hands the room's persistence nothing, so no class is
			// recorded for it (classifyDrained).
			if update.parkedOnly {
				if update.classes != 0 {
					t.Errorf("room %d commit %d: %d classes recorded for a commit that only parked", roomIndex, index, update.classes)
				}
				continue
			}
			if update.classes != 1 {
				t.Errorf("room %d commit %d: %d classes recorded", roomIndex, index, update.classes)
			} else if update.class != update.changed {
				t.Errorf("room %d commit %d: classified content_changed=%t, the shadow says %t", roomIndex, index, update.class, update.changed)
			}
		}
	}
	live := sh.service.srv.GetDoc(sh.artifactID)
	if live == nil {
		t.Fatal("no room is resident to check")
	}
	room := sh.byDoc[weak.Make(live)]
	if room == nil {
		t.Fatal("the resident room was loaded before the shadow watched")
	}
	snapshot := live.Clone(documentCopyOptions(maxUpdateItems)...)
	rendered, asks, _ := shadowRender(snapshot)
	if room.doc == nil {
		// A room that has committed nothing since its load logs no base, so its shadow holds no
		// document to compare: a publish the loaded room already held is no commit.
		if len(room.updates) != 0 {
			t.Errorf("the room logged %d commits and no base", len(room.updates))
		}
	} else if !sameRendering(rendered, room.markdown) {
		t.Errorf("the room renders %s and its shadow %s", describeRendering(rendered), describeRendering(room.markdown))
	}
	if room.doc != nil {
		rendering := sh.service.renderingOf(live)
		if rendering == nil {
			t.Fatal("the room has no rendering state")
		}
		waitForDrainedLog(t, rendering)
		if markdown := renderingMarkdown(live, rendering); !sameRendering(markdown, room.markdown) {
			t.Errorf("the room's rendering is %s and the shadow's %s", describeRendering(markdown), describeRendering(room.markdown))
		}
	}
	if rendered == nil {
		return
	}
	state := sh.service.room(sh.artifactID)
	state.mu.Lock()
	recorded, authors := maps.Clone(state.askBlocks), maps.Clone(state.askAuthors)
	state.mu.Unlock()
	if !sameIDs(recorded, asks) {
		t.Errorf("the room records ask blocks %v, its rendering holds %v", sortedIDs(recorded), sortedIDs(asks))
	}
	for id := range authors {
		if _, held := asks[id]; !held {
			t.Errorf("the room records an author for ask block %q, which its rendering does not hold", id)
		}
	}
}

func sameIDs(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for id := range a {
		if _, ok := b[id]; !ok {
			return false
		}
	}
	return true
}

func sortedIDs(ids map[string]struct{}) []string {
	return slices.Sorted(maps.Keys(ids))
}

// newRenderReuseServiceTo watches renders from before the seed. Settlement is staged so a test
// controls when it runs. The rooms stay resident: an idle sweep could retire a room the shadow
// must check, or stop its persistence worker while a test holds an append across a transaction.
func newRenderReuseServiceTo(t *testing.T, logger *slog.Logger, document string) (*Service, string, *renderShadow) {
	t.Helper()
	return newRenderReuseServiceOn(t, storetest.Open(t), logger, document)
}

// newRenderReuseServiceOn is newRenderReuseServiceTo on database, which can trace appends for a
// test that must identify their backends.
func newRenderReuseServiceOn(t *testing.T, database *store.Store, logger *slog.Logger, document string) (*Service, string, *renderShadow) {
	t.Helper()
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOnTo(t, database, logger)
	service.settle = stagedAhead
	holdRoomsResident(t, service)
	sh := watchRenders(t, service, artifactID)
	seedServiceText(t, service, artifactID, document)
	return service, artifactID, sh
}

// newWarmRenderReuseRoom loads the selected sections with one browser edit in section 0 committed
// and durable, so the room stands at its first commit position.
func newWarmRenderReuseRoom(t *testing.T, sections ...int) (*Service, string, *renderShadow) {
	t.Helper()
	return newWarmRenderReuseRoomTo(t, nil, nil, sections...)
}

// newWarmRenderReuseRoomTo is newWarmRenderReuseRoom writing its lines to logger. A non-nil
// tracer records the store's statements so a wait can identify an append's own backend.
func newWarmRenderReuseRoomTo(t *testing.T, logger *slog.Logger, tracer *statementTracer, sections ...int) (*Service, string, *renderShadow) {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = storetest.TracedStore(t, database, tracer)
	}
	service, artifactID, sh := newRenderReuseServiceOn(t, database, logger, renderReuseSections(sections...))
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "carol"}, replaceRun("Paragraph 0 opens", "Paragraph 0 first opens"))
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	rendering := service.renderingOf(live)
	if rendering == nil || rendering.position(live) != 1 {
		t.Fatal("the warm-up edit left no rendering state at the room's first commit")
	}
	sh.check(t)
	return service, artifactID, sh
}

func applyOps(service *Service, artifactID string, actor model.Actor, ops ...model.EditOp) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, ops, actor, nil)
		return err
	}
}

var (
	reuseAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	reuseAlice = model.Actor{Kind: "user", ID: "alice"}
	reuseBob   = model.Actor{Kind: "user", ID: "bob"}
)

// E1. A warm edit of a caught-up room takes the room's rendering as its fork's, and the room's
// commit note takes the edit's rendering as the room's: nothing renders but the edit's own
// after-render.
func TestRenderReuseAWarmReplaceRendersOnlyItsResult(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t, 7)
	m := sh.measure()
	write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 7 opens", With: "Paragraph 7 now opens"}))
	sh.check(t)
	m.expect(t, renderPaths{beforeFromRoom: 1, noteReused: 1})
	if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
		t.Errorf("content_changed = %v, want [true]", stored)
	}
	if sh.forkMarkdownChecks != 1 {
		t.Errorf("%d fork reads took the room's rendering, want 1", sh.forkMarkdownChecks)
	}
}

// E2. An anchored root comment is MarkQuote then ProjectMark in one transaction. MarkQuote takes
// the room's rendering as its before-rendering, and the room's note takes the rendering it
// published. ProjectMark is a margin write (applyMargin), which renders nothing before it writes,
// so it takes no before-rendering at all, not even its predecessor's (no beforeFromWrite), and
// publishes none: its publish changes only the marks map, so the note finds it touched no block
// and renders nothing. Neither changes content.
func TestRenderReuseAnAnchoredCommentRendersNothingTwice(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t, 3)
	m := sh.measure()
	write := sh.write(t,
		func(ctx context.Context) error {
			_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-reuse", By: reuseAlice}, "Step 3 two is taken next", nil)
			return err
		},
		func(ctx context.Context) error {
			return service.ProjectMark(ctx, artifactID, "c-reuse", MarkRecord{
				Kind: "comment", By: "user:alice", CreatedAt: "2026-09-23T00:00:00Z", Text: "note",
			}, reuseAlice)
		},
	)
	sh.check(t)
	m.expect(t, renderPaths{beforeFromRoom: 1, noteReused: 1, noteUntouched: 1})
	if stored := sh.versions(t, write); len(stored) != 2 || stored[0] || stored[1] {
		t.Errorf("content_changed = %v, want [false false]", stored)
	}
}

// E3. A warm write that adds an ask block publishes the rendering its note takes, and the note
// reads the ask block it inserted, so the room records the block and its author as rendering
// would: the write's actor.
func TestRenderReuseAWarmAskKeepsItsAuthor(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t)
	m := sh.measure()
	write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{
		Op: "insert", After: "end", Markdown: ":::ask{#reuse-ask urgency=\"high\" multiple=\"false\"}\nWhich store backs the cache?\n:::",
	}))
	sh.check(t)
	m.expect(t, renderPaths{beforeFromRoom: 1, noteReused: 1})
	if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
		t.Errorf("content_changed = %v, want [true]", stored)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	_, recorded := state.askBlocks["reuse-ask"]
	author, authored := state.askAuthors["reuse-ask"]
	state.mu.Unlock()
	if !recorded {
		t.Error("the room does not record the write's ask block")
	}
	if !authored || author != reuseAgent {
		t.Errorf("the room owes the ask block to %#v (recorded %t), want %#v", author, authored, reuseAgent)
	}
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "reuse-ask"); author != reuseAgent {
		t.Errorf("the settled ask's author = %#v, want %#v", author, reuseAgent)
	}
	sh.check(t)
}

// E4, E5. A browser edit committed into the room once the write's fork has read it moves the room
// past that read: the write's publish is classified from the room's state, and so is the
// browser's. The browser's adds or drops a top-level block, which the note splices in, as it
// splices the write's, which changes one paragraph. A delete-only edit, which advances no clock of
// the room's state vector, breaks the chain of commits since the fork read all the same.
func TestRenderReuseABrowserEditAfterTheForkReadIsRendered(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		sections   []int
		edit       func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node
		deleteOnly bool
	}{
		{name: "insert", sections: []int{11}, edit: func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node {
			return appendBlocks(t, "A paragraph the browser typed.\n")
		}},
		{name: "delete only", sections: []int{9, 11}, deleteOnly: true, edit: func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node {
			return dropBlock(t, "- Bullet 9 alpha")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tracer := &statementTracer{}
			service, artifactID, sh := newWarmRenderReuseRoomTo(t, nil, tracer, test.sections...)
			edited := false
			sh.onForkRead = func() {
				if edited {
					return
				}
				edited = true
				room := service.srv.GetDoc(artifactID)
				clocks := room.StateVector()
				since := tracer.mark()
				editAsConnectedPeer(t, service, artifactID, 2, reuseBob, test.edit(t))
				awaitAppendLandedOrQueued(t, service, tracer, artifactID, since)
				if test.deleteOnly && !maps.Equal(clocks, room.StateVector()) {
					t.Error("the browser's delete moved the room's state vector, so it is not delete-only")
				}
			}
			m := sh.measure()
			write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 11 opens", With: "Paragraph 11 now opens"}))
			sh.onForkRead = nil
			if !edited {
				t.Fatal("the write never read its fork")
			}
			waitForLandedAppends(t, service, artifactID)
			sh.check(t)
			m.expect(t, renderPaths{beforeFromRoom: 1, noteIncremental: 2})
			sh.versions(t, write)
		})
	}
}

// serviceEdit writes edit into the room as the service's own repair (serviceTransact).
func serviceEdit(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	var updateErr error
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := pmdoc.Read(fragment)
		if err != nil {
			updateErr = err
			return
		}
		want := edit(tree)
		wrapped, release := service.serviceTransact(transact)
		defer release()
		wrapped(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, fragment, want) })
	})
	if err != nil || updateErr != nil {
		t.Fatalf("service edit: %v %v", err, updateErr)
	}
}

// E6. A commit of the service's own into the room while the write holds its slot moves the room
// past the write's fork read just as a browser's does. So does an identity repair: the block-id
// backfill re-minting the id a browser's block repeats. Each update that changes inside one block
// - the repair's paragraph, the backfill's re-minted id, the write's paragraph - is spliced in, and
// so is the browser's appended block.
func TestRenderReuseAServiceCommitAfterTheForkReadIsRendered(t *testing.T) {
	t.Parallel()
	t.Run("service repair", func(t *testing.T) {
		t.Parallel()
		service, artifactID, sh := newWarmRenderReuseRoom(t, 12, 13)
		edited := false
		sh.onForkRead = func() {
			if !edited {
				edited = true
				serviceEdit(t, service, artifactID, replaceRun("Paragraph 12 opens", "Paragraph 12 now opens"))
			}
		}
		m := sh.measure()
		write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 13 opens", With: "Paragraph 13 now opens"}))
		sh.onForkRead = nil
		if !edited {
			t.Fatal("the write never read its fork")
		}
		sh.check(t)
		m.expect(t, renderPaths{beforeFromRoom: 1, noteIncremental: 2})
		sh.versions(t, write)
	})
	t.Run("identity repair", func(t *testing.T) {
		t.Parallel()
		tracer := &statementTracer{}
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, nil, tracer, 13)
		first := liveTree(t, service, artifactID).Children[0].ID()
		if first == "" {
			t.Fatal("the document's first block has no id to repeat")
		}
		read := false
		sh.onForkRead = func() {
			if read {
				return
			}
			read = true
			since := tracer.mark()
			editAsConnectedPeer(t, service, artifactID, 2, reuseBob, appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
			awaitAppendLandedOrQueued(t, service, tracer, artifactID, since)
		}
		// The repair appends in its own transaction, under the document's advisory lock the write
		// holds from its fork read until it commits, so it runs in the window after that commit and
		// before the publish: its commit still reaches the room after the write's fork read, which
		// is what moves the room's commit position past that read.
		repaired := false
		service.afterLiveCommit = onFirst(artifactID, func() {
			report := service.backfillBlockIDs(context.Background(), artifactID)
			if report.Err != nil || report.Stamped == 0 {
				t.Errorf("the backfill repaired nothing: %+v", report)
				return
			}
			repaired = true
		})
		defer func() { service.afterLiveCommit = nil }()
		m := sh.measure()
		write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 13 opens", With: "Paragraph 13 now opens"}))
		sh.onForkRead = nil
		if !read {
			t.Fatal("the write never read its fork")
		}
		if !repaired {
			t.Fatal("the backfill never repaired the repeated block id")
		}
		waitForLandedAppends(t, service, artifactID)
		sh.check(t)
		m.expect(t, renderPaths{beforeFromRoom: 1, noteIncremental: 3})
		sh.versions(t, write)
	})
}

// E7. A room evicted and reloaded between the write's fork read and its publish is another room
// instance, so the write's rendering is never taken there. Reloaded before the write's append, the
// room measures the update, which changes one paragraph, so it is spliced in; reloaded after its
// commit, the room's load already holds it, so its publish is no commit and nothing classifies it -
// and a browser's edit, which appends a block, is spliced in; the new room's commit position is
// then the fork read's, so only the room instance tells the two apart.
func TestRenderReuseAReloadedRoomNeverTakesTheWritesRendering(t *testing.T) {
	t.Parallel()
	for _, afterCommit := range []bool{false, true} {
		name := "before the append"
		if afterCommit {
			name = "after the commit"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, sh := newWarmRenderReuseRoom(t, 21)
			reload := func() {
				closeDocumentRoom(t, service, artifactID)
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("reload the room: %v", err)
				}
			}
			reloaded := false
			if !afterCommit {
				sh.onForkRead = func() {
					if !reloaded {
						reloaded = true
						reload()
					}
				}
			}
			m := sh.measure()
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			write := sh.op(t, joined, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "delete", Find: "Paragraph 21 opens the section with enough words"}))
			sh.onForkRead = nil
			if err := ledger.commit(ctx); err != nil {
				t.Fatalf("commit the write: %v", err)
			}
			rendering := write.renderings[0]
			if !rendering.warm() {
				t.Fatal("the write's fork was not read warm, so nothing here is tested")
			}
			if afterCommit {
				reload()
				reloaded = true
				editAsConnectedPeer(t, service, artifactID, 2, reuseBob, appendBlocks(t, "A paragraph typed into the reloaded room.\n"))
				waitForLandedAppends(t, service, artifactID)
			}
			if !reloaded {
				t.Fatal("the room was never reloaded")
			}
			live := service.srv.GetDoc(artifactID)
			roomRender := service.renderingOf(live)
			if rendering.cursor == service.cursorOf(live) {
				t.Error("the reloaded room is the room instance the write's fork read")
			}
			if afterCommit && roomRender.position(live) != rendering.seq {
				t.Fatalf("the reloaded room's commit position is %d, the fork read's %d", roomRender.position(live), rendering.seq)
			}
			ledger.publish()
			sh.check(t)
			m.expect(t, renderPaths{beforeFromRoom: 1, noteIncremental: 1})
			sh.versions(t, write)
		})
	}
}

// E9. A browser commit F between a transaction's two operations: the transaction reads the
// document once, so F never moves its fork - the second operation takes the rendering the first
// left - and F breaks the chain of commits since that read, so the room's note classifies both of
// the write's updates from the room's state, whether the room delivered F before the second
// operation or after it. Every update changes one paragraph, so each is spliced in.
func TestRenderReuseAForeignCommitBetweenOperations(t *testing.T) {
	t.Parallel()
	for _, consumedFirst := range []bool{true, false} {
		name := "F consumed later"
		if consumedFirst {
			name = "F consumed first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, sh := newWarmRenderReuseRoom(t, 15, 16, 17)
			m := sh.measure()
			var write *liveWrite
			if err := joinedWrite(service, func(ctx context.Context) error {
				sh.op(t, ctx, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 15 opens", With: "Paragraph 15 now opens"}))
				release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Paragraph 16 opens", "Paragraph 16 then opens"))
				if consumedFirst {
					release()
				}
				write = sh.op(t, ctx, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 17 opens", With: "Paragraph 17 now opens"}))
				if !consumedFirst {
					release()
				}
				return nil
			}); err != nil {
				t.Fatalf("commit the write: %v", err)
			}
			service.beforeObserveUpdate = nil
			waitForLandedAppends(t, service, artifactID)
			sh.check(t)
			// The transaction reads the document once, so F never reaches its fork: the second
			// operation takes the rendering the first left, and both published updates are
			// classified from the room's state, since F committed after the one fork read. When
			// the room delivers F makes no difference to either. Each update changed one
			// paragraph, so each is spliced into the room's markdown.
			m.expect(t, renderPaths{beforeFromRoom: 1, beforeFromWrite: 1, noteIncremental: 3})
			sh.versions(t, write)
		})
	}
}

// E10. A cold write's room loads after the write committed, from the store, which holds the
// write, so nothing of the write reaches that room as a commit and no observer classifies it.
func TestRenderReuseAColdWriteIsAlreadyInTheRoom(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		sections []int
		ops      []model.EditOp
		want     renderPaths
	}{
		{
			name:     "one operation",
			sections: []int{18},
			ops:      []model.EditOp{{Op: "replace", Find: "Paragraph 18 opens", With: "Paragraph 18 now opens"}},
			want:     renderPaths{beforeRendered: 1},
		},
		{
			name:     "two operations",
			sections: []int{18, 19},
			ops: []model.EditOp{
				{Op: "replace", Find: "Paragraph 18 opens", With: "Paragraph 18 now opens"},
				{Op: "replace", Find: "Paragraph 19 opens", With: "Paragraph 19 now opens"},
			},
			want: renderPaths{beforeRendered: 1, beforeFromWrite: 1},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, sh := newRenderReuseServiceTo(t, nil, renderReuseSections(test.sections...))
			m := sh.measure()
			var ops []func(ctx context.Context) error
			for _, op := range test.ops {
				ops = append(ops, applyOps(service, artifactID, reuseAgent, op))
			}
			write := sh.writeThenLoad(t, ops...)
			sh.check(t)
			m.expect(t, test.want)
			sh.versions(t, write)
			sh.mu.Lock()
			for _, room := range sh.rooms {
				for index, update := range room.updates {
					if update.class {
						t.Errorf("commit %d of the cold publish was classified a content change", index)
					}
				}
			}
			sh.mu.Unlock()
		})
	}
}

// E11. A cold write whose version is appended while a room load is under way meets a room whose
// load read the head before it (roomLoad.took): its update is not in that room, so it is measured,
// and spliced in, since it changes one paragraph.
func TestRenderReuseAColdWriteAppendedDuringALoadIsRendered(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newRenderReuseServiceTo(t, nil, renderReuseSections(22))
	entered, release := make(chan struct{}), make(chan struct{})
	// A failure still releases the held load before service shutdown.
	letLoad := letGoOnCleanup(t, release)
	var once sync.Once
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room == artifactID {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		return load(ctx, room, doc)
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room's load to reach the held window", entered)
	m := sh.measure()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock document owner: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	write := sh.op(t, joined, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 22 opens", With: "Paragraph 22 now opens"}))
	if !write.cold {
		t.Fatal("the write forked the loading room, so nothing here is tested")
	}
	if err := ledger.commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	letLoad()
	if err := testwait.Receive(t, "the held room load to return after release", loaded); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	instance := service.instanceOf(service.srv.GetDoc(artifactID))
	if instance == nil || instance.hold.snapshot().through >= int64(write.versions[0]) {
		t.Fatalf("the room's load holds the write's version %d (loaded head %+v)", write.versions[0], instance)
	}
	ledger.publish()
	sh.check(t)
	m.expect(t, renderPaths{beforeRendered: 1, noteIncremental: 1})
	sh.versions(t, write)
}

// E12. A document outside the schema: a warm repair's rendering is taken and counted a change; a
// document pushed outside the schema after the fork read renders, and WARNs, as before; a cold
// repair is already in the room that loads after it committed, so nothing of it is classified.
func TestRenderReuseADocumentOutsideTheSchema(t *testing.T) {
	t.Parallel()
	const updatedOutside = "updated document outside Proof schema"
	// Every write below repairs a tree outside the Proof schema, which renders no markdown and
	// has no token for any caller to name (ReplaceText's one exception).
	replaceWhole := func(service *Service, artifactID string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := service.ReplaceText(ctx, artifactID, renderReuseSections(), reuseAgent, nil)
			return err
		}
	}
	t.Run("warm repair", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger, nil)
		mark := logs.Len()
		writeSchemaInvalidElement(t, service, artifactID)
		m := sh.measure()
		write := sh.write(t, replaceWhole(service, artifactID))
		sh.check(t)
		m.expect(t, renderPaths{noteReused: 1})
		if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
			t.Errorf("content_changed = %v, want [true]", stored)
		}
		if warned := strings.Count(logs.String()[mark:], updatedOutside); warned != 1 {
			t.Errorf("%d %q WARNs, want 1, the crafted element's:\n%s", warned, updatedOutside, logs.String()[mark:])
		}
	})
	t.Run("pushed outside after the fork read", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger, nil, 23)
		mark := logs.Len()
		pushed := false
		sh.onForkRead = func() {
			if !pushed {
				pushed = true
				writeSchemaInvalidElement(t, service, artifactID)
			}
		}
		m := sh.measure()
		write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 23 opens", With: "Paragraph 23 now opens"}))
		sh.onForkRead = nil
		if !pushed {
			t.Fatal("the write never read its fork")
		}
		sh.check(t)
		m.expect(t, renderPaths{beforeFromRoom: 1, noteRendered: 2})
		sh.versions(t, write)
		if warned := strings.Count(logs.String()[mark:], updatedOutside); warned != 2 {
			t.Errorf("%d %q WARNs, want 2:\n%s", warned, updatedOutside, logs.String()[mark:])
		}
	})
	t.Run("cold repair", func(t *testing.T) {
		logs, logger := testLogger(slog.LevelWarn)
		service, artifactID, sh := newWarmRenderReuseRoomTo(t, logger, nil)
		writeSchemaInvalidElement(t, service, artifactID)
		closeDocumentRoom(t, service, artifactID)
		mark := logs.Len()
		m := sh.measure()
		write := sh.writeThenLoad(t, replaceWhole(service, artifactID))
		sh.check(t)
		m.expect(t, renderPaths{})
		if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
			t.Errorf("content_changed = %v, want [true]", stored)
		}
		if warned := strings.Count(logs.String()[mark:], "outside Proof schema"); warned != 0 {
			t.Errorf("%d schema WARNs during the cold repair, want none:\n%s", warned, logs.String()[mark:])
		}
	})
}

// E13. A committed warm write keeps no fork, rendering, update or published rendering: each goes
// with the publish (finishLiveWrite). TestAColdWriteLoadsNoRoom holds a cold write to the same.
func TestRenderReuseACommittedWriteKeepsNoRendering(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t, 24, 25)
	m := sh.measure()
	write := sh.write(t,
		applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 24 opens", With: "Paragraph 24 now opens"}),
		applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 25 opens", With: "Paragraph 25 now opens"}),
	)
	if write.fork != nil || write.tree != nil || write.updates != nil || write.renderings != nil || write.forkMarkdown != nil {
		t.Errorf("the committed write kept fork=%t tree=%t updates=%d renderings=%d forkMarkdown=%t",
			write.fork != nil, write.tree != nil, len(write.updates), len(write.renderings), write.forkMarkdown != nil)
	}
	sh.check(t)
	m.expect(t, renderPaths{beforeFromRoom: 1, beforeFromWrite: 1, noteReused: 2})
	sh.versions(t, write)
}

// E14. A room resident but behind the durable head (another process appended) makes the write
// fork cold, from the store, and the publish goes into that room: a cold fork carries no
// rendering, and the version is above the room's loaded head, so the update, which deletes text
// in one paragraph, is measured, and spliced in.
func TestRenderReuseARoomBehindTheHeadRendersThePublish(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	holdRoomsResident(t, taskA)
	holdRoomsResident(t, taskB)
	sh := watchRenders(t, taskA, artifactID)
	seedServiceText(t, taskA, artifactID, renderReuseSections(26))
	if err := taskA.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	editAsBrowserPeer(t, taskB, artifactID, 1, reuseBob, appendBlocks(t, "A paragraph typed on the other process.\n"))
	waitForLandedAppends(t, taskB, artifactID)
	if !roomBehind(t, taskA, artifactID) {
		t.Fatal("task A's room stands at the head after task B's edit, so nothing here is tested")
	}
	m := sh.measure()
	cold := false
	write := sh.write(t, func(ctx context.Context) error {
		if err := applyOps(taskA, artifactID, reuseAgent, model.EditOp{Op: "delete", Find: "Paragraph 26 opens the section with enough words"})(ctx); err != nil {
			return err
		}
		cold = joinedLiveWrite(ctx, artifactID).cold
		return nil
	})
	if !cold {
		t.Fatal("the write forked the room behind the head, so nothing here is tested")
	}
	sh.check(t)
	m.expect(t, renderPaths{beforeRendered: 1, noteIncremental: 1})
	sh.versions(t, write)
}

// E15. A peer sends the room the second of its two transactions first: its structs wait for the
// first transaction's, which the room lacks, so the room parks them and the commit integrates
// nothing. ygo calls no update observer for that commit, but notes and logs it with what it parked
// (crdt.LoggedUpdate.Parked), and the room drains it right after the transaction
// (onLoadDocument's after-transaction drain), so its read copy holds what the room holds parked
// while it waits, and the peer's update hook stores those parked bytes (onPeerUpdate). When the
// first transaction arrives both integrate what waited behind it: the room, its read copy, its
// rendering and a render of the room all hold the text of both transactions, and the commit that
// brought them is a content change.
func TestRenderReuseAReplicaRebuiltFromTheLogHoldsWhatTheRoomParked(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t)
	live := service.srv.GetDoc(artifactID)
	rendering := service.renderingOf(live)
	if rendering == nil {
		t.Fatal("the warm room has no rendering state")
	}
	// A log of the test's own, opened before the peer's commits, to read what each one parked:
	// the room's log hands its updates to the observer, which drains it.
	parked := live.OpenUpdateLog()
	testcleanup.Add(t, parked.Close)

	const firstText = "A paragraph the peer's first transaction wrote."
	const secondText = "A paragraph the peer's second transaction wrote."
	peer := newRoomPeer(t, service, artifactID, 2, reuseBob, nil)
	before := peer.doc.StateVector()
	peerAppendsBlock(t, peer, firstText)
	between := peer.doc.StateVector()
	peerAppendsBlock(t, peer, secondText)
	first := crdt.EncodeStateAsUpdateV1(peer.doc, before)
	second := crdt.EncodeStateAsUpdateV1(peer.doc, between)

	m := sh.measure()
	sendPeerUpdate(t, service, artifactID, live, second)
	logged := drainOneLoggedUpdate(t, parked, "the peer's second transaction")
	if logged.Parked == nil {
		t.Fatal("the room logged nothing parked for an update whose structs wait for an earlier one of the same peer")
	}
	if waiting := live.PendingStats(); waiting.Items == 0 {
		t.Fatal("the room parked nothing, so nothing here is tested")
	}
	shadowHoldsTheRoom(t, sh, live, rendering, "the peer's second transaction")
	if rendered := roomMarkdown(t, service, artifactID); strings.Contains(rendered, firstText) || strings.Contains(rendered, secondText) {
		t.Error("the room renders a paragraph of the peer's while the transaction that holds its place is missing")
	}

	sendPeerUpdate(t, service, artifactID, live, first)
	integrated := drainOneLoggedUpdate(t, parked, "the peer's first transaction")
	if integrated.Parked != nil {
		t.Error("the commit that fills the gap parked something of its own, so nothing here is tested")
	}
	if waiting := live.PendingStats(); waiting.Items != 0 {
		t.Fatalf("the room still holds %d structs parked once the first transaction arrived", waiting.Items)
	}
	shadowHoldsTheRoom(t, sh, live, rendering, "the peer's first transaction")
	waitForLandedAppends(t, service, artifactID)
	sh.check(t)
	rendered := roomMarkdown(t, service, artifactID)
	if !strings.Contains(rendered, firstText) || !strings.Contains(rendered, secondText) {
		t.Error("the room's rendering is missing the text one of the peer's transactions wrote")
	}
	if markdown := renderingMarkdown(live, rendering); markdown == nil || *markdown != rendered {
		t.Errorf("the room's rendering is %s and a render of the room %d bytes", describeRendering(markdown), len(rendered))
	}
	// The commit that integrated what the room parked rendered two blocks more, so it changed the
	// room's markdown; the commit that only parked changed nothing of it. ygo hands the room's
	// persistence no update for that commit, so what is stored of it is the bytes it parked, which
	// the peer's update hook stored as no content change. The two blocks are one paragraph each,
	// appended at the end, which the note splices in as inserted blocks.
	if changed := storedClassOf(t, service, artifactID, integrated.Update); !changed {
		t.Error("the commit that integrated what the room parked was not recorded as a content change")
	}
	if changed := storedClassOf(t, service, artifactID, logged.Parked); changed {
		t.Error("the bytes the commit that only parked kept were recorded as a content change")
	}
	m.expect(t, renderPaths{noteUntouched: 1, noteIncremental: 1})
}

// peerAppendsBlock writes markdown as a paragraph at the end of the peer's document, in one
// transaction of its own, and sends the room nothing: the test sends the transactions itself, out
// of the order they were made (sendPeerUpdate).
func peerAppendsBlock(t *testing.T, peer *roomPeer, markdown string) {
	t.Helper()
	tree, err := treeOf(peer.doc)
	if err != nil {
		t.Fatalf("read the peer's document: %v", err)
	}
	want := appendBlocks(t, markdown+"\n")(tree)
	var updateErr error
	peer.doc.Transact(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, peer.fragment, want) })
	if updateErr != nil {
		t.Fatalf("write the peer's paragraph: %v", updateErr)
	}
}

// sendPeerUpdate applies one of the peer's updates to the room as its connection does - through
// the service's peer update hook (onPeerUpdate) - and returns once the room's update observer, or
// its after-transaction drain for a commit that changed nothing, has run for it.
func sendPeerUpdate(t *testing.T, service *Service, artifactID string, live *crdt.Doc, update []byte) {
	t.Helper()
	if err := service.onPeerUpdate(ygws.PeerUpdateInfo{Room: artifactID, Doc: live, Update: update, Origin: "peer"}, func() error {
		return crdt.ApplyUpdateV1(live, update, "peer")
	}); err != nil {
		t.Fatalf("apply the peer's update to the room: %v", err)
	}
}

// drainOneLoggedUpdate is the one commit log has taken since the last drain, named by what made
// it.
func drainOneLoggedUpdate(t *testing.T, log *crdt.UpdateLog, made string) crdt.LoggedUpdate {
	t.Helper()
	_, updates := log.Drain()
	if len(updates) != 1 {
		t.Fatalf("the room logged %d commits for %s, want 1", len(updates), made)
	}
	return updates[0]
}

// shadowHoldsTheRoom asserts that the shadow's replay copy (built with newDocumentCopy, which
// replays Update and Parked from the room's log with format cleanup off) is the room, read every
// way a drift shows in: the same state vector, the same structs and deletions parked
// (crdt.Doc.PendingStats), the same delete set - a format cleanup the copy ran alone tombstones
// markers the room keeps - the same tree, the same runs and marks for every text node of the
// fragment, walked in order, and the same whole state, which carries what is parked
// (crdt.EncodeStateAsUpdateV1), and that the room's rendering state has drained its log and
// matches the shadow's rendering.
func shadowHoldsTheRoom(t *testing.T, sh *renderShadow, live *crdt.Doc, rendering *roomRendering, after string) {
	t.Helper()
	if rendering == nil {
		t.Fatalf("after %s the room has no rendering state", after)
	}
	waitForDrainedLog(t, rendering)
	clocks, waiting, tree := live.StateVector(), live.PendingStats(), live.GetXmlFragment(fragmentName).ToXML()
	deletes, state, want := crdt.DeleteSetFromDoc(live), crdt.EncodeStateAsUpdateV1(live, nil), allTextRuns(live)
	sh.mu.Lock()
	room := sh.byDoc[weak.Make(live)]
	if room == nil {
		sh.mu.Unlock()
		t.Fatalf("after %s the shadow has no record for the room", after)
	}
	room.take(sh, room.log)
	doc := room.doc
	shadowMarkdown := room.markdown
	sh.mu.Unlock()
	if doc == nil {
		t.Fatalf("after %s the shadow holds no document", after)
	}
	if got := doc.StateVector(); !maps.Equal(got, clocks) {
		t.Fatalf("after %s the replay copy stands at state vector %v and the room at %v", after, got, clocks)
	}
	if got := doc.PendingStats(); got.Items != waiting.Items || got.DeleteRanges != waiting.DeleteRanges || !slices.Equal(got.MissingFor, waiting.MissingFor) {
		t.Fatalf("after %s the replay copy holds %+v parked and the room %+v", after, got, waiting)
	}
	if got := crdt.DeleteSetFromDoc(doc); !sameDeletes(deletes, got) {
		t.Fatalf("after %s the replay copy tombstones what the room does not: %s", after, deleteDifference(got, deletes))
	}
	if got := doc.GetXmlFragment(fragmentName).ToXML(); got != tree {
		t.Fatalf("after %s the replay copy holds a tree of %d bytes and the room one of %d", after, len(got), len(tree))
	}
	got := allTextRuns(doc)
	if len(got) != len(want) {
		t.Fatalf("after %s the replay copy holds %d text nodes and the room %d", after, len(got), len(want))
	}
	for index, runs := range got {
		if runs != want[index] {
			t.Fatalf("after %s the replay copy's text node %d reads %s and the room's %s", after, index, runs, want[index])
		}
	}
	if encoded := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(encoded, state) {
		t.Fatalf("after %s the replay copy's whole state is %d bytes and the room's %d", after, len(encoded), len(state))
	}
	if markdown := renderingMarkdown(live, rendering); !sameRendering(markdown, shadowMarkdown) {
		t.Fatalf("after %s the room's rendering is %s and the shadow's %s", after, describeRendering(markdown), describeRendering(shadowMarkdown))
	}
}

// waitForDrainedLog waits until rendering's update log holds no undelivered commits.
func waitForDrainedLog(t *testing.T, rendering *roomRendering) {
	t.Helper()
	waitFor(t, 0, "the room never delivered its latest commit", func() bool {
		return rendering.log.Pending() == 0
	})
}

// storedClassOf is the content_changed the room's persistence stored for update, the very bytes
// its commit was logged and observed with (sameUpdate).
func storedClassOf(t *testing.T, service *Service, artifactID string, update []byte) bool {
	t.Helper()
	var changed bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select content_changed from doc_updates where artifact_id = $1 and update = $2
	`, artifactID, update).Scan(&changed); err != nil {
		t.Fatalf("read the stored class of a %d-byte update: %v", len(update), err)
	}
	return changed
}

// typingDocument is renderReuseDocument behind a section a browser types into - a paragraph, a
// nested list, a code block, and paragraphs it splits, deletes and leaves to an agent - and ahead
// of appendices holding deeper nested lists and more code blocks.
func typingDocument() string {
	var b strings.Builder
	b.WriteString("# Typing specification\n\n")
	b.WriteString("The typed paragraph opens the document with words a browser types into.\n\n")
	b.WriteString("- Outer item one\n  - Nested item one holds the typing.\n  - Nested item two waits.\n- Outer item two\n\n")
	b.WriteString("```go\nfunc typed() {}\n```\n\n")
	b.WriteString("The split paragraph keeps its words together until the browser presses Enter in it twice.\n\n")
	b.WriteString("The doomed paragraph is deleted by the browser.\n\n")
	b.WriteString("The agent paragraph is rewritten by an agent.\n\n")
	b.WriteString(renderReuseDocument())
	for section := range 20 {
		fmt.Fprintf(&b, "## Appendix %d\n\n- Appendix %d outer\n  - Appendix %d nested\n    - Appendix %d deeper\n\n```text\nappendix %d code\n```\n\n", section, section, section, section, section)
	}
	return b.String()
}

// splitParagraph is the edit Enter makes in the top-level paragraph whose text starts with
// prefix, typed just before the word at: the words from at on move into a new paragraph after it,
// which the browser editor stamps with a block id of its own.
func splitParagraph(t *testing.T, prefix, at string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for index, block := range tree.Children {
			if block.Type != "paragraph" || len(block.Children) != 1 || !strings.HasPrefix(block.Children[0].Text, prefix) {
				continue
			}
			text := block.Children[0].Text
			cut := strings.Index(text, " "+at)
			if cut < 0 {
				t.Fatalf("the paragraph %q has no word %q to split before", text, at)
			}
			parsed, err := pmdoc.Parse(text[cut+1:] + "\n")
			if err != nil {
				t.Fatalf("parse the split paragraph's tail: %v", err)
			}
			pmdoc.EnsureBlockIDs(parsed)
			block.Children[0].Text = text[:cut]
			tree.Children = slices.Insert(tree.Children, index+1, parsed.Children...)
			return tree
		}
		t.Fatalf("no top-level paragraph starts %q", prefix)
		return tree
	}
}

// insertBlocksAfter is the edit that inserts the blocks parsed from markdown, stamped with block
// ids as the browser editor would, after the top-level paragraph whose text starts with prefix.
func insertBlocksAfter(t *testing.T, prefix, markdown string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse inserted blocks: %v", err)
	}
	pmdoc.EnsureBlockIDs(parsed)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for index, block := range tree.Children {
			var text strings.Builder
			for _, run := range block.Children {
				text.WriteString(run.Text)
			}
			if block.Type == "paragraph" && strings.HasPrefix(text.String(), prefix) {
				tree.Children = slices.Insert(tree.Children, index+1, parsed.Children...)
				return tree
			}
		}
		t.Fatalf("no top-level paragraph starts %q", prefix)
		return tree
	}
}

// A2. A browser typing into a live room on a real-size document: words, spaces and backspaces in
// a top-level paragraph and in a nested list item, a bold mark, two Enters, an ask block the
// browser inserts and then types into, a block delete and a margin record, interleaved with an
// agent's write. Every update's class, the room's ask blocks and their authors, and the room's
// markdown after every commit equal the shadow's independent whole render; and the room's commit
// note splices every edit in - every keystroke's block, the blocks each Enter splits, the ask
// block inserted and the block deleted - takes the agent's write's rendering, and reads nothing
// for the margin record.
func TestRenderReuseABrowserTypingScript(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	holdRoomsResident(t, service)
	sh := watchRenders(t, service, artifactID)
	document := typingDocument()
	if len(document) < 390<<10 {
		t.Fatalf("the typing document is %d bytes, short of a real-size document", len(document))
	}
	seedServiceText(t, service, artifactID, document)
	browser := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	m := sh.measure()

	var spliced, untouched, enters, blockEdits, agentWrites int
	typeAt := func(prefix string, at int, typed string) {
		t.Helper()
		for offset, char := range typed {
			text := browser.text(prefix)
			browser.send(func(txn *crdt.Transaction) { text.Insert(txn, at+offset, string(char), nil) })
			spliced++
		}
	}
	backspace := func(prefix string, at, count int) {
		t.Helper()
		for typed := range count {
			text := browser.text(prefix)
			browser.send(func(txn *crdt.Transaction) { text.Delete(txn, at-1-typed, 1) })
			spliced++
		}
	}
	const typedParagraph, nestedItem, question = "The typed paragraph", "Nested item one", "Which store backs the typing"

	// Words, a space and backspaces in a top-level paragraph, then in a nested list item.
	typeAt(typedParagraph, len(typedParagraph), " quickly")
	backspace(typedParagraph, len(typedParagraph+" quickly"), 2)
	typeAt(typedParagraph, len(typedParagraph+" quick"), "ly")
	typeAt(nestedItem, len(nestedItem), " now")
	backspace(nestedItem, len(nestedItem+" now"), 1)
	typeAt(nestedItem, len(nestedItem+" no"), "w")
	// A bold mark over one word.
	text := browser.text(typedParagraph)
	browser.send(func(txn *crdt.Transaction) {
		text.Format(txn, len("The "), len("typed"), crdt.Attributes{"strong": map[string]any{}})
	})
	spliced++
	// Enter, twice, splitting a paragraph.
	browser.editTree(splitParagraph(t, "The split paragraph", "until"))
	browser.editTree(splitParagraph(t, "until the browser", "presses"))
	enters += 2
	// An ask block the browser inserts, then types into.
	browser.editTree(insertBlocksAfter(t, typedParagraph, ":::ask{#typed-ask urgency=\"high\" multiple=\"false\"}\n"+question+"?\n:::\n"))
	blockEdits++
	typeAt(question, len(question), " now")
	// A block delete.
	browser.editTree(dropBlock(t, "The doomed paragraph"))
	blockEdits++
	// An agent's write, which the browser takes in, then types after.
	waitForLandedAppends(t, service, artifactID)
	write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "The agent paragraph is rewritten", With: "The agent paragraph was rewritten"}))
	agentWrites++
	if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
		t.Errorf("the agent's content_changed = %v, want [true]", stored)
	}
	browser.sync()
	typeAt(typedParagraph, len(typedParagraph+" quickly"), ",")
	// A margin record, which changes nothing the rendering reads.
	marks := browser.doc.GetMap(marksMapName)
	browser.send(func(txn *crdt.Transaction) {
		marks.Set(txn, "c-typing", map[string]any{"kind": "comment", "by": "user:bob", "text": "a margin note"})
	})
	untouched++
	text = browser.text(typedParagraph)
	browser.send(func(txn *crdt.Transaction) { text.Insert(txn, len(typedParagraph+" quickly,"), "!", nil) })
	spliced++
	typeAt(nestedItem, len(nestedItem+" now"), " yes")

	waitForLandedAppends(t, service, artifactID)
	sh.check(t)
	m.expect(t, renderPaths{
		noteIncremental: uint64(spliced + enters + blockEdits),
		noteUntouched:   uint64(untouched),
		noteReused:      uint64(agentWrites),
		beforeFromRoom:  uint64(agentWrites),
	})
	state := service.room(artifactID)
	state.mu.Lock()
	author, authored := state.askAuthors["typed-ask"]
	state.mu.Unlock()
	if !authored || author != reuseBob {
		t.Errorf("the room owes the browser's ask block to %#v (recorded %t), want %#v", author, authored, reuseBob)
	}
}

// A3. A commit that leaves the room's ask block unreadable - a chain deeper than a document in
// the schema nests, which pmdoc.ReadBlockForRenderingInView and the whole read refuse - is a
// content change whose note knows no ask blocks, and so is every commit after it while the room
// stays outside what reads: the room's ask blocks and their authors stay as they are, as for any
// update whose state does not render, rather than taking an empty set for the room's record and
// forgetting every author. The note's splice reads the block, cannot, and the whole render that
// follows refuses the tree.
func TestRenderReuseAnUnreadableAskBlockKeepsTheRoomsAskAuthors(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "The typed paragraph opens the document.\n\nThe last paragraph closes it.\n")
	browser := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	browser.editTree(insertBlocksAfter(t, "The typed paragraph",
		":::ask{#unreadable-ask urgency=\"high\" multiple=\"false\"}\nWhich option does the room take?\n:::\n"))
	waitForLandedAppends(t, service, artifactID)
	state := service.room(artifactID)
	state.mu.Lock()
	blocks, authors := maps.Clone(state.askBlocks), maps.Clone(state.askAuthors)
	state.mu.Unlock()
	if _, recorded := blocks["unreadable-ask"]; !recorded || authors["unreadable-ask"] != reuseBob {
		t.Fatalf("the room records ask blocks %v with authors %v, want the browser's ask block credited to it", sortedIDs(blocks), authors)
	}

	before := readRenderPaths(service)
	if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		ask := topLevelAskElement(t, doc.GetXmlFragment(fragmentName))
		wrapped, release := service.serviceTransact(transact)
		defer release()
		wrapped(func(txn *crdt.Transaction) {
			crafted.WriteDeepChain(txn, &ask.YXmlFragment, pmdoc.MaxTreeDepth+1, "deeper than the schema nests")
		})
	}); err != nil {
		t.Fatalf("write the chain into the room's ask block: %v", err)
	}
	text := browser.text("The last paragraph")
	browser.send(func(txn *crdt.Transaction) { text.Insert(txn, len("The last paragraph"), " still", nil) })
	waitForLandedAppends(t, service, artifactID)
	if paths := readRenderPaths(service).minus(before); paths != (renderPaths{noteRendered: 2}) {
		t.Fatalf("the chain and the keystroke took the paths %+v, want two whole renders", paths)
	}
	state.mu.Lock()
	keptBlocks, keptAuthors := maps.Clone(state.askBlocks), maps.Clone(state.askAuthors)
	state.mu.Unlock()
	if !maps.Equal(keptBlocks, blocks) || !maps.Equal(keptAuthors, authors) {
		t.Errorf("after the keystroke the room records ask blocks %v with authors %v, want %v with %v",
			sortedIDs(keptBlocks), keptAuthors, sortedIDs(blocks), authors)
	}
}

// topLevelAskElement is the one ask block among fragment's top-level blocks.
func topLevelAskElement(t *testing.T, fragment *crdt.YXmlFragment) *crdt.YXmlElement {
	t.Helper()
	for _, child := range fragment.Children() {
		if element, isElement := child.(*crdt.YXmlElement); isElement && element.NodeName == "ask" {
			return element
		}
	}
	t.Fatal("the document holds no top-level ask block")
	return nil
}

// A4. A room's commit note splices its first commit into the rendering the room's load made, held
// strongly from the load on, so the first commit after a load renders nothing whole, whether or
// not a collection ran between the load and it; the room's rendering equals the shadow's
// independent render after every commit.
func TestRenderReuseACatchUpTakesTheLoadsRendering(t *testing.T) {
	t.Parallel()
	for _, collect := range []bool{false, true} {
		name := "the first commit takes the load's rendering"
		if collect {
			name = "a collection before the first commit leaves the room its rendering"
		}
		t.Run(name, func(t *testing.T) {
			service, artifactID, sh := newRenderReuseServiceTo(t, nil, renderReuseSections())
			m := sh.measure()
			rendering := loadRoomForCatchUp(t, service, artifactID)
			if collect {
				runtime.GC()
			}
			live := service.srv.GetDoc(artifactID)
			if renderingMarkdown(live, rendering) == nil {
				t.Fatal("the loaded room holds no rendering of its load before its first commit")
			}
			editAsConnectedPeer(t, service, artifactID, 1, reuseBob, replaceRun("Paragraph 0 opens", "Paragraph 0 first opens"))
			waitForLandedAppends(t, service, artifactID)
			sh.check(t)
			m.expect(t, renderPaths{noteIncremental: 1})
		})
	}
}

// loadRoomForCatchUp loads artifactID's room, committing nothing, and answers its rendering state.
func loadRoomForCatchUp(t *testing.T, service *Service, artifactID string) *roomRendering {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	rendering := service.renderingOf(service.srv.GetDoc(artifactID))
	if rendering == nil {
		t.Fatal("the loaded room has no rendering state")
	}
	if rendering.position(service.srv.GetDoc(artifactID)) != 0 {
		t.Fatal("the room committed during its load")
	}
	return rendering
}

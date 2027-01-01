//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func renderReuseDocument() string {
	var b strings.Builder
	b.WriteString("# Equivalence specification\n\n")
	b.WriteString("| Area | Owner | State |\n| --- | --- | --- |\n")
	for row := range 12 {
		fmt.Fprintf(&b, "| Area %d | Team %d | open |\n", row, row%4)
	}
	b.WriteString("\n")
	for section := 0; b.Len() < 400<<10; section++ {
		fmt.Fprintf(&b, "## Section %d\n\n", section)
		fmt.Fprintf(&b, "Paragraph %d opens the section with enough words to read like specification prose about the subject at hand.\n\n", section)
		fmt.Fprintf(&b, "- Bullet %d alpha names one requirement of the section.\n- Bullet %d beta names another requirement of the section.\n\n", section, section)
		fmt.Fprintf(&b, "1. Step %d one is taken first.\n2. Step %d two is taken next.\n\n", section, section)
		if section%5 == 0 {
			fmt.Fprintf(&b, ":::callout{#callout-%d kind=\"note\" title=\"\"}\nCallout %d holds a note the readers of the section need.\n:::\n\n", section, section)
		}
		if section%40 == 0 {
			fmt.Fprintf(&b, ":::ask{#ask-%d urgency=\"high\" multiple=\"false\"}\nWhich option does section %d take?\n:::\n\n", section, section)
		}
	}
	return b.String()
}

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

func (p renderPaths) observed() int {
	return int(p.noteReused + p.noteRendered + p.noteIncremental + p.noteUntouched)
}

type renderShadow struct {
	service    *Service
	artifactID string

	mu       sync.Mutex
	rooms    []*shadowRoom
	byDoc    map[weak.Pointer[crdt.Doc]]*shadowRoom
	failures []string
	aligned  int
	closed   bool

	opCtx               context.Context
	reads               []shadowRead
	forkRenderingChecks int
	onForkRead          func()

	ops       []shadowOp
	lastAfter *string
}

type shadowRoom struct {
	doc      *crdt.Doc
	log      *crdt.UpdateLog
	markdown *string
	updates  []*shadowUpdate
}

type shadowUpdate struct {
	update     []byte
	origin     any
	changed    bool
	observed   int
	classes    int
	class      bool
	parkedOnly bool
}

type shadowRead struct {
	markdown string
	err      error
}

type shadowOp struct {
	changed bool
}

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
			parkedOnly: (len(logged.Parked) > 0 || len(logged.Guarded) > 0) &&
				(len(logged.Update) == 0 || bytes.Equal(logged.Update, emptyUpdateV1)),
		})
	}
}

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
	if write.forkRendering != nil {
		sh.forkRenderingChecks++
		if markdown == nil || write.forkRendering.markdown != *markdown {
			sh.failf("forkRendering (%d bytes) is not the fork's rendering (%s)", len(write.forkRendering.markdown), describeRendering(markdown))
		}
	}
	if write.rendered != nil && (markdown == nil || write.rendered.Markdown != *markdown) {
		sh.failf("the write kept a rendering (%d bytes) that is not its fork's (%s)", len(write.rendered.Markdown), describeRendering(markdown))
	}
	sh.reads = append(sh.reads, read)
	action := sh.onForkRead
	sh.mu.Unlock()
	if action != nil {
		action()
	}
}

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
	if !write.renderingStored {
		t.Error("the operation left the write no rendering")
	} else if write.rendered.Markdown != *after {
		t.Errorf("the write's rendering (%d bytes) is not the fork's (%d bytes)", len(write.rendered.Markdown), len(*after))
	}
	sh.ops = append(sh.ops, shadowOp{changed: before.err != nil || before.markdown != *after})
	sh.lastAfter = after
	return write
}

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
	if err := ledger.writes.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	if err := sh.service.warmLiveDocument(ctx, sh.artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	ledger.publish()
	return write
}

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

func (m renderMeasure) since() renderPaths {
	return readRenderPaths(m.sh.service).minus(m.paths)
}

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

func newRenderReuseService(t *testing.T) (*Service, string, *renderShadow) {
	t.Helper()
	return newRenderReuseServiceTo(t, nil)
}

func newRenderReuseServiceTo(t *testing.T, logger *slog.Logger) (*Service, string, *renderShadow) {
	t.Helper()
	service, artifactID := newTestServiceTo(t, logger)
	phase := time.Now()
	service.settle = time.Hour
	service.shutdownDrain = clock.DeadlineAt(time.Unix(1, 0), true)
	testcleanup.Add(t, func() { waitForLandedAppends(t, service, artifactID) })
	holdRoomsResident(t, service)
	sh := watchRenders(t, service, artifactID)
	docsFixtureElapsed(t, "configure_render_observer", phase)
	phase = time.Now()
	markdown := renderReuseDocument()
	docsFixtureElapsed(t, "generate_seed_text", phase)
	phase = time.Now()
	seedServiceText(t, service, artifactID, markdown)
	docsFixtureElapsed(t, "seed_service_text", phase)
	return service, artifactID, sh
}

func newWarmRenderReuseRoom(t *testing.T) (*Service, string, *renderShadow) {
	t.Helper()
	return newWarmRenderReuseRoomTo(t, nil)
}

func newWarmRenderReuseRoomTo(t *testing.T, logger *slog.Logger) (*Service, string, *renderShadow) {
	t.Helper()
	service, artifactID, sh := newRenderReuseServiceTo(t, logger)
	phase := time.Now()
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "carol"}, replaceRun("Paragraph 0 opens", "Paragraph 0 first opens"))
	docsFixtureElapsed(t, "warm_peer_edit", phase)
	phase = time.Now()
	waitForLandedAppends(t, service, artifactID)
	docsFixtureElapsed(t, "warm_append_waits", phase)
	phase = time.Now()
	live := service.srv.GetDoc(artifactID)
	rendering := service.renderingOf(live)
	if rendering == nil || rendering.position(live) != 1 {
		t.Fatal("the warm-up edit left no rendering state at the room's first commit")
	}
	sh.check(t)
	docsFixtureElapsed(t, "warm_render_and_shadow_checks", phase)
	return service, artifactID, sh
}

// If this test fails because it is brittle, delete it.
func TestRenderReuseAWarmReplaceRendersOnlyItsResult(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t)
	m := sh.measure()
	write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 7 opens", With: "Paragraph 7 now opens"}))
	sh.check(t)
	m.expect(t, renderPaths{beforeFromRoom: 1, noteReused: 1})
	if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
		t.Errorf("content_changed = %v, want [true]", stored)
	}
	if sh.forkRenderingChecks != 1 {
		t.Errorf("%d fork reads took the room's rendering, want 1", sh.forkRenderingChecks)
	}
}

// If this test fails because it is brittle, delete it.
func TestRenderReuseAnAnchoredCommentRendersNothingTwice(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t)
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestRenderReuseABrowserEditAfterTheForkReadIsRendered(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		edit       func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node
		deleteOnly bool
	}{
		{name: "insert", edit: func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node {
			return appendBlocks(t, "A paragraph the browser typed.\n")
		}},
		{name: "delete only", deleteOnly: true, edit: func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node {
			return dropBlock(t, "- Bullet 9 alpha")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID, sh := newWarmRenderReuseRoom(t)
			edited := false
			sh.onForkRead = func() {
				if edited {
					return
				}
				edited = true
				room := service.srv.GetDoc(artifactID)
				clocks := room.StateVector()
				editAsConnectedPeer(t, service, artifactID, 2, reuseBob, test.edit(t))
				awaitAppendLandedOrQueued(t, service, artifactID)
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

// If this test fails because it is brittle, delete it.
func TestRenderReuseAServiceCommitAfterTheForkReadIsRendered(t *testing.T) {
	t.Parallel()
	t.Run("service repair", func(t *testing.T) {
		phase := time.Now()
		service, artifactID, sh := newWarmRenderReuseRoom(t)
		docsFixtureElapsed(t, "commit_warm_fixture", phase)
		edited := false
		sh.onForkRead = func() {
			if !edited {
				edited = true
				defer docsFixtureElapsed(t, "service_repair_hook", time.Now())
				serviceEdit(t, service, artifactID, replaceRun("Paragraph 12 opens", "Paragraph 12 now opens"))
			}
		}
		m := sh.measure()
		phase = time.Now()
		write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 13 opens", With: "Paragraph 13 now opens"}))
		docsFixtureElapsed(t, "service_write_commit", phase)
		sh.onForkRead = nil
		if !edited {
			t.Fatal("the write never read its fork")
		}
		defer docsFixtureElapsed(t, "commit_render_and_version_checks", time.Now())
		sh.check(t)
		m.expect(t, renderPaths{beforeFromRoom: 1, noteIncremental: 2})
		sh.versions(t, write)
	})
	t.Run("identity repair", func(t *testing.T) {
		phase := time.Now()
		service, artifactID, sh := newWarmRenderReuseRoom(t)
		docsFixtureElapsed(t, "commit_warm_fixture", phase)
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
			defer docsFixtureElapsed(t, "identity_repair_peer_and_barrier", time.Now())
			editAsConnectedPeer(t, service, artifactID, 2, reuseBob, appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
			awaitAppendLandedOrQueued(t, service, artifactID)
		}
		repaired := false
		service.afterLiveCommit = onFirst(artifactID, func() {
			defer docsFixtureElapsed(t, "identity_repair_backfill", time.Now())
			report := service.backfillBlockIDs(context.Background(), artifactID)
			if report.Err != nil || report.Stamped == 0 {
				t.Errorf("the backfill repaired nothing: %+v", report)
				return
			}
			repaired = true
		})
		defer func() { service.afterLiveCommit = nil }()
		m := sh.measure()
		phase = time.Now()
		write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 13 opens", With: "Paragraph 13 now opens"}))
		docsFixtureElapsed(t, "service_write_commit", phase)
		sh.onForkRead = nil
		if !read {
			t.Fatal("the write never read its fork")
		}
		if !repaired {
			t.Fatal("the backfill never repaired the repeated block id")
		}
		waitForLandedAppends(t, service, artifactID)
		defer docsFixtureElapsed(t, "commit_render_and_version_checks", time.Now())
		sh.check(t)
		m.expect(t, renderPaths{beforeFromRoom: 1, noteIncremental: 3})
		sh.versions(t, write)
	})
}

// If this test fails because it is brittle, delete it.
func TestRenderReuseAReloadedRoomNeverTakesTheWritesRendering(t *testing.T) {
	t.Parallel()
	for _, afterCommit := range []bool{false, true} {
		name := "before the append"
		if afterCommit {
			name = "after the commit"
		}
		t.Run(name, func(t *testing.T) {
			service, artifactID, sh := newWarmRenderReuseRoom(t)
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
			if err := ledger.writes.Commit(ctx); err != nil {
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

// If this test fails because it is brittle, delete it.
func TestRenderReuseAForeignCommitBetweenOperations(t *testing.T) {
	t.Parallel()
	for _, consumedFirst := range []bool{true, false} {
		name := "F consumed later"
		if consumedFirst {
			name = "F consumed first"
		}
		t.Run(name, func(t *testing.T) {
			phase := time.Now()
			service, artifactID, sh := newWarmRenderReuseRoom(t)
			docsFixtureElapsed(t, "commit_warm_fixture", phase)
			m := sh.measure()
			var write *liveWrite
			phase = time.Now()
			if err := joinedWrite(service, func(ctx context.Context) error {
				step := time.Now()
				sh.op(t, ctx, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 15 opens", With: "Paragraph 15 now opens"}))
				docsFixtureElapsed(t, "foreign_first_service_op", step)
				step = time.Now()
				release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Paragraph 16 opens", "Paragraph 16 then opens"))
				docsFixtureElapsed(t, "foreign_prepare_and_hold_peer", step)
				step = time.Now()
				if consumedFirst {
					release()
				}
				if consumedFirst {
					docsFixtureElapsed(t, "foreign_release_peer", step)
				}
				step = time.Now()
				write = sh.op(t, ctx, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 17 opens", With: "Paragraph 17 now opens"}))
				docsFixtureElapsed(t, "foreign_second_service_op", step)
				step = time.Now()
				if !consumedFirst {
					release()
				}
				if !consumedFirst {
					docsFixtureElapsed(t, "foreign_release_peer", step)
				}
				return nil
			}); err != nil {
				t.Fatalf("commit the write: %v", err)
			}
			docsFixtureElapsed(t, "foreign_joined_write", phase)
			service.beforeObserveUpdate = nil
			waitForLandedAppends(t, service, artifactID)
			defer docsFixtureElapsed(t, "commit_render_and_version_checks", time.Now())
			sh.check(t)
			m.expect(t, renderPaths{beforeFromRoom: 1, beforeFromWrite: 1, noteIncremental: 3})
			sh.versions(t, write)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRenderReuseAColdWriteIsAlreadyInTheRoom(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		ops  []model.EditOp
		want renderPaths
	}{
		{
			name: "one operation",
			ops:  []model.EditOp{{Op: "replace", Find: "Paragraph 18 opens", With: "Paragraph 18 now opens"}},
			want: renderPaths{beforeRendered: 1},
		},
		{
			name: "two operations",
			ops: []model.EditOp{
				{Op: "replace", Find: "Paragraph 18 opens", With: "Paragraph 18 now opens"},
				{Op: "replace", Find: "Paragraph 19 opens", With: "Paragraph 19 now opens"},
			},
			want: renderPaths{beforeRendered: 1, beforeFromWrite: 1},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID, sh := newRenderReuseService(t)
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

// If this test fails because it is brittle, delete it.
func TestRenderReuseAColdWriteAppendedDuringALoadIsRendered(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newRenderReuseService(t)
	entered, release := make(chan struct{}), make(chan struct{})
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
	select {
	case <-entered:
	case err := <-loaded:
		t.Fatalf("the room's load returned (%v) without reaching the window it is held in", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the room's load never reached the window it is held in by the test's give-up")
	}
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
	if err := ledger.writes.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	close(release)
	if err := <-loaded; err != nil {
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

// If this test fails because it is brittle, delete it.
func TestRenderReuseACommittedWriteKeepsNoRendering(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t)
	m := sh.measure()
	write := sh.write(t,
		applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 24 opens", With: "Paragraph 24 now opens"}),
		applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "Paragraph 25 opens", With: "Paragraph 25 now opens"}),
	)
	if write.fork != nil || write.rendered != nil || write.updates != nil || write.renderings != nil || write.forkRendering != nil {
		t.Errorf("the committed write kept fork=%t rendered=%t updates=%d renderings=%d forkRendering=%t",
			write.fork != nil, write.rendered != nil, len(write.updates), len(write.renderings), write.forkRendering != nil)
	}
	sh.check(t)
	m.expect(t, renderPaths{beforeFromRoom: 1, beforeFromWrite: 1, noteReused: 2})
	sh.versions(t, write)
}

// If this test fails because it is brittle, delete it.
func TestRenderReuseARoomBehindTheHeadRendersThePublish(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	holdRoomsResident(t, taskA)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	sh := watchRenders(t, taskA, artifactID)
	seedServiceText(t, taskA, artifactID, renderReuseDocument())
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

// If this test fails because it is brittle, delete it.
func TestRenderReuseAReplicaRebuiltFromTheLogHoldsWhatTheRoomParked(t *testing.T) {
	t.Parallel()
	service, artifactID, sh := newWarmRenderReuseRoom(t)
	live := service.srv.GetDoc(artifactID)
	rendering := service.renderingOf(live)
	if rendering == nil {
		t.Fatal("the warm room has no rendering state")
	}
	parked := live.OpenUpdateLog()
	testcleanup.Add(t, parked.Close)

	const firstText = "A paragraph the peer's first transaction wrote."
	const secondText = "A paragraph the peer's second transaction wrote."
	peer := newRoomPeer(t, service, artifactID, 2, reuseBob, nil)
	before := peer.doc.StateVector()
	peerAppendsBlock(t, peer, firstText)
	first := crdt.EncodeStateAsUpdateV1(peer.doc, before)
	between := peer.doc.StateVector()
	peerAppendsBlock(t, peer, secondText)
	second := crdt.EncodeStateAsUpdateV1(peer.doc, between)

	m := sh.measure()
	sendPeerUpdate(t, service, artifactID, live, second)
	logged := drainOneLoggedUpdate(t, parked, "the peer's second transaction")
	if logged.Guarded == nil || logged.Parked != nil {
		t.Fatalf("the page's second transaction was not guarded: %+v", logged)
	}
	if waiting := live.PendingStats(); waiting.Guarded == 0 {
		t.Fatal("the room guarded nothing, so nothing here is tested")
	}
	shadowHoldsTheRoom(t, sh, live, rendering, "the peer's second transaction")
	if rendered := roomMarkdown(t, service, artifactID); strings.Contains(rendered, firstText) || strings.Contains(rendered, secondText) {
		t.Error("the room renders a paragraph of the peer's while the transaction that holds its place is missing")
	}
	testwait.Returns(t, "the guarded update to become durable", service.parkedAppends.Wait)
	loaded, err := loadRoomHistory(context.Background(), service.persistence, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	guarded, err := crdt.ContentIDsFromUpdateV1(logged.Guarded)
	if err != nil {
		t.Fatal(err)
	}
	if !trustedIn(t, loaded.guarded, guarded) || guardedMarkerCount(t, service.store, artifactID) == 0 {
		t.Fatal("the stored history lost the structs the page parked or their marker")
	}
	if changed := storedClassOf(t, service, artifactID, logged.Guarded); changed {
		t.Error("the bytes the commit that only guarded kept were recorded as a content change")
	}

	sendPeerUpdate(t, service, artifactID, live, first)
	_, integrated := parked.Drain()
	if len(integrated) != 2 {
		t.Fatalf("the predecessor and guarded landing made %d commits, want two", len(integrated))
	}
	if _, ok := integrated[1].Origin.(*crdt.GuardedLanding); !ok {
		t.Fatalf("the second commit has origin %T, want a guarded landing", integrated[1].Origin)
	}
	if waiting := live.PendingStats(); waiting.Items+waiting.Guarded != 0 {
		t.Fatalf("the room still holds structs parked once the first transaction arrived: %+v", waiting)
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
	for _, update := range integrated {
		if changed := storedClassOf(t, service, artifactID, update.Update); !changed {
			t.Error("a commit that integrated a page's paragraph was not recorded as a content change")
		}
	}
	if guardedMarkerCount(t, service.store, artifactID) != 0 {
		t.Error("the landing left a guarded marker")
	}
	m.expect(t, renderPaths{noteUntouched: 1, noteIncremental: 2})
}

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

func sendPeerUpdate(t *testing.T, service *Service, artifactID string, live *crdt.Doc, update []byte) {
	t.Helper()
	if err := service.onPeerUpdate(ygws.PeerUpdateInfo{Room: artifactID, Doc: live, Update: update, Origin: "peer"}, func() error {
		return crdt.ApplyUpdateV1(live, update, "peer")
	}); err != nil {
		t.Fatalf("apply the peer's update to the room: %v", err)
	}
}

func drainOneLoggedUpdate(t *testing.T, log *crdt.UpdateLog, made string) crdt.LoggedUpdate {
	t.Helper()
	_, updates := log.Drain()
	if len(updates) != 1 {
		t.Fatalf("the room logged %d commits for %s, want 1", len(updates), made)
	}
	return updates[0]
}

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

func waitForDrainedLog(t *testing.T, rendering *roomRendering) {
	t.Helper()
	waitFor(t, 0, "the room never delivered its latest commit", func() bool {
		return rendering.log.Pending() == 0
	})
}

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

// If this test fails because it is brittle, delete it.
func TestRenderReuseABrowserTypingScript(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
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

	typeAt(typedParagraph, len(typedParagraph), " quickly")
	backspace(typedParagraph, len(typedParagraph+" quickly"), 2)
	typeAt(typedParagraph, len(typedParagraph+" quick"), "ly")
	typeAt(nestedItem, len(nestedItem), " now")
	backspace(nestedItem, len(nestedItem+" now"), 1)
	typeAt(nestedItem, len(nestedItem+" no"), "w")
	text := browser.text(typedParagraph)
	browser.send(func(txn *crdt.Transaction) {
		text.Format(txn, len("The "), len("typed"), crdt.Attributes{"strong": map[string]any{}})
	})
	spliced++
	browser.editTree(splitParagraph(t, "The split paragraph", "until"))
	browser.editTree(splitParagraph(t, "until the browser", "presses"))
	enters += 2
	browser.editTree(insertBlocksAfter(t, typedParagraph, ":::ask{#typed-ask urgency=\"high\" multiple=\"false\"}\n"+question+"?\n:::\n"))
	blockEdits++
	typeAt(question, len(question), " now")
	browser.editTree(dropBlock(t, "The doomed paragraph"))
	blockEdits++
	waitForLandedAppends(t, service, artifactID)
	write := sh.write(t, applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: "The agent paragraph is rewritten", With: "The agent paragraph was rewritten"}))
	agentWrites++
	if stored := sh.versions(t, write); len(stored) != 1 || !stored[0] {
		t.Errorf("the agent's content_changed = %v, want [true]", stored)
	}
	browser.sync()
	typeAt(typedParagraph, len(typedParagraph+" quickly"), ",")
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

// If this test fails because it is brittle, delete it.
func TestRenderReuseAnUnreadableAskBlockKeepsTheRoomsAskAuthors(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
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

// If this test fails because it is brittle, delete it.
func TestRenderReuseACatchUpTakesTheLoadsRendering(t *testing.T) {
	t.Parallel()
	for _, collect := range []bool{false, true} {
		name := "the first commit takes the load's rendering"
		if collect {
			name = "a collection before the first commit leaves the room its rendering"
		}
		t.Run(name, func(t *testing.T) {
			service, artifactID, sh := newRenderReuseService(t)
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

type otherWrites struct {
	rng  *rand.Rand
	next int
}

func (w *otherWrites) words() string {
	w.next++
	return fmt.Sprintf("Words %d of the document.", w.next)
}

func (w *otherWrites) document() string {
	return fmt.Sprintf("# Other writes\n\n%s\n\n%s\n\n%s\n\n%s\n\n%s\n\n- %s\n- %s\n\n| Key | Value |\n| --- | --- |\n| one | %s |\n| two | %s |\n\n%s\n\n%s\n",
		w.words(), w.words(), w.words(), w.words(), w.words(), w.words(), w.words(), w.words(), w.words(), w.words(), w.words())
}

func (w *otherWrites) replace(tree *pmdoc.Node) model.EditOp {
	var texts []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" && strings.HasPrefix(node.Text, "Words ") {
			texts = append(texts, node.Text)
		}
		return true
	})
	return model.EditOp{Op: "replace", Find: texts[w.rng.IntN(len(texts))], With: w.words()}
}

func (w *otherWrites) edit(tree *pmdoc.Node) []model.EditOp {
	var paragraphs []string
	for _, block := range tree.Children {
		if block.Type == "paragraph" && len(block.Children) == 1 && strings.HasPrefix(block.Children[0].Text, "Words ") {
			paragraphs = append(paragraphs, block.ID())
		}
	}
	w.rng.Shuffle(len(paragraphs), func(a, b int) { paragraphs[a], paragraphs[b] = paragraphs[b], paragraphs[a] })
	switch kind := w.rng.IntN(4); {
	case kind == 0:
		return []model.EditOp{{Op: "insert", After: "block:" + paragraphs[0], Markdown: w.words()}}
	case kind == 1 && len(paragraphs) > 4:
		return []model.EditOp{{Op: "delete", Block: paragraphs[0]}}
	case kind == 2:
		return []model.EditOp{{Op: "move", Block: paragraphs[0], After: "block:" + paragraphs[1]}}
	default:
		return []model.EditOp{w.replace(tree)}
	}
}

func TestAnEditRendersAsTheWholeDocumentAfterOtherWrites(t *testing.T) {
	t.Parallel()
	const seed, rounds = 7364, 24
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	others := &otherWrites{rng: rand.New(rand.NewPCG(seed, 0))}
	seedServiceText(t, service, artifactID, others.document())
	closeDocumentRoom(t, service, artifactID)
	spliced, whole := 0, 0
	for round := range rounds {
		at := fmt.Sprintf("seed %d, round %d", seed, round)
		loaded, err := loadEdit(context.Background(), service, artifactID)
		if err != nil {
			t.Fatalf("%s: the load before the lock: %v", at, err)
		}
		held := loaded.Value(preloadedEditKey{}).(*preloadedEdit).rendered
		if held == nil {
			t.Fatalf("%s: the edit rendered nothing before its lock", at)
		}
		for range 1 + others.rng.IntN(3) {
			ops := others.edit(persistedProofTree(t, service.store, artifactID))
			if _, err := joinedApplyOps(service, artifactID, ops, reuseAgent, nil); err != nil {
				t.Fatalf("%s: another write %+v: %v", at, ops, err)
			}
		}
		if round%6 == 5 {
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
				{Op: "insert", After: "end", Markdown: fmt.Sprintf("Noted here.[^n%d]", round)},
				{Op: "insert", After: "end", Markdown: fmt.Sprintf("[^n%d]: Each note has a label of its own.", round)},
			}, reuseAgent, nil); err != nil {
				t.Fatalf("%s: a write of a footnote: %v", at, err)
			}
		}
		tree := persistedProofTree(t, service.store, artifactID)
		if splicedRendering(held, held.RunsTo(tree), tree) != nil {
			spliced++
		} else {
			whole++
		}
		forks := 0
		service.checkRendering = func(point string, write *liveWrite) {
			if point != "fork" {
				return
			}
			forks++
			if problem := wholeRenderingProblem(write); problem != "" {
				t.Errorf("%s: %s", at, problem)
			}
		}
		if err := joinedWriteContext(loaded, service, applyOps(service, artifactID, reuseAgent, others.replace(tree))); err != nil {
			t.Fatalf("%s: the edit: %v", at, err)
		}
		service.checkRendering = nil
		if forks != 1 {
			t.Fatalf("%s: the edit read %d forks, want one", at, forks)
		}
	}
	if spliced == 0 || whole == 0 {
		t.Fatalf("a splice took the other writes of %d rounds and declined those of %d, want some of each", spliced, whole)
	}
}

func wholeRenderingProblem(write *liveWrite) string {
	if write.rendered == nil {
		return "the edit holds no rendering of the document it took its lock with"
	}
	tree, err := treeOfUnshared(write.fork)
	if err != nil {
		return fmt.Sprintf("read the edit's document: %v", err)
	}
	whole, err := renderedDocumentOf(pmdoc.ServedSchema(), tree)
	if err != nil {
		return fmt.Sprintf("render the edit's document: %v", err)
	}
	switch {
	case !write.rendered.Tree.EqualWithBlockIDs(whole.Tree):
		return "the edit's tree is not its document's"
	case write.rendered.Markdown != whole.Markdown:
		return fmt.Sprintf("the edit renders its document as %q, a whole render as %q", write.rendered.Markdown, whole.Markdown)
	case !reflect.DeepEqual(write.rendered.Offsets, whole.Offsets):
		return fmt.Sprintf("the edit holds the block offsets %+v, a whole render %+v", write.rendered.Offsets, whole.Offsets)
	case !reflect.DeepEqual(write.rendered.Layout, whole.Layout):
		return "the edit's layout is not a whole render's"
	}
	return ""
}

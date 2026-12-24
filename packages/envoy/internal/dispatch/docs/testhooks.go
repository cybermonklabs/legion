//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var blockReadBacksCounted atomic.Pointer[atomic.Int64]

func countBlockReadBack() {
	if count := blockReadBacksCounted.Load(); count != nil {
		count.Add(1)
	}
}

// InjectSchemaInvalidForTest writes the malformed element a crafted client can persist. It is
// mounted only through Dispatch's test-hook route.
func (s *Service) InjectSchemaInvalidForTest(ctx context.Context, artifactID string) error {
	return s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(transaction *crdt.Transaction) {
			fragment.InsertElement(transaction, 0, crdt.NewYXmlElement("callout"))
		})
	})
}

// UnknownElementForTest is the type name of the element InjectUnknownElementForTest writes. No
// build's manifest names it.
const UnknownElementForTest = "test_newer_block"

// InjectUnknownElementForTest appends to artifactID's live document an element whose type name
// this build does not know (UnknownElementForTest), holding one paragraph. Two builds serve one
// database during a release, and a newer build writes such an element where it creates an element
// this build lacks. The element is well formed, so the document is newer content
// (ErrDocNewerContent), not a tree outside the schema.
func (s *Service) InjectUnknownElementForTest(ctx context.Context, artifactID string) error {
	return s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(transaction *crdt.Transaction) {
			element := crdt.NewYXmlElement(UnknownElementForTest)
			fragment.InsertElement(transaction, len(fragment.Children()), element)
			paragraph := crdt.NewYXmlElement("paragraph")
			element.InsertElement(transaction, 0, paragraph)
			text := crdt.NewYXmlText()
			paragraph.InsertText(transaction, 0, text)
			text.Insert(transaction, 0, "Written by a newer build.", nil)
		})
	})
}

// InjectEmptiedTaskForTest appends to artifactID's live document, with no editor, a task list
// whose one item's first paragraph is empty and holds a list after it, a task `B` under it: the
// item Tab, Backspace over a task's words or a paste leaves in the browser editor, written as a
// document already stored holds it. Each block it writes carries an id, so a browser that opens
// the document stamps none and writes nothing. It is mounted only through Dispatch's test-hook
// route.
func (s *Service) InjectEmptiedTaskForTest(ctx context.Context, artifactID string) error {
	item := pmdoc.Attrs{Core: pmdoc.ListItemAttrs{Checked: pmdoc.Some(false), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(false)}}
	tight := pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}}
	list := &pmdoc.Node{Type: "bullet_list", Attrs: tight, Children: []*pmdoc.Node{{
		Type:  "list_item",
		Attrs: item,
		Children: []*pmdoc.Node{
			{Type: "paragraph"},
			{Type: "bullet_list", Attrs: tight, Children: []*pmdoc.Node{{
				Type:     "list_item",
				Attrs:    item,
				Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "B"}}}},
			}}},
		},
	}}}
	pmdoc.EnsureBlockIDs(list)
	var writeErr error
	err := s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(transaction *crdt.Transaction) {
			tree, err := pmdoc.ReadInTransaction(transaction, fragment)
			if err != nil {
				writeErr = err
				return
			}
			tree.Children = append(tree.Children, list)
			writeErr = pmdoc.Update(transaction, fragment, tree)
		})
	})
	return errors.Join(err, writeErr)
}

var (
	// ErrSeedTreeRefused refuses the Yjs state SeedStoredVersionForTest is given for a document's
	// tree: bytes that do not decode, an update that depends on state it does not carry, or a tree
	// the Proof schema refuses or this build may not create.
	ErrSeedTreeRefused = errors.New("the seeded tree is refused")
	// ErrSeedTreeOverContent refuses a tree SeedStoredVersionForTest would write into a document
	// whose live tree is not empty.
	ErrSeedTreeOverContent = errors.New("the document's live tree is not empty: a tree is seeded only into a document that holds nothing")
	// ErrSeedMarkdownUncounted refuses a counted seed with no tree whose markdown renders no tree
	// (pmdoc.ParseRendering), so it has no tree to count: a form the Proof schema refuses, or
	// markdown nested past the reader's bounds.
	ErrSeedMarkdownUncounted = errors.New("the seeded markdown's task items cannot be counted")
	// ErrSeedTaskProgress refuses a SeedTaskProgress SeedStoredVersionForTest does not know.
	ErrSeedTaskProgress = errors.New(`the seed's task progress is neither "counted" nor "uncounted"`)
)

// SeedTaskProgress is what SeedStoredVersionForTest does with the task count of the issue whose
// primary document the seeded version is of.
type SeedTaskProgress string

const (
	// SeedCounted records this build's count and stamp in the version's transaction, the mode
	// of the form fixtures.
	SeedCounted SeedTaskProgress = "counted"
	// SeedUncounted counts nothing: it clears the issue's three count columns together, as the
	// migration that added them left every row, and leaves the stamp as it stood, absent or naming
	// the version an earlier count read (clearSeededTaskProgress). The issue is then drift
	// (TaskProgressDrift) to this build and to every earlier one, whose reconciliation counts it by
	// its own rule: the fixture of a row in which a process of an earlier build writes the count.
	SeedUncounted SeedTaskProgress = "uncounted"
)

const clearSeededTaskProgress = `
	update issues set tasks_done = null, tasks_total = null, tasks_version = null
	where key = (select issue_key from artifacts where id = $1 and is_primary)`

// SeedStoredVersionForTest appends to artifactID's history one version whose stored markdown is
// markdown byte for byte, with no event, as the offline seed (cmd/dispatch-seed) writes a
// document's versions, and does with the issue's task count what progress says, in the same
// transaction. No parse a write makes rewrites markdown, so a test stores the spelling a fixture
// holds - a CRLF line end, a form the read-back refuses, a control no writer of this build
// stores - and every route that reads a version reads it as stored. It is mounted only through
// Dispatch's test-hook route, and it is fixture provenance: a version it wrote says nothing of
// what a writer accepts.
//
// Under SeedCounted the count is of the tree the version is seeded from, as every writer of a
// version counts the tree it wrote: the supplied tree, else the rendering of markdown, the tree
// every read of the version renders (pmdoc.ParseRendering). Markdown with no tree that renders
// none (pmdoc.ErrSchema) is refused before anything is written, with ErrSeedMarkdownUncounted.
// Under SeedUncounted the issue's count is cleared (clearSeededTaskProgress) and its stamp is
// left as it stood, so the version stands uncounted until reconciliation. Other modes return
// ErrSeedTaskProgress.
//
// The version carries no render stamp (RenderStamp), so a read of the document's text renders
// its tree, and it records the head of the stored history it is written at: a settlement owed
// for updates stored before it finds no content past it and versions none of them over it. It
// declares the schema version of the tree markdown parses to (pmdoc.DocumentSince), as every
// writer's version does, or, where markdown does not parse, this build's own
// (pmdoc.SchemaVersion). Either declaration admits the version, so the seed is never refused for
// its content.
//
// tree, where it is not empty, is the whole state of a document a browser wrote, as one Yjs V1
// update (the corpus's yjs_update_v1_b64), and its tree is written into the document's live tree
// first, through the room, as InjectEmptiedTaskForTest writes its tree. The update is decoded on a
// document of its own and read there whole and inside the Proof schema before anything is written
// (seedTree), or refused, ErrSeedTreeRefused. It is written only into a live tree that holds
// nothing - no block, or the one empty paragraph a document with no content holds
// (pmdoc.EmptyDocument) - and ErrSeedTreeOverContent refuses any other rather than merging the
// two; a closed issue's document, whose room stores no write, is ErrIssueClosed. A refusal stores
// nothing.
//
// The owner's lock (lockArtifactOwner) is taken first and held from before the tree is written
// until the version commits, so the settlement the room's append of the tree leaves owed, which
// takes that lock, runs after the version and writes none. The document's lock
// (lockDocumentRoom), which the room's append takes too, comes once the room has stored the tree,
// and the head is read under it.
func (s *Service) SeedStoredVersionForTest(ctx context.Context, artifactID, markdown string, tree []byte, progress SeedTaskProgress) (model.Version, error) {
	if progress != SeedCounted && progress != SeedUncounted {
		return model.Version{}, fmt.Errorf("%w: %q", ErrSeedTaskProgress, progress)
	}
	var seed pmdoc.ValidDocument
	if len(tree) > 0 {
		var err error
		if seed, err = seedTree(tree); err != nil {
			return model.Version{}, err
		}
	}
	var counted pmdoc.TaskProgress
	if progress == SeedCounted {
		if node := seed.Node(); node != nil {
			counted = pmdoc.CountTasks(node)
		} else {
			rendered, err := pmdoc.ParseRendering(markdown)
			if err != nil {
				return model.Version{}, uncountedSeed(err)
			}
			counted = pmdoc.CountTasks(rendered)
		}
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return model.Version{}, fmt.Errorf("begin the seeded version: %w", err)
	}
	defer tx.Rollback(ctx)
	_, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return model.Version{}, err
	}
	if len(tree) > 0 {
		if !open {
			return model.Version{}, ErrIssueClosed
		}
		if err := s.seedLiveTree(ctx, artifactID, seed); err != nil {
			return model.Version{}, err
		}
	}
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return model.Version{}, err
	}
	schemaVersion := pmdoc.SchemaVersion()
	if parsed, err := pmdoc.ParseRendering(markdown); err == nil {
		schemaVersion = pmdoc.DocumentSince(parsed)
	}
	version, err := queueVersionInsert(ctx, tx, artifactID, markdown, []model.Actor{}, false, nil, nil, RenderStamp{}, schemaVersion)
	if err != nil {
		return model.Version{}, err
	}
	switch progress {
	case SeedCounted:
		if err := recordTaskProgress(ctx, tx, artifactID, counted); err != nil {
			return model.Version{}, err
		}
	case SeedUncounted:
		if err := writeExec(ctx, tx, "clear the seeded issue's task progress", clearSeededTaskProgress, artifactID); err != nil {
			return model.Version{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Version{}, fmt.Errorf("commit the seeded version: %w", err)
	}
	return version, nil
}

func uncountedSeed(err error) error {
	if errors.Is(err, pmdoc.ErrSchema) {
		return fmt.Errorf("%w: %w", ErrSeedMarkdownUncounted, err)
	}
	return err
}

func seedTree(update []byte) (pmdoc.ValidDocument, error) {
	doc := newDocumentCopy()
	if err := decodeStoredState(doc, update); err != nil {
		return pmdoc.ValidDocument{}, fmt.Errorf("%w: the Yjs update does not decode: %w", ErrSeedTreeRefused, err)
	}
	if parked := doc.PendingStats(); parked.Items > 0 || parked.DeleteRanges > 0 {
		return pmdoc.ValidDocument{}, fmt.Errorf("%w: the Yjs update depends on state it does not carry (%d structs and %d delete ranges wait on it); send the document's whole state, as Y.encodeStateAsUpdate writes it",
			ErrSeedTreeRefused, parked.Items, parked.DeleteRanges)
	}
	tree, err := pmdoc.ReadUnshared(doc.GetXmlFragment(fragmentName))
	if err != nil {
		return pmdoc.ValidDocument{}, fmt.Errorf("%w: the Yjs update's tree is outside the schema: %w", ErrSeedTreeRefused, err)
	}
	return tree, nil
}

func (s *Service) seedLiveTree(ctx context.Context, artifactID string, tree pmdoc.ValidDocument) error {
	var writeErr error
	err := s.srv.Apply(withOwnerVerified(ctx), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(transaction *crdt.Transaction) {
			var held *pmdoc.Node
			if len(fragment.Children()) > 0 {
				live, err := pmdoc.ReadInTransaction(transaction, fragment)
				if err != nil {
					writeErr = fmt.Errorf("%w; it does not read: %w", ErrSeedTreeOverContent, err)
					return
				}
				if !pmdoc.EmptyDocument(live) {
					writeErr = ErrSeedTreeOverContent
					return
				}
				held = live
			}
			if err := pmdoc.UpdateDocument(transaction, fragment, tree, held); err != nil {
				writeErr = fmt.Errorf("%w: %w", ErrSeedTreeRefused, err)
			}
		})
	})
	if writeErr != nil {
		return writeErr
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return err
	}
	if err := s.waitForPendingUpdates(ctx, artifactID); err != nil {
		return err
	}
	if err := s.waitForDurableAppends(ctx, artifactID); err != nil {
		return err
	}
	return s.roomFailure(artifactID)
}

// SettlementApplicationName is the application_name a settlement's transaction shows in
// pg_stat_activity while it runs, where the test hooks are on (Deps.TestHooks); the connection's own
// name comes back when the transaction ends.
const SettlementApplicationName = "dispatch-settlement"

// IdleForTest waits until the service runs no document work a caller could measure a request
// beside: no resident room's record counts an update its persistence has not taken or an append
// that has not landed, no forced eviction is in flight, and no settlement runs or is armed to run
// before ctx ends. For the first two it waits on the service's own signals: the evictions' group
// (waitEvictions) and each such room's idle signal (waitForPendingUpdates, waitForDurableAppends),
// and it looks the rooms over again after each wait, since an eviction or an append can leave work
// behind it. Nothing signals a settlement's end - settles counts the armed timers too, and a
// service whose settle delay outlasts its test keeps one armed throughout - so IdleForTest does
// not wait for a settlement: it answers an error naming the document one runs on
// (roomState.settling) or is armed for (isSettleTimerArmed, which holds for a fired timer until
// its settlement has returned), and a caller that waits at a pace of its own asks again, as
// package api's awaitQuietDatabase does. An armed timer counts only while it is due before ctx's
// deadline (settlesBeforeForTest): one due past that deadline is no work a test meets. Under a
// -timeout over an hour, one armed an hour out can be due before that deadline, so a test whose
// settlement must stay out of the wait arms it a day out (package api's pastTheRun), past every
// -timeout this repository gives.
// It answers ctx's error if ctx ends first.
func (s *Service) IdleForTest(ctx context.Context) error {
	for {
		s.waitEvictions(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		busy, settling, armed, left := s.roomWorkForTest(ctx)
		switch {
		case settling != "":
			return fmt.Errorf("a settlement of document %s is running", settling)
		case armed != "":
			return fmt.Errorf("a settlement of document %s is armed to run in %s", armed, left.Round(time.Millisecond))
		case len(busy) == 0:
			return nil
		}
		for _, room := range busy {
			if err := s.waitForPendingUpdates(ctx, room); err != nil {
				return err
			}
			if err := s.waitForDurableAppends(ctx, room); err != nil {
				return err
			}
		}
	}
}

func (s *Service) roomWorkForTest(ctx context.Context) (busy []string, settling, armed string, left time.Duration) {
	var rooms []string
	s.rooms.Range(func(key, _ any) bool {
		rooms = append(rooms, key.(string))
		return true
	})
	for _, room := range rooms {
		state := s.lockExistingState(room)
		if state == nil {
			continue
		}
		if state.settling > 0 && settling == "" {
			settling = room
		}
		if armed == "" && s.isSettleTimerArmed(state.settle) {
			if remaining := state.settleDue.at.Sub(s.clock.Now()); settlesBeforeForTest(ctx, remaining) {
				armed, left = room, remaining
			}
		}
		if state.pendingLocked() || state.appendingLocked() {
			busy = append(busy, room)
		}
		s.unlockState(room, state)
	}
	return busy, settling, armed, left
}

const noDeadlineWindowForTest = 10 * time.Minute

func settlesBeforeForTest(ctx context.Context, left time.Duration) bool {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return left < noDeadlineWindowForTest
	}
	return time.Now().Add(left).Before(deadline)
}

// AppendStoredChangeForTest appends to artifactID's stored history the update change makes to
// its stored document: the update a crafted document websocket client can send, written below
// pmdoc.Update's validation while no room holds the document.
func AppendStoredChangeForTest(ctx context.Context, database *store.Store, artifactID string, change func(*crdt.Transaction, *crdt.YXmlFragment) error) error {
	versioned := NewPgVersioned(database)
	loaded, err := versioned.Load(ctx, artifactID)
	if err != nil {
		return fmt.Errorf("load document before crafted update: %w", err)
	}
	doc := crdt.New()
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		return fmt.Errorf("decode document before crafted update: %w", err)
	}
	before := doc.StateVector()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(transaction *crdt.Transaction) error { return change(transaction, fragment) }); err != nil {
		return err
	}
	if _, err := versioned.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, before)); err != nil {
		return fmt.Errorf("append crafted update: %w", err)
	}
	return nil
}

// StoredTreeForTest is artifactID's document tree as its stored history holds it now: the state a
// room loads, which every update a settlement wrote into the live document is part of once it
// commits. Tests in package api read a settlement's repairs of the live tree through it.
func StoredTreeForTest(ctx context.Context, database *store.Store, artifactID string) (*pmdoc.Node, error) {
	loaded, err := NewPgVersioned(database).Load(ctx, artifactID)
	if err != nil {
		return nil, fmt.Errorf("load the stored document: %w", err)
	}
	doc := crdt.New()
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		return nil, fmt.Errorf("decode the stored document: %w", err)
	}
	return pmdoc.Read(doc.GetXmlFragment(fragmentName))
}

// DocumentReadWeightForTest is the cache weight of markdown parsed as a document read. The
// memory-process test uses it to choose enough distinct documents to cross ColdReadBudgetDefault
// without duplicating the cache's accounting.
func DocumentReadWeightForTest(markdown string) (int64, error) {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return 0, err
	}
	valid, err := pmdoc.ValidateDocument(tree, "BlockPathsAndTableRows")
	if err != nil {
		return 0, err
	}
	read, err := buildDocumentRead("", DocumentStamp{}, valid)
	if err != nil {
		return 0, err
	}
	return read.weight, nil
}

// ResidentReadBuildsForTest counts the room-generation builds started by resident reads,
// including builds that reuse a rendering or refuse the tree.
func (s *Service) ResidentReadBuildsForTest() int64 {
	return int64(s.renderPaths.residentReadBuilds.Load())
}

func (s *Service) BlockPathWalksForTest() int64 {
	return int64(s.renderPaths.blockPathWalks.Load())
}

// OnCommitNoteForTest sets the hook every room's commit note runs once the note is complete,
// still under the document's write lock, with the note's JSON (commitNote.MarshalJSON). While a
// hook is set every note of every room is also recorded for CommitNotesForTest, a room's list
// starting at its load. It is set before the room loads; nil clears it.
func (s *Service) OnCommitNoteForTest(hook func(room string, note []byte)) {
	if hook == nil {
		s.commitHooks.afterCommitNote.Store(nil)
		return
	}
	s.commitHooks.afterCommitNote.Store(&hook)
}

// CommitNotesForTest is the JSON array of the notes recorded for artifactID's resident room
// since its load, in commit order, read inside one read of the room's document: those its commit
// note made while OnCommitNoteForTest had a hook. It is [] where none is recorded or no room is
// resident.
func (s *Service) CommitNotesForTest(artifactID string) []byte {
	var notes [][]byte
	if live, rendering, err := s.residentRendering(context.Background(), artifactID); err == nil && rendering != nil {
		live.View(func(*crdt.ApplyView) { notes = slices.Clone(rendering.notes.raw) })
	}
	return append(append([]byte{'['}, bytes.Join(notes, []byte{','})...), ']')
}

// CommitPositionForTest is the commit position of artifactID's resident room (roomRendering.seq),
// read inside one read of the room's document, or an error where no room is resident.
func (s *Service) CommitPositionForTest(artifactID string) (uint64, error) {
	live, rendering, err := s.residentRendering(context.Background(), artifactID)
	if err != nil {
		return 0, err
	}
	if live == nil {
		return 0, fmt.Errorf("%s: no room is resident", artifactID)
	}
	if rendering == nil {
		return 0, fmt.Errorf("%s: the resident room keeps no rendering state", artifactID)
	}
	return rendering.position(live), nil
}

// OnClassQueuedForTest sets the hook queueUpdateClass runs, under the room state's lock, with the
// class it queues: its room instance's *roomCursor, its commit position, whether it changed the
// content and whether it was queued stored. nil clears it.
func (s *Service) OnClassQueuedForTest(hook func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool)) {
	if hook == nil {
		s.commitHooks.afterClassQueued.Store(nil)
		return
	}
	s.commitHooks.afterClassQueued.Store(&hook)
}

// OnForkPointPositionForTest sets the hook forkPoint runs inside the live-document read, after it
// has read the commit position and before it copies the document. nil clears it.
func (s *Service) OnForkPointPositionForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.afterForkPointPosition.Store(nil)
		return
	}
	s.commitHooks.afterForkPointPosition.Store(&hook)
}

// ResidentEntryHoldsTreeForTest reports whether artifactID's resident room's cached read entry
// keeps a document tree, and whether that entry records holdsAsk.
func (s *Service) ResidentEntryHoldsTreeForTest(artifactID string) (holdsTree, holdsAsk bool) {
	_, rendering, err := s.residentRendering(context.Background(), artifactID)
	if err != nil || rendering == nil {
		return false, false
	}
	rendering.resident.mu.Lock()
	entry := rendering.resident.entry
	rendering.resident.mu.Unlock()
	if entry == nil {
		return false, false
	}
	return entry.tree != nil, entry.holdsAsk
}

// RoomLogHoldsBaseForTest runs artifactID's resident room's own drain of its update log under
// deliver and answers whether that drain handed over a base.
func (s *Service) RoomLogHoldsBaseForTest(artifactID string) (bool, error) {
	live, rendering, err := s.residentRendering(context.Background(), artifactID)
	if err != nil {
		return false, err
	}
	if live == nil {
		return false, fmt.Errorf("%s: no room is resident", artifactID)
	}
	if rendering == nil {
		return false, fmt.Errorf("%s: the resident room keeps no rendering state", artifactID)
	}
	hasBase, outcome, _ := rendering.drain(math.MaxUint64)
	s.armDrainedSettle(artifactID, outcome)
	return hasBase, nil
}

var documentRenders atomic.Pointer[renderRecord]

type renderRecord struct {
	mu       sync.Mutex
	markdown []string
}

func (r *renderRecord) record(markdown string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.markdown = append(r.markdown, markdown)
}

func (r *renderRecord) rendered() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.markdown)
}

func countDocumentRender(markdown string) {
	if record := documentRenders.Load(); record != nil {
		record.record(markdown)
	}
}

// RoomCapsForTest is the service's room and connection caps (reserveRoom, reserveConnection).
// cmd/dispatch's settings test reads it to see DISPATCH_MAX_LIVE_ROOMS and
// DISPATCH_MAX_DOC_CONNECTIONS reach the service through Deps.
func (s *Service) RoomCapsForTest() (rooms, connections int) {
	return s.roomCap, s.connectionCap
}

type roomSettleDue struct{ at time.Time }

func (d *roomSettleDue) arm(c clock.Clock, delay time.Duration) { d.at = c.Now().Add(delay) }

type settleSeams struct {
	afterSettleLock         func(room string)
	beforeSettleStart       func(room string)
	afterSettleVersionWrite func(room string) error
}

func (seams *settleSeams) afterLock(room string) {
	if seams.afterSettleLock != nil {
		seams.afterSettleLock(room)
	}
}

func (seams *settleSeams) beforeStart(room string) {
	if seams.beforeSettleStart != nil {
		seams.beforeSettleStart(room)
	}
}

func (seams *settleSeams) afterVersionWrite(room string) error {
	if seams.afterSettleVersionWrite != nil {
		return seams.afterSettleVersionWrite(room)
	}
	return nil
}

func (h *testHooks) nameSettlement(ctx context.Context, tx pgx.Tx) error {
	if h == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, SettlementApplicationName)
	return err
}

var (
	// ErrSocketPausePoint refuses a pause at a point a document socket's token step has no seam for.
	ErrSocketPausePoint = errors.New("unknown socket pause point")
	// ErrSocketPauseArmed refuses a pause armed for a document and point already armed.
	ErrSocketPauseArmed = errors.New("a socket pause is already armed for this document and point")
	// ErrSocketPauseNotArmed refuses a wait for, or a release of, a pause nobody armed.
	ErrSocketPauseNotArmed = errors.New("no socket pause is armed for this document and point")
)

// SocketPausePoint names where the token step of a document socket (authorizeSchemaVersion) parks
// for a test, so the test can commit a delete between the socket's admission and its token's
// answer.
type SocketPausePoint string

const (
	// SocketPauseBeforeToken parks the token step before it reads the document's count of deletes
	// again.
	SocketPauseBeforeToken SocketPausePoint = "before-token"
	// SocketPauseAfterTokenRead parks the token step once it has read that count, before it
	// judges it.
	SocketPauseAfterTokenRead SocketPausePoint = "after-token-read"
)

type socketPauseKey struct {
	artifactID string
	point      SocketPausePoint
}

// ArmSocketPause makes the next token step of a socket of artifactID to reach point park there
// until ReleaseSocketPause. AwaitSocketParked says when it has.
func (s *Service) ArmSocketPause(artifactID string, point SocketPausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	if point != SocketPauseBeforeToken && point != SocketPauseAfterTokenRead {
		return ErrSocketPausePoint
	}
	return armPause(h, h.socketPauses, socketPauseKey{artifactID: artifactID, point: point}, ErrSocketPauseArmed)
}

// AwaitSocketParked waits until a token step has parked at the pause armed for artifactID and
// point, or ctx ends.
func (s *Service) AwaitSocketParked(ctx context.Context, artifactID string, point SocketPausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	return awaitPause(ctx, h, h.socketPauses, socketPauseKey{artifactID: artifactID, point: point}, ErrSocketPauseNotArmed)
}

// ReleaseSocketPause disarms the pause armed for artifactID and point and lets the token step
// parked there, if one is, go on. It reports whether a token step had parked.
func (s *Service) ReleaseSocketPause(artifactID string, point SocketPausePoint) (bool, error) {
	h := s.hooks
	if h == nil {
		return false, ErrTestHooksOff
	}
	return releasePause(h, h.socketPauses, socketPauseKey{artifactID: artifactID, point: point}, ErrSocketPauseNotArmed)
}

func (s *Service) socketPause(ctx context.Context, room string, point SocketPausePoint) {
	h := s.hooks
	if h == nil {
		return
	}
	pause := takePause(h, h.socketPauses, socketPauseKey{artifactID: room, point: point})
	if pause == nil {
		return
	}
	s.log().Info("dispatch: test hook parked a document socket's token step", "room", room, "point", string(point))
	pause.hold(ctx)
	s.log().Info("dispatch: test hook let a document socket's token step go on", "room", room, "point", string(point),
		"socket_ended", ctx.Err() != nil)
}

func (s *Service) pauseBeforeToken(ctx context.Context, room string) {
	s.socketPause(ctx, room, SocketPauseBeforeToken)
}

func (s *Service) pauseAfterTokenRead(ctx context.Context, room string) {
	s.socketPause(ctx, room, SocketPauseAfterTokenRead)
}

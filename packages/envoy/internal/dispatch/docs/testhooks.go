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

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var blockReadBacksCounted atomic.Pointer[atomic.Int64]

func countBlockReadBack() {
	if count := blockReadBacksCounted.Load(); count != nil {
		count.Add(1)
	}
}

func (s *Service) InjectSchemaInvalidForTest(ctx context.Context, artifactID string) error {
	return s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(transaction *crdt.Transaction) {
			fragment.InsertElement(transaction, 0, crdt.NewYXmlElement("callout"))
		})
	})
}

const UnknownElementForTest = "test_newer_block"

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

func (s *Service) AfterSettleLockForTest(hook func(room string)) {
	s.afterSettleLock = hook
}

const SettlementApplicationName = "dispatch-settlement"

func (s *Service) AfterSettleVersionWriteForTest(hook func(room string) error) {
	s.afterSettleVersionWrite = hook
}

func (s *Service) BeforeSettleStartForTest(hook func(room string)) {
	s.beforeSettleStart = hook
}

func (s *Service) ResumeOwedSettlementsForTest(ctx context.Context, age time.Duration) error {
	return s.resumeOwedSettlements(ctx, age)
}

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
			if remaining := state.settleDue.Sub(s.clock.Now()); settlesBeforeForTest(ctx, remaining) {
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

func AppendRenderOnlySchemaViolationForTest(ctx context.Context, database *store.Store, artifactID string) error {
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
		Type:     "callout",
		Attrs:    pmdoc.Attrs{Block: pmdoc.BlockValues{"kind": "note"}},
		Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Unreadable callout"}}}},
	}}}
	if err := doc.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		return fmt.Errorf("write render-only violation: %w", err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, nil)); err != nil {
		return fmt.Errorf("persist render-only violation: %w", err)
	}
	return nil
}

type OutsideSchemaCorruptionForTest struct {
	Name       string
	Corrupt    func(ctx context.Context, database *store.Store, artifactID string) error
	Refusal    string
	RenderOnly bool
}

var OutsideSchemaCorruptionsForTest = []OutsideSchemaCorruptionForTest{
	{Name: "a tree the reader refuses", Corrupt: appendSchemaInvalidUpdate,
		Refusal: `typed block "callout" content "block+" requires one or more blocks`},
	{Name: "a tree only the renderer refuses", Corrupt: AppendRenderOnlySchemaViolationForTest,
		Refusal: `typed block "callout" is missing blockId`, RenderOnly: true},
	{Name: "a paragraph whose text holds an embed", Corrupt: appendTextEmbed,
		Refusal: "unsupported yjs text embed map[string]interface {}"},
	{Name: "a mark nested past the bound", Corrupt: AppendNestedLinkForTest,
		Refusal: `mark "link" attribute "nested" nests more than 99 arrays and objects`},
	{Name: "a mark on a code block's text", Corrupt: appendMarkedCodeBlock,
		Refusal: `code block cannot contain mark "strong"`},
	{Name: "a mark whose value is not an object", Corrupt: appendTextMark(crdt.Attributes{"strong": true}),
		Refusal: `mark "strong" attributes: want object, got bool`},
}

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

func appendTextMark(attrs crdt.Attributes) func(context.Context, *store.Store, string) error {
	return func(ctx context.Context, database *store.Store, artifactID string) error {
		return AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			text := crafted.FirstText(fragment)
			if text == nil {
				return errors.New("document holds no text to mark")
			}
			text.Format(transaction, 0, text.Len(), attrs)
			return nil
		})
	}
}

func appendMarkedCodeBlock(ctx context.Context, database *store.Store, artifactID string) error {
	return AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		code := crdt.NewYXmlElement("code_block")
		fragment.InsertElement(transaction, 0, code)
		run := crdt.NewYXmlText()
		code.InsertText(transaction, 0, run)
		run.Insert(transaction, 0, "code", crdt.Attributes{"strong": map[string]any{}})
		return nil
	})
}

func appendSchemaInvalidUpdate(ctx context.Context, database *store.Store, artifactID string) error {
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(transaction *crdt.Transaction) {
		fragment.InsertElement(transaction, 0, crdt.NewYXmlElement("callout"))
	})
	if _, err := NewPgVersioned(database).AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, nil)); err != nil {
		return fmt.Errorf("append crafted document update: %w", err)
	}
	return nil
}

func appendTextEmbed(ctx context.Context, database *store.Store, artifactID string) error {
	versioned := NewPgVersioned(database)
	loaded, err := versioned.Load(ctx, artifactID)
	if err != nil {
		return fmt.Errorf("load document before crafted embed: %w", err)
	}
	doc := crdt.New()
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		return fmt.Errorf("decode document before crafted embed: %w", err)
	}
	before := doc.StateVector()
	var text *crdt.YXmlText
	for _, block := range doc.GetXmlFragment(fragmentName).Children() {
		if paragraph, ok := block.(*crdt.YXmlElement); ok && paragraph.NodeName == "paragraph" {
			for _, child := range paragraph.Children() {
				if found, ok := child.(*crdt.YXmlText); ok {
					text = found
				}
			}
		}
	}
	if text == nil {
		return errors.New("document holds no paragraph text to embed into")
	}
	doc.Transact(func(transaction *crdt.Transaction) {
		text.InsertEmbed(transaction, 0, map[string]any{"image": "crafted"}, nil)
	})
	if _, err := versioned.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, before)); err != nil {
		return fmt.Errorf("append crafted embed: %w", err)
	}
	return nil
}

func AppendNestedLinkForTest(ctx context.Context, database *store.Store, artifactID string) error {
	versioned := NewPgVersioned(database)
	loaded, err := versioned.Load(ctx, artifactID)
	if err != nil {
		return fmt.Errorf("load document before crafted link: %w", err)
	}
	doc := crdt.New()
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		return fmt.Errorf("decode document before crafted link: %w", err)
	}
	update, err := crafted.NestedLinkUpdate(doc, crafted.NestedValue(100))
	if err != nil {
		return err
	}
	if _, err := versioned.AppendUpdate(ctx, artifactID, update); err != nil {
		return fmt.Errorf("append crafted link: %w", err)
	}
	return nil
}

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

func (s *Service) ResidentReadBuildsForTest() int64 {
	return int64(s.renderPaths.residentReadBuilds.Load())
}

func (s *Service) BlockPathWalksForTest() int64 {
	return int64(s.renderPaths.blockPathWalks.Load())
}

func (s *Service) OnCommitNoteForTest(hook func(room string, note []byte)) {
	if hook == nil {
		s.commitHooks.afterCommitNote.Store(nil)
		return
	}
	s.commitHooks.afterCommitNote.Store(&hook)
}

func (s *Service) CommitNotesForTest(artifactID string) []byte {
	var notes [][]byte
	if live, rendering, err := s.residentRendering(context.Background(), artifactID); err == nil && rendering != nil {
		live.View(func(*crdt.ApplyView) { notes = slices.Clone(rendering.notes) })
	}
	return append(append([]byte{'['}, bytes.Join(notes, []byte{','})...), ']')
}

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

func (s *Service) OnClassQueuedForTest(hook func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool)) {
	if hook == nil {
		s.commitHooks.afterClassQueued.Store(nil)
		return
	}
	s.commitHooks.afterClassQueued.Store(&hook)
}

func (s *Service) OnForkPointPositionForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.afterForkPointPosition.Store(nil)
		return
	}
	s.commitHooks.afterForkPointPosition.Store(&hook)
}

// OnReadPointDrainForTest sets the hook drainReadPoint runs once a read of the room at an exact
// commit position (atPoint, a settlement's stamp read) has returned and before its drain under
// deliver. nil clears it.
func (s *Service) OnReadPointDrainForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.beforeReadPointDrain.Store(nil)
		return
	}
	s.commitHooks.beforeReadPointDrain.Store(&hook)
}

func (s *Service) NoteReusedForTest() int64 {
	return int64(s.renderPaths.noteReused.Load())
}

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

func (s *Service) ResidentReadJoinsForTest() int64 {
	return int64(s.renderPaths.residentReadJoins.Load())
}

func (s *Service) OnResidentBuildForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.beforeResidentBuildPublish.Store(nil)
		return
	}
	s.commitHooks.beforeResidentBuildPublish.Store(&hook)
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

func (s *Service) RoomCapsForTest() (rooms, connections int) {
	return s.roomCap, s.connectionCap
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

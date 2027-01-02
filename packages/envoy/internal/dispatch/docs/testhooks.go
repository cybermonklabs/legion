//go:build testhooks

package docs

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

// WriteBrowserMarkForTest puts mark over quote in the caller's transaction. A browser's editor writes
// marks that MarkQuote never makes: a suggestion to insert or to delete, and an author of any length.
func (s *Service) WriteBrowserMarkForTest(ctx context.Context, artifactID string, mark pmdoc.Mark, quote string) error {
	if mark.Type == string(MarkComment) {
		ctx = commentMarkOperation(ctx)
	}
	return s.applyLive(ctx, artifactID, model.Actor{}, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		at, err := valid.QuoteFinder().FindPlain(quote, nil)
		if err != nil {
			return err
		}
		// A transaction holds the document's lock, which GetXmlFragment takes.
		fragment := doc.GetXmlFragment(fragmentName)
		var markErr error
		transact(func(txn *crdt.Transaction) {
			markErr = pmdoc.MarkRange(txn, fragment, at, mark)
		})
		return markErr
	})
}

// HoldRoomReadForTest loads room and holds it as one read of its stored updates does, until release.
func (s *Service) HoldRoomReadForTest(ctx context.Context, room string) (release func(), err error) {
	if err := s.warmLiveDocument(ctx, room); err != nil {
		return nil, err
	}
	instance := s.liveInstance(room)
	if instance == nil {
		return nil, errDocUnloaded
	}
	if err := lockCatchUp(ctx, instance.catchUp); err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() { instance.catchUp.Release(1) }), nil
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
	ids, err := versions.StoredPlanTaskIDs(markdown)
	if err != nil {
		return model.Version{}, err
	}
	runs, err := prepareVersionTaskRuns(ctx, tx, artifactID, ids)
	if err != nil {
		return model.Version{}, err
	}
	version, err := queueVersionInsert(ctx, tx, artifactID, storedVersionText{markdown: markdown}, []model.Actor{}, false, nil, nil, RenderStamp{}, schemaVersion, runs, nil)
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
	if err := s.waitForRoomIdle(ctx, artifactID, (*roomState).pendingLocked); err != nil {
		return err
	}
	if err := s.waitForDurableAppends(ctx, artifactID); err != nil {
		return err
	}
	return s.roomFailure(artifactID)
}

// AfterSettleLockForTest sets the hook every settlement runs once it holds its document's owner
// lock - its issue's, for an issue's document - and before it reads the room. Tests in package
// api hold a settlement there to race an issue's close against it. It is set before the service
// settles anything, since a settlement reads it unlocked.
func (s *Service) AfterSettleLockForTest(hook func(room string)) {
	s.afterSettleLock = hook
}

// SetSettlementHoldForTest sets how long a settlement keeps its document's owner lock before its
// first change, so that a test can hold one there (AfterSettleLockForTest) for longer than the limit.
// It is set before the service settles anything, since a settlement reads it unlocked.
func (s *Service) SetSettlementHoldForTest(hold time.Duration) { s.settlementLimits.hold = hold }

// SettlementApplicationName is the application_name a settlement's transaction shows in
// pg_stat_activity while it runs, before the process's identity (store.SessionName), where the test
// hooks are on (Deps.TestHooks); the connection's own name comes back when the transaction ends.
const SettlementApplicationName = "dispatch-settlement"

// AfterSettleVersionWriteForTest sets the hook a settlement that writes a version runs once it has
// queued that version, past its last check of the room's generation and before its write phase
// (afterSettleVersionWrite): a settlement armed while it waits there runs once it has committed.
// Tests in api/tests/legion hold a close's settlement there while they raise the Legion fence, so
// the fence refuses the settlement at its step. It is set before the service settles anything,
// since a settlement reads it unlocked; an error it returns abandons the settlement.
func (s *Service) AfterSettleVersionWriteForTest(hook func(room string) error) {
	s.afterSettleVersionWrite = hook
}

// AfterCommitFailedForTest sets the hook a failed document commit runs after releasing its room state.
func (s *Service) AfterCommitFailedForTest(hook func(room string)) {
	s.afterCommitFailed = hook
}

// BeforeFailedEvictionForTest sets the hook a failed room runs before its eviction starts.
func (s *Service) BeforeFailedEvictionForTest(hook func(room string)) {
	s.beforeFailedEviction = hook
}

// LimitRoomItemsForTest makes limit the items a document may hold, so that a settlement that has
// something to write into a room finds the document full. Set it while no settlement runs.
func (s *Service) LimitRoomItemsForTest(limit int) { s.roomItemLimit = limit }

// BeforeSettleStartForTest sets the hook every settlement runs as it starts, before it compares
// the room's generation and before it takes any lock (beforeSettleStart). A test holds a
// settlement there until the room's own append has landed, which that settlement's lock would
// otherwise hold back. It is set before the service settles anything, since a settlement reads it
// unlocked.
func (s *Service) BeforeSettleStartForTest(hook func(room string)) {
	s.beforeSettleStart = hook
}

// ResumeOwedSettlementsForTest runs one pass of the settlement resumption
// (resumeOwedSettlements): it arms the settlement of at most settlementResumeBatch documents whose
// pending-settlement row is at least age old, those no pass has tried first, as
// RunSettlementResumption's pass does once a minute under its lease. Tests in package api run it
// with age 0 to settle a document that nothing else settles, whether or not its issue is closed.
func (s *Service) ResumeOwedSettlementsForTest(ctx context.Context, age time.Duration) error {
	return s.resumeOwedSettlements(ctx, age)
}

// IdleForTest waits until the service runs no document work a caller could measure a request
// beside: no resident room's record counts an update its persistence has not taken or an append
// that has not landed, no forced eviction is in flight, and no settlement runs or is armed to run
// before ctx ends. For the first two it waits on the service's own signals: the evictions' group
// (waitEvictions) and each such room's idle signal (waitForRoomIdle, waitForDurableAppends),
// and it looks the rooms over again after each wait, since an eviction or an append can leave work
// behind it. Nothing signals a settlement's end - settles counts the armed timers too, and a
// service whose settle delay outlasts its test keeps one armed throughout - so IdleForTest does
// not wait for a settlement: it answers an error naming the document one runs on
// (roomState.settling) or is armed for (isSettleTimerArmed, which holds for a fired timer until
// its settlement has returned), and a caller that waits at a pace of its own asks again, as
// package api's AwaitQuietDatabase does. An armed timer counts only while it is due before ctx's
// deadline (settlesBeforeForTest): one due past that deadline is no work a test meets. Under a
// -timeout over an hour, one armed an hour out can be due before that deadline, so a test whose
// settlement must stay out of the wait arms it a day out (package api's PastTheRun), past every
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
			if err := s.waitForRoomIdle(ctx, room, (*roomState).pendingLocked); err != nil {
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

// AppendRenderOnlySchemaViolationForTest appends to artifactID's stored history a tree the
// validator reads and the renderer refuses: a callout with no block id, whose directive line has
// no id to write. A crafted client can write it; the live editor gives every block an id. Tests
// here and in package api build that history with it, while no room holds the document.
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

// OutsideSchemaCorruptionForTest is one stored tree outside the Proof schema a document can come
// to hold. Corrupt appends the tree to artifactID's stored history, written while no room holds the
// document, as a crafted client or an older server could have left it. Refusal is the schema's
// refusal of the tree, the part of every read's error that names what is wrong. RenderOnly marks
// a tree the reader takes and only the renderer refuses, so a read of the tree alone (a block's
// path) answers it, and an edit, which gives each block of the tree it writes the id it lacks,
// repairs the one such tree (AppendRenderOnlySchemaViolationForTest).
type OutsideSchemaCorruptionForTest struct {
	Name       string
	Corrupt    func(ctx context.Context, database *store.Store, artifactID string) error
	Refusal    string
	RenderOnly bool
}

// OutsideSchemaCorruptionsForTest are the stored trees outside the Proof schema a document can
// come to hold: one the reader refuses, one only the renderer refuses, one whose paragraph text
// carries an embed, one whose text carries a mark nested past what ygo's text writers take, and the
// malformed marks pmdoc's own tests refuse - a mark where the schema keeps marks off, and a mark
// whose value is not an object. A mark no manifest of this build names is not one of them: it is
// an element this build does not know, which a newer build serving the same database can have
// written, so it reads as newer content (NewerContentError) and no repair applies to it. Tests
// here and in package api put a document through every one of them.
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

// RebuildStoredHistoryForTest replaces artifactID's stored history with one that holds markdown, as
// a rebuild on another server does: no room of this process hears of it.
func RebuildStoredHistoryForTest(ctx context.Context, database *store.Store, artifactID, markdown string) error {
	tree, err := parseInput(markdown)
	if err != nil {
		return fmt.Errorf("parse the rebuilt document: %w", err)
	}
	seed, err := encodeDocumentTree(tree)
	if err != nil {
		return fmt.Errorf("encode the rebuilt document: %w", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the rebuild: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return fmt.Errorf("lock the document: %w", err)
	}
	stored, err := readHistoryHead(ctx, tx, artifactID)
	if err != nil {
		return fmt.Errorf("read the head and the generation the rebuild replaces: %w", err)
	}
	versioned := NewPgVersioned(database)
	versioned.owners = roomowner.New(uuid.NewString(), func(context.Context, string) error { return roombus.ErrOwnerGone })
	claim, err := versioned.owners.Judge(ctx, tx, artifactID)
	if err != nil {
		return fmt.Errorf("judge the document's owner: %w", err)
	}
	if _, err := versioned.RebuildTx(ctx, tx, artifactID, persistence.Version(stored.head), stored.generation, seed, claim); err != nil {
		return fmt.Errorf("rebuild the stored history: %w", err)
	}
	return tx.Commit(ctx)
}

// AppendTaskWithNoRoleForTest appends a plan_task that needs an issue and names no role to
// artifactID's stored history: a block whose pointer breaks a rule (pmdoc.ErrBlockPointer).
func AppendTaskWithNoRoleForTest(ctx context.Context, database *store.Store, artifactID string) error {
	return appendStoredBlock(ctx, database, artifactID, "plan_task", map[string]any{"needs": []any{"dispatch://TEST-1"}})
}

// AppendUnknownElementForTest appends an element this build does not know (UnknownElementForTest)
// to artifactID's stored history, as a newer build stores it.
func AppendUnknownElementForTest(ctx context.Context, database *store.Store, artifactID string) error {
	return appendStoredBlock(ctx, database, artifactID, UnknownElementForTest, nil)
}

func appendStoredBlock(ctx context.Context, database *store.Store, artifactID, name string, attributes map[string]any) error {
	return AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		element := crdt.NewYXmlElement(name)
		fragment.InsertElement(transaction, len(fragment.Children()), element)
		element.SetAttribute(transaction, pmdoc.BlockIDAttr, "stored-block")
		for attribute, value := range attributes {
			element.SetAttributeValue(transaction, attribute, value)
		}
		paragraph := crdt.NewYXmlElement("paragraph")
		element.InsertElement(transaction, 0, paragraph)
		paragraph.SetAttribute(transaction, pmdoc.BlockIDAttr, "stored-block-words")
		text := crdt.NewYXmlText()
		paragraph.InsertText(transaction, 0, text)
		text.Insert(transaction, 0, "A stored block.", nil)
		return nil
	})
}

// FillItemsForTest writes items map entries into a document, one CRDT item each, so that it nears
// the items ygo decodes in one update (MaxUpdateItems). Each call of a document takes a name of its own.
func FillItemsForTest(transaction *crdt.Transaction, name string, items int) {
	filler := transaction.GetMap("item-limit-filler")
	for entry := range items {
		filler.Set(transaction, name+strconv.Itoa(entry), true)
	}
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
		run.Insert(transaction, 0, "code", crdt.Attributes{"strong": struct{}{}})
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
		text.InsertEmbed(transaction, 0, struct {
			Image string `json:"image"`
		}{Image: "crafted"}, nil)
	})
	if _, err := versioned.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, before)); err != nil {
		return fmt.Errorf("append crafted embed: %w", err)
	}
	return nil
}

// AppendNestedLinkForTest persists a link over the first text whose value is the string "x" inside
// 100 nested arrays, one level more than a mark's attribute may: the update a crafted document
// websocket client can send, and what a server whose bound did not count the map ygo stores a mark
// as could write.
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

// SeededUpdateForTest is the update the seed of a new document stores for markdown: SeedText's
// rendering and encoding (seedRendering, encodeDocumentTree), which an upload of a new document
// appends as the document's one stored row. A seed draws its document's client id and every
// block's id at random, so no two seeds of one markdown are equal byte for byte. The
// memory-process test stores copies of it to fill the cold-read cache without uploading every
// copy, and checks it against an upload with SeededUpdateAsStoredForTest.
func SeededUpdateForTest(markdown string) ([]byte, error) {
	return seededUpdateForTest(markdown, crdt.New(), nil)
}

// SeededUpdateAsStoredForTest is SeededUpdateForTest drawn as the seed that stored stored was
// drawn: with the client id stored names and, block by block, the ids its blocks hold. It errs
// where stored names other than one client or holds another count of blocks than markdown's
// seed. It equals stored, byte for byte, exactly where markdown's seed stores what stored holds
// but for those draws.
func SeededUpdateAsStoredForTest(markdown string, stored []byte) ([]byte, error) {
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, stored, nil); err != nil {
		return nil, fmt.Errorf("decode the stored update: %w", err)
	}
	clients := doc.StateVector()
	if len(clients) != 1 {
		return nil, fmt.Errorf("the stored update names %d clients, want the one a seed writes as", len(clients))
	}
	var client crdt.ClientID
	for id := range clients {
		client = id
	}
	tree, err := treeOf(doc)
	if err != nil {
		return nil, fmt.Errorf("read the stored update's tree: %w", err)
	}
	var ids []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			ids = append(ids, id)
		}
		return true
	})
	return seededUpdateForTest(markdown, crdt.New(crdt.WithClientID(client)), ids)
}

// seededUpdateForTest encodes markdown's seed into doc, its blocks taking ids in order where ids
// is not nil.
func seededUpdateForTest(markdown string, doc *crdt.Doc, ids []string) ([]byte, error) {
	seeded, _, err := seedRendering(markdown, notInTransaction)
	if err != nil {
		return nil, err
	}
	if ids != nil {
		var blocks []*pmdoc.Node
		pmdoc.Walk(seeded.tree, func(node *pmdoc.Node) bool {
			if node.ID() != "" {
				blocks = append(blocks, node)
			}
			return true
		})
		if len(blocks) != len(ids) {
			return nil, fmt.Errorf("the seed holds %d blocks with an id, the stored update %d", len(blocks), len(ids))
		}
		for index, block := range blocks {
			block.SetID(ids[index])
		}
	}
	return encodeDocumentTreeInto(doc, seeded.tree, nil, nil)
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
	read, err := buildDocumentRead("", DocumentStamp{}, pmdoc.ServedSchema(), valid)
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
		live.View(func(*crdt.ApplyView) { notes = slices.Clone(rendering.notes) })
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

// SetHistorySizeLimitForTest sets the time after which PostgreSQL ends the read of
// StoredHistoryBytes. It is set before the first edit, since an edit uses it unlocked.
func (s *Service) SetHistorySizeLimitForTest(limit time.Duration) {
	s.historySizeLimit = limit
}

// OnRowsBehindReadForTest sets the hook that a read of an open document runs before it reads the
// stored updates that the document lacks (beforeRowsBehindRead). It is set before the service reads
// anything, since a read uses it unlocked.
func (s *Service) OnRowsBehindReadForTest(hook func(room string)) {
	s.beforeRowsBehindRead = hook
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

// OnColdForkDecodedForTest sets the hook loadedUnderLock runs once it has folded the stored history
// under the lock and decoded the result. It does not run where the store gives a document that the
// edit can own. nil clears it.
func (s *Service) OnColdForkDecodedForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.afterColdForkDecoded.Store(nil)
		return
	}
	s.commitHooks.afterColdForkDecoded.Store(&hook)
}

// OnOpenCopyFollowsForTest sets the hook copyOpen runs before it copies the open document for an edit that
// has no lock yet. nil clears it.
func (s *Service) OnOpenCopyFollowsForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.afterOpenCopyFollows.Store(nil)
		return
	}
	s.commitHooks.afterOpenCopyFollows.Store(&hook)
}

// OnDifferenceTakenForTest sets the hook differenceFrom runs once it has what an edit's copy lacks of
// the open document, with the size of it. nil clears it.
func (s *Service) OnDifferenceTakenForTest(hook func(room string, bytes int)) {
	if hook == nil {
		s.commitHooks.afterDifferenceTaken.Store(nil)
		return
	}
	s.commitHooks.afterDifferenceTaken.Store(&hook)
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

// NoteReusedForTest is the service-wide count of commits whose note took its write's published
// rendering (renderPathCounts.noteReused).
func (s *Service) NoteReusedForTest() int64 {
	return int64(s.renderPaths.noteReused.Load())
}

// ResidentEntryHoldsTreeForTest reports whether artifactID's resident room's cached read entry
// keeps a document tree beside the one that the room keeps, and whether that entry records holdsAsk.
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
	for index, block := range rendering.standingTree().nodes {
		if entry.tree.Children[index] != block {
			return true, entry.holdsAsk
		}
	}
	return false, entry.holdsAsk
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

// ResidentReadJoinsForTest counts resident reads that waited for a build of their generation.
func (s *Service) ResidentReadJoinsForTest() int64 {
	return int64(s.renderPaths.residentReadJoins.Load())
}

// OnResidentBuildForTest sets the hook residentRead runs on the build's leader after it has taken
// its snapshot inside the live-document read and before it installs its entry. nil clears it.
func (s *Service) OnResidentBuildForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.beforeResidentBuildPublish.Store(nil)
		return
	}
	s.commitHooks.beforeResidentBuildPublish.Store(&hook)
}

// OnWriteSchemaCheckForTest sets the hook a joined write runs at each check of its block schema,
// once it has read and rendered what it stores and before it appends, stores or carries it. nil
// clears it.
func (s *Service) OnWriteSchemaCheckForTest(hook func()) {
	if hook == nil {
		s.commitHooks.beforeWriteSchemaCheck.Store(nil)
		return
	}
	s.commitHooks.beforeWriteSchemaCheck.Store(&hook)
}

// OnWriteStepForTest sets the hook a joined write runs as each schema-dependent step starts, before
// the step reads or decides anything, with the write's ledger. nil clears it.
func (s *Service) OnWriteStepForTest(hook func(ledger *Ledger)) {
	if hook == nil {
		s.commitHooks.beforeWriteStep.Store(nil)
		return
	}
	s.commitHooks.beforeWriteStep.Store(&hook)
}

// OnAwaitingBlockChangeForTest sets the hook that a write runs each time it starts to wait for the next change of a
// block that somebody changed before (AwaitChange). Set it while no request runs.
func (s *Service) OnAwaitingBlockChangeForTest(hook func(room string)) {
	s.serviceSeams.awaitingBlockChange = hook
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
	countStoredWork(StoredRender, len(markdown))
}

// StoredWorkKind names what a StoredWork counts.
type StoredWorkKind string

const (
	// StoredDecode is a decode of an encoded document state or update.
	StoredDecode StoredWorkKind = "decode"
	// StoredRender is a render of a whole document as Markdown.
	StoredRender StoredWorkKind = "render"
)

// StoredWork is one pass over a document's stored history or its whole text: a decode with the
// bytes it read, or a render with the bytes of the Markdown it wrote.
type StoredWork struct {
	Kind  StoredWorkKind
	Bytes int
}

var storedWork atomic.Pointer[func(StoredWork)]

// CountStoredWorkForTest calls report with each StoredWork of this process until stop is called.
// It counts for the whole process, from any goroutine, so report must be safe for concurrent use,
// and a test that calls it runs beside no other. It does not see the renders inside
// pmdoc.RefuseMisreadWrite and pmdoc.AgreeWithReadBack: an edit that adds a row or a block, or puts
// two blocks in the place of one, reaches them and renders and reads back the whole document there.
// pmdoc.CountReadBacksForTest counts the parses, and renders of one edit that are equal share one.
func CountStoredWorkForTest(report func(StoredWork)) (stop func()) {
	previous := storedWork.Swap(&report)
	return func() { storedWork.Store(previous) }
}

func countStoredDecode(bytes int) { countStoredWork(StoredDecode, bytes) }

func countStoredWork(kind StoredWorkKind, bytes int) {
	if report := storedWork.Load(); report != nil {
		(*report)(StoredWork{Kind: kind, Bytes: bytes})
	}
}

// ConnectionCapForTest is the service's connection cap (reserveConnection). cmd/dispatch's
// settings test reads it to see DISPATCH_MAX_DOC_CONNECTIONS reach the service through Deps.
func (s *Service) ConnectionCapForTest() int {
	return s.connectionCap
}

type roomSettleDue struct{ time.Time }

func (d *roomSettleDue) arm(c clock.Clock, delay time.Duration) { d.Time = c.Now().Add(delay) }

type issueSeams struct {
	beforeWakeRecords       func(room string)
	afterWakeFoundNoRecord  func(room string)
	beforeSocketIssueRecord func(room string)
}

func (seams *issueSeams) beforeWake(room string) {
	if seams.beforeWakeRecords != nil {
		seams.beforeWakeRecords(room)
	}
}

func (seams *issueSeams) afterMissingRecord(room string) {
	if seams.afterWakeFoundNoRecord != nil {
		seams.afterWakeFoundNoRecord(room)
	}
}

func (seams *issueSeams) beforeSocketRecord(room string) {
	if seams.beforeSocketIssueRecord != nil {
		seams.beforeSocketIssueRecord(room)
	}
}

type persistenceSeams struct {
	afterAppendCommit       func(room string, version persistence.Version)
	afterAppendCommitFailed func(room string, cause error)
	beforeAppendRollback    func(room string, conn *pgxpool.Conn)
	afterAppendRelease      func(room string)
	storedHistoryHeld       func(room string)
	beforePruneLock         func(room string)
	duringCompactionFold    func(room string)
	duringHistoryMerge      func(readBack *crdt.Doc) *crdt.Doc
	beforeFold              func(room string)
}

func (seams *persistenceSeams) onAppendCommit(room string, run []persistence.Version) {
	if seams.afterAppendCommit != nil {
		for _, version := range run {
			seams.afterAppendCommit(room, version)
		}
	}
}

func (seams *persistenceSeams) onAppendCommitFailed(room string, cause error) {
	if seams.afterAppendCommitFailed != nil {
		seams.afterAppendCommitFailed(room, cause)
	}
}

func (seams *persistenceSeams) onAppendRollback(room string, conn *pgxpool.Conn) {
	if seams.beforeAppendRollback != nil {
		seams.beforeAppendRollback(room, conn)
	}
}

func (seams *persistenceSeams) onAppendRelease(room string) {
	if seams.afterAppendRelease != nil {
		seams.afterAppendRelease(room)
	}
}

func (seams *persistenceSeams) onHistoryHeld(room string) {
	if seams.storedHistoryHeld != nil {
		seams.storedHistoryHeld(room)
	}
}

func (seams *persistenceSeams) onPruneLock(room string) {
	if seams.beforePruneLock != nil {
		seams.beforePruneLock(room)
	}
}

func (seams *persistenceSeams) onCompactionFold(room string) {
	if seams.duringCompactionFold != nil {
		seams.duringCompactionFold(room)
	}
}

func (seams *persistenceSeams) onHistoryMerge(readBack *crdt.Doc) *crdt.Doc {
	if seams.duringHistoryMerge != nil {
		return seams.duringHistoryMerge(readBack)
	}
	return readBack
}

func (seams *persistenceSeams) onFold(room string) {
	if seams.beforeFold != nil {
		seams.beforeFold(room)
	}
}

type catchUpSeams struct {
	decided   func(room string)
	afterRead func(room string)
}

func (seams *catchUpSeams) noteRead(room string) {
	if seams.afterRead != nil {
		seams.afterRead(room)
	}
}

func (seams *catchUpSeams) noteDecided(room string) {
	if seams.decided != nil {
		seams.decided(room)
	}
}

type closeGateSeams struct {
	awaitingCloseGate func(room string)
	service           *Service
}

func (seams *closeGateSeams) onGateWait(room string) {
	if seams.awaitingCloseGate != nil {
		seams.awaitingCloseGate(room)
	}
}

func (seams *closeGateSeams) countClosesOf(service *Service) { seams.service = service }

func (seams *closeGateSeams) afterClose(room string, err error) error {
	if err == nil && seams.service != nil {
		seams.service.hooks.countRoomClose(room)
	}
	return err
}

type deleteCloseSeams struct {
	earlierPage4410 bool
}

func (seams *deleteCloseSeams) beforeDeleteClose(switches *safedeletehooks.Switches) {
	seams.earlierPage4410 = switches.EarlierPageClosedWith4410()
}

func (seams *deleteCloseSeams) afterDeleteCode(chosen deleteClose) deleteClose {
	if seams.earlierPage4410 {
		return earlierPageClose(false, chosen.why)
	}
	return chosen
}

type roundTripSeams struct {
	roundTripped func(received, returned time.Time, outcome string)
}

func (seams *roundTripSeams) onRoundTrip(received, returned time.Time, applied bool) {
	if seams.roundTripped == nil {
		return
	}
	outcome := roundTripRefused
	if applied {
		outcome = roundTripApplied
	}
	seams.roundTripped(received, returned, outcome)
}

// kept for one release: one-source-ref-repair
type oneSourceSeams struct {
	held func(refs.OneSourceSeedBatch) time.Duration
}

func (seams *oneSourceSeams) onSeedBatch(batch refs.OneSourceSeedBatch, held *time.Duration) {
	if seams.held != nil {
		*held = seams.held(batch)
	}
}

type awarenessWindows struct {
	beforeWatch        func(room string, aw *awareness.Awareness)
	beforeSnapshot     func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeRecord       func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeAnswerRecord func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeResolve      func(room string, batch map[uint64]awarenessEntry)
	beforeRaise        func(room string, batch map[uint64]awarenessEntry)
}

func (s *Service) awarenessWindows() awarenessWindows {
	return awarenessWindows{
		beforeWatch:        s.beforeAwarenessWatch,
		beforeRecord:       s.beforeAwarenessRecord,
		beforeAnswerRecord: s.beforeAwarenessAnswerRecord,
		beforeResolve:      s.beforeAwarenessResolve,
	}
}

func (w awarenessWindows) onWatch(room string, aw *awareness.Awareness) {
	if w.beforeWatch != nil {
		w.beforeWatch(room, aw)
	}
}

func (w awarenessWindows) onSnapshot(room string, aw *awareness.Awareness, entries []awarenessEntry) {
	if w.beforeSnapshot != nil {
		w.beforeSnapshot(room, aw, entries)
	}
}

func (w awarenessWindows) onRecord(room string, aw *awareness.Awareness, entries []awarenessEntry) {
	if w.beforeRecord != nil {
		w.beforeRecord(room, aw, entries)
	}
}

func (w awarenessWindows) onAnswerRecord(room string, aw *awareness.Awareness, entries []awarenessEntry) {
	if w.beforeAnswerRecord != nil {
		w.beforeAnswerRecord(room, aw, entries)
	}
}

func (w awarenessWindows) onResolve(room string, batch map[uint64]awarenessEntry) {
	if w.beforeResolve != nil {
		w.beforeResolve(room, batch)
	}
}

func (w awarenessWindows) onRaise(room string, batch map[uint64]awarenessEntry) {
	if w.beforeRaise != nil {
		w.beforeRaise(room, batch)
	}
}

func (h *testHooks) nameSettlement(ctx context.Context, pool *store.Pool, tx pgx.Tx, err error) (pgx.Tx, error) {
	if err != nil || h == nil {
		return tx, err
	}
	if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, pool.SessionName(SettlementApplicationName)); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("name the settlement transaction: %w", err)
	}
	return tx, nil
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

// HoldFoldsForTest takes every slot in which a load folds a document, so each load waits for one inside its own read
// transaction. The function it returns gives them back.
func (p *PgVersioned) HoldFoldsForTest() (release func()) {
	for range cap(p.foldSlots) {
		p.foldSlots <- struct{}{}
	}
	return sync.OnceFunc(func() {
		for range cap(p.foldSlots) {
			<-p.foldSlots
		}
	})
}

// SetWriterWaitForTest sets how long a write waits for its document's previous writer (awaitEarlierWork), and how much of
// that the session's own idle bound covers.
func (s *Service) SetWriterWaitForTest(wait, grace time.Duration) {
	s.writerWait, s.writerGrace = wait, grace
}

// ForgetColdReads clears renderings whose document stamps can recur after a test restore (the
// forget test hook, api/core.forgetDatabaseReads).
func (s *Service) ForgetColdReads() {
	r := s.reads
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = make(map[string]*list.Element)
	r.order = list.New()
	r.bytes = 0
}

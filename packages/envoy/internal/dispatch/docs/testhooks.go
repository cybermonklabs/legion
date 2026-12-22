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

// blockReadBacksCounted is the count a test installs over every read-back of a document-level
// block this package makes (blockReadBacks.of, pmdoc.ReadBackBlock), as documentRenders is the
// record over its renders: the block an edit lands in can hold the whole document's text, so an
// edit costs what its read-backs cost. Outside a test it is nil, and a read-back loads it and does
// nothing else. One test at a time holds it, and clears it in a cleanup.
var blockReadBacksCounted atomic.Pointer[atomic.Int64]

// countBlockReadBack counts one read-back of a document-level block on the count a test installed.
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
	// ErrSeedMarkdownUncounted refuses markdown SeedStoredVersionForTest is given with no tree whose
	// rendering the reader cannot read (pmdoc.ParseRendering), so it has no tree to count: markdown
	// nested past its bounds.
	ErrSeedMarkdownUncounted = errors.New("the seeded markdown's task items cannot be counted")
	// ErrSeedTaskProgress refuses a SeedTaskProgress SeedStoredVersionForTest does not know.
	ErrSeedTaskProgress = errors.New(`the seed's task progress is neither "counted" nor "uncounted"`)
)

// SeedTaskProgress is what SeedStoredVersionForTest does with the task count of the issue whose
// primary document the seeded version is of.
type SeedTaskProgress string

const (
	// SeedCounted records this build's count of the tree the version is seeded from, and its
	// stamp, in the version's transaction (RecordTaskProgress), as every writer of a version
	// counts the tree it wrote: the mode of the form fixtures.
	SeedCounted SeedTaskProgress = "counted"
	// SeedUncounted counts nothing: it clears the issue's three count columns together, as the
	// migration that added them left every row, and leaves the stamp as it stood, absent or naming
	// the version an earlier count read (clearSeededTaskProgress). The issue is then drift
	// (TaskProgressDrift) to this build and to every earlier one, whose reconciliation counts it by
	// its own rule: the fixture of a row in which a process of an earlier build writes the count.
	SeedUncounted SeedTaskProgress = "uncounted"
)

// clearSeededTaskProgress clears the count of the issue whose primary document is $1, its three
// columns in one update as their constraint holds them (issues_task_progress_complete), and
// writes no stamp: SeedUncounted's write, after the version's insert. A document that is no
// issue's primary updates no row.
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
// Under SeedCounted the count is recorded by RecordTaskProgress, after the version's insert, of
// the tree the version is seeded from: the given tree, where there is one, which seedTree has read
// whole and inside the schema before anything is written, so it is always counted; else the
// rendering of markdown, the tree every read of the version renders (pmdoc.ParseRendering).
// Markdown with no tree whose rendering the reader cannot read (nested past its bounds,
// pmdoc.ErrSchema) is refused, ErrSeedMarkdownUncounted, and the transaction rolls back, so no
// version stands without the count of its tree. No count reads markdown a second way: the one
// reading of a task count is pmdoc.CountTasks of a tree. Under SeedUncounted no count is taken at
// all, before or after the insert: the
// issue's count is cleared (clearSeededTaskProgress) and its stamp left as it stood, so the
// version stands uncounted until a reconciliation counts it. Any other progress is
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
		counted := seed.Node()
		if counted == nil {
			if counted, err = pmdoc.ParseRendering(markdown); err != nil {
				return model.Version{}, uncountedSeed(err)
			}
		}
		if err := RecordTaskProgress(ctx, tx, artifactID, counted); err != nil {
			return model.Version{}, uncountedSeed(err)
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

// uncountedSeed is err, a failure to count a seeded version's task items or to record the count,
// marked ErrSeedMarkdownUncounted where it is the reader's refusal of the markdown
// (pmdoc.ErrSchema) rather than a failure of the store or a bug of the reader.
func uncountedSeed(err error) error {
	if errors.Is(err, pmdoc.ErrSchema) {
		return fmt.Errorf("%w: %w", ErrSeedMarkdownUncounted, err)
	}
	return err
}

// seedTree is the tree of update, the whole state of a document a browser wrote: decoded on a
// document of its own, as a room decodes stored state, and read there inside the Proof schema
// (pmdoc.ReadUnshared). An update holding structs or deletions that wait on state it does not
// carry is refused, since the tree read without them is not the tree the browser held.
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

// seedLiveTree writes tree into artifactID's live tree through the document's room, loading the
// room where none is resident, when that tree holds nothing, and waits until the room has stored
// the update (SeedStoredVersionForTest). The emptiness is read in the transaction that writes, so
// no edit lands between the two. The caller holds the owner's lock and read the issue's state
// under it, so the injection carries that mark (withOwnerVerified) and reads the issue through no
// second pooled connection.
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
	// A tree equal to the empty one the document holds writes nothing.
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

// AfterSettleLockForTest sets the hook every settlement runs once it holds its document's owner
// lock - its issue's, for an issue's document - and before it reads the room. Tests in package
// api hold a settlement there to race an issue's close against it. It is set before the service
// settles anything, since a settlement reads it unlocked.
func (s *Service) AfterSettleLockForTest(hook func(room string)) {
	s.afterSettleLock = hook
}

// SettlementApplicationName is the application_name a settlement's transaction shows in
// pg_stat_activity while it runs, where the test hooks are on (Deps.TestHooks); the connection's own
// name comes back when the transaction ends.
const SettlementApplicationName = "dispatch-settlement"

// AfterSettleVersionWriteForTest sets the hook a settlement that writes a version runs once it has
// queued that version, past its last check of the room's generation and before its write phase
// (afterSettleVersionWrite): a settlement armed while it waits there runs once it has committed.
// A test holds a settlement there to arm the resumption's behind it (package api's, once the api
// piece of INFRA-3149 stages that race). It is set before the service settles anything, since a settlement reads it unlocked; an error it returns
// abandons the settlement.
func (s *Service) AfterSettleVersionWriteForTest(hook func(room string) error) {
	s.afterSettleVersionWrite = hook
}

// BeforeSettleStartForTest sets the hook every settlement runs as it starts, before it compares
// the room's generation and before it takes any lock (beforeSettleStart). A test holds a
// settlement there until the room's own append has landed, which that settlement's lock would
// otherwise hold back (package api's, once the api piece of INFRA-3149 stages that race). It is set before the service settles anything, since a settlement
// reads it unlocked.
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

// roomWorkForTest answers every room whose record counts an update its persistence has not taken
// or an append that has not landed (IdleForTest), a room a settlement runs on, and a room whose
// settlement timer is armed and due before ctx's deadline (settlesBeforeForTest) with what is left
// of its delay on the service's clock, "" when none is. Each record is read under its own lock, as
// every lookup reads one.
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

// noDeadlineWindowForTest is how far ahead of a read settlesBeforeForTest looks under a ctx with
// no deadline (go test -timeout 0): 10 minutes, go test's default -timeout, the deadline a run
// that names no -timeout has.
const noDeadlineWindowForTest = 10 * time.Minute

// settlesBeforeForTest reports whether a settlement due in left counts as work for IdleForTest:
// what is left of its delay, read on the service's clock (Deps.Clock) as its due time
// (roomState.settleDue) less that clock's now. It does when that span ends before ctx's deadline,
// the test binary's deadline less testwait's margin for a ctx testwait.Context gives, which is a
// wall-clock moment. The due time is when the timer was armed plus its delay, so a timer armed
// earlier counts though now plus its delay is past the deadline. Under go test -timeout 0 ctx has
// no deadline, and it counts when left is less than noDeadlineWindowForTest: a 20 ms settlement
// counts in every mode, and one a fixture arms a day out (package api's xidFixtureSettlesNothing)
// in none. Under a clocktest.Fake the span is the fake's, which only the test moves. An armed
// settlement is counted at all because ignoring it let a wait return beside one about to run: in
// 2 of 5 runs of the setup of package api's route window row for an issue reopen
// (readyIssueReopen), the settlement the close armed took its owner lock after a wait that counted
// only running settlements had returned.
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

// appendTextMark persists attrs, one mark, over the whole of the document's first text, so that
// text carries the mark on every run.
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

// appendMarkedCodeBlock persists, as the document's first block, a code block whose text carries
// a strong mark: the one place a Y tree can put a mark on a node the schema keeps marks off, since
// the reader gives marks to text alone and a code block's text holds only the record marks.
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

// appendSchemaInvalidUpdate persists the element a crafted client can write, which the tree
// reader refuses.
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

// appendTextEmbed persists the update a crafted document websocket client can send: an embed in
// the first paragraph's text, which the tree reader refuses and pmdoc.Update cannot diff against.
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

// OnForkPointPositionForTest sets the hook forkPoint runs inside the live-document read, after it
// has read the commit position and before it copies the document. nil clears it.
func (s *Service) OnForkPointPositionForTest(hook func(room string)) {
	if hook == nil {
		s.commitHooks.afterForkPointPosition.Store(nil)
		return
	}
	s.commitHooks.afterForkPointPosition.Store(&hook)
}

// OnReadPointDrainForTest sets the hook atPoint runs after its live-document read has returned and
// before its drain under deliver. nil clears it.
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

// documentRenders is the record a test installs over every rendering of a document tree this
// package makes, in place of a hook field on Service: the renders are made by the package's
// render helpers (countDocumentRender), which hold no service. A render loads it and, outside a
// test, finds it nil and does nothing else, so no production path changes. One test at a time
// holds it, as the hook fields on Service are held, and clears it in a cleanup (testcleanup.Add).
var documentRenders atomic.Pointer[renderRecord]

// renderRecord is what the renderings a test watches produced: the markdown of each, in the
// order the renders finished. It is the markdown and not a count alone because what a write
// costs is which documents it rendered and not only how many times it rendered one: a write
// that renders the text it was given twice costs the same count as one that renders the
// document it replaces and then that text. A document's writes render on the request's
// goroutine and its room renders on the room's, so the lock is held for every record.
type renderRecord struct {
	mu       sync.Mutex
	markdown []string
}

func (r *renderRecord) record(markdown string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.markdown = append(r.markdown, markdown)
}

// rendered is the markdown of every rendering recorded so far, a copy the caller may read while
// later renders are recorded.
func (r *renderRecord) rendered() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.markdown)
}

// countDocumentRender records one rendering of a document tree, and the markdown that rendering
// produced, on the record a test installed. It runs after the render, so what it records is what
// the render answered - the empty string for a render that failed, which is a rendering made all
// the same. Every rendering of a whole document goes through one of its callers, so what a read
// or a write costs in renderings is what it records. A rendering of a tree derived from a
// document - the versions an approval carry compares with their ask attributes taken off
// (carryVerdict), a single block (renderBlock) - is not one of them.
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

// socketPause parks the token step of a socket of room at point when a pause is armed there and
// no token step has taken it yet, until the test releases it or ctx, the socket's own context,
// ends. ygo's CloseRoom waits for each socket's read loop, the goroutine the token step runs on, so
// a close of the room that cancels its sockets first meets no parked step. Without the test hooks
// it returns at once.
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

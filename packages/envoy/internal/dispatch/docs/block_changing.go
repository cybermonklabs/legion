package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	blockChangeWait      = 300 * time.Millisecond
	changingBlockLetters = 40
)

// ErrBlockChanging says that somebody changed a block that a write changes too, or that both changed the list of blocks,
// since the write read the document. Nothing of the write is stored. Again says that the whole write can run once more,
// on the newest text.
type ErrBlockChanging struct {
	ArtifactID string
	Block      string
	Words      string
	List       bool
	Again      bool
	service    *Service
	item       crdt.ID
	elsewhere  bool
	silent     []string
}

func (e *ErrBlockChanging) Error() string {
	var block string
	switch {
	case e.List:
		return "somebody added, removed or moved a block while this edit did too; nothing was written; send the edit again"
	case e.Words != "" && e.Block != "":
		block = fmt.Sprintf("the block that begins %q (block %s)", e.Words, e.Block)
	case e.Words != "":
		block = fmt.Sprintf("the block that begins %q", e.Words)
	case e.Block != "":
		block = "block " + e.Block
	default:
		block = "this document"
	}
	return "somebody is changing " + block + " right now; nothing was written; send the edit again, or read the document first"
}

func (e *ErrBlockChanging) Unwrap() error { return ErrServiceUnavailable }

func openingWords(text string) string {
	var first string
	for _, word := range strings.Fields(text) {
		longer := strings.TrimLeft(first+" "+word, " ")
		if utf8.RuneCountInString(longer) > changingBlockLetters {
			break
		}
		first = longer
	}
	return first
}

type changeAwaitedKey struct{}

type awaitedChange struct {
	met   *ErrBlockChanging
	taken atomic.Bool
}

// WithChangeAwaited is ctx for the next run of a write that met a change of its block, which AwaitChange waits for.
func WithChangeAwaited(ctx context.Context, met *ErrBlockChanging) context.Context {
	return context.WithValue(ctx, changeAwaitedKey{}, &awaitedChange{met: met})
}

// AwaitsChange says that the write of ctx runs again and has not waited with AwaitChange yet.
func AwaitsChange(ctx context.Context) bool {
	awaited, _ := ctx.Value(changeAwaitedKey{}).(*awaitedChange)
	return awaited != nil && !awaited.taken.Load()
}

// AwaitChange waits, at most 300 ms and once for each run, until the block of a write that runs again changes the next
// time. Somebody who types leaves the longest time for the write right after a letter. The caller holds no lock and no
// place in a queue. There is no wait for a change that another process has: this one does not hear of its letters.
func AwaitChange(ctx context.Context) {
	awaited, _ := ctx.Value(changeAwaitedKey{}).(*awaitedChange)
	if awaited == nil || !awaited.taken.CompareAndSwap(false, true) || awaited.met.elsewhere || awaited.met.item == (crdt.ID{}) {
		return
	}
	awaited.met.service.awaitBlockChange(ctx, awaited.met)
}

func (s *Service) awaitBlockChange(ctx context.Context, met *ErrBlockChanging) {
	live := s.srv.GetDoc(met.ArtifactID)
	if live == nil {
		return
	}
	changed := make(chan struct{}, 1)
	defer live.OnUpdate(func([]byte, any) {
		select {
		case changed <- struct{}{}:
		default:
		}
	})()
	ctx, cancel := s.clock.WithTimeout(ctx, blockChangeWait)
	defer cancel()
	for start := s.blockNow(live, met.item); start != nil; {
		s.serviceSeams.runAwaitingBlockChange(met.ArtifactID)
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
		if now := s.blockNow(live, met.item); now == nil || !now.EqualWithBlockIDs(start) || s.srv.GetDoc(met.ArtifactID) != live {
			return
		}
	}
}

func (s *Service) blockNow(live *crdt.Doc, item crdt.ID) (block *pmdoc.Node) {
	_ = s.readLive(live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		block = pmdoc.ReadChild(fragment, item, func(element *crdt.YXmlElement) (*pmdoc.Node, error) {
			return pmdoc.ReadBlockForRenderingInView(view, element)
		})
	})
	return block
}

func silentBefore(ctx context.Context) []string {
	if awaited, _ := ctx.Value(changeAwaitedKey{}).(*awaitedChange); awaited != nil {
		return slices.Clip(awaited.met.silent)
	}
	return nil
}

func (s *Service) openRoomOf(write *liveWrite) (live *crdt.Doc, atHead bool) {
	live = s.srv.GetDoc(write.artifactID)
	if live == nil {
		return nil, false
	}
	instance := s.instanceOf(live)
	if instance == nil || staleRoom(instance, write.deletes) || instance.cursor.historyGeneration() != write.generation {
		return nil, false
	}
	return live, !write.cold || !roomOffHistory(instance.cursor.stand(), write.coldAt)
}

func (s *Service) unstoredElsewhere(ctx context.Context, tx pgx.Tx, write *liveWrite, wait time.Duration) ([]roombus.Answer, error) {
	answers, err := s.askWhoHolds(ctx, tx, write, wait)
	if err != nil {
		return nil, err
	}
	return answers, s.keepDocumentAsRead(ctx, tx, write, slices.ContainsFunc(answers, func(answer roombus.Answer) bool { return answer.Holds }))
}

func (s *Service) keepDocumentAsRead(ctx context.Context, tx pgx.Tx, write *liveWrite, openElsewhere bool) error {
	live, atHead := s.openRoomOf(write)
	if !write.cold || atHead || write.asRead != nil || live == nil && !openElsewhere {
		return nil
	}
	head := write.versions[0] - 1
	cuts, err := readGuardedCuts(ctx, tx, write.artifactID, int64(head))
	if err != nil {
		return err
	}
	document, err := documentThrough(ctx, s.log(), write.artifactID, head, storedUpdates(tx, write.artifactID, head, cuts), s.maxPendingItems)
	if err != nil {
		return fmt.Errorf("read the document as the write read it: %w", err)
	}
	if document == nil {
		document = newDocumentCopy()
	}
	if err := cuts.restore(ctx, document); err != nil {
		return fmt.Errorf("judge the guarded part of the document as the write read it: %w", err)
	}
	write.asRead = document
	return nil
}

func (s *Service) refuseChangedByOthers(write *liveWrite, answers []roombus.Answer) error {
	if write.written.Empty() || write.rebuilt {
		return nil
	}
	if slices.ContainsFunc(answers, func(answer roombus.Answer) bool { return answer.TooLarge }) {
		return s.blockChanging(write, &pmdoc.BlockClash{}, true, true)
	}
	return s.refuseChangedBlocks(write, write.written, write.updates, sharedUpdates(answers), true)
}

func (s *Service) refuseChangedBlocks(write *liveWrite, written *pmdoc.WrittenBlocks, updates, others [][]byte, again bool) error {
	if written.Empty() || write.rebuilt {
		return nil
	}
	if clash := s.blockClash(write, written, updates, others); clash != nil {
		return s.blockChanging(write, clash, again, len(others) > 0)
	}
	return nil
}

func (s *Service) blockChanging(write *liveWrite, clash *pmdoc.BlockClash, again, elsewhere bool) *ErrBlockChanging {
	met := &ErrBlockChanging{
		ArtifactID: write.artifactID, List: clash.List, Again: again,
		service: s, item: clash.Item, elsewhere: elsewhere, silent: write.silent,
	}
	if clash.Read != nil {
		met.Block, met.Words = clash.Read.ID(), openingWords(pmdoc.TextContent(clash.Read))
	}
	return met
}

func (s *Service) blockClash(write *liveWrite, written *pmdoc.WrittenBlocks, updates, others [][]byte) *pmdoc.BlockClash {
	live, atHead := s.openRoomOf(write)
	document := live
	switch {
	case atHead && len(others) == 0 && s.standsAsRead(live, write.point):
		return nil
	case !atHead && write.asRead == nil && write.cold && len(others) == 0:
		return nil
	case !atHead && write.asRead == nil:
		return &pmdoc.BlockClash{}
	case !atHead:
		document = write.asRead
		if live != nil {
			others = append(others[:len(others):len(others)], crdt.EncodeStateAsUpdateV1(live, document.StateVector()))
		}
	}
	fragment := document.GetXmlFragment(fragmentName)
	merged := append(others[:len(others):len(others)], updates...)
	if clash := clashAfter(document, merged, func(read pmdoc.BlockReader) *pmdoc.BlockClash {
		clash, err := written.ClashMerged(fragment, read)
		if err != nil {
			s.log().Error("dispatch: refuse a write whose blocks cannot be compared with the document", "room", write.artifactID, "error", err)
			return &pmdoc.BlockClash{}
		}
		return clash
	}); clash != nil {
		return clash
	}
	return clashAfter(document, others, func(read pmdoc.BlockReader) *pmdoc.BlockClash { return written.Clash(fragment, read) })
}

func (s *Service) standsAsRead(live *crdt.Doc, point roomPoint) bool {
	rendering := s.renderingOf(live)
	return rendering != nil && point.cursor != nil && point.cursor == s.cursorOf(live) && rendering.position(live) == point.seq
}

func clashAfter(document *crdt.Doc, updates [][]byte, judge func(read pmdoc.BlockReader) *pmdoc.BlockClash) (clash *pmdoc.BlockClash) {
	if _, err := document.Speculate(crdt.NewClientID(), updates, func(txn *crdt.Transaction) error {
		clash = judge(func(element *crdt.YXmlElement) (*pmdoc.Node, error) {
			return pmdoc.ReadBlockInTransaction(txn, element)
		})
		return nil
	}); err != nil {
		return &pmdoc.BlockClash{}
	}
	return clash
}

func (s *Service) refuseChangedBefore(ctx context.Context, tx pgx.Tx, op *liveOperation, written *pmdoc.WrittenBlocks) error {
	write := op.write
	if len(write.updates) == 0 || written == write.written {
		return nil
	}
	if err := s.keepDocumentAsRead(ctx, tx, write, false); err != nil {
		return err
	}
	return s.refuseChangedBlocks(write, written, append(write.updates[:len(write.updates):len(write.updates)], op.updates...), nil, false)
}

func (l *Ledger) withLastBlockCheck(ctx context.Context) context.Context {
	s := l.service
	type judged struct {
		write   *liveWrite
		answers []roombus.Answer
	}
	var writes []judged
	var failed error
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if len(write.updates) == 0 || write.written.Empty() || write.rebuilt {
			continue
		}
		answers, err := s.unstoredElsewhere(ctx, l.tx, write, s.lastAnswerWait())
		failed = errors.Join(failed, err)
		writes = append(writes, judged{write: write, answers: answers})
	}
	if len(writes) == 0 {
		return ctx
	}
	return store.WithLastCheck(ctx, func() error {
		if failed != nil {
			return failed
		}
		for _, judged := range writes {
			if err := s.refuseChangedByOthers(judged.write, judged.answers); err != nil {
				return err
			}
		}
		l.commitTimed = accesslog.EditOf(ctx).Commit()
		return nil
	})
}

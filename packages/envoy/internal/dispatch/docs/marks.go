package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MarkKind identifies the Proof or Dispatch mark type written into a document tree.
type MarkKind string

const (
	MarkAsk        MarkKind = "dispatchAsk"
	MarkComment    MarkKind = "proofComment"
	MarkSuggestion MarkKind = "proofSuggestion"
)

type MarkSpec struct {
	Kind  MarkKind
	ID    string
	By    model.Actor
	Attrs *pmdoc.MarkAttrs
}

// MarkReply is a reply projected to Proof's stored-mark format.
type MarkReply struct {
	By   string `json:"by"`
	Text string `json:"text"`
	At   string `json:"at"`
}

// MarkRecord is the server-owned projection of a comment or suggestion for Proof.
type MarkRecord struct {
	Kind      string      `json:"kind"`
	By        string      `json:"by"`
	CreatedAt string      `json:"createdAt"`
	Text      string      `json:"text"`
	Resolved  bool        `json:"resolved"`
	Replies   []MarkReply `json:"replies"`
	Content   string      `json:"content,omitempty"`
	Status    string      `json:"status,omitempty"`
}

var (
	// ErrAnchorMissing reports a mark that did not appear before verification timed out.
	ErrAnchorMissing = errors.New("anchor mark is not in the document")
	// ErrAnchorOrphaned reports a suggestion mark that no longer exists.
	ErrAnchorOrphaned = errors.New("anchor mark no longer exists")
	// ErrRetiredDocumentKeepsText answers RejectDeletedCommentSuggestion for a suggestion in a
	// retired document (RetireDocument): a retired document takes no new text, so the suggestion
	// can never apply there, and its mark, an insert's words with it, stays in the frozen text.
	// The reject writes nothing.
	ErrRetiredDocumentKeepsText = errors.New("a retired document keeps the suggestion in its text")
)

type skippedAnchorRefreshKey struct{}

// ActorRef returns the Proof actor reference for an actor.
func ActorRef(actor model.Actor) string {
	return actor.Kind + ":" + actor.ID
}

func (m MarkSpec) pmMark() pmdoc.Mark {
	if m.Attrs != nil {
		return pmdoc.Mark{Type: string(m.Kind), Attrs: *m.Attrs}
	}
	id, by := pmdoc.Some(m.ID), pmdoc.Some(ActorRef(m.By))
	var core pmdoc.CoreMarkAttrs = pmdoc.RecordMarkAttrs{ID: id, By: by}
	if m.Kind == MarkSuggestion {
		core = pmdoc.SuggestionMarkAttrs{ID: id, By: by, Kind: pmdoc.Some("replace")}
	}
	return pmdoc.Mark{Type: string(m.Kind), Attrs: pmdoc.MarkAttrs{Core: core}}
}

// Anchored is what an inline mark anchors to: the text it covers and the stable block that
// contains its full range — empty when the range spans top-level siblings, which have only
// the document root in common.
type Anchored struct {
	Quote   string
	BlockID string
}

// MarkQuote marks one matching quote and returns what the new mark anchors to. A comment mark
// made under WithCommentMarks is written on a closed issue's document too; a suggestion's is not.
func (s *Service) MarkQuote(ctx context.Context, artifactID string, mark MarkSpec, quote string, occurrence *int) (Anchored, error) {
	if mark.Kind == MarkComment {
		ctx = commentMarkOperation(ctx)
	}
	err := s.applyLive(ctx, artifactID, mark.By, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		tree := valid.Node()

		var markErr error
		transact(func(txn *crdt.Transaction) {
			_, markErr = markQuoteInTxn(txn, fragment, tree, quote, occurrence, nil, mark)
		})
		return markErr
	})
	if err != nil {
		return Anchored{}, err
	}
	anchored, err := readAnchored(ledgerFrom(ctx).writtenRendering(artifactID).tree, mark.Kind, mark.ID)
	if errors.Is(err, ErrAnchorMissing) {
		return Anchored{}, fmt.Errorf("%w: written mark %q is missing", ErrDocSchema, mark.ID)
	}
	if err != nil {
		return Anchored{}, err
	}
	return anchored, nil
}

func readAnchored(tree *pmdoc.Node, kind MarkKind, id string) (Anchored, error) {
	r, quote, found := pmdoc.FindMark(tree, string(kind), id)
	if !found {
		return Anchored{}, ErrAnchorMissing
	}
	blockID, err := pmdoc.BlockIDForRange(tree, r)
	if err != nil {
		return Anchored{}, err
	}
	return Anchored{Quote: anchorQuote(quote), BlockID: blockID}, nil
}

func anchorQuote(covered string) string {
	return pmdoc.LineFeeds(covered)
}

func markQuoteInTxn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, doc *pmdoc.Node, quote string, occurrence, near *int, spec MarkSpec) (pmdoc.Range, error) {
	range_, err := pmdoc.FindQuote(doc, quote, occurrence, near)
	if err != nil {
		return pmdoc.Range{}, err
	}
	if err := pmdoc.MarkRange(txn, fragment, range_, spec.pmMark()); err != nil {
		return pmdoc.Range{}, documentSchemaError(err)
	}
	return range_, nil
}

// VerifyMark returns what a browser-written mark anchors to, now or after its next document
// update. It subscribes to the room's updates inside the Apply that loads and holds the room: a
// room looked up again once that Apply returned can have been evicted in between. The wait ends
// with one last read rather than on the subscription alone, so a mark written into a room
// instance that replaced the subscribed one - which another process's eviction can leave behind -
// is still found. Each look reads docTree, which is never older than the stored head: a mark a
// browser on another process placed and that process stored is found at once, from the store
// while this room's catch-up has not applied it. One stored after a look wakes the next look
// through the room's update, a catch-up batch (roomCatchUps) when another process stored it, or a
// browser's update on this process. A comment mark read under WithCommentMarks is read on a
// closed issue's document too.
//
// On a closed issue each look reads the stored document instead (closedIssueCommentAnchor): the
// same tree the comment's anchor is pinned a version from (captureLiveTextAndAuthors) and
// written on (readFork). The usual mark_id is one the browser wrote into the room itself, and on
// a process that has not heard the close that browser is still writable, so its mark can be in
// the room while the store will never take it - the gate refuses the update that carries it
// (gateAppend). Verified from the room, such a comment was answered 201 with an anchor the next
// refresh orphaned at once. Read from the store, a mark the store does not hold is
// ErrAnchorMissing, which the browser's margin recovers from (closedIssueCommentAnchor says
// how). A mark whose append is still in flight - one the room took inside closeMargin, which the
// gate admits - is found by the same wait as any other, from the store it lands in; the version
// pinned after it holds it, since this read comes first and the store only grows.
//
// A transaction whose route prepared the document (WithPrepared) waits for nothing under its
// locks: its read of the mark takes the prepared document, and a miss ends the attempt stale
// (ErrPreparationStale). The route's next preparation runs this same wait outside every
// transaction (awaitMark), and the next attempt reads the mark again, answering ErrAnchorMissing
// where it still finds none.
func (s *Service) VerifyMark(ctx context.Context, artifactID string, kind MarkKind, id string) (Anchored, error) {
	if kind == MarkComment {
		ctx = commentMarkOperation(ctx)
	}
	fromStore, err := s.closedIssueCommentAnchor(ctx, s.queryFrom(ctx), artifactID)
	if err != nil {
		return Anchored{}, err
	}
	if prepared := preparedDocumentFor(ctx, artifactID); prepared != nil {
		if err := s.allowInject(ctx, websocket.InjectInfo{Room: artifactID, Op: websocket.OpApply}); err != nil {
			return Anchored{}, fmt.Errorf("%w: %w", websocket.ErrInjectRefused, err)
		}
		var tree *pmdoc.Node
		if fromStore {
			tx, _ := txFromContext(ctx)
			tree, err = s.preparedStoredTree(ctx, tx, prepared)
		} else {
			tree, err = s.docTree(ctx, artifactID)
		}
		if err != nil {
			return Anchored{}, err
		}
		anchored, err := readAnchored(tree, kind, id)
		if errors.Is(err, ErrAnchorMissing) {
			if mark := prepared.verify; mark != nil && mark.kind == kind && mark.id == id && mark.done {
				return Anchored{}, err
			}
			// The wait for the browser's update runs outside the transaction, under this read's
			// comment mark, before the next attempt reads again (Preparation.Again, awaitMark).
			prepared.verify = &preparedMark{kind: kind, id: id, commentMarks: commentMarks(ctx)}
			return Anchored{}, prepared.stale("the browser's marker has not arrived")
		}
		return anchored, err
	}
	updates := make(chan struct{}, 1)
	var unsubscribe func()
	err = s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		unsubscribe = doc.OnUpdate(func(_ []byte, _ any) {
			select {
			case updates <- struct{}{}:
			default:
			}
		})
	})
	if unsubscribe != nil {
		defer unsubscribe()
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return Anchored{}, err
	}
	if s.afterReadWarm != nil {
		s.afterReadWarm(artifactID)
	}

	wait, stop := s.markTimer(s.markWait)
	defer stop()
	final := false
	for {
		tree, err := s.anchorTree(ctx, artifactID, fromStore)
		if err != nil {
			return Anchored{}, err
		}
		anchored, err := readAnchored(tree, kind, id)
		if err == nil {
			return anchored, nil
		}
		if !errors.Is(err, ErrAnchorMissing) {
			return Anchored{}, err
		}
		if final {
			return Anchored{}, ErrAnchorMissing
		}
		if s.afterMarkMiss != nil {
			s.afterMarkMiss(artifactID)
		}

		select {
		case <-updates:
		case <-wait:
			final = true
		case <-ctx.Done():
			return Anchored{}, ctx.Err()
		}
	}
}

func (s *Service) awaitMark(ctx context.Context, artifactID string, mark *preparedMark) {
	if mark.commentMarks {
		ctx = WithCommentMarks(ctx)
	}
	_, _ = s.VerifyMark(ctx, artifactID, mark.kind, mark.id)
}

func wallMarkTimer(d time.Duration) (<-chan time.Time, func() bool) {
	timer := time.NewTimer(d)
	return timer.C, timer.Stop
}

func markTimerOn(c clock.Clock) func(time.Duration) (<-chan time.Time, func() bool) {
	if c == nil {
		return wallMarkTimer
	}
	return func(d time.Duration) (<-chan time.Time, func() bool) {
		timer := c.NewTimer(d)
		return timer.C(), timer.Stop
	}
}

func (s *Service) anchorTree(ctx context.Context, artifactID string, fromStore bool) (*pmdoc.Node, error) {
	if fromStore {
		return s.storedTree(ctx, artifactID)
	}
	return s.docTree(ctx, artifactID)
}

// BlockForQuote returns the stable block that contains the one matching quote.
// A quote spanning top-level siblings has no block identity.
func (s *Service) BlockForQuote(ctx context.Context, artifactID, quote string) (string, error) {
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return "", err
	}
	r, err := pmdoc.FindQuote(tree, quote, nil, nil)
	if err != nil {
		return "", err
	}
	return pmdoc.BlockIDForRange(tree, r)
}

// SuggestionKind returns the kind recorded on a verified browser or server suggestion mark. A
// projection reads it under WithCommentMarks on a closed issue too: of its thread root, where
// a reply projects, and of the comment's own mark, where its author's edit does.
func (s *Service) SuggestionKind(ctx context.Context, artifactID, id string) (string, error) {
	tree, err := s.docTree(commentMarkOperation(ctx), artifactID)
	if err != nil {
		return "", err
	}
	attrs, found := pmdoc.FindMarkAttrs(tree, string(MarkSuggestion), id)
	if !found {
		return "", ErrAnchorMissing
	}
	return suggestionKind(attrs, id)
}

// AcceptSuggestion applies the replacement for a suggestion mark.
func (s *Service) AcceptSuggestion(ctx context.Context, artifactID, id, replaceWith string, actor model.Actor) error {
	_, err := s.applySuggestion(context.WithValue(ctx, skippedAnchorRefreshKey{}, id), artifactID, id, replaceWith, actor, true)
	return err
}

// RejectSuggestion removes a suggestion mark and its inserted text when necessary.
func (s *Service) RejectSuggestion(ctx context.Context, artifactID, id string, actor model.Actor) error {
	_, err := s.applySuggestion(context.WithValue(ctx, skippedAnchorRefreshKey{}, id), artifactID, id, "", actor, false)
	return err
}

// RejectDeletedCommentSuggestion rejects the pending suggestion of a comment its author is
// deleting: the mark goes and an insert suggestion's text goes with it, as RejectSuggestion
// does. Its caller's joined transaction holds the document owner's lock and has decided under that
// lock that the comment is its author's to delete - the same standing a comment's own anchor
// writes have - and the caller marks the context it passes here as theirs (WithCommentMarks). So
// this reject runs as those writes run, owner-verified under the caller's mark
// (commentMarkOperation), and a closed issue's document takes it: a closed issue still takes the
// delete of its comment, and the suggestion's replacement text is the comment's text too, so it
// leaves the document with the body. Owner-verified, the write meets no closed refusal
// (allowInject); a comment's mark write, it forks the stored document cold (closedIssueCommentMark,
// readFork says why). RejectSuggestion is refused on a closed issue as it always was, and so is
// this reject under a context no caller marked.
//
// It answers the kind the suggestion's mark recorded: "insert", "replace" or "delete"
// (suggestionKind). Only an insert's mark wraps text the suggestion itself put in the document,
// which this reject takes out again (rejectedInsert); a replace's and a delete's wrap document
// text, which an accept would replace and a reject leaves. So only an insert's anchor quote, the
// text its mark wrapped, is a copy of the comment's own text.
//
// A retired document (RetireDocument), read under its owner's lock as ProjectMark reads it
// (retiredUnderOwnerLock), takes no new text, so its suggestion can never apply and stays in the
// frozen text: the reject writes nothing and answers ErrRetiredDocumentKeepsText. A transaction
// that holds its write to the document already read the document standing under that lock
// (joinLiveWrite), so it reads nothing again.
func (s *Service) RejectDeletedCommentSuggestion(ctx context.Context, artifactID, id string, actor model.Actor) (string, error) {
	retired, err := retiredOutsideLiveWrite(ctx, artifactID)
	if err != nil {
		return "", err
	}
	if retired {
		return "", ErrRetiredDocumentKeepsText
	}
	return s.applySuggestion(context.WithValue(commentMarkOperation(ctx), skippedAnchorRefreshKey{}, id), artifactID, id, "", actor, false)
}

func (s *Service) applySuggestion(ctx context.Context, artifactID, id, replaceWith string, actor model.Actor, accept bool) (string, error) {
	var kind string
	err := s.applyLive(ctx, artifactID, actor, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		since := authoredClock(ctx, artifactID, doc)
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		tree := valid.Node()
		range_, _, ok := pmdoc.FindMark(tree, string(MarkSuggestion), id)
		if !ok {
			return ErrAnchorOrphaned
		}
		attrs, ok := pmdoc.FindMarkAttrs(tree, string(MarkSuggestion), id)
		if !ok {
			return fmt.Errorf("%w: suggestion mark %q has no attributes", ErrDocSchema, id)
		}
		kind, err = suggestionKind(attrs, id)
		if err != nil {
			return err
		}

		splice := (accept && (kind == "replace" || kind == "delete")) || (!accept && kind == "insert")
		if !splice {
			var unmarkErr error
			transact(func(txn *crdt.Transaction) {
				unmarkErr = documentSchemaError(pmdoc.Unmark(txn, fragment, string(MarkSuggestion), id))
			})
			if unmarkErr != nil {
				return unmarkErr
			}
			return nil
		}

		write := func(next *pmdoc.Node, refused func(error) error) error {
			valid, err := pmdoc.ValidateDocument(next, "Update")
			if err != nil {
				return err
			}
			written := editBatch{tree: next, operations: 1}
			return recordInsertedText(ctx, artifactID, id, !accept, fragment, since, written.writes, func() error {
				var updateErr error
				transact(func(txn *crdt.Transaction) {
					updateErr = pmdoc.UpdateDocument(txn, fragment, valid, tree)
				})
				if refused != nil && errors.Is(updateErr, pmdoc.ErrSchema) {
					return refused(updateErr)
				}
				return updateErr
			})
		}
		if !accept {
			next, err := rejectedInsert(tree, id)
			if err != nil {
				return err
			}
			return write(next, nil)
		}

		with := pmdoc.LineFeeds(replaceWith)
		budget := pmdoc.NewWriteBudget()
		at, _ := pmdoc.ContainingTextblock(tree, range_.From)
		if err := refuseCutLink(tree, at, range_, with); err != nil {
			return err
		}
		code := at.Node.Type == "code_block"
		var replacement *pmdoc.Node
		if code {
			replacement = codeReplacement(acceptedCode(tree, with, at, range_))
		} else if replacement, err = inlineAware(with, edgesOf(at, range_), opensDocument(tree, range_.From), budget, tree); err != nil {
			return err
		}
		inline := code || isInlineDocument(replacement)
		if inline {
			anchors, spans := pmdoc.MarksCovering(tree, range_)
			pmdoc.AddMarks(replacement, slices.DeleteFunc(anchors, func(mark pmdoc.Mark) bool {
				markID, held := mark.Attrs.ID().Get()
				return mark.Type == string(MarkSuggestion) && held && markID == id
			}))
			pmdoc.AddSpanMarks(replacement, pmdoc.WithoutWholeLinkWrittenAsItsText(tree, spans, range_))
		}
		next, cut, err := valid.SpliceCut(range_, replacement)
		if err != nil {
			return acceptSpliceRefusal(err)
		}
		found, err := matchedBlocks(valid, range_)
		if err != nil {
			return err
		}
		if padsLikeTheBrowser(tree, range_, at, inline) {
			if next, err = padCutTables(next, found, cut, budget); err != nil {
				return acceptSpliceRefusal(err)
			}
		}
		backs := blockReadBacks{}
		if code {
			if err := refuseAcceptedCodeThatReshapes(valid, next, found, at, with, backs); err != nil {
				return err
			}
		}
		next = settleAccepted(valid, next, found, with)
		if err := refuseCodePipeInTableCell(valid, next, found, "replace_with", "replace_with", with, "reject the suggestion, or reply asking for text the cell can hold"); err != nil {
			return err
		}
		if !insideAsk(at) {
			if err := refuseUnreadableAccept(valid, next, found, range_, at, with, replacement, backs); err != nil {
				return err
			}
			if err := refuseReshapedAccept(valid, next, found, range_, at, with, replacement, backs); err != nil {
				return err
			}
		}
		if err := pmdoc.RepeatedBlockID(tree, next, replacement); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
		}
		if err := refuseBrokenAsks(tree, next); err != nil {
			return err
		}
		if err := refuseMisreadAccept(tree, next, with); err != nil {
			return err
		}
		return write(next, func(refusal error) error {
			return &ErrInvalidOp{Field: "replace_with", Reason: fmt.Sprintf(
				"replace_with %q leaves the document holding what this Dispatch build cannot write (%v); reject the suggestion", with, refusal,
			)}
		})
	})
	if err != nil {
		return "", err
	}
	return kind, nil
}

func refuseBrokenAsks(before, after *pmdoc.Node) error {
	unreadable, held := map[string]bool{}, map[string]int{}
	askReadability(before, func(id string, reason error) bool {
		unreadable[id] = unreadable[id] || reason != nil
		held[id]++
		return true
	})
	var refusal error
	written := map[string]int{}
	askReadability(after, func(id string, reason error) bool {
		written[id]++
		if reason != nil && (!unreadable[id] || written[id] > held[id]) {
			refusal = reason
		}
		return refusal == nil
	})
	if refusal != nil {
		return &ErrInvalidAskBlock{Reason: refusal}
	}
	return nil
}

func suggestionKind(attrs pmdoc.MarkAttrs, id string) (string, error) {
	suggestion, _ := attrs.Core.(pmdoc.SuggestionMarkAttrs)
	kind, held := suggestion.Kind.Get()
	if !held {
		if value, malformed := attrs.MalformedSuggestionKind(); malformed {
			return "", fmt.Errorf("%w: suggestion mark %q kind is %T", ErrDocSchema, id, value)
		}
		if suggestion.Kind.Present() {
			return "", fmt.Errorf("%w: suggestion mark %q kind is <nil>", ErrDocSchema, id)
		}
		return "replace", nil
	}
	switch kind {
	case "replace", "delete", "insert":
		return kind, nil
	default:
		return "", fmt.Errorf("%w: suggestion mark %q has kind %q", ErrDocSchema, id, kind)
	}
}

// ProjectMark writes a comment or suggestion record for Proof's margin projection. Under
// WithCommentMarks - a comment's own record, or its thread root's that a reply adds itself to -
// it is written on a closed issue's document too. A document that is retired (RetireDocument),
// read under its owner's lock (retiredUnderOwnerLock), is written nothing: a thread's resolve,
// reopen, edit and reply change the thread's own rows, and the retired document, which takes no new
// text, keeps the record it holds. A transaction that holds its write to the document already read
// the document standing under that lock (joinLiveWrite), which no retirement passes before the
// transaction ends, so it reads nothing again.
func (s *Service) ProjectMark(ctx context.Context, artifactID, markID string, record MarkRecord, actor model.Actor) error {
	if retired, err := retiredOutsideLiveWrite(ctx, artifactID); err != nil || retired {
		return err
	}
	plain, err := toPlain(record)
	if err != nil {
		return err
	}
	return s.applyMargin(commentMarkOperation(ctx), artifactID, actor, markID, plain)
}

func toPlain(record MarkRecord) (map[string]any, error) {
	if record.Replies == nil {
		record.Replies = []MarkReply{}
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	var plain map[string]any
	if err := json.Unmarshal(encoded, &plain); err != nil {
		return nil, err
	}
	return plain, nil
}

type anchorTarget struct {
	table      string
	artifactID string
	index      string
	open       string
}

var (
	asksAnchorTarget     = anchorTarget{table: "asks", artifactID: store.CanonicalUUID(`anchor->>'artifact_id'`), index: "asks_anchor_artifact_id", open: "state = 'open'"}
	commentsAnchorTarget = anchorTarget{table: "comments", artifactID: `(anchor->>'artifact_id')::uuid`, index: "comments_anchor_artifact", open: "not resolved"}

	anchorTargets = []anchorTarget{asksAnchorTarget, commentsAnchorTarget}
)

func (t anchorTarget) anchoredOn() string {
	return `anchor is not null and anchor->>'artifact_id' = $1 and ` + t.artifactID + ` = $1::uuid`
}

var (
	recordedAskMarksQuery = `
		select anchor, ` + commentMarkType(asksAnchorTarget.table) + `
		from ` + asksAnchorTarget.table + `
		where ` + asksAnchorTarget.anchoredOn() + `
	`
	recordedCommentMarksQuery = `
		select anchor, ` + commentMarkType(commentsAnchorTarget.table) + `
		from ` + commentsAnchorTarget.table + `
		where ` + commentsAnchorTarget.anchoredOn() + `
	`
)

func (s *Service) recordedMarkRefs(ctx context.Context, artifactID string) (map[pmdoc.MarkRef]struct{}, error) {
	recorded := make(map[pmdoc.MarkRef]struct{})
	q := s.queryFrom(ctx)
	asks, err := q.Query(ctx, recordedAskMarksQuery, artifactID)
	if err := collectRecordedMarks(recorded, asksAnchorTarget.table, asks, err); err != nil {
		return nil, err
	}
	comments, err := q.Query(ctx, recordedCommentMarksQuery, artifactID)
	if err := collectRecordedMarks(recorded, commentsAnchorTarget.table, comments, err); err != nil {
		return nil, err
	}
	return recorded, nil
}

func collectRecordedMarks(recorded map[pmdoc.MarkRef]struct{}, table string, rows pgx.Rows, err error) error {
	if err != nil {
		return fmt.Errorf("list recorded %s marks: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var encoded []byte
		var markType string
		if err := rows.Scan(&encoded, &markType); err != nil {
			return fmt.Errorf("scan recorded %s mark: %w", table, err)
		}
		var anchor model.Anchor
		if err := model.DecodeAnchor(encoded, &anchor); err != nil {
			return fmt.Errorf("decode recorded %s mark: %w", table, err)
		}
		if anchor.MarkID != "" {
			recorded[pmdoc.MarkRef{Type: markType, ID: anchor.MarkID}] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list recorded %s marks: %w", table, err)
	}
	return nil
}

func (s *Service) sweepUnrecordedMarks(room string, tree *pmdoc.Node) {
	recordedRefs, err := s.recordedMarkRefs(context.Background(), room)
	if err != nil {
		s.log().Error("dispatch: list recorded marks for sweep", "room", room, "error", err)
		return
	}
	now := s.now()
	marks := pmdoc.ListMarks(tree)
	seen := make(map[pmdoc.MarkRef]struct{})
	var expired []pmdoc.MarkRef
	var next time.Duration
	state := s.lockState(room)
	var authors map[string]struct{}
	if len(state.unrecorded) > 0 {
		authors = connectedMarkAuthors(state.connected)
	}
	for _, mark := range marks {
		if mark.Type != string(MarkAsk) && mark.Type != string(MarkComment) && mark.Type != string(MarkSuggestion) {
			continue
		}
		seen[mark.MarkRef] = struct{}{}
		if _, found := recordedRefs[mark.MarkRef]; found {
			delete(state.unrecorded, mark.MarkRef)
			continue
		}
		firstSeen, seenBefore := state.unrecorded[mark.MarkRef]
		_, writing := authors[mark.By]
		if writing || !seenBefore {
			firstSeen = now
			state.unrecorded[mark.MarkRef] = firstSeen
		}
		since := firstSeen
		if left, away := state.departed[mark.By]; away && left.After(since) {
			since = left
		}
		age := now.Sub(since)
		if age >= s.unrecordedMarkTTL {
			expired = append(expired, mark.MarkRef)
		} else if wait := s.unrecordedMarkTTL - age; next == 0 || wait < next {
			next = wait
		}
	}
	for mark := range state.unrecorded {
		if _, found := seen[mark]; !found {
			delete(state.unrecorded, mark)
		}
	}
	for author, left := range state.departed {
		if now.Sub(left) >= s.unrecordedMarkTTL {
			delete(state.departed, author)
		}
	}
	if next > 0 {
		s.scheduleSettleAfterLocked(room, state, next)
	}
	s.unlockState(room, state)
	if len(expired) == 0 {
		return
	}
	if err := s.unmarkExpired(room, expired); err != nil {
		s.log().Error("dispatch: sweep unrecorded marks", "room", room, "error", err)
	}
}

func connectedMarkAuthors(connected map[uint64]model.Actor) map[string]struct{} {
	var authors map[string]struct{}
	for _, actor := range connected {
		if actor.Kind != "user" || actor.ID == "" {
			continue
		}
		if authors == nil {
			authors = make(map[string]struct{}, 2*len(connected))
		}
		authors[actor.ID] = struct{}{}
		authors[ActorRef(actor)] = struct{}{}
	}
	return authors
}

func recordMarkAuthorDeparture(state *roomState, actor model.Actor, now time.Time) {
	if actor.Kind != "user" || actor.ID == "" {
		return
	}
	for _, other := range state.connected {
		if other.Kind == actor.Kind && other.ID == actor.ID {
			return
		}
	}
	state.departed[actor.ID] = now
	state.departed[ActorRef(actor)] = now
}

func forgetMarkAuthorDeparture(state *roomState, actor model.Actor) {
	if actor.Kind != "user" || actor.ID == "" {
		return
	}
	delete(state.departed, actor.ID)
	delete(state.departed, ActorRef(actor))
}

func (s *Service) unmarkExpired(room string, expired []pmdoc.MarkRef) error {
	var sweepErr error
	err := s.srv.Apply(context.Background(), room, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		transact, release := s.serviceTransact(transact)
		defer release()
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(txn *crdt.Transaction) {
			fresh, readErr := treeOfTransaction(txn, fragment)
			if readErr != nil {
				sweepErr = readErr
				return
			}
			for _, mark := range expired {
				if _, _, found := pmdoc.FindMark(fresh, mark.Type, mark.ID); !found {
					continue
				}
				if err := pmdoc.Unmark(txn, fragment, mark.Type, mark.ID); err != nil {
					sweepErr = documentSchemaError(err)
					return
				}
			}
		})
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		sweepErr = err
	}
	return sweepErr
}

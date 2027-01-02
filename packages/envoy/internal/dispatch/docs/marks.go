package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/sentence"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type MarkKind string

const (
	MarkAsk        MarkKind = "dispatchAsk"
	MarkComment    MarkKind = "proofComment"
	MarkSuggestion MarkKind = "proofSuggestion"
)

type MarkSpec struct {
	Kind       MarkKind
	ID         string
	By         model.Actor
	BlockRange *model.AnchorBlockRange
}

type MarkReply struct {
	By   MarkAuthor `json:"by"`
	Text string     `json:"text"`
	At   string     `json:"at"`
}

type MarkRecord struct {
	Kind      string      `json:"kind"`
	By        MarkAuthor  `json:"by"`
	CreatedAt string      `json:"createdAt"`
	Text      string      `json:"text"`
	Resolved  bool        `json:"resolved"`
	Replies   []MarkReply `json:"replies"`
	Content   string      `json:"content,omitempty"`
	Status    string      `json:"status,omitempty"`
}

var (
	ErrAnchorMissing            = errors.New("anchor mark is not in the document")
	ErrAnchorOrphaned           = errors.New("anchor mark no longer exists")
	ErrRetiredDocumentKeepsText = errors.New("a retired document keeps the suggestion in its text")
)

func ActorRef(actor model.Actor) string {
	return actor.Kind + ":" + actor.ID
}

// MarkAuthor names who wrote a mark or its record. It is a type of its own so that ActorRef, which names an agent,
// cannot be stored in its place.
type MarkAuthor string

// MarkAuthorOf names actor for a mark or its record. Everybody who opens the document gets both as they are stored,
// and some may not see the agent, so an agent gets the word that the editor has for a mark without a writer.
func MarkAuthorOf(actor model.Actor) MarkAuthor {
	if actor.Kind == "session" {
		return "unknown"
	}
	return MarkAuthor(ActorRef(actor))
}

func (m MarkSpec) pmMark() pmdoc.Mark {
	id, by := pmdoc.Some(m.ID), pmdoc.Some(string(MarkAuthorOf(m.By)))
	var core pmdoc.CoreMarkAttrs = pmdoc.RecordMarkAttrs{ID: id, By: by}
	if m.Kind == MarkSuggestion {
		core = pmdoc.SuggestionMarkAttrs{ID: id, By: by, Kind: pmdoc.Some("replace")}
	}
	return pmdoc.Mark{Type: string(m.Kind), Attrs: pmdoc.MarkAttrs{Core: core}}
}

func (s *Service) VerifyQuoteSnapshot(ctx context.Context, artifactID string, encoded []byte) error {
	ctx = commentMarkOperation(ctx)
	stale := fmt.Errorf("%w: the document changed. Select the text again to quote it", ErrAnchorOrphaned)
	expected, err := crdt.DecodeSnapshot(encoded)
	if err != nil {
		return stale
	}
	if err := s.JoinWrite(ctx, artifactID); err != nil {
		return err
	}
	doc, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return err
	}
	if !crdt.EqualSnapshots(expected, crdt.CaptureSnapshot(doc)) {
		return stale
	}
	return nil
}

// Anchored is what an anchor stores of a mark. VerifyMark's answer also names, for JoinMark, the room that it read the mark
// in, and no room where it read the store.
type Anchored struct {
	Quote   string
	BlockID string

	room *roomCursor
}

func (s *Service) MarkQuote(ctx context.Context, artifactID string, mark MarkSpec, quote string, occurrence *int) (Anchored, error) {
	if mark.Kind == MarkComment {
		ctx = commentMarkOperation(ctx)
	}
	var asRead *pmdoc.Node
	err := s.applyLiveOperation(ctx, artifactID, mark.By, liveWriteOptions{asRead: &asRead, marksAlone: new(true)}, withoutPrevious(func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		tree := valid.Node()
		if err := checkReviewedDocument(ctx, cmp.Or(asRead, tree), ""); err != nil {
			return err
		}

		var markErr error
		transact(func(txn *crdt.Transaction) {
			if selected := mark.BlockRange; selected != nil {
				r, err := valid.BlockQuoteRange(selected.BlockID, selected.From, selected.To, selected.Quote)
				if errors.Is(err, pmdoc.ErrTargetNotFound) {
					markErr = fmt.Errorf("%w: the selected text changed. Select it again to comment", ErrAnchorOrphaned)
				} else if err != nil {
					markErr = err
				} else if err := pmdoc.MarkRange(txn, fragment, r, mark.pmMark()); err != nil {
					markErr = documentSchemaError(err)
				}
				return
			}
			_, markErr = markQuoteInTxn(txn, fragment, tree, quote, occurrence, mark)
		})
		return markErr
	}))
	if err != nil {
		return Anchored{}, err
	}
	return readWrittenAnchor(ledgerFrom(ctx).writtenRendering(artifactID).tree, mark)
}

type previewAskAnchorKey struct{}

// PreviewAskAnchor checks the stored document and applies a new mark only to the private copy.
func (s *Service) PreviewAskAnchor(ctx context.Context, artifactID string, input model.AnchorInput, actor model.Actor) error {
	loaded, err := s.persistence.LoadDocument(context.WithValue(ctx, previewAskAnchorKey{}, true), artifactID)
	if err != nil {
		return err
	}
	doc := loaded.Doc
	if doc == nil {
		doc = newDocumentCopy()
	}
	before, err := s.readForkTree(doc)
	if err != nil {
		return err
	}
	if input.Quote == nil {
		_, err := readAnchored(before.Node(), MarkAsk, *input.MarkID)
		return err
	}
	if err := checkReviewedDocument(ctx, before.Node(), ""); err != nil {
		return err
	}
	mark := MarkSpec{Kind: MarkAsk, ID: uuid.NewString(), By: actor}
	fragment := doc.GetXmlFragment(fragmentName)
	var markErr error
	doc.Transact(func(txn *crdt.Transaction) {
		_, markErr = markQuoteInTxn(txn, fragment, before.Node(), *input.Quote, input.Occurrence, mark)
	})
	if markErr != nil {
		return markErr
	}
	after, err := s.readForkTree(doc)
	if err != nil {
		return err
	}
	if err := (anchorWatch{before: before.Node(), after: after.Node()}).refusal(); err != nil {
		return err
	}
	_, err = readWrittenAnchor(after.Node(), mark)
	return err
}

func readWrittenAnchor(tree *pmdoc.Node, mark MarkSpec) (Anchored, error) {
	anchored, err := readAnchored(tree, mark.Kind, mark.ID)
	if errors.Is(err, ErrAnchorMissing) {
		return Anchored{}, fmt.Errorf("%w: written mark %q is missing", ErrDocSchema, mark.ID)
	}
	return anchored, err
}

func readAnchored(tree *pmdoc.Node, kind MarkKind, id string) (Anchored, error) {
	row := pmdoc.PlaceRow{Mark: pmdoc.MarkRef{Type: string(kind), ID: id}}
	place, found, err := pmdoc.NewPlaceFinder(pmdoc.NewQuoteFinder(tree), []pmdoc.PlaceRow{row}).Find(row)
	if err != nil {
		return Anchored{}, documentSchemaError(err)
	}
	if !found {
		return Anchored{}, ErrAnchorMissing
	}
	block, err := blockNamedFor(tree, place.Range)
	return Anchored{Quote: anchorQuote(place.Quote), BlockID: block}, err
}

func blockNamedFor(tree *pmdoc.Node, place pmdoc.Range) (string, error) {
	blocks, ids, err := pmdoc.BlockIDsForRanges(tree, []pmdoc.Range{place})
	if err != nil {
		return "", err
	}
	if block := anchorBlockAfter(markRecord{kind: markFound, at: blocks[0]}, false, nil, ids); block != nil {
		return *block, nil
	}
	return "", nil
}

func anchorQuote(covered string) string {
	return lineending.ToLF(covered)
}

type ErrQuoteTakesNoMark struct {
	Kind  MarkKind
	Place string
}

func (e *ErrQuoteTakesNoMark) Error() string {
	noun := anchorKinds[string(e.Kind)]
	if e.Kind == MarkAsk {
		noun = "question"
	}
	return fmt.Sprintf("A %s cannot stand on text in %s. Quote a paragraph or a heading beside it.", noun, e.Place)
}

func markQuoteInTxn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, doc *pmdoc.Node, quote string, occurrence *int, spec MarkSpec) (pmdoc.Range, error) {
	range_, err := pmdoc.FindQuote(doc, quote, occurrence)
	if err != nil {
		return pmdoc.Range{}, err
	}
	if err := pmdoc.MarkRange(txn, fragment, range_, spec.pmMark()); err != nil {
		var notAllowed *pmdoc.MarkNotAllowedError
		if errors.As(err, &notAllowed) {
			return pmdoc.Range{}, &ErrQuoteTakesNoMark{Kind: spec.Kind, Place: notAllowed.Place()}
		}
		return pmdoc.Range{}, documentSchemaError(err)
	}
	return range_, nil
}

func (s *Service) VerifyMark(ctx context.Context, artifactID string, kind MarkKind, id string) (Anchored, error) {
	if kind == MarkComment {
		ctx = commentMarkOperation(ctx)
	}
	fromStore, err := s.closedIssueCommentAnchor(ctx, s.queryFrom(ctx), artifactID)
	if err != nil {
		return Anchored{}, err
	}
	updates := make(chan struct{}, 1)
	var unsubscribe func()
	err = s.whileRoomLoads(ctx, artifactID, func() error {
		return s.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
			unsubscribe = doc.OnUpdate(func(_ []byte, _ any) {
				select {
				case updates <- struct{}{}:
				default:
				}
			})
		})
	})
	if unsubscribe != nil {
		defer unsubscribe()
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return Anchored{}, err
	}
	s.serviceSeams.runAfterReadWarm(artifactID)

	wait, stop := s.markTimer(s.markWait)
	defer stop()
	final := false
	for {
		tree, room, err := s.anchorTree(ctx, artifactID, fromStore)
		if err != nil {
			return Anchored{}, err
		}
		anchored, err := readAnchored(tree, kind, id)
		if err == nil {
			anchored.room = room
			return anchored, nil
		}
		if !errors.Is(err, ErrAnchorMissing) {
			return Anchored{}, err
		}
		if final {
			return Anchored{}, ErrAnchorMissing
		}
		s.serviceSeams.runAfterMarkMiss(artifactID)

		select {
		case <-updates:
		case <-wait:
			final = true
		case <-ctx.Done():
			return Anchored{}, ctx.Err()
		}
	}
}

// JoinMark joins the transaction to the document's write and answers what the anchor of a mark that VerifyMark found
// stores. That is VerifyMark's own answer where it read the store or the room that the write copies: a later refresh
// then records each move of the mark since. A room can fail to save and close between the two calls, and then nothing
// stores what VerifyMark read there, so JoinMark reads the mark again from the write's copy. A mark that the copy lacks is
// refused at once, since a wait would hold the document's writer.
func (s *Service) JoinMark(ctx context.Context, artifactID string, kind MarkKind, id string, verified Anchored) (Anchored, error) {
	if err := s.JoinWrite(ctx, artifactID); err != nil {
		return Anchored{}, err
	}
	if verified.room == nil {
		return verified, nil
	}
	ctx = commentMarkOperation(ctx)
	if _, err := s.joinRead(ctx, artifactID); err != nil {
		return Anchored{}, err
	}
	if joinedLiveWrite(ctx, artifactID).point.cursor == verified.room {
		return verified, nil
	}
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return Anchored{}, err
	}
	anchored, err := readAnchored(tree, kind, id)
	if errors.Is(err, ErrAnchorMissing) {
		return Anchored{}, fmt.Errorf("%w: mark %q is not in the document that the write joined", ErrServiceUnavailable, id)
	}
	return anchored, err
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

func (s *Service) anchorTree(ctx context.Context, artifactID string, fromStore bool) (*pmdoc.Node, *roomCursor, error) {
	if fromStore {
		tree, err := s.storedTree(ctx, artifactID)
		return tree, nil, err
	}
	return s.docTreeAndRoom(ctx, artifactID)
}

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

// AcceptedSuggestion is what an accept changed.
type AcceptedSuggestion struct {
	Sentence string
	Before   VersionBefore
}

// VersionBefore is the latest version from before an accept. Exact says that it holds the text that the accept read.
type VersionBefore struct {
	Number int
	Exact  bool
}

// AcceptSuggestion applies the replacement for a suggestion mark. The replacement is the
// suggestion's own, text the server already holds, so no count of deletes is judged for it
// (withCallerContent).
func (s *Service) AcceptSuggestion(ctx context.Context, artifactID, commentID, markID, replaceWith string, actor model.Actor) (AcceptedSuggestion, error) {
	var accepted AcceptedSuggestion
	if _, err := s.applySuggestion(ctx, artifactID, commentID, markID, replaceWith, actor, &accepted); err != nil {
		return AcceptedSuggestion{}, err
	}
	return accepted, nil
}

func (s *Service) RejectSuggestion(ctx context.Context, artifactID, commentID, markID string, actor model.Actor) error {
	_, err := s.applySuggestion(ctx, artifactID, commentID, markID, "", actor, nil)
	return err
}

type replaceSuggestionOnlyKey struct{}

func WithReplacementRejection(ctx context.Context) context.Context {
	return context.WithValue(ctx, replaceSuggestionOnlyKey{}, true)
}

var ErrSuggestionNoLongerReplacement = errors.New("the suggestion no longer marks a replacement")

func (s *Service) RejectDeletedCommentSuggestion(ctx context.Context, artifactID, commentID, markID string, actor model.Actor) (string, error) {
	retired, err := retiredOutsideLiveWrite(ctx, artifactID)
	if err != nil {
		return "", err
	}
	if retired {
		return "", ErrRetiredDocumentKeepsText
	}
	return s.applySuggestion(commentMarkOperation(ctx), artifactID, commentID, markID, "", actor, nil)
}

func (s *Service) applySuggestion(ctx context.Context, artifactID, commentID, id, replaceWith string, actor model.Actor, accepted *AcceptedSuggestion) (string, error) {
	accept := accepted != nil
	var kind string
	var marksAlone bool
	err := s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{decidedComment: commentID, marksAlone: &marksAlone}, func(doc *crdt.Doc, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		since := authoredClock(ctx, artifactID, doc)
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		tree := valid.Node()
		ref := pmdoc.MarkRef{Type: string(MarkSuggestion), ID: id}
		attrs, ok := pmdoc.FindMarkAttrs(tree, ref.Type, id)
		if !ok {
			return ErrAnchorOrphaned
		}
		kind, err = suggestionKind(attrs, id)
		if err != nil {
			return err
		}
		if !accept && kind != "replace" && ctx.Value(replaceSuggestionOnlyKey{}) == true {
			return ErrSuggestionNoLongerReplacement
		}

		if accept {
			if accepted.Before, err = versionBefore(ctx, artifactID, previous); err != nil {
				return err
			}
		}
		splice := (accept && (kind == "replace" || kind == "delete")) || (!accept && kind == "insert")
		marksAlone = !splice
		if !splice {
			if accept {
				words := pmdoc.MarkSpans(tree, ref.Type, id)
				accepted.Sentence = sentence.After(tree, tree, pmdoc.Range{From: words[0].From, To: words[len(words)-1].To})
			}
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
			next = withWrittenBlockIDs(tree, next)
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

		row, err := s.suggestionPlaceRow(ctx, commentID, ref)
		if err != nil {
			return err
		}
		place, found, err := pmdoc.NewPlaceFinder(valid.QuoteFinder(), []pmdoc.PlaceRow{row}).Find(row)
		switch {
		case err != nil:
			return documentSchemaError(err)
		case !found:
			return ErrAnchorOrphaned
		case len(place.Beside) > 0:
			return &ErrInvalidOp{Field: "anchor", Reason: "other text carries the mark of the suggestion too, " +
				"and accepting it would replace only a part of that text; reject the suggestion, or make it again on the text to replace"}
		case place.Torn:
			return &ErrInvalidOp{Field: "anchor", Reason: refusedUnshown + "; reject the suggestion, or make it again without it"}
		}
		with := pmdoc.LineFeeds(replaceWith)
		next, err := acceptedSuggestionTree(valid, place.Range, id, with)
		if err != nil {
			return err
		}
		next, _ = pmdoc.KeepMarksWithin(next, map[pmdoc.MarkRef][]pmdoc.Range{ref: nil})
		accepted.Sentence = sentence.After(tree, next, place.Range)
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

func withWrittenBlockIDs(before, after *pmdoc.Node) *pmdoc.Node {
	after = after.Clone()
	first := 0
	for first < len(before.Children) && first < len(after.Children) &&
		before.Children[first].EqualWithBlockIDs(after.Children[first]) {
		first++
	}
	last, behind := len(after.Children)-1, len(before.Children)-1
	for last >= first && behind >= first && before.Children[behind].EqualWithBlockIDs(after.Children[last]) {
		last, behind = last-1, behind-1
	}
	pmdoc.StampMissingBlockIDs(after, after.Children[first:last+1]...)
	return after
}

func versionBefore(ctx context.Context, artifactID string, previous func() (*pmdoc.RenderedDocument, error)) (VersionBefore, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return VersionBefore{}, errUnjoined
	}
	was, err := previous()
	if err != nil {
		return VersionBefore{}, err
	}
	latest, err := latestVersion(ctx, tx, artifactID)
	if err != nil {
		return VersionBefore{}, err
	}
	exact, err := latest.holdsNow(ctx, tx, artifactID, was.Markdown)
	if err != nil {
		return VersionBefore{}, err
	}
	return VersionBefore{Number: latest.Number, Exact: exact}, nil
}

const refusedUnshown = "something that the suggestion does not show, such as other words or a picture, stands between its words, " +
	"and accepting it would remove that"

func (s *Service) suggestionPlaceRow(ctx context.Context, commentID string, ref pmdoc.MarkRef) (pmdoc.PlaceRow, error) {
	if commentID == "" {
		return pmdoc.PlaceRow{Mark: ref}, nil
	}
	var encoded []byte
	if err := s.queryFrom(ctx).QueryRow(ctx, `select anchor from comments where id = $1`, commentID).Scan(&encoded); err != nil {
		return pmdoc.PlaceRow{}, fmt.Errorf("read the anchor of suggestion %s: %w", commentID, err)
	}
	row := anchoredMark{id: commentID, markType: ref.Type}
	if err := model.DecodeAnchor(encoded, &row.anchor); err != nil {
		return pmdoc.PlaceRow{}, fmt.Errorf("decode the anchor of suggestion %s: %w", commentID, err)
	}
	return placeRowOf(row, row.anchor.BlockID), nil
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

func (s *Service) ProjectMark(ctx context.Context, artifactID, markID string, record MarkRecord, actor model.Actor) error {
	if retired, err := retiredOutsideLiveWrite(ctx, artifactID); err != nil || retired {
		return err
	}
	return s.applyMargin(commentMarkOperation(ctx), artifactID, actor, markID, record)
}

func toPlain(record MarkRecord) (any, error) {
	if record.Replies == nil {
		record.Replies = []MarkReply{}
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	var plain any
	if err := json.Unmarshal(encoded, &plain); err != nil {
		return nil, err
	}
	return plain, nil
}

type anchorTarget struct {
	table        string
	from         string
	artifactID   string
	clearedIndex string
	blockIndex   string
	open         string
	follows      string
}

var (
	asksAnchorTarget = anchorTarget{
		table: "asks", from: askrows.Unchecked(askrows.ID, askrows.Anchor, askrows.RowOpen, askrows.CreatedAt) + ` a`,
		artifactID:   store.CanonicalUUID(`anchor->>'artifact_id'`),
		clearedIndex: "asks_anchor_cleared", blockIndex: "asks_anchor_block_id_idx", open: "row_open", follows: "true",
	}
	commentsAnchorTarget = anchorTarget{
		table: "comments", from: "comments", artifactID: `(anchor->>'artifact_id')::uuid`,
		clearedIndex: "comments_anchor_cleared", blockIndex: "comments_anchor_block_id_idx", open: "not resolved",
		follows: "suggestion->>'accepted' is null",
	}

	anchorTargets = []anchorTarget{asksAnchorTarget, commentsAnchorTarget}
)

const namingABlock = `anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null`

func (t anchorTarget) anchoredOn() string {
	return `anchor is not null and anchor->>'artifact_id' = $1 and ` + t.artifactID + ` = $1::uuid`
}

var (
	recordedAskMarksQuery = `
		select anchor, ` + commentMarkType(asksAnchorTarget.table) + `
		from ` + asksAnchorTarget.from + `
		where ` + asksAnchorTarget.anchoredOn() + `
	`
	recordedCommentMarksQuery = `
		select anchor, ` + commentMarkType(commentsAnchorTarget.table) + `
		from ` + commentsAnchorTarget.from + `
		where ` + commentsAnchorTarget.anchoredOn() + ` and ` + commentsAnchorTarget.follows + `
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

func (s *Service) sweepUnrecordedMarks(room string, settled uint64, tree *pmdoc.Node) {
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
		if state.roomGeneration != settled {
			next = min(next, s.settlePauseLocked(room, state))
		}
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

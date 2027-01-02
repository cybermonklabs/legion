package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func SeedRendering(markdown string) (string, error) {
	parsed, read, err := pmdoc.ParseWrittenToCheck(markdown)
	checked, size, err := checkedInput(markdown, parsed, read, err)
	if err != nil {
		return "", err
	}
	seeded, err := seedOf(checked.tree, func() (renderedTree, error) { return fittedRendering(checked, size, notInTransaction) })
	return seeded.markdown, err
}

func seedRendering(markdown string, working stillWorking) (seeded renderedTree, read pmdoc.WrittenReadBack, err error) {
	written, _, read, err := parseWrittenReplacing(nil, markdown)
	if err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	seeded, err = seedOf(written.tree, func() (renderedTree, error) { return wholeDocumentRendering(written, working) })
	if err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	if seeded.droppedLinks > 0 {
		read = pmdoc.WrittenReadBack{}
	}
	read = seeded.readAs(read)
	return seeded, read, nil
}

func seedOf(tree *pmdoc.Node, rendered func() (renderedTree, error)) (renderedTree, error) {
	if err := validateWrittenAskBlocks(tree); err != nil {
		return renderedTree{}, &ErrInvalidAskBlock{Reason: err}
	}
	seeded, err := rendered()
	if err != nil {
		return renderedTree{}, err
	}
	if _, err := refuseBlockText(seeded.tree, nil); err != nil {
		return renderedTree{}, err
	}
	return seeded, nil
}

func wholeDocumentRendering(whole renderedTree, working stillWorking) (renderedTree, error) {
	if err := working(); err != nil {
		return renderedTree{}, err
	}
	return fittedRendering(whole, renderingOf(whole.markdown), working)
}

func fittedRendering(whole renderedTree, size rendering, working stillWorking) (renderedTree, error) {
	err := weigh(renderingOf(""), size)
	if err != nil {
		_, whole, err = fitWithoutImageLinks(&renderingRefusal{err}, renderedTree{}, whole, working)
	}
	return whole, err
}

func ReplacementRendering(markdown string) (string, error) {
	parsed, read, err := pmdoc.ParseWrittenAsReplacement(markdown)
	checked, _, err := checkedInput(markdown, parsed, read, err)
	return checked.markdown, err
}

type textRefusalError struct{ error }

func (e *textRefusalError) Unwrap() error { return e.error }

func (s *Service) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error) {
	ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	anchors, err := s.openAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return Stored{}, err
	}
	by := dropperOf(ctx, actor)
	var canonical string
	var read pmdoc.WrittenReadBack
	var unchanged bool
	var written renderedTree
	var orphans int
	var whole wholeText
	var roomRemovals map[string]map[string]heldRemoval
	err = s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{rendered: &written, stamp: &whole.stamp, capRebuild: capRebuildUpload}, func(doc *crdt.Doc, start pmdoc.ValidDocument, before func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
		unchanged, roomRemovals, orphans = false, nil, 0
		fragment := doc.GetXmlFragment(fragmentName)
		valid, err := startTree(start, doc)
		current := valid.Node()
		var currentMarkdown string
		if err == nil {
			var was *pmdoc.RenderedDocument
			if was, err = before(); err == nil {
				currentMarkdown = was.Markdown
			}
		}
		repairing := errors.Is(err, ErrDocOutsideSchema)
		if err != nil && !repairing {
			return err
		}
		if repairing {
			current = nil
		}
		if repairing {
			if precondition.ChecksContent() {
				return ErrPreconditionUnavailable
			}
		} else if !precondition.ChecksContent() {
			return ErrPreconditionRequired
		} else if err := checkEditPrecondition(current, *precondition); err != nil {
			return err
		}
		working := s.stillWorkingIn(ctx)
		if err := working(); err != nil {
			return err
		}
		upload, err := readUpload(pmdoc.ParseWritten, current, markdown)
		if err != nil {
			return err
		}
		if err := working(); err != nil {
			return err
		}
		if upload, err = upload.withoutImageLinksWhereTooLarge(markdown, currentMarkdown, working); err != nil {
			return err
		}
		current, written, read = upload.live, upload.stored, upload.read
		target := written.tree
		canonical = written.markdown
		if repairing {
			if err := validateWrittenAskBlocks(target); err != nil {
				return &ErrInvalidAskBlock{Reason: err}
			}
			if err := s.refuseDroppedAskBlocks(ctx, artifactID, target, by); err != nil {
				return err
			}
		} else {
			if err := refuseChangedAsks(current, target, readWrittenAskBlockStrictly, newAskMarkdown()); err != nil {
				return &ErrInvalidAskBlock{Reason: err}
			}
			if dropped := droppedAskBlocks(current, target); len(dropped) > 0 {
				if err := answerDroppedAnsweredAsks(ctx, s.queryFrom(ctx), artifactID, target, droppedBlock(dropped), by, false); err != nil {
					return err
				}
			}
			authors, err := s.pendingRoomAuthors(ctx, tx, artifactID, joinedLiveWrite(ctx, artifactID))
			if err == nil {
				roomRemovals, err = ledgerFrom(ctx).captureRemovals(func() error {
					return holdRoomRemovals(ctx, tx, artifactID, current, authors)
				})
			}
			if err != nil {
				return err
			}
		}
		whole = wholeText{markdown: canonical, schemaVersion: pmdoc.DocumentSince(target), repaired: repairing}
		if !repairing && currentMarkdown == canonical {
			unchanged = true
			return nil
		}
		whole.layout = written.layout
		type reanchor struct {
			mark  anchoredMark
			place pmdoc.Range
			attrs pmdoc.MarkAttrs
		}
		reanchors := make([]reanchor, 0, len(anchors))
		var decided map[anchorRowKey]markRecord
		if !repairing && len(anchors) > 0 {
			stands, err := upload.stands.In(current, target)
			if err != nil {
				return err
			}
			placing := uploadAnchors{
				live: current, target: target, stands: stands, aligned: upload.stands,
				liveQuotes: valid.QuoteFinder(), uploaded: pmdoc.NewQuoteFinder(target),
			}
			chosen, err := placing.choose(anchors)
			if err != nil {
				return err
			}
			var places map[pmdoc.MarkRef][]pmdoc.Range
			if places, decided, orphans, err = placing.decide(anchors, chosen); err != nil {
				return err
			}
			for _, mark := range anchors {
				ref := mark.markRef()
				for _, place := range places[ref] {
					reanchors = append(reanchors, reanchor{mark: mark, place: place, attrs: chosen[placeRowOf(mark, mark.anchor.BlockID)].attrs})
				}
				delete(places, ref)
			}
			if err := working(); err != nil {
				return err
			}
		}
		write := target
		if len(reanchors) > 0 {
			if write, err = markedOnScratch(target, func(txn *crdt.Transaction, writer *pmdoc.MarkWriter) error {
				for _, reanchor := range reanchors {
					mark := pmdoc.Mark{Type: reanchor.mark.markType, Attrs: reanchor.attrs}
					refused := writer.Mark(txn, reanchor.place, mark)
					if refused == nil || errors.Is(refused, pmdoc.ErrTargetNotFound) {
						continue
					}
					return reanchorError(reanchor.mark, refused)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if held := joinedLiveWrite(ctx, artifactID); held != nil {
			ledgerFrom(ctx).stageUploadVerdicts(held, anchors, decided)
		}
		if err := working(); err != nil {
			return err
		}
		var updateErr error
		transact(func(transaction *crdt.Transaction) {
			if length := fragment.Len(); repairing && length > 0 {
				fragment.Delete(transaction, 0, length)
			}
			updateErr = writeJudged(transaction, fragment, write)
		})
		return updateErr
	})
	if err != nil && !(unchanged && errors.Is(err, websocket.ErrNoChanges)) {
		var refused *textRefusalError
		if errors.As(err, &refused) {
			return Stored{}, refused.error
		}
		return Stored{}, wrapUnlessTooLarge(err, "replace live document")
	}
	ledger := ledgerFrom(ctx)
	ledger.uploaded(artifactID, orphans)
	ledger.stageRemovals(roomRemovals)
	ledger.wroteReadBack(artifactID, read)
	if err := ledger.wroteWholeText(ctx, tx, artifactID, whole, written.tree); err != nil {
		return Stored{}, err
	}
	return Stored{Markdown: canonical, Tree: written.tree}, nil
}

func markedOnScratch(target *pmdoc.Node, mark func(txn *crdt.Transaction, writer *pmdoc.MarkWriter) error) (*pmdoc.Node, error) {
	scratch := newDocumentCopy()
	fragment := scratch.GetXmlFragment(fragmentName)
	var marked *pmdoc.Node
	err := scratch.TransactE(func(txn *crdt.Transaction) error {
		if err := writeJudged(txn, fragment, target); err != nil {
			return err
		}
		if err := mark(txn, pmdoc.NewMarkWriter(fragment)); err != nil {
			return err
		}
		var err error
		marked, err = pmdoc.ReadInTransaction(txn, fragment)
		return err
	})
	return marked, err
}

var anchorKinds = map[string]string{
	string(MarkAsk):        "ask",
	string(MarkComment):    "comment",
	string(MarkSuggestion): "suggestion",
}

func reanchorError(mark anchoredMark, causes ...error) error {
	kind, named := anchorKinds[mark.markType]
	places := make([]refusedPlace, 0, len(causes))
	for _, cause := range causes {
		var notAllowed *pmdoc.MarkNotAllowedError
		if !named || !errors.As(cause, &notAllowed) {
			return fmt.Errorf("%w: re-anchor %s %s: %v", ErrDocSchema, mark.markType, mark.anchor.MarkID, errors.Join(causes...))
		}
		place := notAllowed.Place()
		if index := slices.IndexFunc(places, func(seen refusedPlace) bool { return seen.singular == place }); index >= 0 {
			if !slices.Contains(places[index].at, notAllowed.At) {
				places[index].at = append(places[index].at, notAllowed.At)
			}
			continue
		}
		places = append(places, refusedPlace{singular: place, plural: notAllowed.PlacePlural(), at: []int{notAllowed.At}})
	}
	them, distinct := "it", 0
	for _, place := range places {
		distinct += len(place.at)
	}
	if distinct > 1 {
		them = "them"
	}
	counted := make([]string, len(places))
	for index, place := range places {
		counted[index] = place.String()
	}
	return fmt.Errorf("%w: the open %s anchored on %q would land in %s, where its mark is not allowed, and the upload leaves its quote nowhere it may stand; move that text out of %s, or resolve the %s first",
		ErrInvalidMarkdown, kind, mark.anchor.Quote, placeList(counted), them, kind)
}

type refusedPlace struct {
	singular string
	plural   string
	at       []int
}

func (p refusedPlace) String() string {
	count := len(p.at)
	if count < 2 {
		return p.singular
	}
	if count < len(spelledCounts) {
		return spelledCounts[count] + " " + p.plural
	}
	return strconv.Itoa(count) + " " + p.plural
}

var spelledCounts = [...]string{2: "two", 3: "three", 4: "four", 5: "five", 6: "six", 7: "seven", 8: "eight", 9: "nine", 10: "ten"}

func placeList(places []string) string {
	if len(places) < 2 {
		return strings.Join(places, "")
	}
	return strings.Join(places[:len(places)-1], ", ") + " and " + places[len(places)-1]
}

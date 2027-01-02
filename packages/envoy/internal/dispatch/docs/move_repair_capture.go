package docs

import (
	"context"
	"fmt"
	"slices"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type documentWriter func(txn *crdt.Transaction, frag *crdt.YXmlFragment, before pmdoc.ValidDocument, runs []pmdoc.BlockRun, want pmdoc.ValidDocument, held *pmdoc.Node) (pmdoc.ValidDocument, error)

type moveCapture struct {
	record *moveRecord
}

type moveCaptureKey struct{}

func moveCaptureFrom(ctx context.Context) *moveCapture {
	capture, _ := ctx.Value(moveCaptureKey{}).(*moveCapture)
	return capture
}

func (s *Service) moveWriterFor(ctx context.Context, ops []model.EditOp) (context.Context, documentWriter, error) {
	if !slices.ContainsFunc(ops, func(op model.EditOp) bool { return op.Op == "move" }) {
		return ctx, pmdoc.UpdateEditedDocument, nil
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return ctx, pmdoc.UpdateEditedDocument, nil
	}
	earlier, err := earlierMoveProcesses(ctx, tx, false)
	if err != nil {
		return ctx, nil, err
	}
	if earlier {
		return ctx, pmdoc.UpdateEditedDocument, nil
	}
	capture := &moveCapture{}
	ctx = context.WithValue(ctx, moveCaptureKey{}, capture)
	return ctx, capture.writer(), nil
}

func (c *moveCapture) writer() documentWriter {
	return func(txn *crdt.Transaction, frag *crdt.YXmlFragment, before pmdoc.ValidDocument, runs []pmdoc.BlockRun, want pmdoc.ValidDocument, held *pmdoc.Node) (pmdoc.ValidDocument, error) {
		c.record = nil
		source, sourceErr := readMovedElements(frag)
		written, err := pmdoc.UpdateMovedDocument(txn, frag, before, runs, want, held)
		if err != nil {
			return written, err
		}
		destination, destinationErr := readMovedElements(frag)
		if err := firstError(sourceErr, destinationErr); err != nil {
			return written, fmt.Errorf("read the blocks an API move of a document moves: %w", err)
		}
		c.record = pairMovedElements(source, destination)
		return written, nil
	}
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func moveChildOwners(parent *crdt.YXmlFragment) []moveItemID {
	var owners []moveItemID
	parent.EachChildItem(func(id crdt.ID, _ uint64, deleted bool) bool {
		if !deleted {
			owners = append(owners, moveItemID(id))
		}
		return true
	})
	return owners
}

func readMovedElements(fragment *crdt.YXmlFragment) ([]moveElement, error) {
	seen := make(map[string]bool)
	var elements []moveElement
	var visit func(parent *crdt.YXmlFragment) error
	visit = func(parent *crdt.YXmlFragment) error {
		owners := moveChildOwners(parent)
		var err error
		parent.EachChild(func(index int, child crdt.XMLNode) bool {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				return true
			}
			if index >= len(owners) {
				err = fmt.Errorf("%w: an XML child has no owner item", errMoveProjection)
				return false
			}
			if blockID, _ := element.GetAttribute(pmdoc.BlockIDAttr); blockID != "" {
				if seen[blockID] {
					err = fmt.Errorf("%w: duplicate block ID %q in a move snapshot", errMoveProjection, blockID)
					return false
				}
				seen[blockID] = true
				var read moveElement
				if read, err = readMovedElement(element, blockID, owners[index]); err != nil {
					return false
				}
				elements = append(elements, read)
			}
			err = visit(&element.YXmlFragment)
			return err == nil
		})
		return err
	}
	if err := visit(fragment); err != nil {
		return nil, err
	}
	return elements, nil
}

func readMovedElement(element *crdt.YXmlElement, blockID string, owner moveItemID) (moveElement, error) {
	owners := moveChildOwners(&element.YXmlFragment)
	read := moveElement{BlockID: blockID, Owner: owner, Kind: element.NodeName, Children: owners}
	var err error
	element.EachChild(func(index int, child crdt.XMLNode) bool {
		if index >= len(owners) {
			err = fmt.Errorf("%w: a child of block %q has no owner item", errMoveProjection, blockID)
			return false
		}
		if text, ok := child.(*crdt.YXmlText); ok {
			read.TextSlots = append(read.TextSlots, moveTextSlot{Index: index, Owner: owners[index], Runs: readMovedRuns(text)})
		}
		return true
	})
	return read, err
}

func readMovedRuns(text *crdt.YXmlText) []moveTextRun {
	var runs []moveTextRun
	text.EachTextItem(func(item crdt.TextItem) bool {
		if _, isString := item.Content.(*crdt.ContentString); isString && !item.Deleted {
			runs = append(runs, moveTextRun{Start: moveItemID(item.ID), Length: item.Len})
		}
		return true
	})
	return runs
}

func pairMovedElements(before, after []moveElement) *moveRecord {
	byBlock := make(map[string]moveElement, len(before))
	for _, element := range before {
		byBlock[element.BlockID] = element
	}
	var record moveRecord
	for _, next := range after {
		previous, found := byBlock[next.BlockID]
		if !found {
			continue
		}
		if previous.Owner == next.Owner && slices.EqualFunc(previous.TextSlots, next.TextSlots, func(a, b moveTextSlot) bool {
			return a.Owner == b.Owner
		}) {
			continue
		}
		record.Source = append(record.Source, previous)
		record.Destination = append(record.Destination, next)
	}
	if len(record.Source) == 0 {
		return nil
	}
	return &record
}

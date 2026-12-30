package pmdoc

import (
	"fmt"

	"github.com/reearth/ygo/crdt"
)

func MoveBlock(doc *Node, blockID string, target Range, after bool) (*Node, error) {
	valid, err := ValidateDocument(doc, "MoveBlock")
	if err != nil {
		return nil, err
	}
	return valid.MoveBlock(blockID, target, after)
}

func TableRowMarks(doc *Node, blockID string, index int) ([]MarkRef, error) {
	valid, err := ValidateDocument(doc, "TableRowMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableRowMarks(blockID, index)
}

func TableColumnMarks(doc *Node, blockID string, index int) ([]MarkRef, error) {
	valid, err := ValidateDocument(doc, "TableColumnMarks")
	if err != nil {
		return nil, err
	}
	return valid.TableColumnMarks(blockID, index)
}

func DeleteTableRow(doc *Node, blockID string, index int) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteTableRow")
	if err != nil {
		return nil, err
	}
	return valid.DeleteTableRow(blockID, index)
}

func DeleteTableColumn(doc *Node, blockID string, index int) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteTableColumn")
	if err != nil {
		return nil, err
	}
	return valid.DeleteTableColumn(blockID, index)
}

func FindHeading(doc *Node, title string, occurrence *int) (Range, error) {
	if doc == nil {
		return Range{}, wantsDocument("FindHeading")
	}
	if err := doc.Validate(); err != nil {
		return Range{}, err
	}
	return findHeading(doc, title, occurrence)
}

func ParseForWrite(markdown string, live *Node) (*Node, error) {
	doc, _, err := ParseWritten(markdown, live)
	return doc, err
}

func ReadBlockForRendering(e *crdt.YXmlElement) (*Node, error) {
	if e == nil {
		return nil, fmt.Errorf("%w: ReadBlockForRendering wants an element, got nil", ErrSchema)
	}
	return readElement(e, readLiveText, 1, false)
}

func RefuseMisreadDocument(doc *Node) error {
	_, misread, refused, err := documentMisread(doc)
	return refuseMisread(misread, refused, err)
}

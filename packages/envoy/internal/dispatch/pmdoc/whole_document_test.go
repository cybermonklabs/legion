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
	return valid.MoveBlock(blockID, target, after, nil)
}

func DeleteTableColumn(doc *Node, blockID string, index int) (*Node, error) {
	valid, err := ValidateDocument(doc, "DeleteTableColumn")
	if err != nil {
		return nil, err
	}
	return valid.DeleteTableColumn(blockID, index)
}

func TableRows(doc *Node) (map[string][]TableRow, error) {
	valid, err := ValidateDocument(doc, "TableRows")
	if err != nil {
		return nil, err
	}
	return valid.TableRows()
}

func BlockIndexAndTableRows(doc *Node) (*BlockIndex, map[string][]TableRow, error) {
	valid, err := ValidateDocument(doc, "BlockIndexAndTableRows")
	if err != nil {
		return nil, nil, err
	}
	return valid.BlockIndexAndTableRows()
}

func BlockPathsAndTableRows(doc *Node) (map[string]BlockPath, map[string][]TableRow, error) {
	valid, err := ValidateDocument(doc, "BlockPathsAndTableRows")
	if err != nil {
		return nil, nil, err
	}
	return valid.BlockPathsAndTableRows()
}

func TableDescendantIDs(doc *Node) (map[string][]string, error) {
	valid, err := ValidateDocument(doc, "TableDescendantIDs")
	if err != nil {
		return nil, err
	}
	return valid.TableDescendantIDs()
}

func FindHeading(doc *Node, title string, occurrence *int) (Range, error) {
	valid, err := ValidateDocument(doc, "FindHeading")
	if err != nil {
		return Range{}, err
	}
	return valid.FindHeading(title, occurrence)
}

func ParseForWrite(markdown string, live *Node) (*Node, error) {
	doc, _, _, err := ParseWritten(markdown, live)
	return doc, err
}

func ParseFragment(markdown string, budget *WriteBudget) (*Node, error) {
	return ParseFragmentHolding(markdown, false, budget, nil)
}

func ReadBlockForRendering(e *crdt.YXmlElement) (*Node, error) {
	if e == nil {
		return nil, fmt.Errorf("%w: ReadBlockForRendering wants an element, got nil", ErrSchema)
	}
	return (&treeReader{text: readLiveText, inexact: &inexactNodes{}}).element(e, nil, 1)
}

func RefuseMisreadDocument(doc *Node) error {
	_, misread, refused, err := documentMisread(doc, nil)
	return refuseMisread(misread, refused, err)
}

package pmdoc

import (
	"encoding/json"
	"fmt"
)

// DecodeDisplayTree is the tree the display encoding holds (toDisplayJSON), read back as data: it
// keeps every node type, every attribute and every mark the bytes carry, and checks none of them
// against this build's schema.
//
// It checks nothing because a stored tree is chosen by its text's digest, its mode and the
// display version (texttrees), never by the build or the block schema that wrote it, and a typed
// block's attributes are stored whole for that reason (display_encode.go). So in a rolling deploy
// one process reads a tree whose attributes its own manifest does not declare, and a reader that
// refused it would answer a version nothing at all. FromJSON, the test decoder, calls Validate
// and is the reader of fixtures this build wrote itself.
//
// The only bytes it refuses are bytes that are no tree: JSON it cannot read, and a node naming no
// type. A refusal is therefore a defect of the writer or of the store, which a caller answers as
// one rather than drawing a tree it could not read.
//
// Every attribute the encoding leaves out is filled at the default the encoding leaves it out by
// (displayNodeDefaults, displayMarkDefaults), which is the default the browser's schema fills it
// back at, so a tree decoded and encoded again is the bytes it was decoded from.
func DecodeDisplayTree(encoded []byte) (*Node, error) {
	var read jsonNode
	if err := json.Unmarshal(encoded, &read); err != nil {
		return nil, fmt.Errorf("pmdoc: decode the display tree: %w", err)
	}
	if read.Type == "" {
		return nil, fmt.Errorf("pmdoc: decode the display tree: the root names no type")
	}
	return read.displayNode()
}

// displayNode is the node j holds, with every node under it, or the refusal of a child naming no
// type. The attributes are filled as DecodeDisplayTree says.
func (j *jsonNode) displayNode() (*Node, error) {
	node := &Node{Type: j.Type, Attrs: withDisplayDefaults(j.Attrs, displayNodeDefaults[j.Type]), Text: j.Text}
	if len(j.Marks) > 0 {
		node.Marks = make([]Mark, len(j.Marks))
		for index, mark := range j.Marks {
			if mark.Type == "" {
				return nil, fmt.Errorf("pmdoc: decode the display tree: a mark of a %s node names no type", j.Type)
			}
			node.Marks[index] = Mark{Type: mark.Type, Attrs: withDisplayDefaults(mark.Attrs, displayMarkDefaults[mark.Type])}
		}
	}
	if len(j.Content) > 0 {
		node.Children = make([]*Node, len(j.Content))
		for index, child := range j.Content {
			if child == nil || child.Type == "" {
				return nil, fmt.Errorf("pmdoc: decode the display tree: a child of a %s node names no type", j.Type)
			}
			read, err := child.displayNode()
			if err != nil {
				return nil, err
			}
			node.Children[index] = read
		}
	}
	return node, nil
}

// withDisplayDefaults is attrs with every default it does not name written into it, which is what
// the browser's schema does for a node it is handed no attribute for (ProseMirror's
// NodeType.create). attrs is the decode's own map, so it is written in place; a node the bytes
// gave no attributes at all takes a map of the defaults alone.
func withDisplayDefaults(attrs, defaults Attrs) Attrs {
	if len(defaults) == 0 {
		return attrs
	}
	for name, value := range defaults {
		if _, named := attrs[name]; named {
			continue
		}
		if attrs == nil {
			attrs = make(Attrs, len(defaults))
		}
		attrs[name] = value
	}
	return attrs
}

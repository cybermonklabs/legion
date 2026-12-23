package pmdoc

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"
)

func (n *Node) toDisplayJSON() *displayNode {
	return n.toDisplayNode(&displayScratch{})
}

func (n *Node) toDisplayNode(scratch *displayScratch) *displayNode {
	j := &displayNode{Type: n.Type, Attrs: displayAttrs{attrs: &n.Attrs, typ: n.Type, scratch: scratch}, Text: n.Text}
	entries := n.Attrs.appendDisplayEntries(scratch.entries[:0], n.Type)
	scratch.entries = entries
	j.Attrs.present = len(entries) > 0
	if len(n.Marks) > 0 {
		j.Marks = make([]jsonMark, len(n.Marks))
		for index, mark := range n.Marks {
			j.Marks[index] = jsonMark{Type: mark.Type, Attrs: jsonSafeAttrs(mark.Attrs.asMap(mark.Type, true))}
		}
	}
	if len(n.Children) > 0 {
		j.Content = make([]*displayNode, len(n.Children))
		for index, child := range n.Children {
			j.Content[index] = child.toDisplayNode(scratch)
		}
	}
	return j
}

// displayNode is jsonNode as the display tree encodes it: the same fields in the same order, with
// its attributes written by displayAttrs, which writes none where the node has none to write, as
// jsonNode's omitempty leaves out an empty map.
type displayNode struct {
	Type    string         `json:"type"`
	Attrs   displayAttrs   `json:"attrs,omitzero"`
	Content []*displayNode `json:"content,omitempty"`
	Text    string         `json:"text,omitempty"`
	Marks   []jsonMark     `json:"marks,omitempty"`
}

// displayScratch is the one list a display tree's encoding collects each node's attribute entries
// into, a node at a time: the encoder writes one node's attributes before it reaches the next.
type displayScratch struct {
	entries []attrEntry
}

// entriesOf collects a's entries into the scratch list (Attrs.appendDisplayEntries) and answers
// them as asMap's map holds them: by name, in the order encoding/json writes a map's keys, a later
// entry of a name standing for the earlier ones as a later put overwrites the map's. The answer is
// the scratch's until its next call.
func (s *displayScratch) entriesOf(a displayAttrs) []attrEntry {
	entries := a.attrs.appendDisplayEntries(s.entries[:0], a.typ)
	s.entries = entries
	if len(entries) < 2 {
		return entries
	}
	slices.SortStableFunc(entries, compareAttrEntries)
	kept := entries[:0]
	for index, entry := range entries {
		if index+1 < len(entries) && entries[index+1].name == entry.name {
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

// displayAttrs is a node's attributes as the display tree writes them (toDisplayJSON).
type displayAttrs struct {
	attrs   *Attrs
	typ     string
	scratch *displayScratch
	// present says the node has an attribute to write.
	present bool
}

// IsZero reports that the node has no attribute to write, which leaves the field out (omitzero).
func (a displayAttrs) IsZero() bool { return !a.present }

// MarshalJSONTo writes the node's attributes as the object encoding/json writes of the map
// asMap(typ, true) builds once jsonSafeAttrs has taken out what JSON cannot hold: each key a
// token and each value through the encoder's own options, as the map's value was.
func (a displayAttrs) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, entry := range a.scratch.entriesOf(a) {
		if err := enc.WriteToken(jsontext.String(entry.name)); err != nil {
			return err
		}
		var err error
		switch entry.kind {
		case tokenString:
			err = enc.WriteToken(jsontext.String(entry.text))
		case tokenNumber:
			if nonfiniteAttrNumber(entry.number) {
				err = enc.WriteToken(jsontext.Null)
			} else {
				err = jsonv2.MarshalEncode(enc, entry.number)
			}
		default:
			value := entry.value
			if replacement, changed := jsonAttrValue(value); changed {
				value = replacement
			}
			err = jsonv2.MarshalEncode(enc, value)
		}
		if err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}

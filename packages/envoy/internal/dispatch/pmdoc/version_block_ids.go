package pmdoc

import (
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"hash"
	"strconv"

	"github.com/google/uuid"
)

// versionBlockNamespace is the namespace every derived block id of a past version is computed
// under (StampVersionBlockIDs). It is fixed for the life of the product: a reader who wrote an
// id down - a deep link into a version, a note of which block a version's paragraph is - gets
// that id again at every later read, and a change here would give every block of every version
// another one.
var versionBlockNamespace = uuid.MustParse("18ee059f-ca71-4fb8-997b-a29282f4197d")

// StampVersionBlockIDs gives every block of a past version's tree an id, in place, so that two
// reads of one version answer the same ids: the ids are computed from the artifact and the
// blocks themselves, and nothing is stored for them.
//
// A block whose markdown wrote an id keeps it. Where one id stands on two blocks - which a
// browser peer's merged edits can leave until the settlement repairs them - the first in document
// order keeps it and each later holder takes a derived id, as every Go parse keeps the first
// (ensureBlockIDs): an id unique in its document can stand on one block alone.
//
// Each other block takes a derived id: the version-5 UUID (RFC 9562) of the artifact id, the
// block's content and its rank, computed under versionBlockNamespace. The content is the block's
// display encoding with the block id of the block and of every node under it left out
// (displayContent), so a block keeps its id while the ids around it change; the rank counts the
// blocks of that content before it in document order, so of two blocks of one content the first
// takes rank 0 and the second rank 1, and the one left when its twin is deleted takes rank 0's
// id. A derived id that is already in the tree - written, or derived for an earlier block - is
// computed again from the same name and a count of the tries, so two blocks never share one id
// and a writer who writes a block's derived id into a typed block's markdown changes that one
// block's id.
//
// It walks the tree twice: once to reserve the written ids, since a written id is never given to
// a derived block, and once in document order to stamp. Each block's content is encoded once,
// which costs the tree's size times its depth, a depth maxNesting bounds.
//
// The refusal is the encoding's: an attribute no JSON holds, which no parse and no decode of the
// display encoding can make, so a caller answers it as the defect it is.
func StampVersionBlockIDs(artifactID string, tree *Node) error {
	if tree == nil {
		return nil
	}
	reserved := make(map[string]struct{})
	repeated := make(map[*Node]struct{})
	Walk(tree, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) {
			return true
		}
		id, written := storedBlockID(node)
		if !written {
			return true
		}
		if _, held := reserved[id]; held {
			repeated[node] = struct{}{}
			return true
		}
		reserved[id] = struct{}{}
		return true
	})

	hasher := sha1.New()
	ranks := make(map[string]int)
	derived := make(map[string]struct{})
	var failed error
	Walk(tree, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) {
			return true
		}
		content, err := node.displayContent()
		if err != nil {
			failed = err
			return false
		}
		of := string(content)
		rank := ranks[of]
		ranks[of] = rank + 1
		if _, written := storedBlockID(node); written {
			if _, later := repeated[node]; !later {
				return true
			}
		}
		id := derivedBlockID(hasher, artifactID, content, rank, 0)
		for try := 1; taken(reserved, derived, id); try++ {
			id = derivedBlockID(hasher, artifactID, content, rank, try)
		}
		derived[id] = struct{}{}
		if node.Attrs == nil {
			node.Attrs = Attrs{}
		}
		node.Attrs[BlockIDAttr] = id
		return true
	})
	return failed
}

// taken reports whether id is already in the tree: written on a block the stamp leaves alone, or
// derived for a block before this one.
func taken(reserved, derived map[string]struct{}, id string) bool {
	if _, held := reserved[id]; held {
		return true
	}
	_, held := derived[id]
	return held
}

// derivedBlockID is the version-5 UUID of one block's name: the artifact id, a zero byte, the
// block's content, a zero byte and the rank in decimal, with a zero byte and the count of the
// tries after a collision (try is 0 for the first try, which writes neither). The zero bytes
// separate parts no part can hold, since a UUID, a display encoding and a decimal are each free
// of them, so two blocks of two names never hash one name.
//
// The hasher is the stamp's own, reused for every block of the tree: NewHash resets it before
// each name.
func derivedBlockID(hasher hash.Hash, artifactID string, content []byte, rank, try int) string {
	name := make([]byte, 0, len(artifactID)+len(content)+24)
	name = append(name, artifactID...)
	name = append(name, 0)
	name = append(name, content...)
	name = append(name, 0)
	name = strconv.AppendInt(name, int64(rank), 10)
	if try > 0 {
		name = append(name, 0)
		name = strconv.AppendInt(name, int64(try), 10)
	}
	return uuid.NewHash(hasher, versionBlockNamespace, name, 5).String()
}

// displayContent is what a block's derived id is computed from: the block's own display encoding
// (toDisplayJSON) - its type, its attributes, its marks, its text and its children - with the
// block id of the block and of every node under it left out, so the content of a block is what
// the block says and never what it or its children are called.
func (n *Node) displayContent() ([]byte, error) {
	content, err := json.Marshal(n.displayJSONWithoutBlockIDs())
	if err != nil {
		return nil, fmt.Errorf("pmdoc: encode a %s block's content: %w", n.Type, err)
	}
	return content, nil
}

// displayJSONWithoutBlockIDs is toDisplayJSON of n with the block id left out of n and of every
// node under it. It writes into none of the attributes it was given: a node holding an id takes a
// map of its own, and every other node's attributes are the node's own map, shared as
// toDisplayJSON shares them.
func (n *Node) displayJSONWithoutBlockIDs() *jsonNode {
	j := &jsonNode{
		Type:  n.Type,
		Attrs: withoutBlockID(withoutDefaults(n.Attrs, displayNodeDefaults[n.Type])),
		Text:  n.Text,
	}
	if len(n.Marks) > 0 {
		j.Marks = make([]jsonMark, len(n.Marks))
		for index, mark := range n.Marks {
			j.Marks[index] = jsonMark{Type: mark.Type, Attrs: withoutDefaults(mark.Attrs, displayMarkDefaults[mark.Type])}
		}
	}
	if len(n.Children) > 0 {
		j.Content = make([]*jsonNode, len(n.Children))
		for index, child := range n.Children {
			j.Content[index] = child.displayJSONWithoutBlockIDs()
		}
	}
	return j
}

// withoutBlockID is attrs with the block id left out, attrs itself where it names none, and nil
// where the id was all it named.
func withoutBlockID(attrs Attrs) Attrs {
	if _, held := attrs[BlockIDAttr]; !held {
		return attrs
	}
	if len(attrs) == 1 {
		return nil
	}
	out := make(Attrs, len(attrs)-1)
	for name, value := range attrs {
		if name == BlockIDAttr {
			continue
		}
		out[name] = value
	}
	return out
}

// VersionDisplayTree is the display encoding of a past version's text with every block of it
// stamped (StampVersionBlockIDs): the bytes a version read answers.
//
// It decodes into a tree of its own (DecodeDisplayTree) and encodes that tree again, so it never
// writes into the bytes it was given - the display cache and the text_trees row hold those, and
// they are shared with every other reader of the same text (DisplayJSON, "shared, never copied").
// A hit of the process cache, a hit of the table and a rebuild therefore answer the same ids, and
// none of the three is changed by the stamp.
//
// A refusal is a defect of the writer or of the store rather than anything a caller sent: the
// bytes are no tree, or a block holds an attribute no JSON can write.
func VersionDisplayTree(artifactID string, encoded []byte) ([]byte, error) {
	tree, err := DecodeDisplayTree(encoded)
	if err != nil {
		return nil, err
	}
	if err := StampVersionBlockIDs(artifactID, tree); err != nil {
		return nil, err
	}
	stamped, err := json.Marshal(tree.toDisplayJSON())
	if err != nil {
		return nil, fmt.Errorf("pmdoc: encode the stamped display tree: %w", err)
	}
	return stamped, nil
}

package pmdoc

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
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
// block's content and its rank, computed under versionBlockNamespace. The content is named by its
// digest (blockDigests), which leaves out the block id of the block and of every node under it, so
// a block keeps its id while the ids around it change; the rank counts the blocks of that content
// before it in document order, so of two blocks of one content the first takes rank 0 and the
// second rank 1, and the one left when its twin is deleted takes rank 0's id. A derived id that is
// already in the tree - written, or derived for an earlier block - is computed again from the
// same name and a count of the tries, so two blocks never share one id and a writer who writes a
// block's derived id into a typed block's markdown changes that one block's id.
//
// It walks the tree twice: once to reserve the written ids, since a written id is never given to
// a derived block, and once to build each block's digest from its own encoding and its children's
// digests. Each node is encoded once, so a stamp costs one pass over the tree, however deep.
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

	blocks, digests, err := blockDigests(tree)
	if err != nil {
		return err
	}
	hasher := sha1.New()
	ranks := make(map[[sha256.Size]byte]int)
	derived := make(map[string]struct{})
	for index, node := range blocks {
		digest := digests[index]
		rank := ranks[digest]
		ranks[digest] = rank + 1
		if _, written := storedBlockID(node); written {
			if _, later := repeated[node]; !later {
				continue
			}
		}
		id := derivedBlockID(hasher, artifactID, digest, rank, 0)
		for try := 1; taken(reserved, derived, id); try++ {
			id = derivedBlockID(hasher, artifactID, digest, rank, try)
		}
		derived[id] = struct{}{}
		node.SetID(id)
	}
	return nil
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
// block's content digest in hex, a zero byte and the rank in decimal, with a zero byte and the
// count of the tries after a collision (try is 0 for the first try, which writes neither). The
// zero bytes separate parts no part can hold, since a UUID, a hex digest and a decimal are each
// free of them, so two blocks of two names never hash one name.
//
// The hasher is the stamp's own, reused for every block of the tree: NewHash resets it before
// each name.
func derivedBlockID(hasher hash.Hash, artifactID string, digest [sha256.Size]byte, rank, try int) string {
	name := make([]byte, 0, len(artifactID)+2*sha256.Size+24)
	name = append(name, artifactID...)
	name = append(name, 0)
	name = hex.AppendEncode(name, digest[:])
	name = append(name, 0)
	name = strconv.AppendInt(name, int64(rank), 10)
	if try > 0 {
		name = append(name, 0)
		name = strconv.AppendInt(name, int64(try), 10)
	}
	return uuid.NewHash(hasher, versionBlockNamespace, name, 5).String()
}

// blockDigests is each block of root - root among them where it is a block - in document order,
// with the digest that names its content, built from the leaves up in one walk: the SHA-256 of
// the node's own canonical encoding (canonicalContent), a zero byte, and the digests of its
// children in order. A block's digest reads the whole of its content, its descendants' through
// their digests, while each node is encoded once. The zero byte ends the encoding, which JSON
// never holds, and each digest after it is of one length, so two contents never read as one.
func blockDigests(root *Node) ([]*Node, [][sha256.Size]byte, error) {
	var blocks []*Node
	var digests [][sha256.Size]byte
	// stack holds the digests of the children read so far of each node being read.
	var stack [][sha256.Size]byte
	hasher := sha256.New()
	var read func(node *Node) error
	read = func(node *Node) error {
		at := -1
		if node.Type != "doc" && !isInlineNodeType(node.Type) {
			at = len(blocks)
			blocks = append(blocks, node)
			digests = append(digests, [sha256.Size]byte{})
		}
		from := len(stack)
		for _, child := range node.Children {
			if err := read(child); err != nil {
				return err
			}
		}
		own, err := node.canonicalContent()
		if err != nil {
			return err
		}
		hasher.Reset()
		hasher.Write(own)
		hasher.Write([]byte{0})
		for _, child := range stack[from:] {
			hasher.Write(child[:])
		}
		var digest [sha256.Size]byte
		hasher.Sum(digest[:0])
		stack = append(stack[:from], digest)
		if at >= 0 {
			digests[at] = digest
		}
		return nil
	}
	if err := read(root); err != nil {
		return nil, nil, err
	}
	return blocks, digests, nil
}

// canonicalNode is what canonicalContent encodes of one node: everything toDisplayJSON writes of
// it but its children, with its block id left out.
type canonicalNode struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
	Text  string         `json:"text,omitempty"`
	Marks []jsonMark     `json:"marks,omitempty"`
}

// canonicalContent is node's own content as its derived id reads it: its display encoding
// (toDisplayJSON) - its type, its attributes, its text and its marks - without its children and
// without its block id. encoding/json writes an object's names in sorted order and each number in
// one form for its value, so two nodes of one content write the same bytes.
func (n *Node) canonicalContent() ([]byte, error) {
	own := canonicalNode{Type: n.Type, Attrs: jsonSafeAttrs(n.Attrs.withoutID().asMap(n.Type, true)), Text: n.Text}
	if len(n.Marks) > 0 {
		own.Marks = make([]jsonMark, len(n.Marks))
		for index, mark := range n.Marks {
			own.Marks[index] = jsonMark{Type: mark.Type, Attrs: jsonSafeAttrs(mark.Attrs.asMap(mark.Type, true))}
		}
	}
	content, err := json.Marshal(own)
	if err != nil {
		return nil, fmt.Errorf("pmdoc: encode a %s node's content: %w", n.Type, err)
	}
	return content, nil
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

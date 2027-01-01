package pmdoc

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

var versionBlockNamespace = uuid.MustParse("18ee059f-ca71-4fb8-997b-a29282f4197d")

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

func taken(reserved, derived map[string]struct{}, id string) bool {
	if _, held := reserved[id]; held {
		return true
	}
	_, held := derived[id]
	return held
}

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

func blockDigests(root *Node) ([]*Node, [][sha256.Size]byte, error) {
	var blocks []*Node
	var digests [][sha256.Size]byte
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

type canonicalNode struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
	Text  string         `json:"text,omitempty"`
	Marks []jsonMark     `json:"marks,omitempty"`
}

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

// VersionBlockText returns the Markdown of the text block or front matter that VersionDisplayTree
// gives id in a version whose text is markdown.
func VersionBlockText(artifactID, markdown, id string) (string, bool, error) {
	encoded := DisplayJSONOf(TextSum(markdown), markdown, DisplayVersion)
	if encoded == nil {
		return "", false, nil
	}
	tree, err := DecodeDisplayTree(encoded)
	if err != nil {
		return "", false, err
	}
	if err := StampVersionBlockIDs(artifactID, tree); err != nil {
		return "", false, err
	}
	var block *Node
	Walk(tree, func(node *Node) bool {
		if (isTextblock(node.Type) || node.Type == "frontmatter") && node.ID() == id {
			block = node
		}
		return block == nil
	})
	if block == nil {
		return "", false, nil
	}
	body, err := Render(&Node{Type: "doc", Children: []*Node{block}})
	return strings.TrimSuffix(body, "\n"), err == nil, err
}

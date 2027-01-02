// Package roomtext says how far the finished text of an open document is behind the document's
// blocks, and writes what is missing. It knows no database and no Yjs type: its caller hands over the
// blocks, and keeps the text that comes out.
package roomtext

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	blockBytes = 2*sha256.Size + 8
	partsBytes = sha256.Size + 24
	unitBytes  = 2 * sha256.Size
)

type digest [sha256.Size]byte

// Block stands for one top-level block of a document and says what its text has to show. Its zero
// value stands for a block that cannot be read, and is the same as no other.
type Block struct {
	sum, ids digest
	parts    *parts
}

type parts struct {
	frame digest
	units []unit
}

type unit struct{ sum, ids digest }

// Of is the Block of block. That of a table or a typed block also stands for each of its rows or
// children, so that one of them can be written alone.
func Of(block *pmdoc.Node) Block {
	if block == nil {
		return Block{}
	}
	of := Block{sum: sumOf(block), ids: idsOf(block)}
	if !holdsUnits(block) {
		return of
	}
	frame := *block
	frame.Children = nil
	of.parts = &parts{frame: withID(sumOf(&frame), block.ID()), units: make([]unit, len(block.Children))}
	for index, child := range block.Children {
		of.parts.units[index] = unit{sum: sumOf(child), ids: idsOf(child)}
	}
	return of
}

// HeapBytes is what b takes of the process's memory.
func (b Block) HeapBytes() int {
	if b.parts == nil {
		return blockBytes
	}
	return blockBytes + partsBytes + cap(b.parts.units)*unitBytes
}

// SameContent says whether the texts of was and now show the same: as many blocks, each with what it
// showed before, in the same order. The ids of blocks that no text shows can differ. Lists that hold a
// block that cannot be read are never the same.
func SameContent(was, now []Block) bool {
	if len(was) != len(now) {
		return false
	}
	for index, block := range was {
		if !block.readable() || block.sum != now[index].sum {
			return false
		}
	}
	return true
}

func (b Block) readable() bool { return b.sum != digest{} }

func holdsUnits(block *pmdoc.Node) bool {
	return block.Type == "table" || pmdoc.IsTypedBlock(block.Type)
}

func sumOf(block *pmdoc.Node) (sum digest) {
	if _, err := hex.Decode(sum[:], []byte(pmdoc.BlockSum(block))); err != nil {
		return digest{}
	}
	return sum
}

func withID(sum digest, id string) digest { return sha256.Sum256(append(sum[:], id...)) }

func idsOf(block *pmdoc.Node) (sum digest) {
	ids := sha256.New()
	eachPlaced(block, "", func(node *pmdoc.Node, _ string) {
		if !pmdoc.IsTypedBlock(node.Type) {
			id := digest(sha256.Sum256([]byte(node.ID())))
			ids.Write(id[:])
		}
	})
	ids.Sum(sum[:0])
	return sum
}

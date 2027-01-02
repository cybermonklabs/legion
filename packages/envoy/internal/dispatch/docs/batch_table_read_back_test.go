package docs

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

type comparedBatch struct {
	name         string
	backs, whole *blockReadBacks
	first, last  *pmdoc.Node
	refused      int
}

func compareBatch(name string, tables ...*pmdoc.Node) *comparedBatch {
	intro := &pmdoc.Node{
		Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("intro")},
		Children: []*pmdoc.Node{{Type: "text", Text: "Before the tables."}},
	}
	doc := &pmdoc.Node{Type: "doc", Children: append([]*pmdoc.Node{intro}, tables...)}
	return &comparedBatch{name: name, backs: newBlockReadBacks(), whole: newBlockReadBacks(), first: doc, last: doc}
}

func (b *comparedBatch) table(at int) *pmdoc.Node { return b.last.Children[1+at] }

func (b *comparedBatch) replace(t *testing.T, at int, table *pmdoc.Node) {
	t.Helper()
	next := &pmdoc.Node{Type: "doc", Children: slices.Clone(b.last.Children)}
	next.Children[1+at] = table
	found := matchBlocks{first: 1 + at, last: 1 + at, blocks: len(next.Children)}
	paired := b.backs.replaced(b.last, next, found)
	for _, check := range []struct {
		name        string
		pair, whole func(*pmdoc.Node) error
	}{
		{"read", paired.read, blockReader(b.whole.of).read},
		{"shape", paired.shape, blockReader(b.whole.of).shape},
	} {
		block, broke, err := replacementBroke(b.last, next, found, check.pair)
		wantBlock, wantBroke, wantErr := replacementBroke(b.last, next, found, check.whole)
		if got, want := fmt.Sprint(block, broke, err), fmt.Sprint(wantBlock, wantBroke, wantErr); got != want {
			t.Errorf("%s: the %s check of the pair answers %q, want %q as the whole tables do", b.name, check.name, got, want)
		}
		if wantBroke != nil || wantErr != nil {
			b.refused++
		}
	}
	b.last = next
}

func copiedTree(node *pmdoc.Node) *pmdoc.Node {
	copied := *node
	copied.Children = slices.Clone(node.Children)
	for index, child := range copied.Children {
		copied.Children[index] = copiedTree(child)
	}
	return &copied
}

func giveMintedIDs(want, settled *pmdoc.Node) {
	held := map[string]bool{}
	pmdoc.Walk(want, func(node *pmdoc.Node) bool {
		held[node.ID()] = true
		return true
	})
	var minted []string
	pmdoc.Walk(settled, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" && !held[id] {
			minted = append(minted, id)
		}
		return true
	})
	given := 0
	pmdoc.EnsureBlockIDsWith(want, func() string {
		given++
		if given > len(minted) {
			return fmt.Sprintf("block %d without an id in the batch", given)
		}
		return minted[given-1]
	})
}

func (b *comparedBatch) settle(t *testing.T) (want *pmdoc.Node, read bool) {
	t.Helper()
	want = copiedTree(pmdoc.SettleDerived(b.first, b.last, b.whole.of))
	valid, err := pmdoc.ValidateDocument(b.first, "test")
	if err != nil {
		t.Fatalf("%s: the document before the batch: %v", b.name, err)
	}
	distinct := valid.DistinctBlockIDs()
	paired := pmdoc.SettleDerived(b.first, b.last, b.backs.edited(b.first, b.last, distinct != nil))
	read = !slices.ContainsFunc(b.last.Children, func(block *pmdoc.Node) bool {
		return block.Type == "table" && b.whole.of(block).Block == nil
	})
	if read && !paired.EqualWithBlockIDs(want) {
		t.Errorf("%s: the tables settle otherwise than the whole tables do", b.name)
	}
	batch, err := settleBatchTree(editBatch{beforeTree: b.first, tree: b.last, backs: b.backs, distinctIDs: distinct})
	if err != nil {
		t.Fatalf("%s: settle the batch: %v", b.name, err)
	}
	giveMintedIDs(want, batch.tree)
	if read && !batch.tree.EqualWithBlockIDs(want) {
		t.Errorf("%s: the batch settles its tables otherwise than the whole tables do", b.name)
	}
	return want, read
}

func TestABatchOnATableSettlesAsTheWholeTable(t *testing.T) {
	t.Parallel()
	for name, count := range map[string]int{"one table": 1, "two tables that share ids": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const batches = 150
			refused, settled, unread := 0, 0, 0
			for seed := range uint64(batches) {
				var sources []*pmdoctest.Tables
				var made []*pmdoc.Node
				for source := seed; len(sources) < count; source += batches {
					tables := pmdoctest.NewTables(source)
					if len(sources) > 0 && seed%2 == 1 {
						tables.Table()
					}
					sources, made = append(sources, tables), append(made, tables.Table())
				}
				batch := compareBatch(fmt.Sprintf("seed %d", seed), made...)
				edits := count + int(seed%3)
				for index := range edits {
					at := index % count
					table, edit := sources[at].Edit(batch.table(at))
					batch.name += fmt.Sprintf(", table %d: %s", at, edit)
					batch.replace(t, at, table)
				}
				refused += batch.refused
				want, read := batch.settle(t)
				if !read {
					unread++
				} else if edits > 1 && !want.Equal(batch.last) {
					settled++
				}
			}
			t.Logf("%d batches: %d refused checks, %d batches of several edits that settled a cell, %d with a table that does not read back",
				batches, refused, settled, unread)
			if refused == 0 || settled == 0 {
				t.Errorf("%d checks refused an edit and %d batches of several edits settled a cell, want some of both", refused, settled)
			}
		})
	}

	for index, test := range pmdoctest.TablesWithUnclearCellIDs() {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			split := pmdoctest.TablesWithUnclearCellIDs()[index]
			split.After[0].Children[2].Children[0].Children[0].Children = pmdoctest.LineEnds()[:1]
			broken := compareBatch(test.Name+", with a row on two lines", split.Before[:]...)
			broken.replace(t, 0, split.After[0])
			if broken.refused == 0 {
				t.Error("no check refuses a row on two lines")
			}

			batch := compareBatch(test.Name, test.Before[:]...)
			for at, table := range test.After {
				batch.replace(t, at, table)
			}
			if batch.refused != 0 {
				t.Errorf("%d checks refuse the edits, want none", batch.refused)
			}
			if _, read := batch.settle(t); !read {
				t.Error("a table does not read back")
			}
		})
	}
}

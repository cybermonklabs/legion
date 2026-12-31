//go:build !race

package docs

import (
	"context"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	madeRewrites         = 50
	madeHistoryMaxBytes  = 2_000_000
	madeParagraphs       = 330
	madeWordsInParagraph = 72
)

func TestFiftyRewritesByWordsKeepTheHistorySmall(t *testing.T) {
	t.Parallel()
	checkRewrittenHistoryStaysSmall(t, (*madeText).rewriteWords)
}

func TestFiftyRewritesByParagraphsKeepTheHistorySmall(t *testing.T) {
	t.Parallel()
	checkRewrittenHistoryStaysSmall(t, (*madeText).rewriteParagraphs)
}

func checkRewrittenHistoryStaysSmall(t *testing.T, rewrite func(*madeText)) {
	t.Helper()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, "history")
	made := newMadeText(madeParagraphs, madeWordsInParagraph)
	written := func(*pmdoc.Node) *pmdoc.Node {
		t.Helper()
		lines := make([]string, len(made.paragraphs))
		for index, words := range made.paragraphs {
			lines[index] = "Part " + strings.Join(words, " ") + "."
		}
		tree, err := pmdoc.Parse(strings.Join(lines, "\n\n") + "\n")
		if err != nil {
			t.Fatalf("parse the made text: %v", err)
		}
		return tree
	}
	started := time.Now()
	last := rewriteStored(t, versioned, artifactID, 0, written)
	for number := 1; number <= madeRewrites; number++ {
		rewrite(made)
		last = rewriteStored(t, versioned, artifactID, number, written)
		compactStored(t, versioned, database, artifactID)
	}
	stored := storedUpdateBytes(t, database, artifactID)
	t.Logf("%d rewrites left %d bytes and took %v", madeRewrites, stored, time.Since(started))

	held, err := treeOf(loadDocument(t, versioned, artifactID).Doc)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if !held.EqualWithBlockIDs(last) {
		t.Fatal("the stored document reads otherwise than the last rewrite")
	}
	if stored > madeHistoryMaxBytes {
		t.Fatalf("%d rewrites left %d bytes, want at most %d", madeRewrites, stored, madeHistoryMaxBytes)
	}
}

func rewriteStored(t *testing.T, versioned *PgVersioned, artifactID string, number int, next func(held *pmdoc.Node) *pmdoc.Node) *pmdoc.Node {
	t.Helper()
	ctx := context.Background()
	loaded, err := versioned.Load(ctx, artifactID)
	if err != nil {
		t.Fatalf("load the document for rewrite %d: %v", number, err)
	}
	row, tree := rewrittenRow(t, loaded.Update, number, next)
	if _, err := versioned.AppendUpdate(ctx, artifactID, row); err != nil {
		t.Fatalf("append rewrite %d: %v", number, err)
	}
	return tree
}

func rewrittenRow(t *testing.T, state []byte, number int, next func(held *pmdoc.Node) *pmdoc.Node) (row []byte, tree *pmdoc.Node) {
	t.Helper()
	doc := newDocumentCopy(crdt.WithClientID(crdt.ClientID(1<<31 + number)))
	if len(state) > 0 {
		if err := decodeStoredState(doc, state); err != nil {
			t.Fatalf("open the document for rewrite %d: %v", number, err)
		}
	}
	before := doc.StateVector()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		var held *pmdoc.Node
		if len(state) > 0 {
			var err error
			if held, err = treeOfTransaction(txn, fragment); err != nil {
				return err
			}
		}
		tree = next(held)
		valid, err := pmdoc.ValidateDocument(tree, "a rewrite")
		if err != nil {
			return err
		}
		return pmdoc.UpdateDocument(txn, fragment, valid, held)
	}); err != nil {
		t.Fatalf("write rewrite %d: %v", number, err)
	}
	return crdt.EncodeStateAsUpdateV1(doc, before), tree
}

func compactStored(t *testing.T, versioned *PgVersioned, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := versioned.Compact(context.Background(), artifactID, 1); err != nil {
		t.Fatalf("compact the document: %v", err)
	}
	if rows := storedUpdateCount(t, database, artifactID); rows != 1 {
		t.Fatalf("the compaction left %d rows, want 1", rows)
	}
}

type madeText struct {
	random     *rand.Rand
	paragraphs [][]string
}

func newMadeText(paragraphs, words int) *madeText {
	made := &madeText{random: rand.New(rand.NewPCG(7364, 3))}
	for range paragraphs {
		made.paragraphs = append(made.paragraphs, made.words(words))
	}
	return made
}

func (m *madeText) rewriteWords() {
	for _, words := range m.paragraphs {
		length := len(words) * 3 / 5
		from := m.random.IntN(len(words) - length + 1)
		copy(words[from:], m.words(length))
	}
}

func (m *madeText) rewriteParagraphs() {
	for index, words := range m.paragraphs {
		if m.random.IntN(5) < 3 {
			m.paragraphs[index] = m.words(len(words))
		}
	}
}

func (m *madeText) words(count int) []string {
	words := make([]string, count)
	for index := range words {
		words[index] = m.word()
	}
	return words
}

func (m *madeText) word() string {
	letters := make([]byte, 3+m.random.IntN(7))
	for index := range letters {
		letters[index] = byte('a' + m.random.IntN(26))
	}
	word := string(letters)
	switch m.random.IntN(24) {
	case 0, 1, 2:
		return "`" + word + "`"
	case 3:
		return "[" + word + "](https://example.test/" + word + ")"
	case 4:
		return "**" + word + "**"
	default:
		return word
	}
}

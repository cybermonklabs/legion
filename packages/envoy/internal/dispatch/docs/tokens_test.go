package docs

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// separateTokens is the oracle the one-pass tokens are held to: each block's token encoded on its
// own (nodeToken), in pre-order, the last node carrying an id holding it, and the first block that
// cannot be encoded its error.
func separateTokens(t *testing.T, tree *pmdoc.Node) (map[string]string, error) {
	t.Helper()
	tokens := make(map[string]string)
	var failure error
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		id := node.ID()
		if id == "" {
			return true
		}
		token, err := nodeToken(node)
		if err != nil {
			failure = err
			return false
		}
		tokens[id] = token
		return true
	})
	if failure != nil {
		return nil, failure
	}
	return tokens, nil
}

// parseTokenTree parses markdown into the tree a test plants its block ids and values in. The ids
// the parse mints are removed, so every id in the tree is one the test chose.
func parseTokenTree(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	removeBlockIDs(tree)
	return tree
}

// setBlockID gives node the block id id.
func setBlockID(node *pmdoc.Node, id string) {
	node.Attrs.BlockID = pmdoc.Some(id)
}

// validTokenTree is tree validated as the read cache validates it, for the reads that take a
// validated tree (documentTokens, assembleRenderedBlocks, buildDocumentRead).
func validTokenTree(t *testing.T, tree *pmdoc.Node) pmdoc.ValidDocument {
	t.Helper()
	valid, err := pmdoc.ValidateDocument(tree, "BlockPathsAndTableRows")
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	return valid
}

func TestDocumentTokensKeepTheLastNodeInPreOrderForARepeatedID(t *testing.T) {
	t.Parallel()
	tree := parseTokenTree(t, "- Item one.\n\nFirst.\n\nSecond.\n")
	list := tree.Children[0]
	item := list.Children[0]
	itemParagraph := item.Children[0]
	first, second := tree.Children[1], tree.Children[2]
	setBlockID(item, "dup-a")
	setBlockID(itemParagraph, "dup-a")
	setBlockID(first, "dup-b")
	setBlockID(second, "dup-b")
	if err := tree.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}

	want, err := separateTokens(t, tree)
	if err != nil {
		t.Fatalf("separate tokens: %v", err)
	}
	wantDocument, err := nodeToken(tree)
	if err != nil {
		t.Fatalf("document token: %v", err)
	}
	for id, node := range map[string]*pmdoc.Node{"dup-a": itemParagraph, "dup-b": second} {
		token, err := nodeToken(node)
		if err != nil {
			t.Fatal(err)
		}
		if want[id] != token {
			t.Fatalf("oracle holds %q as %s, want the last node's %s", id, want[id], token)
		}
	}

	tokens := documentTokens(validTokenTree(t, tree))
	if tokens.documentErr != nil || tokens.blocksErr != nil {
		t.Fatalf("documentTokens errors: document %v, blocks %v", tokens.documentErr, tokens.blocksErr)
	}
	if tokens.document != wantDocument {
		t.Fatalf("document token = %s, want %s", tokens.document, wantDocument)
	}
	if !maps.Equal(tokens.blocks, want) {
		t.Fatalf("block tokens = %v, want %v", tokens.blocks, want)
	}

	document, blocks, err := encodedTokens(tree)
	if err != nil {
		t.Fatalf("encodedTokens: %v", err)
	}
	if document != wantDocument || !maps.Equal(blocks, want) {
		t.Fatalf("encodedTokens = %s %v, want %s %v", document, blocks, wantDocument, want)
	}
}

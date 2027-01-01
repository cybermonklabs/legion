//go:build !race

package docs

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	pagesParagraphs = 24
	pagesMadeWords  = 30
)

func TestPagesKeepTheirTextAfterFiftyRewrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	made := docstest.NewRewrittenText(pagesParagraphs, pagesMadeWords)
	artifactID := createDocument(t, database, "history")
	seedServiceText(t, service, artifactID, pagesMarkdown(made))

	alice := model.Actor{Kind: "user", ID: "alice"}
	comments := map[string]string{
		"untouched": "Opening 5 keeps its bold",
		"undone":    "Closing 7 holds",
		"offline":   "Opening 9 keeps",
	}
	for _, id := range []string{"untouched", "undone"} {
		if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: id, By: alice}, comments[id], nil); err != nil {
			t.Fatalf("mark the comment %q: %v", id, err)
		}
		if err := joinedProjectMark(service, artifactID, id, MarkRecord{Kind: "comment", By: "user:alice", Text: "About " + id}, alice); err != nil {
			t.Fatalf("record the comment %q: %v", id, err)
		}
	}
	waitForLandedAppends(t, service, artifactID)

	versioned := NewPgVersioned(database)
	rewrites := 0
	rewrite := func(count int) {
		t.Helper()
		for range count {
			rewrites++
			made.RewriteWords()
			rewriteStored(t, versioned, artifactID, rewrites, func(held *pmdoc.Node) *pmdoc.Node { return withMadeParts(t, held, made) })
			outcome, err := service.catchUpRoom(ctx, database.Pool, artifactID, service.srv.GetDoc(artifactID))
			if err != nil || outcome == catchUpGone || outcome == catchUpReplaced {
				t.Fatalf("bring the room to rewrite %d: outcome %v, %v", rewrites, outcome, err)
			}
			compactStored(t, versioned, database, artifactID)
		}
	}
	edits := []string{}
	shown := func() string {
		t.Helper()
		return renderedMarkdown(t, strings.NewReplacer(edits...).Replace(pagesMarkdown(made)))
	}
	requireStored := func(what string) {
		t.Helper()
		want := shown()
		waitFor(t, roomWait(t), what, func() bool { return storedMarkdown(t, database, artifactID) == want })
		waitForLandedAppends(t, service, artifactID)
	}
	shows := func(peer *docstest.Peer, who string) {
		t.Helper()
		if err := peer.AwaitText(t, peerMarkdown, shown()); err != nil {
			t.Fatalf("%s's page: %v", who, err)
		}
	}

	stays := connectWriter(t, server.URL, artifactID, "alice")
	leaves := connectWriter(t, server.URL, artifactID, "bob")
	undoes := connectWriter(t, server.URL, artifactID, "carol")
	shows(stays, "alice")
	shows(leaves, "bob")
	shows(undoes, "carol")

	origin := &pageOrigin{}
	undo := crdt.NewUndoManager(undoes.Doc, []crdt.SharedType{undoes.Doc.GetXmlFragment(fragmentName)}, crdt.WithTrackedOrigins(origin))
	defer undo.Destroy()
	sendPageUpdate(t, undoes, pageEdit(undoes.Doc, func() {
		editPage(t, undoes.Doc, origin, func(tree *pmdoc.Node) *pmdoc.Node {
			return replacedText(replacedText(tree, 7, comments["undone"], ""), 7, " the ", "the ")
		})
	}))
	edits = append(edits, "Closing 7 holds the", "the")
	requireStored("the page's delete to be stored")

	leaves.Close()
	undoes.Close()
	unsent := pageEdit(leaves.Doc, func() {
		editPage(t, leaves.Doc, origin, func(tree *pmdoc.Node) *pmdoc.Node {
			return replacedText(tree, 3, "Opening 3 keeps", "Opening 3 surely keeps")
		})
		markPage(t, leaves.Doc, "Closing 4 holds", pmdoc.Mark{Type: "strong"})
		markPage(t, leaves.Doc, comments["offline"], MarkSpec{Kind: MarkComment, ID: "offline", By: model.Actor{Kind: "user", ID: "bob"}}.pmMark())
	})

	rewrite(docstest.TextRewrites / 2)
	shows(stays, "alice")
	sendPageUpdate(t, stays, pageEdit(stays.Doc, func() {
		editPage(t, stays.Doc, origin, func(tree *pmdoc.Node) *pmdoc.Node {
			return replacedText(tree, 11, "Closing 11 holds", "Closing 11 still holds")
		})
	}))
	edits = append(edits, "Closing 11 holds", "Closing 11 still holds")
	requireStored("the open page's edit to be stored")
	rewrite(docstest.TextRewrites - docstest.TextRewrites/2)

	leaves = reconnectWriter(t, server.URL, artifactID, "bob", leaves.Doc)
	sendPageUpdate(t, leaves, unsent)
	edits = append(edits, "Opening 3 keeps", "Opening 3 surely keeps", "Closing 4 holds", "**Closing 4 holds**")
	requireStored("the page's offline edits to be stored")

	undoes = reconnectWriter(t, server.URL, artifactID, "carol", undoes.Doc)
	shows(undoes, "carol")
	sendPageUpdate(t, undoes, pageEdit(undoes.Doc, func() {
		if !undo.Undo() {
			t.Fatal("the page undid nothing")
		}
	}))
	edits = edits[2:]
	requireStored("the page's undo to be stored")

	shows(stays, "alice")
	shows(leaves, "bob")
	shows(undoes, "carol")
	select {
	case <-stays.Ended:
		t.Fatalf("the page that stayed was closed: %s", stays.Ending())
	default:
	}
	compactStored(t, versioned, database, artifactID)
	if stored, want := storedMarkdown(t, database, artifactID), shown(); stored != want {
		t.Fatalf("the compacted document renders\n%s\nwant\n%s", stored, want)
	}
	for who, doc := range map[string]*crdt.Doc{
		"the stored document": loadDocument(t, versioned, artifactID).Doc,
		"alice's page":        stays.Doc,
		"bob's page":          leaves.Doc,
		"carol's page":        undoes.Doc,
	} {
		tree, err := treeOf(doc)
		if err != nil {
			t.Fatalf("read %s: %v", who, err)
		}
		for id, words := range comments {
			if _, quote, found := pmdoc.FindMark(tree, string(MarkComment), id); !found || quote != words {
				t.Errorf("in %s the comment %q covers %q, want %q", who, id, quote, words)
			}
		}
		for _, id := range []string{"untouched", "undone"} {
			if _, recorded := doc.GetMap(marksMapName).Get(id); !recorded {
				t.Errorf("%s holds no record of the comment %q", who, id)
			}
		}
	}
}

type pageOrigin struct{ _ byte }

func pagesMarkdown(made *docstest.RewrittenText) string {
	lines := make([]string, len(made.Paragraphs))
	for index, words := range made.Paragraphs {
		lines[index] = fmt.Sprintf("Opening %[1]d keeps its **bold** words. **Part:** %[2]s **End:** Closing %[1]d holds the `code` words.",
			index, strings.Join(words, " "))
	}
	return strings.Join(lines, "\n\n") + "\n"
}

func renderedMarkdown(t *testing.T, markdown string) string {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the expected document: %v", err)
	}
	rendered, err := renderTree(tree)
	if err != nil {
		t.Fatalf("render the expected document: %v", err)
	}
	return rendered
}

func withMadeParts(t *testing.T, held *pmdoc.Node, made *docstest.RewrittenText) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(pagesMarkdown(made))
	if err != nil {
		t.Fatalf("parse the made parts: %v", err)
	}
	next := *held
	next.Children = make([]*pmdoc.Node, len(held.Children))
	for index, block := range held.Children {
		from, to := madePart(t, block)
		newFrom, newTo := madePart(t, tree.Children[index])
		rewritten := *block
		rewritten.Children = slices.Concat(block.Children[:from], tree.Children[index].Children[newFrom:newTo], block.Children[to:])
		next.Children[index] = &rewritten
	}
	return &next
}

func madePart(t *testing.T, block *pmdoc.Node) (from, to int) {
	t.Helper()
	at := func(label string) int {
		return slices.IndexFunc(block.Children, func(run *pmdoc.Node) bool { return run.Text == label })
	}
	from, to = at("Part:"), at("End:")
	if from < 0 || to < from {
		t.Fatalf("a paragraph has no made part: its runs %d and %d hold its labels", from, to)
	}
	return from, to
}

func replacedText(tree *pmdoc.Node, paragraph int, old, replacement string) *pmdoc.Node {
	for _, run := range tree.Children[paragraph].Children {
		run.Text = strings.Replace(run.Text, old, replacement, 1)
	}
	return tree
}

func editPage(t *testing.T, page *crdt.Doc, origin any, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	fragment := page.GetXmlFragment(fragmentName)
	if err := page.TransactE(func(txn *crdt.Transaction) error {
		tree, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		return pmdoc.Update(txn, fragment, edit(tree))
	}, origin); err != nil {
		t.Fatalf("edit the page: %v", err)
	}
}

func markPage(t *testing.T, page *crdt.Doc, quote string, mark pmdoc.Mark) {
	t.Helper()
	fragment := page.GetXmlFragment(fragmentName)
	if err := page.TransactE(func(txn *crdt.Transaction) error {
		tree, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		words, err := pmdoc.FindQuote(tree, quote, nil, nil)
		if err != nil {
			return err
		}
		return pmdoc.MarkRange(txn, fragment, words, mark)
	}); err != nil {
		t.Fatalf("mark %q in the page: %v", quote, err)
	}
}

func pageEdit(page *crdt.Doc, edit func()) []byte {
	before := page.StateVector()
	edit()
	return crdt.EncodeStateAsUpdateV1(page, before)
}

func sendPageUpdate(t *testing.T, peer *docstest.Peer, update []byte) {
	t.Helper()
	if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send the page's edit: %v", err)
	}
}

func reconnectWriter(t *testing.T, serverURL, artifactID, login string, doc *crdt.Doc) *docstest.Peer {
	t.Helper()
	peer := docstest.Dial(t, socketURL(serverURL, artifactID), http.Header{"X-Dispatch-User": []string{login}}, artifactID, doc)
	if _, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("authenticate %s's page again: %v", login, err)
	}
	return peer
}

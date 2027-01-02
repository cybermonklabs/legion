package refs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func TestTheCommentLoaderReadsTheExcerptWindowAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	createReferenceProject(t, tx, "WINDOW")
	createReferenceIssue(t, tx, "WINDOW-1", "WINDOW")
	const linkTail = "](dispatch://WINDOW-1)"
	linkAtTheEdge := "[" + strings.Repeat("x", itemExcerptWindow-2-len(linkTail)) + linkTail + " and more"
	if ItemCut(linkAtTheEdge[:itemExcerptWindow-1]).Head(text.Origins{}) == ItemCut(linkAtTheEdge).Head(text.Origins{}) {
		t.Fatal("a window one character shorter gives the link's body the same excerpt, so the body does not hold the window's length")
	}
	bodies := []string{
		strings.Repeat("x", 240), strings.Repeat("x", 1264), strings.Repeat("x", 1265), strings.Repeat("x", 10000),
		strings.Repeat("x", 230) + " dispatch://WINDOW-1 " + strings.Repeat("y", 2000), linkAtTheEdge,
	}
	want := map[[2]string]string{}
	for _, body := range bodies {
		comment := scanFixture(t, tx, "create the comment", `insert into comments (issue_key, author, body)
			values ('WINDOW-1', '{"kind":"user","id":"alice"}', $1) returning id::text`, body)
		insertReference(t, tx, "comment", comment, "issue", "WINDOW-1")
		want[[2]string{"comment", comment}] = mentions.HeadRefs(body, excerptRunes, "", text.Origins{})
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	sent := &storetest.SentStatements{}
	pool := storetest.SentStore(t, database, sent).Pool
	edges, err := Edges(ctx, pool, model.ServerReader, Query{Direction: "in", Kind: "issue", ID: "WINDOW-1", Kinds: []string{"mentions"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != len(want) {
		t.Fatalf("read %d edges, want %d", len(edges), len(want))
	}
	for _, edge := range edges {
		key := [2]string{edge.Node.Kind, edge.Node.ID}
		excerpt, found := want[key]
		if !found || edge.Excerpt == nil || edge.Excerpt.Text != excerpt {
			t.Errorf("%v excerpt = %#v, want %q", key, edge.Excerpt, excerpt)
		}
		delete(want, key)
	}
	loaders := 0
	for _, statement := range sent.Statements() {
		if !strings.Contains(statement.SQL, "select c.id::text") {
			continue
		}
		loaders++
		if statement.Rows != len(bodies) || statement.MaxColumnBytes != 1265 {
			t.Errorf("the comment loader returned %d rows with a longest column of %d bytes, want %d rows and 1265 bytes", statement.Rows, statement.MaxColumnBytes, len(bodies))
		}
	}
	if loaders != 1 {
		t.Errorf("recorded %d comment loader statements, want one", loaders)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Errorf("recorder missed wire data: %v", blind)
	}
}

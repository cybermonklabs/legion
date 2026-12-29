package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAskNodeKeepsTheDocumentAnUpperCaseOrBracedAnchorNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	specID, specRefKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	blockID, _ := createReferenceArtifact(t, tx, "", "CORE", "handbook-md")
	spellings := map[string]string{
		"upper case": insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000b1", "CORE-1", strings.ToUpper(specID), &blockID),
		"braces":     insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000b2", "CORE-1", "{"+specID+"}", &blockID),
	}
	wantParent := model.NodeParent{Kind: "artifact", ID: specID, Ref: "dispatch://" + specRefKey,
		NamedDocument: model.NamedDocument{QuestionDocument: model.TextScope{Named: true, Document: specID}}}
	for spelling, askID := range spellings {
		node, found, err := Node(ctx, tx, model.ServerReader, "ask", askID, false)
		if err != nil || !found {
			t.Fatalf("read the %s ask node: found=%t err=%v", spelling, found, err)
		}
		if node.Parent == nil || *node.Parent != wantParent {
			t.Errorf("the %s anchor's ask parent = %#v, want the spec %#v", spelling, node.Parent, wantParent)
		}
	}
}

func TestAnIDInAnotherSpellingNamesNoNodeAndFailsNoRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := WithResultNodes(context.Background())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	document, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	comment := createReferenceComment(t, tx, "CORE-1")
	message := insertScopeMessage(t, tx, "CORE-1")
	spellings := func(id string) []string { return []string{"{" + id + "}", "not-a-uuid"} }

	stored := []Target{{"artifact", document}, {"comment", comment}, {"message", message}}
	asked := []Target{{ResultNodeKind, "not-a-uuid"}}
	for _, target := range stored {
		asked = append(asked, target)
		for _, spelling := range spellings(target.ID) {
			asked = append(asked, Target{target.Kind, spelling})
			if _, found, err := Node(ctx, tx, model.ServerReader, target.Kind, spelling, false); err != nil || found {
				t.Errorf("read the %s %q alone: found=%t err=%v, want no node and no error", target.Kind, spelling, found, err)
			}
		}
	}
	nodes, err := resolveTargets(ctx, tx, model.ServerReader, false, asked)
	if err != nil {
		t.Fatalf("read the nodes of %v: %v", asked, err)
	}
	for _, target := range stored {
		if _, found := nodes[[2]string{target.Kind, target.ID}]; !found {
			t.Errorf("the %s %s names no node beside ids in another spelling", target.Kind, target.ID)
		}
	}
	if len(nodes) != len(stored) {
		t.Errorf("%d nodes answer %v, want the %d whose id is spelled as stored", len(nodes), asked, len(stored))
	}

	if _, err := tx.Exec(ctx, `update comments set edited_at = now() where id = $1::uuid`, comment); err != nil {
		t.Fatalf("edit the comment: %v", err)
	}
	if _, err := tx.Exec(ctx, `update messages set edited_at = now() where id = $1::uuid`, message); err != nil {
		t.Fatalf("edit the message: %v", err)
	}
	marks, err := ReadEventPostMarks(ctx, tx, map[ItemKind][]string{
		ItemComment: append(spellings(comment), comment),
		ItemMessage: append(spellings(message), message),
	})
	if err != nil {
		t.Fatalf("read the marks of posts beside ids in another spelling: %v", err)
	}
	for _, post := range []EventPost{{ItemComment, comment}, {ItemMessage, message}} {
		if _, found := marks[post]; !found {
			t.Errorf("the edited %s %s has no mark", post.Kind, post.ID)
		}
	}
	if len(marks) != 2 {
		t.Errorf("%d posts have marks, want the 2 whose id is spelled as stored", len(marks))
	}
}

package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestNoReadOutOfANodeNamesAHiddenEnd: a comment of PUB-1 links to a node of every kind that a reader can be kept from.
// The comment's own edges and the references of PUB-1 name each of them to a reader of PRIV, and none to one outside it.
//
// Control: keep every row in resolveNodes, or in the loader of one kind.
func TestNoReadOutOfANodeNamesAHiddenEnd(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	type end struct {
		target            Target
		outsider, insider model.Actor
	}
	documents := map[string]string{"PRIV-1/secret": accessPrivateDocument, "agent/" + accessPrivateSession + "/notes": accessConversationFile}
	var ends []end
	planted := map[string]bool{}
	for _, access := range nodeAccessCases() {
		if access.kind == graphstore.KindArtifact && !access.byRefKey {
			continue
		}
		planted[access.kind] = planted[access.kind] || len(access.hidden) == 0
		for _, id := range access.hidden {
			if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, $2, $3)`,
				accessPublicComment, access.kind, id); err != nil {
				t.Fatalf("link the comment to the %s %s: %v", access.kind, id, err)
			}
			if document, named := documents[id]; named {
				id = document
			}
			ends = append(ends, end{Target{Kind: access.kind, ID: id}, access.outsider, access.insider})
			planted[access.kind] = true
		}
	}
	for _, kind := range ResolvableKinds() {
		if !planted[kind] {
			t.Errorf("no link here leads to a hidden %s", kind)
		}
	}
	named := func(who model.Actor) map[string][]Target {
		t.Helper()
		edges, err := Edges(ctx, database.Pool, who, Query{Direction: "out", Kind: graphstore.KindComment, ID: accessPublicComment})
		if err != nil {
			t.Fatalf("read the edges out of the comment for %s: %v", who.ID, err)
		}
		references, err := Closure(ctx, database.Pool, who, accessIssue, text.Origins{})
		if err != nil {
			t.Fatalf("read the references of %s for %s: %v", accessIssue, who.ID, err)
		}
		found := map[string][]Target{}
		for _, edge := range edges {
			found["the comment's edges"] = append(found["the comment's edges"], Target{Kind: edge.Node.Kind, ID: edge.Node.ID})
		}
		for _, link := range references.Links {
			found["the issue's references"] = append(found["the issue's references"], Target{Kind: link.Node.Kind, ID: link.Node.ID})
		}
		return found
	}
	readers := map[string]map[string][]Target{}
	of := func(who model.Actor) map[string][]Target {
		if readers[who.ID] == nil {
			readers[who.ID] = named(who)
		}
		return readers[who.ID]
	}
	for _, end := range ends {
		for _, read := range []string{"the comment's edges", "the issue's references"} {
			if slices.Contains(of(end.outsider)[read], end.target) {
				t.Errorf("%s name the hidden %s %s to %s", read, end.target.Kind, end.target.ID, end.outsider.ID)
			}
			if !slices.Contains(of(end.insider)[read], end.target) {
				t.Errorf("%s leave the %s %s out for %s, who may read it", read, end.target.Kind, end.target.ID, end.insider.ID)
			}
		}
	}
}

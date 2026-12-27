package refs

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestGraphNodeParentsRequireIndependentVisibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	arms := refstest.SeedGraphArms(t, database)
	arms = append(arms, refstest.GraphArmFixture{
		Table: "graph_tuples", FromKind: "constraint", FromID: "44444444-4444-4444-8444-444444444441",
		Kind: "part_of", ToKind: "issue", ToID: "CORE-1",
	})
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ('ARMHIDDEN', 'Hidden parents', 'alice', 'private')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 1, 'Retained block text', '[{"kind":"user","id":"alice"}]'::jsonb
		from artifacts where ref_key = 'CORE-1/spec'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text)
		select id, 'b1', 1, 'Retained block text' from artifacts where ref_key = 'CORE-1/spec'`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	who := model.Actor{Kind: "user", ID: "alice"}
	selected := map[[2]string]bool{
		{"issues", "child_of"}:       true,
		{"artifacts", "attached_to"}: true,
		{"asks", "anchored_to"}:      true,
		{"asks", "owned_by"}:         true,
		{"comments", "anchored_to"}:  true,
		{"comments", "owned_by"}:     true,
		{"comments", "replies_to"}:   true,
		{"messages", "replies_to"}:   true,
		{"components", "part_of"}:    true,
		{"graph_tuples", "part_of"}:  true,
	}
	for index, arm := range arms {
		if !selected[[2]string{arm.Table, arm.Kind}] {
			continue
		}
		t.Run(fmt.Sprintf("arm-%02d/%s/%s", index+1, arm.Table, arm.Kind), func(t *testing.T) {
			before, found, err := Node(ctx, database.Pool, who, arm.FromKind, arm.FromID, false)
			if err != nil || !found || before.Parent == nil {
				t.Fatalf("read the subject with its parent: node=%+v found=%t error=%v", before, found, err)
			}
			parent, found, err := Node(ctx, database.Pool, who, arm.ToKind, arm.ToID, true)
			if err != nil || !found || before.Parent.Kind != parent.Kind || before.Parent.ID != parent.ID {
				t.Fatalf("subject parent=%+v, target=%+v found=%t error=%v", before.Parent, parent, found, err)
			}
			hideArmEndpoint(t, database, arm.ToKind, arm.ToID)
			target := Target{Kind: arm.FromKind, ID: arm.FromID}
			if arm.FromKind == "artifact" {
				if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, arm.FromID).Scan(&target.ID); err != nil {
					t.Fatal(err)
				}
			}
			for _, open := range []bool{true, false} {
				for _, allowed := range []bool{false, true, false} {
					projects := []string{"CORE"}
					if allowed {
						projects = append(projects, "ARMHIDDEN")
					}
					read := store.WithViewer(ctx, store.Viewer{Person: "alice", Open: open, Sees: projects})
					check := func(surface string, node model.GraphNode) {
						t.Helper()
						if node.ID != before.ID || node.Kind != before.Kind || node.Ref != before.Ref {
							t.Errorf("%s changed the visible subject: open=%t allowed=%t node=%+v, want %s %s at %s", surface, open, allowed, node, before.Kind, before.ID, before.Ref)
						}
						if allowed {
							if node.Parent == nil || node.Parent.Kind != before.Parent.Kind || node.Parent.ID != before.Parent.ID ||
								node.Parent.Ref != before.Parent.Ref || !reflect.DeepEqual(node.ParentVersion, before.ParentVersion) {
								t.Errorf("%s lost the authorized parent: got %+v at %v, want %+v at %v", surface, node.Parent, node.ParentVersion, before.Parent, before.ParentVersion)
							}
							if surface == "Node" && node.Parent != nil && node.Parent.NamedDocument != before.Parent.NamedDocument {
								t.Errorf("%s lost the authorized parent's question_document: got %+v, want %+v", surface, node.Parent.NamedDocument, before.Parent.NamedDocument)
							}
						} else {
							if node.Parent != nil || node.ParentVersion != nil {
								t.Errorf("%s disclosed the hidden parent: %+v at %v", surface, node.Parent, node.ParentVersion)
							}
							if arm.ToKind == "issue" && node.IssueKey != nil && *node.IssueKey == parent.ID {
								t.Errorf("%s disclosed the hidden parent as issue_key: %s", surface, *node.IssueKey)
							}
							if arm.ToKind == "artifact" && node.QuestionDocument.Document == parent.ID {
								t.Errorf("%s disclosed the hidden parent as question_document: %s", surface, parent.ID)
							}
						}
					}
					node, found, err := Node(read, request.Pool, who, arm.FromKind, arm.FromID, false)
					if err != nil || !found {
						t.Fatalf("Node lost the visible subject: open=%t allowed=%t found=%t error=%v", open, allowed, found, err)
					}
					check("Node", node)
					missing := Target{Kind: "issue", ID: "MISSING-1999999999"}
					nodes, err := Nodes(read, request.Pool, who, []Target{target, target, missing})
					if err != nil || len(nodes) != 1 {
						t.Fatalf("Nodes: nodes=%+v error=%v, want the subject alone", nodes, err)
					}
					check("Nodes", nodes[target])
					excerpts, err := ExcerptedNodes(read, request.Pool, who, []Target{target}, text.Origins{})
					if err != nil || len(excerpts) != 1 {
						t.Fatalf("ExcerptedNodes: nodes=%+v error=%v, want the subject", excerpts, err)
					}
					check("ExcerptedNodes", excerpts[target].Node)
					if allowed && arm.FromKind == "artifact" {
						block, found, err := Node(read, request.Pool, who, "block", target.ID+"#b1", true)
						if err != nil || !found || block.Parent == nil || block.Parent.ID != before.ID {
							t.Fatalf("read the authorized document block: node=%+v found=%t error=%v", block, found, err)
						}
						if body, err := CurrentBlockText(read, request.Pool, block.Parent.ID, block.BlockID); err != nil || body != "Retained block text" {
							t.Errorf("read the block through its retained internal parent: text=%q error=%v", body, err)
						}
					}
				}
			}
		})
	}
}

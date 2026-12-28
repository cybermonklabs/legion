package refs

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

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
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, owner, visibility) values ('ARMHIDDEN', 'Hidden parents', 'alice', 'alice', 'private')`); err != nil {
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
	server := model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}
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
			before, found, err := Node(ctx, database.Pool, server, arm.FromKind, arm.FromID, false)
			if err != nil || !found || before.Parent == nil {
				t.Fatalf("read the subject with its parent: node=%+v found=%t error=%v", before, found, err)
			}
			parent, found, err := Node(ctx, database.Pool, server, arm.ToKind, arm.ToID, true)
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
					viewer := store.Viewer{Person: "alice", Open: open, Sees: projects}
					read, who := store.WithViewer(ctx, viewer), actorOf(viewer)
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

func TestConversationFileSessionParentVisibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	storetest.CompleteSessionHistory(t, database)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values
		('SPOPEN', 'Visible sessions', 'alice', 'public'), ('SPHIDDEN', 'Hidden sessions', 'bob', 'private')`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	server := model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}
	type source struct {
		project, person string
		seenBefore      bool
	}
	type projection struct{ project, visibility, author string }
	type sight struct{ full, limited bool }
	for _, tc := range []struct {
		session         string
		source          *source
		projection      *projection
		outside, inside sight
	}{
		{"unknown", nil, nil, sight{true, false}, sight{true, false}},
		{"unknown-visible-node", nil, &projection{"SPOPEN", "project", "alice"}, sight{true, false}, sight{true, false}},
		{"unknown-hidden-node", nil, &projection{"SPHIDDEN", "project", "alice"}, sight{false, false}, sight{true, false}},
		{"visible-source", &source{project: "SPOPEN"}, nil, sight{true, true}, sight{true, true}},
		{"visible-source-visible-node", &source{project: "SPOPEN"}, &projection{"SPOPEN", "project", "alice"}, sight{true, true}, sight{true, true}},
		{"visible-source-hidden-node", &source{project: "SPOPEN"}, &projection{"SPHIDDEN", "project", "alice"}, sight{false, false}, sight{true, true}},
		{"visible-source-reserved-node", &source{project: "SPOPEN"}, &projection{"SPOPEN", "author", "bob"}, sight{false, false}, sight{false, false}},
		{"visible-source-own-reserved-node", &source{project: "SPOPEN"}, &projection{"SPOPEN", "author", "alice"}, sight{true, true}, sight{true, true}},
		{"hidden-source", &source{project: "SPHIDDEN"}, nil, sight{false, false}, sight{true, true}},
		{"hidden-source-stale-node", &source{project: "SPHIDDEN"}, &projection{"SPOPEN", "project", "alice"}, sight{false, false}, sight{true, true}},
		{"unplaced-own", &source{person: "alice"}, nil, sight{true, true}, sight{true, true}},
		{"unplaced-other", &source{person: "bob"}, nil, sight{true, false}, sight{true, false}},
		{"unplaced-shared", &source{}, nil, sight{true, false}, sight{true, false}},
		{"unplaced-earlier-use", &source{person: "alice", seenBefore: true}, nil, sight{true, false}, sight{true, false}},
	} {
		t.Run(tc.session, func(t *testing.T) {
			if tc.source != nil {
				if _, err := database.Pool.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker, person, seen_before)
					values ($1, nullif($2::text, ''), case when $2::text <> '' then true end, nullif($3::text, ''), $4)`,
					tc.session, tc.source.project, tc.source.person, tc.source.seenBefore); err != nil {
					t.Fatal(err)
				}
			}
			if tc.projection != nil {
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
							subject_project, target_project_keys, target_owner_required, target_parties,
							copied_project_keys, copied_owner_required, copied_parties)
						values ('session', $1, 'session', $2, 'live', '{}', now(), jsonb_build_object('kind', 'user', 'id', $3::text), 0,
							$4, '{}', false, '{}', '{}', false, '{}')`,
						tc.session, tc.projection.visibility, tc.projection.author, tc.projection.project)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			var id, refKey string
			if err := database.Pool.QueryRow(ctx, `insert into artifacts (session_id, slug, name, kind, created_by)
				values ($1, 'photo-png', 'photo.png', 'image', '{"kind":"user","id":"alice","project":"SPOPEN"}')
				returning id::text, ref_key`, tc.session).Scan(&id, &refKey); err != nil {
				t.Fatal(err)
			}
			before, found, err := Node(ctx, database.Pool, server, "artifact", refKey, true)
			if err != nil || !found || before.ID != id || before.Ref != "dispatch://agent/"+tc.session+"/artifact/photo-png" ||
				before.MadeAt == nil || before.ChangedAt == nil {
				t.Fatalf("read the conversation's file: node=%+v found=%t error=%v", before, found, err)
			}
			target := Target{Kind: "artifact", ID: refKey}
			for _, open := range []bool{true, false} {
				for _, allowed := range []bool{false, true, false} {
					projects, sees := []string{"SPOPEN"}, tc.outside
					if allowed {
						projects, sees = append(projects, "SPHIDDEN"), tc.inside
					}
					expected := before
					expected.Parent, expected.ParentVersion = nil, nil
					if (open && sees.full) || (!open && sees.limited) {
						expected.Parent = &model.NodeParent{Kind: "session", ID: tc.session, NamedDocument: noParentDocument()}
					}
					check := func(surface string, node model.GraphNode) {
						t.Helper()
						if node.MadeAt == nil || !node.MadeAt.Equal(*before.MadeAt) || node.ChangedAt == nil || !node.ChangedAt.Equal(*before.ChangedAt) {
							t.Errorf("%s changed the file's times: open=%t allowed=%t node=%+v", surface, open, allowed, node)
						}
						node.MadeAt, node.ChangedAt = before.MadeAt, before.ChangedAt
						if !reflect.DeepEqual(node, expected) {
							t.Errorf("%s: open=%t allowed=%t node=%+v, want %+v", surface, open, allowed, node, expected)
						}
					}
					viewer := store.Viewer{Person: "alice", Open: open, Sees: projects}
					read, who := store.WithViewer(ctx, viewer), actorOf(viewer)
					sessionNode, sessionFound, err := Node(read, request.Pool, who, "session", tc.session, false)
					wantSession := tc.projection != nil && expected.Parent != nil
					if err != nil || sessionFound != wantSession || (sessionFound && sessionNode.ID != tc.session) {
						t.Errorf("session Node: open=%t allowed=%t node=%+v found=%t error=%v, want found=%t", open, allowed, sessionNode, sessionFound, err, wantSession)
					}
					node, found, err := Node(read, request.Pool, who, "artifact", id, false)
					if err != nil || !found {
						t.Fatalf("Node lost the visible file: open=%t allowed=%t found=%t error=%v", open, allowed, found, err)
					}
					check("Node", node)
					nodes, err := Nodes(read, request.Pool, who, []Target{target, target, {Kind: "artifact", ID: "agent/missing/photo-png"}})
					if err != nil || len(nodes) != 1 {
						t.Fatalf("Nodes: nodes=%+v error=%v, want the file alone", nodes, err)
					}
					check("Nodes", nodes[target])
					excerpts, err := ExcerptedNodes(read, request.Pool, who, []Target{target}, text.Origins{})
					if err != nil || len(excerpts) != 1 {
						t.Fatalf("ExcerptedNodes: nodes=%+v error=%v, want the file alone", excerpts, err)
					}
					check("ExcerptedNodes", excerpts[target].Node)
				}
			}
		})
	}
}

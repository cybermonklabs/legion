//go:build testhooks

package graph_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestALinkToATypeThatItsAttributeRefusesIsInNoReadersList points blocks at blocks by an attribute that declares one type of
// target, out of an issue's spec and into it. A full and a limited member both get the links to that type and neither of the links
// to another, also while the attributes are hidden from the role of requests.
func TestALinkToATypeThatItsAttributeRefusesIsInNoReadersList(t *testing.T) {
	t.Parallel()
	const full, limited = apitest.BrokerTestPerson, "dave@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with a spec", map[string]any{"spec": "# Spec\n\nA passage.\n"})
	var spec string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1`, issue).Scan(&spec); err != nil {
		t.Fatalf("read the spec of %s: %v", issue, err)
	}
	document := func(name string) string {
		t.Helper()
		return testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, name, "# A document\n\nA passage.\n").ID
	}
	allowedOut, refusedOut, allowedIn, refusedIn := document("allowed-out.md"), document("refused-out.md"), document("allowed-in.md"), document("refused-in.md")
	testserver.AwaitSettledDocuments(t, rig.Database)

	apitest.SeedExec(t, rig.Database, "an attribute with one type of target", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('attribute', 'narrow/serves', 'attribute', 'project', 'live', '{"name": "serves", "targets": ["wanted"]}', now(), '{"kind":"user","id":"alice"}', 0)`)
	apitest.SeedExec(t, rig.Database, "its type of block", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('attribute', 'narrow/serves', 'attribute_of', 'supertag', 'narrow', now(), '{"kind":"user","id":"alice"}', 0, true)`)
	block := func(document, id, blockType string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "the block "+id, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, $2::text, ref_key || '#' || $2::text, $3, 'sha', 'excerpt', 1, now() from artifacts where id = $1::uuid`, document, id, blockType)
		apitest.SeedExec(t, rig.Database, "the node of the block "+id, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0 from document_blocks where artifact_id = $1::uuid and block_id = $2`, document, id)
	}
	point := func(from, fromBlock, to, toBlock string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "a pointer from "+fromBlock+" to "+toBlock, `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select source.artifact_id, source.block_id, source.node_id, 'block', target.node_id, 'serves', 1, 'block', source.node_id
			from document_blocks source, document_blocks target
			where source.artifact_id = $1::uuid and source.block_id = $2 and target.artifact_id = $3::uuid and target.block_id = $4`, from, fromBlock, to, toBlock)
	}
	block(spec, "pointing", "narrow")
	block(spec, "wanted", "wanted")
	block(spec, "other", "other")
	block(allowedOut, "target", "wanted")
	block(refusedOut, "target", "other")
	block(allowedIn, "source", "narrow")
	block(refusedIn, "source", "narrow")
	point(spec, "pointing", allowedOut, "target")
	point(spec, "pointing", refusedOut, "target")
	point(allowedIn, "source", spec, "wanted")
	point(refusedIn, "source", spec, "other")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	storetest.TurnRowSecurityOn(t, rig.Database)

	requireLists := func(when string) {
		t.Helper()
		for _, path := range []string{
			"/api/v1/issues/" + issue + "/references",
			"/api/v2/issues/" + issue + "/references?relation=links&relation=linked_from",
			"/api/v2/issues/" + issue + "/reference-summary",
		} {
			for _, login := range []string{full, limited} {
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
				apitest.RequireTaken(t, login+" reads "+path, answer, http.StatusOK)
				for _, link := range []struct {
					name, document string
					listed         bool
				}{
					{"out to a declared type", allowedOut, true}, {"out to another type", refusedOut, false},
					{"in to a declared type", allowedIn, true}, {"in to another type", refusedIn, false},
				} {
					if strings.Contains(answer.Body.String(), link.document) != link.listed {
						t.Errorf("%s, %s reads %s, where the link %s has to be listed: %t: %s", when, login, path, link.name, link.listed, answer.Body)
					}
				}
			}
		}
	}
	requireLists("with the attributes open")
	storetest.HideFromRequests(t, rig.Database, "graph_nodes", "kind = 'attribute'")
	storetest.HideFromRequests(t, rig.Database, "graph_tuples", "from_kind = 'attribute'")
	requireLists("with the attributes hidden from the role of requests")
}

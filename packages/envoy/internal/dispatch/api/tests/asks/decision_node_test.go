//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func requireDecidedBy(t *testing.T, database *store.Store, what, address, login string) graphstore.Tuple {
	t.Helper()
	return apitest.RequireDecidedByNode(t, database, what, address, graphstore.KindPerson, login)
}

func decisionNode(id, text string, attributes pmdoc.BlockValues) *pmdoc.Node {
	values := make(pmdoc.BlockValues, len(attributes))
	for name, value := range attributes {
		values[name] = value
	}
	attrs := pmdoc.Attrs{BlockID: pmdoc.Some(id), Block: values}
	return &pmdoc.Node{Type: "decision", Attrs: attrs, Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}},
	}}
}

func TestATieToAnotherIssueIsRefusedOnEveryWritePath(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	requirement := ":::requirement{#r1}\nA requirement.\n:::\n"
	titled := func(title string) model.Issue {
		response := apitest.CreateIssueRequest(t, handler, map[string]any{"project": "CORE", "title": title, "spec": requirement})
		if response.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	other := titled("Another team's transport")
	issue := titled("Our storage engine")
	const foreignAsk = "33333333-3333-4333-8333-333333333333"
	fromAsk := "dispatch://" + other.Key + "/ask/" + foreignAsk
	shaped := "dispatch://" + other.Key + "/spec#b-r1"
	for _, tie := range []struct {
		attribute, value, markdown string
	}{
		{"from_ask", fromAsk, ":::decision{#d1 from_ask=\"" + fromAsk + "\"}\nWe chose theirs.\n:::\n"},
		{"shaped", shaped, ":::decision{#d1 shaped=\"" + shaped + "\"}\nWe chose theirs.\n:::\n"},
	} {
		t.Run(tie.attribute, func(t *testing.T) {
			names := []string{`"` + tie.attribute + `"`, tie.value, other.Key, issue.Key}
			apitest.ExpectRefusal(t, "an upload", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "ties-" + tie.attribute + ".md", "content": tie.markdown,
			}, "alice"), http.StatusBadRequest, "INVALID_MARKDOWN", names...)
			apitest.ExpectRefusal(t, "an editor operation", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/spec/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": tie.markdown}},
			}, "alice"), http.StatusBadRequest, "INVALID_OP", names[:2]...)
			apitest.ExpectRefusal(t, "the issue's first document", apitest.CreateIssueRequest(t, handler, map[string]any{
				"project": "CORE", "title": "Quarterly hiring plan " + tie.attribute, "spec": tie.markdown,
			}), http.StatusBadRequest, "INVALID_MARKDOWN", names[:3]...)
		})
	}

	apitest.UploadAs(t, handler, issue.Key, "browser.md", "Before.\n", "alice")
	browser := apitest.ReadDecisionDocument(t, database, issue.Key, "browser-md")
	own := "dispatch://" + issue.Key + "/spec#b-r1"
	peer := apitest.ConnectBrowserPeer(t, documents, browser.Id)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, decisionNode("b1", "The browser ties elsewhere.", pmdoc.BlockValues{
			"from_ask": fromAsk, "shaped": []string{own, shaped},
		}))
		return nil
	})
	peer.Barrier(t)
	apitest.SettleIssue(t, documents, issue.Key)
	if apitest.LatestVersion(t, database, browser.Id).Number < 2 {
		t.Fatalf("settlement refused the browser's write, want it stored")
	}
	address := browser.Address("b1")
	if held := apitest.CurrentTies(t, database, address, refs.TupleShaped); len(held) != 1 || held[0].ToID != issue.Key+"/spec#r1" {
		t.Errorf("the browser's decision states the shaped %+v, want its tie inside %s alone", held, issue.Key)
	}
	if held := apitest.CurrentTies(t, database, address, refs.TupleFromAsk); len(held) != 0 {
		t.Errorf("the browser's decision states the from_ask %+v, want none to an ask of %s", held, other.Key)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from block_refs where artifact_id = $1 and block_id = 'b1' and (to_id = $2 or to_id like $3)
	`, browser.Id, foreignAsk, other.Key+"/%").Scan(&rows); err != nil {
		t.Fatalf("count the browser's rows into %s: %v", other.Key, err)
	}
	if rows != 0 {
		t.Errorf("the browser's decision holds %d block_refs rows into %s, want none", rows, other.Key)
	}
	requireDecidedBy(t, database, "the browser's tied decision", address, "alice")
}

func requireTypedNode(t *testing.T, database *store.Store, what, address, want, toKind, toID string) {
	t.Helper()
	apitest.RequireSupertag(t, database, address, want)
	if parents := apitest.CurrentTies(t, database, address, graphstore.TuplePartOf); len(parents) != 1 || parents[0].ToKind != toKind || parents[0].ToID != toID {
		t.Errorf("%s: %s states the part_of %+v, want one, to %s/%s", what, address, parents, toKind, toID)
	}
}

func TestADecisionInASettlementOfSeveralWritersNamesTheOneWhoWroteIt(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "browser.md", "Before.\n", "alice")
	browser := apitest.ReadDecisionDocument(t, database, issue.Key, "browser-md")

	bob := apitest.ConnectPeerAs(t, documents, browser.Id, "bob")
	testcleanup.Add(t, bob.Close)
	alice := apitest.ConnectPeerAs(t, documents, browser.Id, "alice")
	alice.AppendParagraph(t, "Alice adds an unrelated line.")
	alice.Barrier(t)
	alice.CloseAndWait(t)
	bob.Barrier(t)
	decision := decisionNode("b1", "Bob decides.", nil)
	decision.Children = append(decision.Children, &pmdoc.Node{Type: "reading", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("g1")}, Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Bob reads his own decision."}}},
	}})
	bob.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, decision)
		return nil
	})
	bob.Barrier(t)
	apitest.SettleIssue(t, documents, issue.Key)

	settled := apitest.LatestVersion(t, database, browser.Id)
	var authors []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(a->>'id' order by a->>'id'), '{}') from artifact_versions v, jsonb_array_elements(v.authors) a
		where v.artifact_id = $1 and v.number = $2
	`, browser.Id, settled.Number).Scan(&authors); err != nil {
		t.Fatalf("read the settled version's authors: %v", err)
	}
	if !slices.Equal(authors, []string{"alice", "bob"}) {
		t.Fatalf("the settled version %d lists the authors %v, want alice and bob: the settlement of several writers this case needs", settled.Number, authors)
	}
	requireDecidedBy(t, database, "a settlement alice and bob both wrote", browser.Address("b1"), "bob")
	if held := apitest.CurrentTies(t, database, browser.Address("g1"), graphstore.TupleAuthoredBy); len(held) != 1 || held[0].ToKind != graphstore.KindPerson || held[0].ToID != "bob" {
		t.Errorf("the reading g1 states the authored_by %+v, want bob, who wrote it; the version lists alice first", held)
	}
}

func TestAReadingInAnAskBlockStandsUnderTheAskTheBlockShows(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	t.Run("a browser's new ask block", func(t *testing.T) {
		apitest.UploadAs(t, handler, issue.Key, "browser.md", "Before.\n", "alice")
		browser := apitest.ReadDecisionDocument(t, database, issue.Key, "browser-md")
		apitest.WriteBrowserDocument(t, documents, browser.Id, "Before.\n\n::::ask{#a9 urgency=\"med\" multiple=\"false\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait\n\n"+
			":::reading{#g9}\nThe agent reads it as shipping.\n:::\n::::\n")
		apitest.SettleIssue(t, documents, issue.Key)
		if apitest.LatestVersion(t, database, browser.Id).Number < 2 {
			t.Fatalf("settlement wrote no version of the browser's ask block")
		}
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where block_artifact_id = $1`, browser.Id).Scan(&rows); err != nil {
			t.Fatalf("count the browser document's asks: %v", err)
		}
		if rows != 0 {
			t.Fatalf("the browser's ask block holding a reading opened %d asks, want none: settlement flags it", rows)
		}
		requireTypedNode(t, database, "a reading in a new ask block that shows no ask", browser.Address("g9"), refs.BlockSupertag, refs.BlockNodeKind, browser.Address("a9"))
	})
}

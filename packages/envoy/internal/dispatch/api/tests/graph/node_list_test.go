//go:build testhooks

package graph_test

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func requireTheNodeListHoldsEachTarget(t *testing.T, handler http.Handler, references []string, targets []displaymodel.ReferenceTarget) {
	t.Helper()
	most := min(len(references), 200)
	references, targets = references[:most], targets[:most]
	address := "/api/v2/nodes?include=made_by&limit=200&" + url.Values{"ref": references}.Encode()
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "alice")
	apitest.WantStatus(t, "list the nodes of the references", answer, http.StatusOK)
	list := apitest.DecodeBody[struct {
		Items []ops.Node `json:"items"`
		Total int        `json:"total"`
	}](t, answer)
	if len(list.Items) != len(targets) || list.Total != len(targets) {
		t.Errorf("the list holds %d of %d nodes for %d references", len(list.Items), list.Total, len(targets))
	}
	items := map[string]ops.Node{}
	for _, item := range list.Items {
		items[item.Ref] = item
	}
	for _, target := range targets {
		item, listed := items[target.Ref]
		if !listed {
			t.Errorf("the list holds no node for %s", target.Ref)
			continue
		}
		want := target
		want.Kind, want.Name, want.NameTree, want.TextTree, want.DocumentName = "", "", nil, nil, ""
		got := displaymodel.ReferenceTarget{
			Ref: item.Ref, Gone: item.State == graphstore.StateGone, Ambiguous: item.Ambiguous,
			EditedAt: item.EditedAt, DeletedAt: item.DeletedAt, DeletedBy: item.DeletedBy, Author: item.MadeBy,
		}
		if block := item.Block; block != nil {
			got.IndexOwed, got.Pin = block.IndexOwed, block.Pin
			got.Gone = got.Gone || block.IndexOwed && target.Gone
		}
		if item.Issue != nil {
			got.Status = item.Issue.Status
		}
		if item.Ask != nil {
			got.AskPart = item.Ask.Part
		}
		if target.Author == nil {
			got.Author = nil
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the list holds %s as %s, and the references' read as %s", target.Ref, apitest.AsJSON(t, got), apitest.AsJSON(t, want))
		}
		if line, _ := refs.Title(target.Name, text.Origins{}); strings.TrimSuffix(item.Title, "…") != strings.TrimSuffix(line, "…") {
			t.Errorf("the list titles %s %q, and the references' read names it %q", target.Ref, item.Title, target.Name)
		}
		if name := target.DocumentName; name != "" && (item.Document == nil || item.Document.Name != name) {
			t.Errorf("the list holds %s in the document %s, want %s", target.Ref, apitest.AsJSON(t, item.Document), name)
		}
	}
}

func TestANodeListIsAskedForInExactlyOneWay(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	issue := "issue=" + rig.Issue
	refs, on, person := "ref="+url.QueryEscape(rig.Spec), "on="+url.QueryEscape(rig.Spec), "person=alice"
	for _, asked := range []struct {
		name, query, input string
	}{
		{"none of the four", "", "ref"},
		{"none of the four beside a limit", "limit=1", "ref"},
		{"ref and issue", refs + "&" + issue + "&kind=lens", "issue"},
		{"ref and on", refs + "&" + on, "on"},
		{"issue and person", issue + "&kind=lens&" + person, "person"},
		{"on and person", on + "&" + person, "person"},
		{"an issue with no kind and no state", issue, "kind"},
		{"an issue with a kind and a state", issue + "&kind=lens&state=proposed", "state"},
		{"an issue with a kind that it does not list", issue + "&kind=block", "kind"},
		{"a view beside another kind than decision", issue + "&kind=lens&view=spec-marks", "view"},
		{"a kind with no issue", on + "&kind=lens", "kind"},
		{"a state with no issue", person + "&state=proposed", "state"},
		{"a project with no person", issue + "&kind=lens&project=RSN", "project"},
		{"a member that it does not add", issue + "&kind=lens&include=author", "include"},
		{"an offset with no person", issue + "&kind=lens&offset=1", "offset"},
		{"a ref that names no node", refs + "&ref=not+an+address", "ref"},
		{"an empty ref", "ref=", "ref"},
		{"more addresses than one request takes", strings.Repeat(refs+"&", 200) + refs, "ref"},
		{"an on that names no node", "on=not+an+address", "on"},
		{"an empty on", "on=", "on"},
		{"an on that names a person", "on=" + url.QueryEscape("dispatch://person/alice"), "on"},
	} {
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?"+asked.query, nil, "alice")
		refusal := apitest.DecodeBody[struct {
			Code  string `json:"code"`
			Input string `json:"input"`
		}](t, answer)
		if answer.Code != http.StatusBadRequest || refusal.Code != "INVALID_INPUT" || refusal.Input != asked.input {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_INPUT that names %s", asked.name, answer.Code, answer.Body.String(), asked.input)
		}
	}
	for _, query := range []string{refs, issue + "&kind=constraint", issue + "&state=proposed", issue + "&kind=decision&view=spec-marks", on, person, person + "&project=RSN"} {
		if answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?"+query, nil, "alice"); answer.Code != http.StatusOK {
			t.Errorf("GET /api/v2/nodes?%s: status=%d body=%s, want 200", query, answer.Code, answer.Body.String())
		}
	}
}

func TestANodeListTitlesANamedNodeByItsWholeName(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	titleOf := func(address string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?"+url.Values{"ref": {address}}.Encode(), nil, "alice")
		apitest.WantStatus(t, "read "+address, answer, http.StatusOK)
		list := apitest.DecodeBody[struct {
			Items []ops.Node `json:"items"`
		}](t, answer)
		if len(list.Items) != 1 || list.Items[0].State != graphstore.StateLive {
			t.Fatalf("the list answers %s for %s, want the one live node", answer.Body.String(), address)
		}
		return list.Items[0].Title
	}
	for _, named := range []struct{ project, name, title string }{
		{"TWO", "Find the nodes\nof the whole graph", "Find the nodes\nof the whole graph"},
		{"CUT", "Find the nodes\n" + strings.Repeat("x", 300), "Find the nodes\n" + strings.Repeat("x", 224) + "…"},
	} {
		issue := apitest.CreateInteractionIssue(t, handler, named.project, named.name, "A paragraph.\n")
		apitest.SeedExec(t, database, "a document's name of two lines", `update artifacts set name = $2 where id = $1::uuid`, issue.PrimaryArtifactID, named.name)
		apitest.SeedExec(t, database, "a component's title of two lines", `
			with source as (
				insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
				values ($1, 'example/core', 'main', 1, '{"kind":"user","id":"alice"}') returning id
			), snapshot as (
				insert into architecture_snapshots (project_key, commit, files) values ($1, 'abc123', '{}'::jsonb) returning id
			)
			insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select $1, 'web', $2, '', snapshot.id, source.id from source, snapshot`, named.project, named.name)
		for _, address := range []string{"dispatch://" + issue.Key, "dispatch://" + issue.Key + "/spec", "dispatch://" + named.project + "/component/web"} {
			if title := titleOf(address); title != named.title {
				t.Errorf("the list titles %s %q, want %q", address, title, named.title)
			}
		}
		comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": named.name}, "alice")
		if title := titleOf("dispatch://" + issue.Key + "/comment/" + comment.ID); title != "Find the nodes" {
			t.Errorf("the list titles a comment of two lines %q, want its first line", title)
		}
	}
}

func walkNodeList(t *testing.T, handler http.Handler, address, reader string) (ids []string, totals []int) {
	t.Helper()
	for address != "" {
		page := nodeListAnswer(t, apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, reader))
		if len(page.Items) == 0 {
			t.Fatalf("GET %s as %s holds no node, after %v", address, reader, ids)
		}
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		totals = append(totals, page.Total)
		if address = ""; page.Next != nil {
			address = *page.Next
		}
	}
	return ids, totals
}

// TestThePageBehindAnOffsetGoesOnFromIt walks a lens with its findings, which share one time, so that the kind and
// the id alone order them.
func TestThePageBehindAnOffsetGoesOnFromIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	rig.Invoke(rig.Paragraph, graphstore.LensKindPreMortem, "alice", map[string]any{"findings": []string{"The first.", "The second."}})
	for range 2 {
		apitest.CreateThreadComment(t, rig.Handler, rig.Issue, map[string]any{"body": "A remark"}, "alice")
	}
	require := func(when, reader string) {
		t.Helper()
		const list = "/api/v2/nodes?person=alice"
		want, _ := walkNodeList(t, rig.Handler, list+"&limit=1", reader)
		if len(want) < 5 {
			t.Fatalf("%s, %s walks %v, want the lens, its two findings and the two comments", when, reader, want)
		}
		for _, from := range []struct{ limit, offset int }{{1, 0}, {2, 0}, {2, 1}, {3, 2}} {
			got, _ := walkNodeList(t, rig.Handler, fmt.Sprintf("%s&limit=%d&offset=%d", list, from.limit, from.offset), reader)
			if !slices.Equal(got, want[from.offset:]) {
				t.Errorf("%s, %s walks %v from limit=%d&offset=%d, want %v", when, reader, got, from.limit, from.offset, want[from.offset:])
			}
		}
		behind := nodeListAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, fmt.Sprintf("%s&limit=1&offset=%d", list, len(want)), nil, reader))
		if len(behind.Items) != 0 || behind.Total != len(want) || behind.Next != nil {
			t.Errorf("%s, %s reads %d nodes of %d behind the last one, want none of %d and no next page", when, reader, len(behind.Items), behind.Total, len(want))
		}
	}
	require("while every project is public", "bob")
	apitest.CreateReferenceAPIProject(t, rig.Handler, "HIDDEN")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HIDDEN")
	require("while a project is private", "bob")
}

func TestAnAddressThatNamesNothingStandsBehindEveryNode(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "An issue", "A paragraph.\n")
	apitest.SeedExec(t, database, "a component", `
		with source as (
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('CORE', 'example/core', 'main', 1, '{"kind":"user","id":"alice"}') returning id
		), snapshot as (
			insert into architecture_snapshots (project_key, commit, files) values ('CORE', 'abc123', '{}'::jsonb) returning id
		)
		insert into components (project_key, id, title, prose, snapshot_id, source_id)
		select 'CORE', 'web', 'Web', '', snapshot.id, source.id from source, snapshot`)
	query := url.Values{"ref": {"dispatch://CORE/component/zzz", "dispatch://CORE-404", "dispatch://CORE/component/web", "dispatch://" + issue.Key}}
	address, want := "/api/v2/nodes?limit=1&"+query.Encode(), []string{issue.Key, "CORE/web", "", ""}
	for place, id := range want {
		page := nodeListAnswer(t, apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "alice"))
		gone := page.Items[0].State == graphstore.StateGone
		if gone != (id == "") || !gone && page.Items[0].ID != id {
			t.Errorf("place %d holds %s %q, want %q, and nothing where that is empty", place, page.Items[0].State, page.Items[0].ID, id)
		}
		if page.Next == nil {
			if place != len(want)-1 {
				t.Fatalf("the list ends at place %d, want %d", place, len(want)-1)
			}
			break
		}
		address = *page.Next
	}
}

func TestADecisionThatNoReadCanShowTakesNoPlace(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	var asks [3]string
	for index := range asks {
		asks[index] = apitest.CreateIssueAsk(t, rig.Handler, rig.Issue, fmt.Sprintf("Question %d?", index))
	}
	for _, broken := range asks[1:] {
		apitest.SeedExec(t, rig.Database, "options of no words", `update asks set options = '[1]'::jsonb where id = $1::uuid`, broken)
	}
	for _, limit := range []int{1, 2, 50} {
		ids, totals := walkNodeList(t, rig.Handler, fmt.Sprintf("/api/v2/nodes?issue=%s&kind=decision&limit=%d", rig.Issue, limit), "alice")
		if !slices.Equal(ids, asks[:1]) || !slices.Equal(totals, []int{1}) {
			t.Errorf("limit=%d walks %v of %v, want the one question %s of 1", limit, ids, totals, asks[0])
		}
	}
}

//go:build testhooks

package graph_test

import (
	"net/http"
	"net/url"
	"reflect"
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
		got := displaymodel.ReferenceTarget{
			Ref: item.Ref, Kind: target.Kind, Name: target.Name, NameTree: target.NameTree, TextTree: target.TextTree, DocumentName: target.DocumentName,
			Gone: item.State == graphstore.StateGone, Ambiguous: item.Ambiguous,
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
		if !reflect.DeepEqual(got, target) {
			t.Errorf("the list holds %s as %s, and the references' read as %s", target.Ref, apitest.AsJSON(t, got), apitest.AsJSON(t, target))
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

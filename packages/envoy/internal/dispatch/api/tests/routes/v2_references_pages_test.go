//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestTheReferenceSummaryAdmitsTheReadersOfTheReferencesRead(t *testing.T) {
	t.Parallel()
	declared := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
		declared[route.Method+" "+route.Pattern] = route
	}
	list, listed := declared["GET /api/v2/issues/{key}/references"]
	summary, summarized := declared["GET /api/v2/issues/{key}/reference-summary"]
	if !listed || !summarized {
		t.Fatalf("the server declares the references read (%t) and its summary (%t), want both", listed, summarized)
	}
	if !reflect.DeepEqual(summary.Caller, list.Caller) || summary.Sight != list.Sight {
		t.Fatalf("the summary admits the callers %+v at the sight %v, and the references read %+v at %v", summary.Caller, summary.Sight, list.Caller, list.Sight)
	}
}

func TestEachV2ReferencesListPagesPastItsLimit(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Clock: clocktest.New(time.Now()), GraphTestOptions: testserver.GraphTestOptions{ReferencesBound: issues.ReferencesClosureBoundForTest}})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	other := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	otherOwner := "/api/v1/issues/" + other.Key
	want := map[string]map[[2]string]bool{
		"members":     {},
		"links":       {{"issue", other.Key}: false},
		"linked_from": {},
	}
	names := map[string]string{}
	wantNames := map[[2]string]string{{"issue", other.Key}: other.Title}
	body := "It links dispatch://" + other.Key
	for _, name := range []string{"first.md", "second.md", "third.md"} {
		document := apitest.UploadDocument(t, handler, otherOwner, name, "A document the issue links to.\n").Artifact
		body += " dispatch://" + other.Key + "/artifact/" + document.Slug
		names[document.ID] = name
		wantNames[[2]string{"artifact", document.ID}] = name
		want["members"][[2]string{"artifact", document.ID}] = true
		want["links"][[2]string{"artifact", document.ID}] = true
	}
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, body+" here.")
	for _, day := range []string{"**Friday**", "*Monday*"} {
		citingBody := "It cites dispatch://" + issue.Key + " on " + day + "."
		comment := apitest.CreateReferenceAPIComment(t, handler, other.Key, citingBody)
		want["linked_from"][[2]string{"comment", comment.ID}] = false
		wantNames[[2]string{"comment", comment.ID}] = citingBody
	}
	citing := apitest.UploadDocument(t, handler, otherOwner, "cites.md", "It cites dispatch://"+issue.Key+" here.\n").Artifact
	want["linked_from"][[2]string{"artifact", citing.ID}] = false
	wantNames[[2]string{"artifact", citing.ID}] = "cites.md"

	target := "/api/v2/issues/" + issue.Key + "/references"
	read := func(t *testing.T, query string, trees bool) (core.PageForTest[issues.ReferenceRowV2ForTest], string) {
		t.Helper()
		response := testserver.ListRead(t, handler, target+query, apitest.ListReadOptions{Trees: trees})
		tag := apitest.ListETagOf(t, response, "GET "+target+query)
		answer := apitest.DecodeBody[core.PageForTest[issues.ReferenceRowV2ForTest]](t, response)
		raw := apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, response)
		for index, row := range answer.Items {
			node := [2]string{row.Node.Kind, row.Node.ID}
			if name, held := wantNames[node]; !held || name == "" || row.Name != name {
				t.Fatalf("GET %s%s (trees=%v): %s %s is named %q; want the stored name %q",
					target, query, trees, node[0], node[1], row.Name, name)
			}
			if trees {
				if row.NameTree == nil {
					t.Fatalf("GET %s%s with trees: %s %s named %q carries no name_tree", target, query, node[0], node[1], row.Name)
				}
				got := apitest.SameShape(t, json.RawMessage(row.NameTree))
				wantTree := apitest.SameShape(t, pmdoc.DisplayJSONWithout(row.Name, pmdoc.DisplayLatest, nil))
				if !bytes.Equal(got, wantTree) {
					t.Errorf("GET %s%s with trees: %s %s name_tree is\n\t%s\nwant the tree of %q\n\t%s",
						target, query, node[0], node[1], got, row.Name, wantTree)
				}
			} else if tree, carried := raw.Items[index]["name_tree"]; carried {
				t.Errorf("GET %s%s without trees: %s %s carries name_tree %s", target, query, node[0], node[1], tree)
			}
			if row.Artifact != nil {
				document := row.Artifact
				if document.ID != row.Node.ID || document.Name != names[document.ID] ||
					document.IssueKey == nil || *document.IssueKey != other.Key || document.Project != "OPS" {
					t.Fatalf("GET %s%s (trees=%v): %s %s carries artifact %+v; want its own document named %q, owned by %s in OPS",
						target, query, trees, node[0], node[1], document, names[row.Node.ID], other.Key)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw.Items[index]["artifact"], &fields); err != nil {
					t.Fatalf("decode GET %s%s artifact %s: %v", target, query, document.ID, err)
				}
				for _, field := range []string{"approval", "markdown", "markdown_tree", "asks"} {
					if value, carried := fields[field]; carried {
						t.Errorf("GET %s%s (trees=%v): artifact %s carries %s %s; want the cited document's metadata alone",
							target, query, trees, document.ID, field, value)
					}
				}
			}
		}
		return answer, tag
	}
	etags := map[string]string{}
	for _, relation := range []string{"members", "links", "linked_from"} {
		t.Run(relation, func(t *testing.T) {
			nodes := want[relation]
			seen := map[bool]map[[2]string]bool{false: {}, true: {}}
			for offset := 0; offset < len(nodes); offset += 2 {
				query := "?relation=" + relation + "&limit=2&offset=" + strconv.Itoa(offset)
				tags := map[bool]string{}
				for _, trees := range []bool{false, true} {
					answer, tag := read(t, query, trees)
					if answer.Total != len(nodes) || answer.Limit != 2 || answer.Offset != offset ||
						len(answer.Items) != min(2, len(nodes)-offset) {
						t.Fatalf("%s (trees=%v) page: total=%d items=%d limit=%d offset=%d; want total=%d items=%d limit=2 offset=%d",
							relation, trees, answer.Total, len(answer.Items), answer.Limit, answer.Offset,
							len(nodes), min(2, len(nodes)-offset), offset)
					}
					for _, row := range answer.Items {
						node := [2]string{row.Node.Kind, row.Node.ID}
						if seen[trees][node] {
							t.Fatalf("%s (trees=%v) answers %s %s on two pages", relation, trees, node[0], node[1])
						}
						seen[trees][node] = true
						document, listed := nodes[node]
						switch {
						case !listed:
							t.Fatalf("%s (trees=%v) answers %s %s, which the fixture does not put on it", relation, trees, node[0], node[1])
						case document && (row.Artifact == nil || row.Artifact.ID != row.Node.ID):
							t.Fatalf("%s (trees=%v) row %s %s carries artifact %+v; want the document's own row", relation, trees, node[0], node[1], row.Artifact)
						case !document && row.Artifact != nil:
							t.Fatalf("%s (trees=%v) row %s %s carries artifact %s; want null", relation, trees, node[0], node[1], row.Artifact.ID)
						}
					}
					if owner, taken := etags[tag]; taken {
						t.Fatalf("%s (trees=%v, offset=%d) answered the ETag %s that %s answered too", relation, trees, offset, tag, owner)
					}
					etags[tag] = relation
					tags[trees] = tag
					apitest.RequireNotModified(t, testserver.ListRead(t, handler, target+query, apitest.ListReadOptions{Trees: trees, Etag: tag}), tag,
						"GET "+target+query)
				}
				for _, trees := range []bool{false, true} {
					response := testserver.ListRead(t, handler, target+query, apitest.ListReadOptions{Trees: trees, Etag: tags[!trees]})
					if tag := apitest.ListETagOf(t, response, "GET "+target+query+" with the other header variant's ETag"); tag != tags[trees] {
						t.Errorf("%s (trees=%v, offset=%d) sent the other header variant's ETag answered %s; want %s",
							relation, trees, offset, tag, tags[trees])
					}
				}
			}
			for _, trees := range []bool{false, true} {
				if len(seen[trees]) != len(nodes) {
					t.Fatalf("%s (trees=%v) paged %d distinct nodes; want all %d", relation, trees, len(seen[trees]), len(nodes))
				}
			}
		})
	}
	if plain, plainTag := read(t, "?limit=2", false); plain.Total != len(want["members"]) || etags[plainTag] != "members" {
		t.Fatalf("a read naming no relation answered total=%d under the ETag of %q; want members' first page", plain.Total, etags[plainTag])
	}

	firstPage, secondPage := "?relation=members&limit=2", "?relation=members&limit=2&offset=2"
	first, firstTag := read(t, firstPage, false)
	_, secondTag := read(t, secondPage, false)
	var name string
	if len(first.Items) > 0 {
		name = names[first.Items[0].Node.ID]
	}
	if name == "" {
		t.Fatalf("members' first page answered %+v; want it to begin with a document the issue links to", first.Items)
	}
	apitest.UploadDocument(t, handler, otherOwner, name, "A document the issue links to, written again.\n")
	if _, tag := read(t, firstPage, false); tag == firstTag {
		t.Fatalf("members' first page kept the ETag %s after a new version of %s, a document it holds", firstTag, name)
	}
	if _, tag := read(t, secondPage, false); tag != secondTag {
		t.Fatalf("members' second page moved its ETag from %s to %s after a new version of %s, a document it does not hold", secondTag, tag, name)
	}
}

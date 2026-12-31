//go:build testhooks

package graph_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func referenceSectionsForTest(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Independent source for inbound links",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create source issue: %d %s", response.Code, response.Body)
	}
	other := apitest.DecodeBody[model.Issue](t, response)
	both := apitest.CreateReferenceAPIComment(t, handler, other.Key, "A link back to dispatch://"+issue.Key)
	apitest.CreateReferenceAPIComment(t, handler, other.Key, "Incoming only: dispatch://"+issue.Key)
	out := apitest.CreateReferenceAPIComment(t, handler, other.Key, "Outgoing only")
	apitest.CreateReferenceAPIComment(t, handler, issue.Key,
		"dispatch://"+other.Key+"/comment/"+both.ID+" dispatch://"+other.Key+"/comment/"+out.ID)
	return handler, issue.Key, both.ID
}

func TestReferencesCountsOnlyEqualSectionsOfWholeAnswer(t *testing.T) {
	t.Parallel()
	type counts struct {
		Outgoing  int  `json:"references_count"`
		Incoming  int  `json:"referenced_by_count"`
		Truncated bool `json:"truncated"`
	}
	raw, err := os.ReadFile("../../../../../../contracts/fixtures/references-sections.json")
	if err != nil {
		t.Fatal(err)
	}
	var want counts
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	handler, key, _ := referenceSectionsForTest(t)
	whole := apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest", "")
	if whole.Code != http.StatusOK {
		t.Fatalf("whole references: %d %s", whole.Code, whole.Body)
	}
	full := apitest.DecodeBody[model.IssueReferences](t, whole)
	if len(full.Links) != 2 || len(full.LinkedFrom) != 2 {
		t.Fatalf("seeded %d outgoing and %d incoming links; want two each", len(full.Links), len(full.LinkedFrom))
	}
	read := apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest&counts=only", "")
	if read.Code != http.StatusOK {
		t.Fatalf("reference counts: %d %s", read.Code, read.Body)
	}
	if got := apitest.DecodeBody[counts](t, read); got != want {
		t.Fatalf("disclosure counts = %+v, want %+v", got, want)
	}
	if fields := apitest.DecodeBody[map[string]any](t, read); len(fields) != 3 {
		t.Fatalf("counts answer carried more than the three fields: %v", fields)
	}
}

func TestReferencesDirectionPages(t *testing.T) {
	t.Parallel()
	type item struct {
		Row            model.ReferenceLink `json:"row"`
		AlsoReferences bool                `json:"also_references"`
	}
	handler, key, both := referenceSectionsForTest(t)
	whole := apitest.DecodeBody[model.IssueReferences](t, apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest", ""))
	if len(whole.Links) != 2 || len(whole.LinkedFrom) != 2 {
		t.Fatalf("seeded %d outgoing and %d incoming links; want two each", len(whole.Links), len(whole.LinkedFrom))
	}
	for _, query := range []struct {
		params string
		id     string
		total  int
		offset int
	}{
		{"direction=out&limit=1&offset=0", whole.Links[0].Node.ID, 2, 0},
		{"direction=out&limit=1&offset=1", whole.Links[1].Node.ID, 2, 1},
	} {
		read := apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest&"+query.params, "")
		got := apitest.DecodeBody[core.PageForTest[item]](t, read)
		if read.Code != http.StatusOK || len(got.Items) != 1 || got.Total != query.total || got.Offset != query.offset || got.Limit != 1 {
			t.Fatalf("%s answered %d %+v; want one row at %d of %d", query.params, read.Code, got, query.offset, query.total)
		}
		if got.Items[0].Row.Node.ID != query.id || got.Items[0].AlsoReferences != (query.id == both) {
			t.Fatalf("%s answered the wrong row: %+v", query.params, got.Items[0])
		}
	}
	read := apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest&direction=in&limit=1", "")
	got := apitest.DecodeBody[core.PageForTest[item]](t, read)
	if read.Code != http.StatusOK || len(got.Items) != 1 || got.Total != 1 || got.Items[0].Row.Node.ID == both {
		t.Fatalf("incoming page must exclude the row already shown under References: %d %+v", read.Code, got)
	}
}

type disclosureLinkForTest struct {
	row            map[string]any
	id             string
	alsoReferences bool
}

type disclosuresForTest struct {
	handler           http.Handler
	issue             string
	both, out, in     []string
	hiddenBoth, hides string
}

func seedDisclosuresForTest(t *testing.T) disclosuresForTest {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	apitest.CreateReferenceAPIProject(t, handler, "PRIV")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "ACME").Key
	other := apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Work beside it"}, "alice").Key
	private := apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "PRIV", "title": "Private work"}, "alice").Key
	comment := func(owner, body string) (id, ref string) {
		id = apitest.CreateReferenceAPIComment(t, handler, owner, body).ID
		return id, "dispatch://" + owner + "/comment/" + id
	}
	const back = "It rests on **the plan** of dispatch://"
	seeded := disclosuresForTest{handler: handler, issue: issue}
	bothComment, bothRef := comment(other, back+issue)
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+other, "back.md", "# Back\n\n"+back+issue+".\n").Artifact
	seeded.both = []string{bothComment, document.ID}
	links := bothRef + " dispatch://" + other + "/artifact/" + document.Slug
	for range 2 {
		id, ref := comment(other, "It cites nothing.")
		seeded.out = append(seeded.out, id)
		links += " " + ref
		id, _ = comment(other, back+issue)
		seeded.in = append(seeded.in, id)
	}
	var hiddenRef string
	seeded.hiddenBoth, hiddenRef = comment(private, back+issue)
	seeded.hides, _ = comment(private, back+issue)
	comment(issue, "It links "+links+" "+hiddenRef)
	testserver.HideProject(t, database, deps, "PRIV")
	return seeded
}

// TestV2IssueReferencesAnswerWhatTheV1DisclosuresDo: GET /api/v2/issues/{key}/references with
// relation=links answers the rows that direction=out answers at /api/v1, relation=linked_from_only
// those that direction=in answers, page by page, and GET /api/v2/issues/{key}/reference-counts the
// two counts of counts=only, to a reader of each linking node and to one who may not read the
// project that two of them are in.
func TestV2IssueReferencesAnswerWhatTheV1DisclosuresDo(t *testing.T) {
	t.Parallel()
	seeded := seedDisclosuresForTest(t)
	read := func(t *testing.T, login, target string, trees bool) []byte {
		t.Helper()
		response := testserver.ListRead(t, seeded.handler, target, apitest.ListReadOptions{Login: login, Trees: trees})
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body)
		}
		return response.Body.Bytes()
	}
	page := func(t *testing.T, body []byte) core.PageForTest[map[string]any] {
		t.Helper()
		var answer core.PageForTest[map[string]any]
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		return answer
	}
	linkOf := func(t *testing.T, row map[string]any, also any) disclosureLinkForTest {
		t.Helper()
		alsoReferences, stated := also.(bool)
		node, isObject := row["node"].(map[string]any)
		if !stated || !isObject {
			t.Fatalf("the row %v states also_references %v and the node %v; want a boolean and an object", row, also, row["node"])
		}
		return disclosureLinkForTest{row: row, id: node["id"].(string), alsoReferences: alsoReferences}
	}
	v1 := "/api/v1/issues/" + seeded.issue + "/references"
	v2 := "/api/v2/issues/" + seeded.issue + "/references"
	for _, reader := range []struct {
		login           string
		both, out, only []string
	}{
		{"alice", append(slices.Clone(seeded.both), seeded.hiddenBoth), seeded.out, append(slices.Clone(seeded.in), seeded.hides)},
		{"bob", seeded.both, seeded.out, seeded.in},
	} {
		links := slices.Sorted(slices.Values(slices.Concat(reader.both, reader.out)))
		only := slices.Sorted(slices.Values(reader.only))
		for _, trees := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, trees %t", reader.login, trees), func(t *testing.T) {
				for _, list := range []struct {
					relation, direction string
					want                []string
				}{{"links", "out", links}, {"linked_from_only", "in", only}} {
					var listed []string
					for offset := 0; offset <= len(list.want); offset += 2 {
						window := fmt.Sprintf("limit=2&offset=%d", offset)
						old := page(t, read(t, reader.login, v1+"?direction="+list.direction+"&"+window, trees))
						got := page(t, read(t, reader.login, v2+"?relation="+list.relation+"&"+window, trees))
						if got.Total != len(list.want) || old.Total != got.Total || got.Limit != 2 || got.Offset != offset || len(got.Items) != len(old.Items) {
							t.Fatalf("relation=%s at %d answers %d of %d rows, limit %d, offset %d; direction=%s %d of %d; want a total of %d",
								list.relation, offset, len(got.Items), got.Total, got.Limit, got.Offset, list.direction, len(old.Items), old.Total, len(list.want))
						}
						for index := range got.Items {
							want := linkOf(t, old.Items[index]["row"].(map[string]any), old.Items[index]["also_references"])
							row := maps.Clone(got.Items[index])
							delete(row, "also_references")
							delete(row, "artifact")
							link := linkOf(t, row, got.Items[index]["also_references"])
							if !reflect.DeepEqual(link, want) {
								t.Errorf("relation=%s row %d is\n  %+v\ndirection=%s answers\n  %+v", list.relation, offset+index, link, list.direction, want)
							}
							if both := slices.Contains(reader.both, link.id); link.alsoReferences != both {
								t.Errorf("relation=%s answers also_references %t for %s; want %t", list.relation, link.alsoReferences, link.id, both)
							}
							if _, shaped := row["name_tree"]; shaped != trees {
								t.Errorf("relation=%s row %s carries a name_tree: %t; want %t", list.relation, link.id, shaped, trees)
							}
							listed = append(listed, link.id)
						}
					}
					if slices.Sort(listed); !slices.Equal(listed, list.want) {
						t.Errorf("relation=%s lists %v; want %v", list.relation, listed, list.want)
					}
				}
			})
		}

		t.Run(reader.login+", the relations that were there", func(t *testing.T) {
			for relation, want := range map[string][]string{
				"links":       links,
				"linked_from": slices.Sorted(slices.Values(slices.Concat(reader.both, reader.only))),
				"members":     {seeded.both[1]},
			} {
				answer := page(t, read(t, reader.login, v2+"?relation="+relation, false))
				var listed []string
				for _, row := range answer.Items {
					link := linkOf(t, row, row["also_references"])
					listed = append(listed, link.id)
					if both := slices.Contains(reader.both, link.id); link.alsoReferences != both {
						t.Errorf("relation=%s answers also_references %t for %s; want %t", relation, link.alsoReferences, link.id, both)
					}
				}
				if slices.Sort(listed); answer.Total != len(want) || !slices.Equal(listed, want) {
					t.Errorf("relation=%s lists %v of %d; want %v", relation, listed, answer.Total, want)
				}
			}
		})

		t.Run(reader.login+", the counts", func(t *testing.T) {
			var old struct {
				Outgoing int `json:"references_count"`
				Incoming int `json:"referenced_by_count"`
			}
			if err := json.Unmarshal(read(t, reader.login, v1+"?counts=only", false), &old); err != nil {
				t.Fatal(err)
			}
			var got map[string]int
			body := read(t, reader.login, "/api/v2/issues/"+seeded.issue+"/reference-counts", false)
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("decode %s: %v", body, err)
			}
			want := map[string]int{"links": old.Outgoing, "linked_from_only": old.Incoming}
			if !maps.Equal(got, want) || old.Outgoing != len(links) || old.Incoming != len(only) {
				t.Errorf("reference-counts answers %v; counts=only answers %+v, and the seed holds %d links and %d nodes that link back alone",
					got, old, len(links), len(only))
			}
		})
	}
}

// TestIssueReferenceCountsKeepTheirETagUntilACountMoves: GET /api/v2/issues/{key}/reference-counts
// answers 304 to its own ETag, and a new ETag once a new link moves a count.
func TestIssueReferenceCountsKeepTheirETagUntilACountMoves(t *testing.T) {
	t.Parallel()
	handler, key, _ := referenceSectionsForTest(t)
	target := "/api/v2/issues/" + key + "/reference-counts"
	etag := apitest.ListETagOf(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{}), "GET "+target)
	apitest.RequireNotModified(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: etag}), etag, "GET "+target+" with its own ETag")
	citing := apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "CORE", "title": "One more source"}, "alice").Key
	apitest.CreateReferenceAPIComment(t, handler, citing, "One more link to dispatch://"+key)
	moved := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: etag})
	if after := apitest.ListETagOf(t, moved, "GET "+target+" after a new link"); after == etag {
		t.Errorf("GET %s keeps the ETag %s after a new link moved a count: %s", target, etag, moved.Body)
	}
}

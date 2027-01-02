//go:build testhooks

package graph_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type comparedLinks struct {
	citedSpec
	issue, commented, own, child string
}

func newComparedLinks(t *testing.T) comparedLinks {
	t.Helper()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	issue := strings.TrimSuffix(strings.TrimPrefix(spec.ref, "dispatch://"), "/spec")
	world := comparedLinks{citedSpec: spec, issue: "dispatch://" + issue, commented: "dispatch://" + spec.citing + "/comment/" + spec.comment.ID}
	world.own = apitest.CreateReferenceAPIComment(t, spec.handler, issue, "This is "+world.issue+", and "+world.issue+" again.").ID
	apitest.CreateReferenceAPIComment(t, spec.handler, spec.citing, "On "+world.commented+" and "+world.issue+".\n\nAlso "+world.issue+".")
	world.child = "dispatch://" + apitest.CreateIssue(t, spec.handler, map[string]any{"project": "CORE", "title": "Its child", "parent": issue}, "alice").Key
	return world
}

func (world comparedLinks) get(t *testing.T, target string) []byte {
	t.Helper()
	return apitest.WantStatus(t, "GET "+target, apitest.DispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice"), http.StatusOK).Body.Bytes()
}

func readAnswer[T any](t *testing.T, body []byte) T {
	t.Helper()
	var answer T
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("read the answer %s: %v", body, err)
	}
	return answer
}

func sortedLinks(t *testing.T, edges []json.RawMessage) []string {
	t.Helper()
	lines := make([]string, len(edges))
	for index, edge := range edges {
		var read any
		if err := json.Unmarshal(edge, &read); err != nil {
			t.Fatalf("read the link %s: %v", edge, err)
		}
		lines[index] = string(apitest.EncodedForTest(t, read))
	}
	slices.Sort(lines)
	return lines
}

// TestReferencesHoldTheLinksThatTheOldAddressesAnswer sends one request to each old address and the
// same question to GET /api/v2/references. Each link is there with the same members, and these are
// the differences that are meant:
//
//   - one item stands for each thing and holds its links, so total counts things, where
//     /reference-rows and /reference-row-count count links;
//   - the things go by when they were made, where the old addresses go by their links;
//   - what /artifacts/{id}/references answers as rows of its own form are things as everywhere else.
func TestReferencesHoldTheLinksThatTheOldAddressesAnswer(t *testing.T) {
	t.Parallel()
	world := newComparedLinks(t)
	rollout := "dispatch://" + world.citing + "/artifact/" + world.rollout.Slug

	type graphRead struct {
		Node  json.RawMessage   `json:"node"`
		Edges []json.RawMessage `json:"edges"`
	}
	for _, query := range []url.Values{
		{"to": {world.issue}}, {"from": {world.child}}, {"to": {world.ref}}, {"from": {rollout}},
		{"to": {world.commented}}, {"from": {world.commented}}, {"to": {world.ref + "#b-ship%5Fit"}}, {"to": {world.issue}, "kind": {"mentions"}},
	} {
		t.Run("GET /api/v1/references "+query.Encode(), func(t *testing.T) {
			before := readAnswer[graphRead](t, world.get(t, "/api/v1/references?"+query.Encode()))
			now := readAnswer[graphRead](t, apitest.AsGraphReferences(t, world.get(t, "/api/v2/references?"+query.Encode())))
			if len(before.Edges) == 0 {
				t.Fatal("the old address answers no link to compare")
			}
			requireLines(t, "the node", sortedLinks(t, []json.RawMessage{now.Node}), sortedLinks(t, []json.RawMessage{before.Node}))
			requireLines(t, "the links", sortedLinks(t, now.Edges), sortedLinks(t, before.Edges))
		})
	}

	for _, surface := range []string{"header", "details"} {
		t.Run("GET /api/v2/reference-rows surface="+surface, func(t *testing.T) {
			old := apitest.ReferenceRowsQuery(world.issue, surface)
			rows := readAnswer[struct {
				Items   []json.RawMessage `json:"items"`
				Sources []struct {
					Key  string `json:"key"`
					Rows int    `json:"rows"`
				} `json:"sources"`
			}](t, world.get(t, "/api/v2/reference-rows?limit=200&"+old.Encode()))
			count := readAnswer[struct {
				Count int `json:"count"`
			}](t, world.get(t, "/api/v2/reference-row-count?"+old.Encode())).Count

			asked := url.Values{"to": {world.issue}}
			if surface == "details" {
				asked.Set("exclude_own", "true")
			}
			body := world.get(t, "/api/v2/references?"+asked.Encode())
			requireLines(t, "the links", sortedLinks(t, readAnswer[graphRead](t, apitest.AsGraphReferences(t, body)).Edges), sortedLinks(t, rows.Items))
			things := readAnswer[linkedThings](t, body)
			links, before := []int{}, []int{}
			for _, item := range things.Items {
				links = append(links, len(item.Links))
			}
			for _, source := range rows.Sources {
				before = append(before, source.Rows)
			}
			slices.Sort(links)
			slices.Sort(before)
			if !slices.Equal(links, before) {
				t.Errorf("the things hold %v links, and the old sources %v rows", links, before)
			}
			asked.Set("limit", "0")
			total := readAnswer[linkedThings](t, world.get(t, "/api/v2/references?"+asked.Encode())).Total
			if total == nil || *total != len(rows.Sources) || count != len(rows.Items) || count <= *total {
				t.Errorf("limit=0 counts %v things, and /reference-row-count %d links: want the %d sources and the %d links", total, count, len(rows.Sources), len(rows.Items))
			}
			if own := slices.Contains(things.things(), "comment/"+world.own); own != (surface == "header") {
				t.Errorf("the issue's own comment is there: %t", own)
			}
		})
	}

	type documentRow struct {
		Kind     string `json:"kind"`
		ID       string `json:"id"`
		ToID     string `json:"to_id"`
		Artifact *struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	for _, direction := range []struct{ old, key, ref, id string }{{"in", "to", world.ref, world.id}, {"out", "from", rollout, world.rollout.ID}} {
		t.Run("GET /api/v2/artifacts/{id}/references direction="+direction.old, func(t *testing.T) {
			rows := readAnswer[struct {
				Items []documentRow `json:"items"`
			}](t, world.get(t, "/api/v2/artifacts/"+direction.id+"/references?direction="+direction.old)).Items
			var before []string
			for _, row := range rows {
				thing := row.Kind + "/" + row.ID + row.ToID
				if row.Artifact != nil {
					thing = "artifact/" + row.Artifact.ID
				}
				before = append(before, thing)
			}
			slices.Sort(before)
			now := readAnswer[linkedThings](t, world.get(t, "/api/v2/references?"+url.Values{direction.key: {direction.ref}, "kind": {"mentions"}}.Encode())).things()
			slices.Sort(now)
			if before = slices.Compact(before); len(before) == 0 {
				t.Fatal("the old address answers no row to compare")
			}
			requireLines(t, "the things", now, before)
		})
	}

	t.Run("GET /api/v2/block-links", func(t *testing.T) {
		query := url.Values{"from": {rollout}, "to": {world.ref}}.Encode()
		before := readAnswer[struct {
			From, To model.GraphNode
			Items    []model.BlockLink
		}](t, world.get(t, "/api/v2/block-links?"+query))
		now := readAnswer[linkedThings](t, world.get(t, "/api/v2/references?"+query))
		line := func(link model.BlockLink) string {
			return fmt.Sprintf("%s %s %s %d %s", link.Kind, apitest.EncodedForTest(t, link.From), apitest.EncodedForTest(t, link.To), link.CreatedVersion, link.CreatedAt)
		}
		var links, wanted []string
		for _, item := range now.Items {
			for _, link := range item.Links {
				links = append(links, line(model.BlockLink{Kind: link.Kind, From: link.Node, To: *link.At, CreatedVersion: link.CreatedVersion, CreatedAt: link.CreatedAt}))
			}
		}
		for _, link := range before.Items {
			wanted = append(wanted, line(link))
		}
		if len(wanted) == 0 {
			t.Fatal("the old address answers no link to compare")
		}
		requireLines(t, "the links", links, wanted)
		requireLines(t, "the documents", []string{string(apitest.EncodedForTest(t, now.From)), string(apitest.EncodedForTest(t, now.To))},
			[]string{string(apitest.EncodedForTest(t, before.From)), string(apitest.EncodedForTest(t, before.To))})
	})
}

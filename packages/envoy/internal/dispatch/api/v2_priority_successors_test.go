package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestTheV2IssueListTakesOwnAsTheV1ListDoes(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "OWN")
	priority := createTestPriority(t, handler, map[string]any{"id": "keep-the-lights", "title": "Keep the lights"}, "alice").ID
	parent := createAdvancingIssue(t, handler, map[string]any{
		"project": "OWN", "title": "States the priority", "force": true, "advances": []string{priority},
	}, "alice")
	inherits := createAdvancingIssue(t, handler, map[string]any{
		"project": "OWN", "title": "Inherits the priority", "force": true, "parent": parent.Key,
	}, "alice")
	restates := createAdvancingIssue(t, handler, map[string]any{
		"project": "OWN", "title": "Restates the priority", "force": true, "parent": parent.Key, "advances": []string{priority},
	}, "alice")
	v2Keys := func(t *testing.T, target string) []string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		keys := []string{}
		for _, row := range decodeBody[page[displaymodel.IssueSummary]](t, response).Items {
			keys = append(keys, row.Key)
		}
		slices.Sort(keys)
		return keys
	}
	for _, each := range []struct {
		query string
		want  []string
	}{
		{"advances=" + priority, []string{parent.Key, inherits.Key, restates.Key}},
		{"advances=" + priority + "&own=true", []string{parent.Key}},
		{"advances=any&own=true", []string{parent.Key}},
		{"advances=none&own=true", []string{}},
	} {
		want := slices.Sorted(slices.Values(each.want))
		v1 := slices.Sorted(slices.Values(listedIssueKeys(t, handler, "/api/v1/issues?project=OWN&"+each.query)))
		if !slices.Equal(v1, want) {
			t.Errorf("GET /api/v1/issues?project=OWN&%s answers %v, want %v", each.query, v1, want)
		}
		if v2 := v2Keys(t, "/api/v2/issues?project=OWN&"+each.query); !slices.Equal(v2, want) {
			t.Errorf("GET /api/v2/issues?project=OWN&%s answers %v, want %v as /api/v1 answers", each.query, v2, want)
		}
		if v2 := v2Keys(t, "/api/v2/projects/OWN/issues?"+each.query); !slices.Equal(v2, want) {
			t.Errorf("GET /api/v2/projects/OWN/issues?%s answers %v, want %v as /api/v1 answers", each.query, v2, want)
		}
	}
}

func TestTheV2PriorityRoutesAnswerExactnessAndTakeExpected(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	const (
		id      = "exact-heading"
		exact   = "# Why\n\nEvery machine runs the daemon."
		refused = "# Why\n\n<div>now HTML</div>"
	)
	created := decodeBody[displaymodel.Priority](t, priorityTreesRequest(t, handler, http.MethodPost, "/api/v2/priorities",
		map[string]any{"id": id, "title": "Exact heading", "description": exact}, http.StatusCreated))
	requireExactness(t, "the /api/v2 create's answer", created, true)

	listed := decodeBody[page[displaymodel.PriorityRow]](t, treesRequest(t, handler, "/api/v2/priorities", true))
	index := slices.IndexFunc(listed.Items, func(row displaymodel.PriorityRow) bool { return row.ID == id })
	if index < 0 {
		t.Fatalf("GET /api/v2/priorities lists no %s: %+v", id, listed.Items)
	}
	requireExactness(t, "the /api/v2 listing's row", listed.Items[index].Priority, true)

	patched := decodeBody[displaymodel.Priority](t, priorityTreesRequest(t, handler, http.MethodPatch, "/api/v2/priorities/"+id,
		map[string]any{"description": refused, "expected": map[string]any{"description": exact}}, http.StatusOK))
	requireExactness(t, "the /api/v2 write's answer", patched, false)

	stale := priorityTreesRequest(t, handler, http.MethodPatch, "/api/v2/priorities/"+id,
		map[string]any{"description": "Written over a change unseen", "expected": map[string]any{"description": exact}},
		http.StatusConflict)
	if code, _ := refusalOf(t, stale); code != apicode.PriorityChanged.Name() {
		t.Fatalf("a write from a description no longer stored: code=%s, want %s", code, apicode.PriorityChanged.Name())
	}
	if got := readTestPriority(t, handler, id).Description; got != refused {
		t.Fatalf("the refused write left the description %q, want %q", got, refused)
	}
}

type askPriorityRead struct {
	ID               string          `json:"id"`
	Priority         json.RawMessage `json:"priority"`
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
	PriorityFrom     json.RawMessage `json:"priority_from"`
}

func (row askPriorityRead) requirePriority(t *testing.T, id, own, resolved, from string) {
	t.Helper()
	if row.ID != id || string(row.Priority) != own || string(row.ResolvedPriority) != resolved || string(row.PriorityFrom) != from {
		t.Errorf("ask %s: got id=%s priority=%s resolved_priority=%s priority_from=%s, want %s, %s, %s, %s",
			id, row.ID, row.Priority, row.ResolvedPriority, row.PriorityFrom, id, own, resolved, from)
	}
}

func TestV2AsksOrderAndPageByResolvedPriority(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "ACME", "OTHER")
	names := issueNames{}
	parent := fileNamed(t, handler, names, "Parent with priority", "OTHER", "", new(1))
	inherits := fileNamed(t, handler, names, "Child with inherited priority", "ACME", parent, nil)
	explicit := fileNamed(t, handler, names, "Child with its own priority", "ACME", parent, new(2))
	unset := fileNamed(t, handler, names, "Issue with no parent or priority", "ACME", "", nil)
	ids := []string{
		createIssueAsk(t, handler, inherits, "Inherit a priority?"),
		createIssueAsk(t, handler, explicit, "Set a priority?"),
		createIssueAsk(t, handler, unset, "Leave priority unset?"),
	}
	createIssueAsk(t, handler, parent, "Keep this ask out of the ACME list?")
	read := func(t *testing.T, query string) askListV2PriorityRead {
		t.Helper()
		path := "/api/v2/asks?project=ACME&" + query
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		requireTaken(t, path, response, http.StatusOK)
		return decodeBody[askListV2PriorityRead](t, response)
	}
	check := func(t *testing.T, state string) {
		t.Helper()
		for _, sort := range []string{"priority", "-priority"} {
			query := "state=" + state + "&sort=" + sort
			list := read(t, query)
			if list.Count != 3 || list.Total != 3 || len(list.Items) != 3 {
				t.Fatalf("%s: got count=%d total=%d and %d rows, want 3 of each", query, list.Count, list.Total, len(list.Items))
			}
			rows := list.Items
			if sort == "-priority" {
				slices.Reverse(rows)
			}
			rows[0].requirePriority(t, ids[0], "null", "1", strconv.Quote(parent))
			rows[1].requirePriority(t, ids[1], "2", "2", "null")
			rows[2].requirePriority(t, ids[2], "null", "null", "null")
			middle := read(t, query+"&limit=1&offset=1")
			if middle.Total != 3 || len(middle.Items) != 1 {
				t.Fatalf("%s, second page: got total=%d and %d rows, want total 3 and one row", query, middle.Total, len(middle.Items))
			}
			middle.Items[0].requirePriority(t, ids[1], "2", "2", "null")
		}
	}
	t.Run("all", func(t *testing.T) { check(t, "all") })
	t.Run("open", func(t *testing.T) { check(t, "open") })

	legacy := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?project=ACME", nil, "alice")
	requireTaken(t, "read the v1 Inbox", legacy, http.StatusOK)
	legacyRows := decodeBody[[]askPriorityRead](t, legacy)
	if len(legacyRows) != 3 {
		t.Fatalf("v1 Inbox returned %d rows, want 3", len(legacyRows))
	}
	legacyRows[0].requirePriority(t, ids[0], "null", "1", strconv.Quote(parent))

	doc := createProjectDocument(t, handler, "OTHER", "Checklist", "# Checklist")
	docAsk := createSnoozeAsk(t, handler, "/api/v1/artifacts/"+doc.ID+"/asks", "Is the checklist current?")
	docPath := "/api/v2/artifacts/" + doc.ID + "/asks"
	docResponse := dispatchRequest(t, handler, http.MethodGet, docPath, nil, "alice")
	requireTaken(t, docPath, docResponse, http.StatusOK)
	docRows := decodeBody[askListV2PriorityRead](t, docResponse).Items
	if len(docRows) != 1 {
		t.Fatalf("document's ask list returned %d rows, want one", len(docRows))
	}
	docRows[0].requirePriority(t, docAsk, "null", "null", "null")

	for _, id := range ids {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{
			"selected": []string{"Yes"},
		}, "alice")
		requireTaken(t, "answer the ask", response, http.StatusOK)
	}
	t.Run("answered", func(t *testing.T) { check(t, "answered") })
	for index, key := range []string{inherits, explicit, unset} {
		id := createIssueAsk(t, handler, key, "Resolve another ask?")
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/resolve", closeOnV1("resolved", sessionActor()))
		requireTaken(t, "resolve the ask", response, http.StatusOK)
		ids[index] = id
	}
	t.Run("resolved", func(t *testing.T) { check(t, "resolved") })
}

type askListV2PriorityRead struct {
	page[askPriorityRead]
	Count int `json:"count"`
}

func TestV2AsksConcealPrivatePrioritySourcesAndOwners(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Private parent with priority", map[string]any{"priority": 1})
	child := rig.issue(t, brokerTestProject, "Public child of private parent", map[string]any{"parent": parent})
	open := func(issue, question string) string {
		response := rig.asPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/asks", map[string]any{"question": question})
		requireTaken(t, "open the native ask", response, http.StatusCreated)
		ask := decodeBody[askPriorityRead](t, response)
		if ask.ResolvedPriority != nil || ask.PriorityFrom != nil {
			t.Errorf("ask write returned read-only priority fields: %s", response.Body)
		}
		return ask.ID
	}
	private := open(parent, "Private question")
	public := open(child, "Public question")
	rig.makePrivate(t)

	for _, authorized := range []bool{true, false} {
		name, from, wantCount := "authorized", strconv.Quote(parent), 2
		if !authorized {
			name, from, wantCount = "outside", "null", 1
		}
		t.Run(name, func(t *testing.T) {
			get := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				var response *httptest.ResponseRecorder
				if authorized {
					response = rig.asPerson(t, http.MethodGet, path, nil)
				} else {
					response = rig.send(t, scopedToken, http.MethodGet, path, nil)
				}
				requireTaken(t, path, response, http.StatusOK)
				if !authorized && (strings.Contains(response.Body.String(), parent) ||
					strings.Contains(response.Body.String(), private) ||
					strings.Contains(response.Body.String(), "Private question")) {
					t.Errorf("%s disclosed the private priority source or ask: %s", path, response.Body)
				}
				return response
			}
			list := decodeBody[askListV2PriorityRead](t, get("/api/v2/asks?state=open"))
			if list.Count != wantCount || list.Total != wantCount || len(list.Items) != wantCount {
				t.Fatalf("ask list: got count=%d total=%d and %d rows, want %d of each", list.Count, list.Total, len(list.Items), wantCount)
			}
			at := slices.IndexFunc(list.Items, func(row askPriorityRead) bool { return row.ID == public })
			if at < 0 {
				t.Fatal("ask list omitted the public ask")
			}
			list.Items[at].requirePriority(t, public, "null", "1", from)
			decodeBody[askPriorityRead](t, get("/api/v2/asks/"+public)).requirePriority(t, public, "null", "1", from)
			owner := decodeBody[askListV2PriorityRead](t, get("/api/v2/issues/"+child+"/asks"))
			if len(owner.Items) != 1 {
				t.Fatalf("issue's ask list returned %d rows, want one", len(owner.Items))
			}
			owner.Items[0].requirePriority(t, public, "null", "1", from)
			included := decodeBody[struct {
				OpenAsks []askPriorityRead `json:"open_asks"`
			}](t, get("/api/v2/issues/"+child+"?include=open_asks"))
			if len(included.OpenAsks) != 1 {
				t.Fatalf("included open asks returned %d rows, want one", len(included.OpenAsks))
			}
			included.OpenAsks[0].requirePriority(t, public, "null", "1", from)
		})
	}
}

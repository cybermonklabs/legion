//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type criteriaListedEvent struct {
	ID       int64           `json:"id"`
	IssueKey *string         `json:"issue_key"`
	Seq      int             `json:"seq"`
	Type     string          `json:"type"`
	Payload  json.RawMessage `json:"payload"`
}

type criteriaEventPage struct {
	Items []criteriaListedEvent `json:"items"`
	Total *int                  `json:"total"`
}

type criteriaEventsRig struct {
	nodeOperationsRig
	head                   int64
	requirement, criterion string
}

func newCriteriaEventsRig(t *testing.T) criteriaEventsRig {
	t.Helper()
	rig := criteriaEventsRig{nodeOperationsRig: newNodeOperationsRig(t)}
	rig.head = apitest.EventHead(t, rig.database)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	both := rig.write("alice writes a requirement and a criterion under her comment", "alice",
		map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": comment},
		map[string]any{"op": "create", "kind": graphstore.KindCriterion, "text": "A reload keeps the order.", "under": comment})
	rig.write("alice rewords the criterion alone", "alice", nodeOp("text", both[1], "text", "A reload keeps every order."))
	rig.requirement, rig.criterion = both[0].Address, both[1].Address
	var stored []string
	for _, row := range nodeChangedEvents(t, rig.database, rig.issue) {
		stored = append(stored, criteriaNodeNames(row.payload.Nodes))
	}
	if want := rig.shape(true); !slices.Equal(stored, want) {
		t.Fatalf("the store holds the node.changed events %q, want %q", stored, want)
	}
	return rig
}

func (r criteriaEventsRig) shape(criteria bool) []string {
	if !criteria {
		return []string{"requirement " + r.requirement}
	}
	return []string{"requirement " + r.requirement + ", criterion " + r.criterion, "criterion " + r.criterion}
}

func (r criteriaEventsRig) read(target string, criteria bool) *httptest.ResponseRecorder {
	r.t.Helper()
	if criteria && strings.Contains(target, "?") {
		target += "&include=criteria"
	} else if criteria {
		target += "?include=criteria"
	}
	return apitest.WantStatus(r.t, "GET "+target, apitest.DispatchRequest(r.t, r.handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
}

func criteriaNodeNames(nodes []model.ChangedNode) string {
	names := make([]string, len(nodes))
	for index, node := range nodes {
		names[index] = node.Kind + " " + node.Address
	}
	return strings.Join(names, ", ")
}

func criteriaChangedNodes(t *testing.T, events []criteriaListedEvent) ([]string, [][]model.ChangedNode) {
	t.Helper()
	var shape []string
	var nodes [][]model.ChangedNode
	for _, event := range events {
		if event.Type != model.NodeChangedEventType {
			continue
		}
		var payload model.NodeChangedEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the node.changed %d: %v: %s", event.ID, err, event.Payload)
		}
		shape = append(shape, criteriaNodeNames(payload.Nodes))
		nodes = append(nodes, payload.Nodes)
	}
	return shape, nodes
}

// TestAnIssuesEventListNamesACriterionOnlyWhenAskedTo: one write makes a requirement and a
// criterion under one comment, and a second changes the criterion alone. Read without
// include=criteria, as the Activity page reads it, the issue's list of events in v1 and in v2
// answers the first node.changed with the requirement alone, as the store holds it, and leaves the
// second out, before limit, total and ids count it. With include=criteria each lists both as the
// store holds them. The two forms carry different ETags, an unknown include is 400 INVALID_QUERY
// in v1, and the store keeps each criterion in its node.changed.
func TestAnIssuesEventListNamesACriterionOnlyWhenAskedTo(t *testing.T) {
	t.Parallel()
	rig := newCriteriaEventsRig(t)
	base := map[string]string{"v1": "/api/v1/issues/" + rig.issue + "/events", "v2": "/api/v2/issues/" + rig.issue + "/events"}
	newest := map[string]string{"v1": base["v1"] + "?order=desc&limit=1", "v2": base["v2"] + "?sort=-seq&limit=1"}
	list := func(version, target string, criteria bool) ([]criteriaListedEvent, *int) {
		t.Helper()
		if version == "v1" {
			return apitest.DecodeBody[[]criteriaListedEvent](t, rig.read(target, criteria)), nil
		}
		page := apitest.DecodeBody[criteriaEventPage](t, rig.read(target, criteria))
		return page.Items, page.Total
	}
	var alone int64
	for _, version := range []string{"v1", "v2"} {
		totals := map[bool]int{}
		var stored [][]model.ChangedNode
		for _, criteria := range []bool{true, false} {
			events, total := list(version, base[version], criteria)
			shape, nodes := criteriaChangedNodes(t, events)
			if want := rig.shape(criteria); !slices.Equal(shape, want) {
				t.Fatalf("%s with criteria %t lists the node.changed events %q, want %q", version, criteria, shape, want)
			}
			if version == "v2" && (total == nil || *total != len(events)) {
				t.Errorf("v2 with criteria %t totals %v for the %d events it lists", criteria, total, len(events))
			} else if total != nil {
				totals[criteria] = *total
			}
			if !criteria {
				if !reflect.DeepEqual(nodes[0][0], stored[0][0]) {
					t.Errorf("%s without criteria answers the requirement as %+v, want %+v as stored", version, nodes[0][0], stored[0][0])
				}
				continue
			}
			stored = nodes
			for _, event := range events {
				if event.Type == model.NodeChangedEventType {
					alone = event.ID
				}
			}
		}
		if version == "v2" && totals[true]-totals[false] != 1 {
			t.Errorf("v2 totals %d events without criteria and %d with them, want one more with them", totals[false], totals[true])
		}
		for _, criteria := range []bool{false, true} {
			events, _ := list(version, newest[version], criteria)
			shape, _ := criteriaChangedNodes(t, events)
			if want := rig.shape(criteria)[len(rig.shape(criteria))-1:]; len(events) != 1 || !slices.Equal(shape, want) {
				t.Errorf("%s's newest event with criteria %t is %+v, want the node.changed %q", version, criteria, events, want)
			}
		}
		for _, criteria := range []bool{false, true} {
			events, _ := list(version, base[version]+"?ids="+strconv.FormatInt(alone, 10), criteria)
			if want := map[bool]int{false: 0, true: 1}[criteria]; len(events) != want {
				t.Errorf("%s with criteria %t lists %d events for ids=%d, the node.changed of criteria alone, want %d", version, criteria, len(events), alone, want)
			}
		}
		plain, with := rig.read(base[version], false).Header().Get("ETag"), rig.read(base[version], true).Header().Get("ETag")
		if plain == "" || plain == with {
			t.Errorf("%s answers the ETag %s without criteria and %s with them, want two tags", version, plain, with)
		}
		request := apitest.NewDispatchRequest(t, http.MethodGet, base[version]+"?include=criteria", nil, "alice")
		request.Header.Set("If-None-Match", plain)
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Errorf("%s with criteria and the tag of the read without them answers %d, want 200", version, response.Code)
		}
	}
	refused := apitest.DispatchRequest(t, rig.handler, http.MethodGet, base["v1"]+"?include=children", nil, "alice")
	if refused.Code != http.StatusBadRequest || apitest.ResponseCode(t, refused) != "INVALID_QUERY" {
		t.Errorf("v1 with include=children answers %d %s, want 400 INVALID_QUERY", refused.Code, refused.Body.String())
	}
}

// TestTheEventLogAndItsPagesNameACriterionOnlyWhenAskedTo: the event log in v1 and v2 answers the
// node.changed of a requirement and a criterion with the requirement alone and leaves out a
// node.changed of criteria alone without include=criteria, and lists both as stored with it; the
// pages of events (GET /api/v2/events/pages) leave the second out the same way.
func TestTheEventLogAndItsPagesNameACriterionOnlyWhenAskedTo(t *testing.T) {
	t.Parallel()
	rig := newCriteriaEventsRig(t)
	after := strconv.FormatInt(rig.head, 10)
	logs := map[string]func(criteria bool) []criteriaListedEvent{
		"GET /api/v1/events/log": func(criteria bool) []criteriaListedEvent {
			return apitest.DecodeBody[[]criteriaListedEvent](t, rig.read("/api/v1/events/log?after="+after, criteria))
		},
		"GET /api/v2/events": func(criteria bool) []criteriaListedEvent {
			return apitest.DecodeBody[criteriaEventPage](t, rig.read("/api/v2/events?after="+after, criteria)).Items
		},
	}
	ofIssue := func(events []criteriaListedEvent) []criteriaListedEvent {
		return slices.DeleteFunc(events, func(event criteriaListedEvent) bool {
			return event.IssueKey == nil || *event.IssueKey != rig.issue
		})
	}
	for name, read := range logs {
		whole := apitest.AwaitHorizonRead(t, rig.database, name+" with include=criteria",
			func() []criteriaListedEvent { return ofIssue(read(true)) },
			func(events []criteriaListedEvent) bool {
				shape, _ := criteriaChangedNodes(t, events)
				return len(shape) == len(rig.shape(true))
			},
			func(events []criteriaListedEvent) string { return string(apitest.MustEncode(t, events)) })
		if shape, _ := criteriaChangedNodes(t, whole); !slices.Equal(shape, rig.shape(true)) {
			t.Errorf("%s with include=criteria lists the node.changed events %q, want %q", name, shape, rig.shape(true))
		}
		if shape, _ := criteriaChangedNodes(t, ofIssue(read(false))); !slices.Equal(shape, rig.shape(false)) {
			t.Errorf("%s without include=criteria lists the node.changed events %q, want %q", name, shape, rig.shape(false))
		}
	}
	type pages struct {
		Pages []struct {
			Events []struct {
				Type string `json:"type"`
			} `json:"events"`
		} `json:"pages"`
	}
	for _, criteria := range []bool{false, true} {
		read := apitest.DecodeBody[pages](t, rig.read("/api/v2/events/pages?issue="+rig.issue, criteria))
		changed := 0
		for _, event := range read.Pages[0].Events {
			if event.Type == model.NodeChangedEventType {
				changed++
			}
		}
		if want := len(rig.shape(criteria)); changed != want {
			t.Errorf("the pages of events with criteria %t hold %d node.changed events, want %d", criteria, changed, want)
		}
	}
}

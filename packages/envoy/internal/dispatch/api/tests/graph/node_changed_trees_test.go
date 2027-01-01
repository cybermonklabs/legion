//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type loggedEvents struct {
	Items []struct {
		Type    string                     `json:"type"`
		Trees   map[string]json.RawMessage `json:"trees"`
		Payload json.RawMessage            `json:"payload"`
	} `json:"items"`
}

func paragraphWithOneStrongWord(before, strong, after string) json.RawMessage {
	encoded, err := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{
		map[string]any{"type": "text", "text": before},
		map[string]any{"type": "text", "text": strong, "marks": []any{map[string]any{"type": "strong", "attrs": map[string]any{"marker": "*"}}}},
		map[string]any{"type": "text", "text": after},
	}}}})
	if err != nil {
		panic(err)
	}
	return encoded
}

func TestAnEventOfChangedNodesCarriesTheTreeOfEachNodesWords(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	made := rig.write("propose a requirement and its check", "alice",
		map[string]any{"op": "create", "kind": "requirement", "text": "Each **row** keeps its place.", "under": rig.source()},
		map[string]any{
			"op": "create", "kind": "check", "text": "A **moved** row is read back.", "serves": []string{"op:1"},
			"fields": map[string]string{"when": "before_merge", "negative_control": "Leave the **move** out."},
		})
	question := issue + "/ask/" + rig.item("ask", "/api/v1/issues/"+rig.issue+"/asks",
		rig.placed(map[string]any{"question": "Which **order** holds?"}, issue, ""), nodeOperationsAgent)
	note := rig.post("The **oldest** one.<!-- a footer -->", issue, "")
	rig.write("move the question and the comment under the requirement", "alice",
		moveOp(question, made[0].Address), moveOp(note, made[0].Address))

	path := "/api/v2/issues/" + rig.issue + "/events?limit=100"
	read := func(trees bool) loggedEvents {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice")
		if trees {
			request.Header.Set(texttrees.Header, "1")
		}
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return apitest.DecodeBody[loggedEvents](t, apitest.WantStatus(t, "GET "+path, response, http.StatusOK))
	}
	changes := func(logged loggedEvents) int {
		held := 0
		for _, event := range logged.Items {
			if event.Type == model.NodeChangedEventType {
				held++
			}
		}
		return held
	}
	logged := apitest.AwaitHorizonRead(t, rig.database, path, func() loggedEvents { return read(true) },
		func(answer loggedEvents) bool { return changes(answer) == 2 },
		func(answer loggedEvents) string { return string(apitest.MustEncode(t, answer)) })

	want := map[string]json.RawMessage{
		"requirement": paragraphWithOneStrongWord("Each ", "row", " keeps its place."),
		"check":       paragraphWithOneStrongWord("A ", "moved", " row is read back."),
		"ask":         paragraphWithOneStrongWord("Which ", "order", " holds?"),
		"comment":     paragraphWithOneStrongWord("The ", "oldest", " one."),
	}
	var kinds []string
	for _, event := range logged.Items {
		if event.Type != model.NodeChangedEventType {
			continue
		}
		var payload model.NodeChangedEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode a node.changed payload: %v", err)
		}
		if len(event.Trees) != len(payload.Nodes) {
			t.Errorf("node.changed carries the trees %s, want one for the words of each of its %d nodes", apitest.MustEncode(t, event.Trees), len(payload.Nodes))
		}
		for index, node := range payload.Nodes {
			kinds = append(kinds, node.Kind)
			at := "payload.nodes." + strconv.Itoa(index) + ".text"
			if got, wanted := apitest.SameShape(t, event.Trees[at]), apitest.SameShape(t, want[node.Kind]); string(got) != string(wanted) {
				t.Errorf("the %s %q has the tree %s at %s, want %s", node.Kind, node.Text, got, at, wanted)
			}
		}
	}
	slices.Sort(kinds)
	if named := []string{"ask", "check", "comment", "requirement"}; !slices.Equal(kinds, named) {
		t.Errorf("the events name nodes of the kinds %q, want %q", kinds, named)
	}
	for _, event := range read(false).Items {
		if event.Trees != nil {
			t.Errorf("%s carries trees without the header: %s", event.Type, apitest.MustEncode(t, event.Trees))
		}
	}
}

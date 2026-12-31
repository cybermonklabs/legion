//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type readTypeAnswer struct {
	Type   string `json:"type"`
	Fields []struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Required bool   `json:"required"`
	} `json:"fields"`
	Relations []struct {
		Kind string `json:"kind"`
		To   string `json:"to"`
	} `json:"relations"`
	Blocks     []string `json:"blocks"`
	KnownTypes []string `json:"known_types"`
}

func (a readTypeAnswer) field(name string) bool {
	return slices.ContainsFunc(a.Fields, func(f struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Required bool   `json:"required"`
	}) bool {
		return f.Name == name
	})
}

func (a readTypeAnswer) relation(kind, to string) bool {
	return slices.ContainsFunc(a.Relations, func(r struct {
		Kind string `json:"kind"`
		To   string `json:"to"`
	}) bool {
		return r.Kind == kind && r.To == to
	})
}

// TestAReadDescribesAKindOfDispatchRecord is R12's separate read of a type: it describes the
// fields and links of a kind of record, from the server's own types, the installed block
// definitions and the relation rules of the operation catalogue, so a judgment is limited by the
// type and its values can be validated (dispatch://INFRA-1588/spec#b-r12).
func TestAReadDescribesAKindOfDispatchRecord(t *testing.T) {
	t.Parallel()
	rig := newGoingReadsRig(t)
	run, token := rig.working(t, "alice", "what can an issue hold?")
	read := func(t *testing.T, call int, arguments string) (agentwire.CallAnswer, error) {
		t.Helper()
		return rig.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: token, Step: 1, Call: call,
			Kind: agentwire.KindReadType, Arguments: json.RawMessage(arguments)})
	}
	decode := func(t *testing.T, answer agentwire.CallAnswer) readTypeAnswer {
		t.Helper()
		var schema readTypeAnswer
		if err := json.Unmarshal(answer.Body, &schema); err != nil {
			t.Fatalf("decode the type schema %q: %v", answer.Body, err)
		}
		return schema
	}

	t.Run("the issue type describes its fields and links", func(t *testing.T) {
		answer, err := read(t, 1, `{"type":"issue"}`)
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("read the issue type = %d %q, %v", answer.Status, answer.Body, err)
		}
		schema := decode(t, answer)
		update, bound := goingtools.Lookup("dispatch_issue_update")
		if !bound {
			t.Fatal("the catalogue holds no dispatch_issue_update, so this read describes no issue")
		}
		if schema.Type != "issue" {
			t.Errorf("the schema names type %q, want issue", schema.Type)
		}
		for _, argument := range update.Spec.Arguments {
			if !schema.field(argument.Name) {
				t.Errorf("the issue type leaves out the field %q, which dispatch_issue_update takes", argument.Name)
			}
		}
		declared := map[string]bool{}
		for _, route := range update.Routes {
			for _, kind := range route.Relations {
				declared[kind] = true
			}
		}
		if !declared["child_of"] || !declared["affects"] {
			t.Fatalf("dispatch_issue_update declares the relation rules %v, so this read describes no link of an issue", declared)
		}
		for kind := range declared {
			if !slices.ContainsFunc(schema.Relations, func(r struct {
				Kind string `json:"kind"`
				To   string `json:"to"`
			}) bool {
				return r.Kind == kind
			}) {
				t.Errorf("the issue type leaves out the link %s, which the operation catalogue's rules name", kind)
			}
		}
		for _, want := range [][2]string{{"child_of", "issue"}, {"affects", "component"}} {
			if !schema.relation(want[0], want[1]) {
				t.Errorf("the issue type leaves out the link %s -> %s", want[0], want[1])
			}
		}
		if declared["mentions"] {
			for _, kind := range refs.ResolvableKinds() {
				if !schema.relation("mentions", kind) {
					t.Errorf("the issue type leaves out mentions -> %s", kind)
				}
			}
		}
	})

	t.Run("the document type names the installed blocks", func(t *testing.T) {
		answer, err := read(t, 2, `{"type":"document"}`)
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("read the document type = %d %q, %v", answer.Status, answer.Body, err)
		}
		schema := decode(t, answer)
		if len(schema.Blocks) == 0 {
			t.Fatal("the document type names no installed block definition")
		}
		if !slices.Contains(schema.Blocks, "check") {
			t.Errorf("the document type's blocks are %v, want the installed definitions, check among them", schema.Blocks)
		}
	})

	t.Run("a type the store does not hold answers the names it holds", func(t *testing.T) {
		answer, err := read(t, 3, `{"type":"dragon"}`)
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("read an unknown type = %d %q, %v", answer.Status, answer.Body, err)
		}
		schema := decode(t, answer)
		if !slices.Contains(schema.KnownTypes, "issue") || !slices.Contains(schema.KnownTypes, "document") {
			t.Fatalf("an unknown type answered %v, want the names the server holds", schema.KnownTypes)
		}
		if len(schema.Fields) != 0 || len(schema.Relations) != 0 {
			t.Errorf("an unknown type answered fields %v and links %v, want neither", schema.Fields, schema.Relations)
		}
	})

	t.Run("arguments that name no one type are refused", func(t *testing.T) {
		for _, arguments := range []string{`{}`, `{"type":""}`, `{"type":"issue","project":"WEBB"}`, `[]`} {
			if _, err := read(t, 4, arguments); err == nil {
				t.Errorf("a read of %s was taken, want it refused", arguments)
			} else {
				apitest.RequireAgentCode(t, err, apicode.AgentBadRequest.FrameName())
			}
		}
	})
}

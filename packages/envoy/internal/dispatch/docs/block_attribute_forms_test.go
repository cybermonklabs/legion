package docs

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestEachFormOfACheckBlocksAttributesReadsAlike(t *testing.T) {
	t.Parallel()
	const markdown = `:::check{#check-1 serves="dispatch://ACME-1/spec#b-r2 dispatch://ACME-1/spec#b-r1" run="Run the merge test." negative_control="Use a stale head." surface="cli" when="default_branch" ci_check="merge-test" subject="production" program="dispatch"}
Check the head.
:::
`
	const attributes = `{
		"serves":["dispatch://ACME-1/spec#b-r2", "dispatch://ACME-1/spec#b-r1"],
		"run":"Run the merge test.", "negative_control":"Use a stale head.",
		"surface":"cli", "when":"default_branch", "ci_check":"merge-test", "subject":"production", "program":"dispatch"
	}`
	parsed := parseBlockAttributeForm(t, markdown)
	paragraph, err := pmdoc.ParseWithBlockIDs("Check the head.\n", func() string { return "check-1" })
	if err != nil {
		t.Fatal(err)
	}
	valid, err := pmdoc.ValidateDocument(paragraph, "RetypeBlock")
	if err != nil {
		t.Fatal(err)
	}
	retyped, err := valid.RetypeBlock("check-1", "check", decodeBlockAttributeForm(t, attributes))
	if err != nil {
		t.Fatalf("retype the paragraph with JSON check attributes: %v", err)
	}
	wantServes := []string{"dispatch://ACME-1/spec#b-r2", "dispatch://ACME-1/spec#b-r1"}
	want := displaymodel.CheckBlock{
		BlockID: "check-1", Run: "Run the merge test.", NegativeControl: "Use a stale head.",
		Surface: "cli", When: "default_branch", CICheck: "merge-test", Subject: "production", Program: "dispatch",
	}
	for _, form := range []blockAttributeForm{{"markdown", parsed}, {"Yjs", roundTripBlockAttributeForm(t, parsed)}, {"JSON", retyped}} {
		t.Run(form.name, func(t *testing.T) {
			got := CheckBlockOf(form.block(t, "check"))
			if !slices.Equal(got.Serves, wantServes) {
				t.Errorf("CheckBlockOf Serves = %q, want %q", got.Serves, wantServes)
			}
			got.Serves = nil
			if !reflect.DeepEqual(got, want) {
				t.Errorf("CheckBlockOf without Serves = %+v, want %+v", got, want)
			}
		})
	}
}

func TestEachFormOfAnAskBlocksAttributesReadsAlike(t *testing.T) {
	t.Parallel()
	const opener = `:::ask{#ask-copy urgency="high" multiple="true"`
	const body = `}
Which transports should we expose?

- REST: Use HTTP.
- gRPC: Use protobuf.
:::
`
	const server = ` state="answered" answered_by="alice" answered_at="2026-10-08T12:00:00Z" selected="[&#x22;REST&#x22;,&#x22;gRPC&#x22;]" answer="Expose both." copied_from="11111111-1111-4111-8111-111111111111" copied_from_document="22222222-2222-4222-8222-222222222222"`
	const attributes = `{
		"state":"answered", "answered_by":"alice", "answered_at":"2026-10-08T12:00:00Z",
		"selected":["REST","gRPC"], "answer":"Expose both.",
		"copied_from":"11111111-1111-4111-8111-111111111111",
		"copied_from_document":"22222222-2222-4222-8222-222222222222"
	}`
	parsed := parseBlockAttributeForm(t, opener+server+body)
	bare := parseBlockAttributeForm(t, opener+body)
	patched, err := pmdoc.SetBlockAttributes(bare, "ask-copy", decodeBlockAttributeForm(t, attributes))
	if err != nil {
		t.Fatalf("set JSON server attributes on the ask: %v", err)
	}
	wantOptions := []model.AskOption{{Label: "REST", Description: "Use HTTP."}, {Label: "gRPC", Description: "Use protobuf."}}
	ask := asks.Ask{
		ID: "11111111-1111-4111-8111-111111111111", State: "answered",
		Answer: &model.AskAnswer{
			User: "alice", At: time.Date(2026, time.October, 8, 12, 0, 0, 0, time.UTC),
			Selected: []string{"REST", "gRPC"}, Text: new("Expose both."),
		},
	}
	const copied = "22222222-2222-4222-8222-222222222222"
	for _, form := range []blockAttributeForm{{"markdown", parsed}, {"Yjs", roundTripBlockAttributeForm(t, parsed)}, {"JSON", patched}} {
		t.Run(form.name, func(t *testing.T) {
			node := form.block(t, "ask")
			got, err := parseAskBlock(node)
			if err != nil {
				t.Fatal(err)
			}
			if got.id != "ask-copy" || got.urgency != "high" || !got.multiple || got.question != "Which transports should we expose?" || !slices.Equal(got.options, wantOptions) {
				t.Errorf("parseAskBlock = id %q, urgency %q, multiple %t, question %q, options %+v; want the written ask and options %+v",
					got.id, got.urgency, got.multiple, got.question, got.options, wantOptions)
			}
			view := pmdoc.AskOf(node)
			if selected, _ := view.Selected(); !slices.Equal(selected, ask.Answer.Selected) {
				t.Errorf("the answered copy holds the selection %q, want %q", selected, ask.Answer.Selected)
			}
			if words, _ := view.Answer(); words != *ask.Answer.Text {
				t.Errorf("the answered copy holds the answer %q, want %q", words, *ask.Answer.Text)
			}
			if !withoutUnkeptAskAttributes(node) {
				t.Error("withoutUnkeptAskAttributes took no selection and no answer off the answered copy")
			}
			if keptAskState(ask, copied)(node) {
				t.Error("keptAskState changed attributes that already match the answered copy")
			}
		})
	}
}

type blockAttributeForm struct {
	name string
	tree *pmdoc.Node
}

func (f blockAttributeForm) block(t *testing.T, kind string) *pmdoc.Node {
	t.Helper()
	if len(f.tree.Children) != 1 || f.tree.Children[0].Type != kind {
		t.Fatalf("%s form does not hold a single %s block", f.name, kind)
	}
	return f.tree.Children[0]
}

func parseBlockAttributeForm(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func decodeBlockAttributeForm(t *testing.T, raw string) map[string]any {
	t.Helper()
	var attrs map[string]any
	if err := json.Unmarshal([]byte(raw), &attrs); err != nil {
		t.Fatal(err)
	}
	return attrs
}

func roundTripBlockAttributeForm(t *testing.T, tree *pmdoc.Node) *pmdoc.Node {
	t.Helper()
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	var err error
	doc.Transact(func(tx *crdt.Transaction) { err = pmdoc.Update(tx, frag, tree) })
	if err != nil {
		t.Fatalf("write the block attributes to Yjs: %v", err)
	}
	got, err := pmdoc.Read(frag)
	if err != nil {
		t.Fatalf("read the block attributes from Yjs: %v", err)
	}
	return got
}

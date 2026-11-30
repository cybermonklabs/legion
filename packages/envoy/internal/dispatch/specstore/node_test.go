package specstore

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/specchange"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// A version holds every field of each kind of node of The Spec: EncodeNode and DecodeNode give back
// the node they were given, field for field, under the kind a version names it by, and the version's
// document is the one Print writes for the node.
func TestAVersionHoldsEveryFieldOfEachKindOfNode(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		kind string
		node any
	}{
		{specchange.KindStatement, specgraph.Statement{ID: "a-bill-is-sent", Text: "A bill is sent.", Kind: specgraph.KindStructure,
			Parent: "billing-works", Serves: []string{"a-bill-is-paid"}, About: []string{"billing", "mail"}}},
		{specchange.KindCheck, specgraph.Check{ID: "a-sent-bill-reads-sent", Serves: "a-bill-is-sent", Claim: "A sent bill reads sent.",
			ProcedureText: "The test sends a bill.", FailingExample: "A bill that reads unsent.", Subject: specgraph.SubjectCode,
			Procedure: specgraph.ProcedureProgram, Test: &specgraph.Test{Runner: "go", Selector: "./billing:TestSent", Job: "billing-unit"},
			TimeLimit: 90 * time.Second}},
		{specchange.KindComponent, specgraph.Component{ID: "billing", Name: "Billing", Purpose: "Billing sends each bill.", Parent: "the-app"}},
		{specchange.KindInterface, specgraph.Component{ID: "billing-to-mail", Name: "Billing to mail", Purpose: "Billing hands each bill to mail.",
			Parent: "the-app", Interface: true, Joins: []string{"billing", "mail"}}},
	} {
		t.Run(arm.kind, func(t *testing.T) {
			kind, fields, err := EncodeNode(arm.node)
			if err != nil || kind != arm.kind {
				t.Fatalf("EncodeNode answers kind %q, %v; want %q", kind, err, arm.kind)
			}
			decoded, err := DecodeNode(kind, fields)
			if err != nil {
				t.Fatalf("DecodeNode of %s: %v", fields, err)
			}
			if !reflect.DeepEqual(decoded, arm.node) {
				t.Errorf("the version %s decodes to %+v, want %+v", fields, decoded, arm.node)
			}
			document, err := Version{Version: 1, Kind: kind, Node: fields}.Document()
			if err != nil {
				t.Fatalf("print the version: %v", err)
			}
			if printed, err := printNode(arm.node); err != nil || document != printed {
				t.Errorf("the version's document is %q, want %q as Print writes it (%v)", document, printed, err)
			}
		})
	}
}

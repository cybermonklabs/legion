package mentions

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// A bare key and a `#id` carry the mark as an address does, the one reading of the body's code
// contexts serving every reader of it.
func TestMentionsMarksBareCandidatesInCode(t *testing.T) {
	resolver := mapResolver{
		issues:    map[string]bool{"CORE-1": true},
		questions: map[string]text.Ref{"q2": {Kind: "ask", IssueKey: "CORE-1", ID: "a2"}},
	}
	located, err := Mentions("`CORE-1` and #q2 and\n\n    CORE-1\n", text.NewOrigins("https://dispatch.test"), resolver)
	if err != nil {
		t.Fatalf("Mentions() error: %v", err)
	}
	want := []bool{true, false, true}
	got := make([]bool, len(located))
	for index, item := range located {
		got[index] = item.InCode
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Mentions() read %#v with InCode %v, want %v", located, got, want)
	}
}

// An index holds what a text writes as an address wherever it writes it, and drops what it writes
// bare inside code: the address in the code span keeps its place in the scan, and the key and the
// `#id` written there are gone. Adapted from cybermonklabs/legion#6887.
func TestIndexedKeepsAnAddressInCodeAndDropsABareOne(t *testing.T) {
	resolver := mapResolver{
		issues:    map[string]bool{"CORE-1": true},
		questions: map[string]text.Ref{"q2": {Kind: "ask", IssueKey: "CORE-1", ID: "a2"}},
	}
	body := "Run `dispatch://CORE-2/spec` and `CORE-1` and `#q2`, and\n\n    dispatch://CORE-3\n"
	located, err := Mentions(body, text.NewOrigins("https://dispatch.test"), resolver)
	if err != nil {
		t.Fatalf("Mentions() error: %v", err)
	}
	if len(located) != 4 {
		t.Fatalf("Mentions() read %#v, want the two addresses, the key and the `#id`", located)
	}
	indexed := text.Indexed(located)
	want := []text.Ref{
		{Kind: "artifact", IssueKey: "CORE-2", ID: "spec"},
		{Kind: "issue", IssueKey: "CORE-3", ID: "CORE-3"},
	}
	if got := text.Refs(indexed); !reflect.DeepEqual(got, want) {
		t.Fatalf("Indexed() holds %#v, want %#v: an address in code is a reference and a bare key in code is none", got, want)
	}
}

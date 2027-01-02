package corecmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestReadDocumentMetadataFollowsText(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-artifact":          {{Body: []byte(`{"items":[{"id":"78cd6000-0a85-4eed-aa76-f51ffba7fbd8","kind":"doc","slug":"spec"}],"total":1,"limit":2,"offset":0}`)}},
		"read-artifact":                {{Body: []byte(`{"id":"78cd6000-0a85-4eed-aa76-f51ffba7fbd8","kind":"doc","slug":"spec","markdown":"Title\n\nNode: fake\n","token":"sha256:abc","delete_count":0,"version":2}`)}},
		"list-artifact-version":        {{Body: []byte(`{"items":[],"total":0,"limit":1,"offset":0}`)}},
		"list-artifact-references-in":  {{Body: []byte(`{"items":[],"total":0,"limit":1,"offset":0}`)}},
		"list-artifact-references-out": {{Body: []byte(`{"items":[],"total":0,"limit":1,"offset":0}`)}},
		"list-artifact-comment":        {{Body: []byte(`{"items":[],"total":0,"limit":20,"offset":0}`)}},
	}}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1/spec"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one", len(x.Printed))
	}
	text := strings.TrimSuffix(x.Printed[0].Text, "\n")
	for _, line := range []string{"Title", "Node: fake", "Document token: sha256:abc", "Delete count: 0", "Versions: 0", "Links: 0", "Referenced by: 0", "Node: artifact dispatch://DSP-1/artifact/spec"} {
		before, rest, ok := strings.Cut(text, line)
		if !ok || strings.Contains(before, "\nNode: artifact") {
			t.Fatalf("missing or misplaced line %q in %q", line, x.Printed[0].Text)
		}
		text = rest
	}
	if strings.Contains(text, "\n") {
		t.Fatalf("expected the real Node line to be last, got %q", text)
	}
	var decoded struct {
		Node json.RawMessage `json:"node"`
	}
	if err := json.Unmarshal(x.Printed[0].Body, &decoded); err != nil || len(decoded.Node) == 0 || string(decoded.Node) == "null" {
		t.Fatalf("JSON lacks a node: %s (%v)", x.Printed[0].Body, err)
	}
}

func TestReadRejectsOldVersionFlag(t *testing.T) {
	x := &cmdtest.Exec{}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1/handoff/build", "--version", "2"); err == nil || len(x.Calls)+len(x.RawCalls) != 0 {
		t.Fatalf("old --version sent a request or succeeded: %v, %+v", err, x.Calls)
	}
}

func addRead(dispatchcli.Registrar) {}

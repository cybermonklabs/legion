//go:build testhooks

package app_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/schema"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheSchemaIsReadWithItsOwnTypes calls the read on a composed server with the output that its
// operation declares, which refuses a member that the output lacks.
func TestTheSchemaIsReadWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux)
	read, err := apptest.Call(t.Context(), schema.Read, client, address, struct{}{})
	if err != nil || read.Status != http.StatusOK {
		t.Fatalf("the read answered %d, %v, want 200", read.Status, err)
	}
	var installed map[string]json.RawMessage
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &installed); err != nil {
		t.Fatal(err)
	}
	answered := read.Output.Body
	for name, elements := range map[string]schema.Elements{"nodes": answered.Nodes, "marks": answered.Marks, "types": answered.Types} {
		if !sameJSON(t, installed[name], json.RawMessage(elements)) {
			t.Errorf("the read answers %s other than the installed schema holds them: %s", name, elements)
		}
	}
	if len(answered.LensKinds) == 0 || len(answered.LensKinds[0].Sources) == 0 || answered.LensKinds[0].WordsTree != nil {
		t.Errorf("the read answers the lens kinds %+v, want each with its sources and, without Dispatch-Trees, no tree", answered.LensKinds)
	}
	if answered.Limits.FileBytes == 0 || answered.Limits.FileTooLarge == "" {
		t.Errorf("the read answers the limits %+v, want the bounds of a write", answered.Limits)
	}
}

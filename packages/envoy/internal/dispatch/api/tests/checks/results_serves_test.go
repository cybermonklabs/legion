//go:build testhooks

package checks_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestCheckResultsCarryWhatEachCheckServes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ACME", "Serves", apitest.TwoRequirements)
	r1, r2 := "dispatch://"+issue.Key+"/spec#b-r1", "dispatch://"+issue.Key+"/spec#b-r2"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CheckServing("k1", r1)+"\n"+apitest.CheckServing("k2", r2+" "+r1)+"\n"+
			":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\nThe check that serves nothing.\n:::\n")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[apitest.IssueResults](t, response)
	if len(read.Checks) != 3 {
		t.Fatalf("checks = %+v, want k1, k2 and k3", read.Checks)
	}
	for _, want := range []struct {
		check  string
		serves []string
	}{
		{"k1", []string{r1}},
		{"k2", []string{r2, r1}},
		{"k3", nil},
	} {
		if got := apitest.CheckOf(t, read, want.check).Serves; !slices.Equal(got, want.serves) {
			t.Errorf("%s's serves = %q, want %q", want.check, got, want.serves)
		}
	}
	raw := apitest.DecodeBody[struct {
		Checks []map[string]json.RawMessage `json:"checks"`
	}](t, response)
	for _, check := range raw.Checks {
		if string(check["block_id"]) != `"k3"` {
			continue
		}
		if served, carried := check["serves"]; carried {
			t.Fatalf("k3 carries serves %s, want none for a check that serves nothing", served)
		}
		return
	}
	t.Fatalf("the read holds no k3: %s", response.Body.String())
}

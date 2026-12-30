package githubapp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestCheckRunsDecodeTypedWithInt64IDs(t *testing.T) {
	t.Parallel()
	body := recordedPageBody(t, "link-pages-1.txt")
	c := objectListing(t, map[string][]byte{"check-runs": body})
	var example struct {
		Runs []struct {
			ID int64 `json:"id"`
		} `json:"check_runs"`
	}
	if err := json.Unmarshal(body, &example); err != nil || len(example.Runs) == 0 {
		t.Fatalf("read check runs fixture: %v", err)
	}
	runs, err := scannedRuns(t.Context(), c, "token", "acme", "widgets", "c0ffee")
	if err != nil || len(runs) != len(example.Runs) || runs[0].GetID() != example.Runs[0].ID || runs[0].App.GetID() == 0 {
		t.Fatalf("typed check runs: %d entries, %v; want the %d recorded, the first with ID %d and its App ID", len(runs), err, len(example.Runs), example.Runs[0].ID)
	}
}

func TestACheckRunWithARenamedFieldFailsItsDecode(t *testing.T) {
	t.Parallel()
	runs := recordedPageBody(t, "link-pages-1.txt")
	start := bytes.IndexByte(runs, '[')
	if start < 0 {
		t.Fatal("fixture has no item array")
	}
	for _, member := range []string{"id", "name", "status"} {
		t.Run(member, func(t *testing.T) {
			body := append(bytes.Clone(runs[:start]), bytes.Replace(runs[start:], []byte(`"`+member+`":`), []byte(`"renamed_`+member+`":`), 1)...)
			c := objectListing(t, map[string][]byte{"check-runs": body})
			_, err := scannedRuns(t.Context(), c, "token", "acme", "widgets", "c0ffee")
			if err == nil || !strings.Contains(err.Error(), "missing "+member) {
				t.Fatalf("read with its %s renamed: %v; want an error naming the missing member", member, err)
			}
		})
	}
}

func recordedPageBody(t *testing.T, fixture string) []byte {
	t.Helper()
	_, _, body := githubtest.ReadHTTPFixture(t, fixture)
	return body
}

func objectListing(t *testing.T, bodies map[string][]byte) *Client {
	t.Helper()
	const path = "/repos/acme/widgets/commits/c0ffee/"
	base := githubtest.Server(t, githubtest.Spec{Token: "token", Handle: func(w http.ResponseWriter, r *http.Request) {
		endpoint, ok := strings.CutPrefix(r.URL.Path, path)
		if !ok || bodies[endpoint] == nil {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = w.Write(bodies[endpoint])
	}})
	return pageTestClient(t, base)
}

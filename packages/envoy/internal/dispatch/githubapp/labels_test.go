package githubapp

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestAddIssueLabel(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/web/issues/59/labels"
	client := closeEndpointClient(t, closeTestWriteToken, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RequestURI() != path {
			githubtest.Unexpected(t, w, r)
			return
		}
		var body struct {
			Labels []string `json:"labels"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !slices.Equal(body.Labels, []string{"merge-window:held"}) {
			t.Errorf("request body labels = %v, decode error = %v; want [merge-window:held]", body.Labels, err)
		}
		_, _ = w.Write([]byte(`[{"id":1,"name":"bug"},{"id":2,"name":"merge-window:held"}]`))
	})
	got, err := client.AddIssueLabel(t.Context(), closeTestWriteToken, "acme", "web", 59, "merge-window:held")
	if err != nil || !slices.Equal(got, []string{"bug", "merge-window:held"}) {
		t.Fatalf("AddIssueLabel = %v, %v; want [bug merge-window:held]", got, err)
	}
}

func TestRemoveIssueLabel(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/web/issues/59/labels/merge-window:held"
	for _, row := range []struct {
		name   string
		status int
		answer string
		want   []string
		absent bool
	}{
		{name: "a label the pull request holds", status: http.StatusOK, answer: `[{"id":1,"name":"bug"}]`, want: []string{"bug"}},
		{name: "a label the pull request does not hold", status: http.StatusNotFound, answer: `{"message":"Label does not exist"}`, absent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := closeEndpointClient(t, closeTestWriteToken, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete || r.URL.EscapedPath() != "/repos/acme/web/issues/59/labels/merge-window:held" && r.URL.EscapedPath() != "/repos/acme/web/issues/59/labels/merge-window%3Aheld" {
					githubtest.Unexpected(t, w, r)
					return
				}
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte(row.answer))
			})
			got, err := client.RemoveIssueLabel(t.Context(), closeTestWriteToken, "acme", "web", 59, "merge-window:held")
			if row.absent {
				if !errors.Is(err, ErrLabelAbsent) {
					t.Fatalf("RemoveIssueLabel of %s = %v, %v; want ErrLabelAbsent", path, got, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, row.want) {
				t.Fatalf("RemoveIssueLabel of %s = %v, %v; want %v", path, got, err, row.want)
			}
		})
	}
}

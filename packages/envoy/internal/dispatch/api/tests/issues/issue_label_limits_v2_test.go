//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheV2IssueWritesRefuseLabelsPastTheirLimits holds POST /api/v2/issues, and labels and
// labels_add of PATCH /api/v2/issues/{key}, to at most contracts.MaxIssueLabels labels of at most
// contracts.IssueLabelMax characters each: one label more, or one character more, is 400
// LABELS_INPUT naming the limit it passed, and a write at both limits is taken.
func TestTheV2IssueWritesRefuseLabelsPastTheirLimits(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	labels := func(count int, last string) []string {
		made := make([]string, count)
		for index := range made {
			made[index] = fmt.Sprintf("label-%02d", index+1)
		}
		made[count-1] = last
		return made
	}
	longest := strings.Repeat("x", contracts.IssueLabelMax)
	atLimits := labels(contracts.MaxIssueLabels, longest)
	tooMany := labels(contracts.MaxIssueLabels+1, "label-past-the-cap")
	tooLong := []string{longest + "x"}
	countRefusal := fmt.Sprintf("labels is 1 over the %d-item limit (%d/%d)", contracts.MaxIssueLabels, contracts.MaxIssueLabels+1, contracts.MaxIssueLabels)
	lengthRefusal := fmt.Sprintf("each label must be 1 to %d characters", contracts.IssueLabelMax)

	create := func(title string, sent []string) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"project": "CORE", "title": title, "force": true}
		if sent != nil {
			body["labels"] = sent
		}
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")
	}
	created := create("The issue whose labels the test writes", nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	patch := func(field string, sent []string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{field: sent}, "alice")
	}

	for _, row := range []struct {
		name     string
		response func() *httptest.ResponseRecorder
		want     string
	}{
		{"POST /api/v2/issues with one label past the cap", func() *httptest.ResponseRecorder { return create("Too many labels", tooMany) }, countRefusal},
		{"POST /api/v2/issues with a label one character too long", func() *httptest.ResponseRecorder { return create("A label too long", tooLong) }, lengthRefusal},
		{"PATCH labels with one label past the cap", func() *httptest.ResponseRecorder { return patch("labels", tooMany) }, countRefusal},
		{"PATCH labels with a label one character too long", func() *httptest.ResponseRecorder { return patch("labels", tooLong) }, lengthRefusal},
		{"PATCH labels_add with one label past the cap", func() *httptest.ResponseRecorder { return patch("labels_add", tooMany) }, countRefusal},
		{"PATCH labels_add with a label one character too long", func() *httptest.ResponseRecorder { return patch("labels_add", tooLong) }, lengthRefusal},
	} {
		response := row.response()
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "LABELS_INPUT" || text != row.want {
			t.Errorf("%s answered %d %s %q, want 400 LABELS_INPUT %q", row.name, response.Code, code, text, row.want)
		}
	}

	held := create("Labels at both limits", atLimits)
	if held.Code != http.StatusCreated {
		t.Fatalf("POST /api/v2/issues with labels at both limits: status=%d body=%s, want 201", held.Code, held.Body.String())
	}
	if got := apitest.DecodeBody[model.Issue](t, held).Labels; !slices.Equal(got, atLimits) {
		t.Errorf("POST /api/v2/issues at both limits holds labels %q, want %q", got, atLimits)
	}
	for _, field := range []string{"labels_add", "labels"} {
		response := patch(field, atLimits)
		if response.Code != http.StatusOK {
			t.Fatalf("PATCH %s at both limits: status=%d body=%s, want 200", field, response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[model.Issue](t, response).Labels; !slices.Equal(got, atLimits) {
			t.Errorf("PATCH %s at both limits left labels %q, want %q", field, got, atLimits)
		}
	}
}

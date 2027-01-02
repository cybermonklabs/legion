//go:build testhooks

package routes_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestAnAnswerKeptUnderItsParentIsJudgedByIt gives refuseKept each form in which a kept answer names
// the issue or the document that it stands under.
func TestAnAnswerKeptUnderItsParentIsJudgedByIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	open, hidden := testserver.SeedProject(t, rig, repeatsOpen, "Open"), testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	server := usecases.Of(rig.Served.Server)
	reader := model.Viewer{Person: "reader@example.com", Open: true, AnyPrivate: true, Sees: []string{repeatsOpen}}
	created := http.StatusCreated
	judge := func(viewer model.Viewer, stored string) error {
		request := httptest.NewRequestWithContext(core.WithHeldViewer(t.Context(), viewer), http.MethodPost, "/api/v2/tour-inventions", nil)
		return usecases.ServerRefuseKeptForTest(server, httptest.NewRecorder(), request, routing.KeptUnderParent,
			core.HeldRequestKey{Status: &created, Kept: true, Response: []byte(stored)})
	}
	for _, row := range []struct {
		name, stored string
		want         error
	}{
		{"an issue by its key", `{"issue":"` + open.Issue + `"}`, nil},
		{"a hidden issue by its key", `{"issue":"` + hidden.Issue + `"}`, pgx.ErrNoRows},
		{"an issue with its key", `{"issue":{"key":"` + open.Issue + `"}}`, nil},
		{"a hidden issue with its key", `{"issue":{"key":"` + hidden.Issue + `"}}`, pgx.ErrNoRows},
		{"an issue without a key", `{"issue":{"title":"Open"}}`, usecases.ErrKeptUnjudgedForTest},
		{"no issue and the key of one", `{"issue":null,"issue_key":"` + open.Issue + `"}`, nil},
		{"no issue and the key of a hidden one", `{"issue":null,"issue_key":"` + hidden.Issue + `"}`, pgx.ErrNoRows},
		{"the key of an issue", `{"issue_key":"` + open.Issue + `"}`, nil},
		{"the key of a hidden issue", `{"issue_key":"` + hidden.Issue + `"}`, pgx.ErrNoRows},
		{"a hidden issue and a document that is seen", `{"issue_key":"` + hidden.Issue + `","artifact_id":"` + open.Document + `"}`, pgx.ErrNoRows},
		{"a document", `{"issue":null,"artifact_id":"` + open.Document + `"}`, nil},
		{"a hidden document", `{"issue":null,"artifact_id":"` + hidden.Document + `"}`, pgx.ErrNoRows},
		{"a document by no id", `{"artifact_id":"notes"}`, usecases.ErrKeptUnjudgedForTest},
		{"none of them", `{"id":"` + open.Issue + `"}`, usecases.ErrKeptUnjudgedForTest},
		{"no JSON", `{`, usecases.ErrKeptUnjudgedForTest},
	} {
		if got := judge(reader, row.stored); !errors.Is(got, row.want) || (got == nil) != (row.want == nil) {
			t.Errorf("an answer that names %s is refused with %v, want %v", row.name, got, row.want)
		}
		if got := judge(*model.ServerViewer, row.stored); got != nil {
			t.Errorf("an answer that names %s is refused with %v for a reader who sees every project, want it given", row.name, got)
		}
	}
}

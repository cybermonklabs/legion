//go:build testhooks

package documents_test

import (
	"math"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAVersionNumberInABodyAboveTheColumnsRangeIsRefusedNotAFault(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "PLAN", "Version bounds", "A spec\n")
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n")
	const pastTheColumn = int64(math.MaxInt32) + 1

	t.Run("the read mark", func(t *testing.T) {
		path := "/api/v1/me/documents/" + plan.Artifact.ID + "/read"
		over := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{"version": pastTheColumn}, "alice")
		if code, _ := testserver.RefusalOf(t, over); over.Code != http.StatusBadRequest || code != "INVALID_STATE" {
			t.Errorf("PUT %s version %d: status=%d body=%s, want 400 INVALID_STATE", path, pastTheColumn, over.Code, over.Body.String())
		}
		largest := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{"version": math.MaxInt32}, "alice")
		if largest.Code != http.StatusOK {
			t.Fatalf("PUT %s version %d: status=%d body=%s, want 200", path, math.MaxInt32, largest.Code, largest.Body.String())
		}
		if read := apitest.DecodeBody[model.DocumentRead](t, largest); read.Version == nil || *read.Version != math.MaxInt32 {
			t.Errorf("PUT %s version %d stored %v, want %d", path, math.MaxInt32, read.Version, math.MaxInt32)
		}
	})

	t.Run("the read mark under /api/v2", func(t *testing.T) {
		path := "/api/v2/me/marks/document/" + plan.Artifact.ID
		over := apitest.DispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"read_version": pastTheColumn}, "alice")
		if code, _ := testserver.RefusalOf(t, over); over.Code != http.StatusBadRequest || code != "INVALID_STATE" {
			t.Errorf("PATCH %s read_version %d: status=%d body=%s, want 400 INVALID_STATE", path, pastTheColumn, over.Code, over.Body.String())
		}
		largest := apitest.DispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"read_version": math.MaxInt32}, "alice")
		if largest.Code != http.StatusOK {
			t.Fatalf("PATCH %s read_version %d: status=%d body=%s, want 200", path, math.MaxInt32, largest.Code, largest.Body.String())
		}
		if read := apitest.DecodeBody[inbox.MarkV2ForTest](t, largest); read.ReadVersion == nil || *read.ReadVersion != math.MaxInt32 {
			t.Errorf("PATCH %s read_version %d stored %v, want %d", path, math.MaxInt32, read.ReadVersion, math.MaxInt32)
		}
	})

	t.Run("the plan review", func(t *testing.T) {
		path := "/api/v1/artifacts/" + plan.Artifact.ID + "/plan-reviews"
		for _, version := range []int64{pastTheColumn, math.MaxInt32} {
			refused := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": apitest.SessionActor(), "version": version})
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_REVIEW" {
				t.Errorf("POST %s version %d: status=%d body=%s, want 400 INVALID_REVIEW", path, version, refused.Code, refused.Body.String())
			}
		}
	})

	t.Run("the plan review under /api/v2", func(t *testing.T) {
		path := "/api/v2/artifacts/" + plan.Artifact.ID + "/plan-reviews"
		for _, version := range []int64{pastTheColumn, math.MaxInt32} {
			refused := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": apitest.SessionActor(), "version": version})
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_REVIEW" {
				t.Errorf("POST %s version %d: status=%d body=%s, want 400 INVALID_REVIEW", path, version, refused.Code, refused.Body.String())
			}
		}
	})
}

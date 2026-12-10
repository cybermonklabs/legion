package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("folders", foldersTourSteps) }

func tourFolder(t *testing.T, tour *routeTour, issueKey, name string) folderV2 {
	t.Helper()
	response := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issueKey+"/folders", map[string]any{
		"name": name,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("tour create folder %q on %s: status=%d body=%s", name, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[folderV2](t, response)
}

func foldersTourSteps() []tourStep {
	alice := tourPerson("alice")
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	folderMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.FolderNotFound}}
	documentMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/folders", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tourFolder(t, tour, issue.Key, "Tour folder")
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/folder-entries", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tourFolder(t, tour, issue.Key, "Tour root folder")
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/folder-entries", Name: "inside one folder", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				folder := tourFolder(t, tour, issue.Key, "Tour nested root")
				return tourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"folder": {folder.ID}},
					As:    alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/folder", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return tourRequest{Path: map[string]string{"id": issue.Document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/folders", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return tourRequest{
					Path: map[string]string{"key": issue.Key},
					Body: map[string]any{"name": "Created by tour"},
					As:   alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/folders/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				folder := tourFolder(t, tour, issue.Key, "Before rename")
				return tourRequest{
					Path: map[string]string{"id": folder.ID},
					Body: map[string]any{"name": "After rename"},
					As:   alice,
				}
			},
			Missing: folderMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/folders/{id}/parent", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				parent := tourFolder(t, tour, issue.Key, "Tour parent")
				child := tourFolder(t, tour, issue.Key, "Tour child")
				return tourRequest{
					Path: map[string]string{"id": child.ID},
					Body: map[string]any{"parent_id": parent.ID},
					As:   alice,
				}
			},
			Missing: folderMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/folders/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				folder := tourFolder(t, tour, issue.Key, "Tour removed")
				return tourRequest{Path: map[string]string{"id": folder.ID}, As: alice}
			},
			Missing: folderMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/artifacts/{id}/folder", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				folder := tourFolder(t, tour, issue.Key, "Tour placement")
				return tourRequest{
					Path: map[string]string{"id": issue.Document},
					Body: map[string]any{"folder_id": folder.ID},
					As:   alice,
				}
			},
			Missing: documentMissing,
		},
	}
}

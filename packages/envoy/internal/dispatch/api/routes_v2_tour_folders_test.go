package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("folders", foldersTourSteps) }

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
				createTestFolder(t, tour.handler, issue.Key, "Tour folder", nil)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/folder-entries", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				createTestFolder(t, tour.handler, issue.Key, "Tour root folder", nil)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/folder-entries", Name: "inside one folder", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				folder := createTestFolder(t, tour.handler, issue.Key, "Tour nested root", nil)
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
				folder := createTestFolder(t, tour.handler, issue.Key, "Before rename", nil)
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
				parent := createTestFolder(t, tour.handler, issue.Key, "Tour parent", nil)
				child := createTestFolder(t, tour.handler, issue.Key, "Tour child", nil)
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
				folder := createTestFolder(t, tour.handler, issue.Key, "Tour removed", nil)
				return tourRequest{Path: map[string]string{"id": folder.ID}, As: alice}
			},
			Missing: folderMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/artifacts/{id}/folder", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				folder := createTestFolder(t, tour.handler, issue.Key, "Tour placement", nil)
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

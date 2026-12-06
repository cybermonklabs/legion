package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const tourPrivacySubject = "system:serviceaccount:dispatch-tour:privacy-confirmer"

func init() { addTourSteps("privacy", privacyTourSteps) }

func privacyTourSteps() []tourStep {
	missingProject := []tourMissing{{Param: "key", Value: "NOPRIV", Code: apicode.ProjectNotFound}}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/projects/{key}/privacy", Status: http.StatusOK, Missing: missingProject,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.project(t)}, As: tourPerson("alice")}
			}},
		{Method: http.MethodPost, Pattern: "/projects/{key}/privacy/repository-joins", Status: http.StatusCreated, Missing: missingProject,
			NoCredential: apicode.ProjectNotFound, // The request-pool project lookup precedes authentication.
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key, _ := tourPrivacyClosing(t, tour)
				return tourRequest{Path: map[string]string{"key": key}, As: tourPerson("alice"),
					Body: map[string]any{"repository": tourPrivacyRepository(t, tour)}}
			}},
		{Method: http.MethodPut, Pattern: "/projects/{key}/privacy/confirmations/{stopper}", Status: http.StatusOK, Missing: missingProject,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key, since := tourPrivacyClosing(t, tour)
				return tourRequest{Path: map[string]string{"key": key, "stopper": "store-fence"}, As: tourBearer(tour.privacyToken),
					Body: map[string]any{"closing_since": since}}
			}},
		{Method: http.MethodPut, Pattern: "/projects/{key}/privacy/repository-joins/confirmations/{stopper}", Status: http.StatusOK,
			// The join is identified by project, repository and requested_at, not a standalone id.
			Missing: []tourMissing{{Param: "key", Value: "NOPRIV", Code: apicode.RepositoryJoinNotFound}},
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key, _ := tourPrivacyClosing(t, tour)
				made := tourAccessSetup(t, tour, http.MethodPost, "/api/v2/projects/"+key+"/privacy/repository-joins",
					map[string]any{"repository": tourPrivacyRepository(t, tour)})
				join := decodeBody[access.RepositoryJoin](t, made)
				return tourRequest{Path: map[string]string{"key": key, "stopper": "ci-exchange"}, As: tourBearer(tour.privacyToken),
					Body: map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0}}
			}},
		{Method: http.MethodPut, Pattern: "/projects/{key}/privacy/return-confirmations/{stopper}", Status: http.StatusOK, Missing: missingProject,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key, _ := tourPrivacyClosing(t, tour)
				tourAccessSetup(t, tour, http.MethodPut, "/api/v2/projects/"+key+"/access", map[string]any{"visibility": "public"})
				privacy := decodeBody[projectPrivacy](t, tourAccessSetup(t, tour, http.MethodGet, "/api/v2/projects/"+key+"/privacy", nil))
				if privacy.PublicSince == nil {
					t.Fatal("return to public recorded no public_since")
				}
				return tourRequest{Path: map[string]string{"key": key, "stopper": "store-fence"}, As: tourBearer(tour.privacyToken),
					Body: map[string]any{"public_since": *privacy.PublicSince}}
			}},
	}
}

// Use the production closing transition, as the privacy route rig does. Restore public state
// through the real route after each row so subsequent tour steps retain their all-public setup.
func tourPrivacyClosing(t *testing.T, tour *routeTour) (string, time.Time) {
	t.Helper()
	key := tour.project(t)
	ctx := store.WithViewer(t.Context(), personViewer(t, tour.database, "alice"))
	current, committed, err := tour.served.startClosing(ctx, key, model.Actor{Kind: "user", ID: "alice", Proven: true})
	if err != nil {
		t.Fatalf("start closing %s: %v", key, err)
	}
	tour.served.publish(t.Context(), committed...)
	if current.ClosingSince == nil {
		t.Fatal("production startClosing recorded no closing_since")
	}
	t.Cleanup(func() {
		privacy := decodeBody[projectPrivacy](t, tourAccessSetup(t, tour, http.MethodGet, "/api/v2/projects/"+key+"/privacy", nil))
		if privacy.State != "public" {
			tourAccessSetup(t, tour, http.MethodPut, "/api/v2/projects/"+key+"/access", map[string]any{"visibility": "public"})
		}
	})
	return key, *current.ClosingSince
}

// Reuse the tour's installation/token fixture and provide the positive repository identity the
// real join handler requires; no admission or join row is inserted by the setup.
func tourPrivacyRepository(t *testing.T, tour *routeTour) string {
	t.Helper()
	repository := tour.architectureRepo(t)
	tour.github.answer(http.MethodGet, "/repos/"+repository, func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"id": stableSwitchHarnessRepositoryID(repository), "full_name": repository})
	})
	return repository
}

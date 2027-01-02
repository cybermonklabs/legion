//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() {
	testserver.AddTourSteps("the deploys", func() []testserver.TourStep {
		const older, newer = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
		var steps []testserver.TourStep
		store := func(t *testing.T, tour *testserver.RouteTour, body map[string]any) {
			t.Helper()
			if stored := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/deploys", body, "alice"); stored.Code != http.StatusCreated {
				t.Fatalf("store a deploy: %d %s", stored.Code, stored.Body)
			}
		}
		const key = "&origin_repository_id=5&run_id=6&run_attempt=1&record_key=apply"
		for _, read := range []struct {
			name, query, as string
			status          int
		}{
			{"a repository of three programs", "repo=side/deploys", "alice", http.StatusOK},
			{"the same for another person", "repo=side/deploys", "bob", http.StatusOK},
			{"a repository in capitals", "repo=Side/Deploys", "alice", http.StatusOK},
			{"a page", "repo=side/deploys&limit=1&offset=1", "alice", http.StatusOK},
			{"a page past the end", "repo=side/deploys&offset=99", "alice", http.StatusOK},
			{"the largest page", "repo=side/deploys&limit=200", "alice", http.StatusOK},
			{"a page of none", "repo=side/deploys&limit=0", "alice", http.StatusBadRequest},
			{"a page past the largest", "repo=side/deploys&limit=201", "alice", http.StatusBadRequest},
			{"an empty limit", "repo=side/deploys&limit=", "alice", http.StatusBadRequest},
			{"a limit sent twice", "repo=side/deploys&limit=1&limit=2", "alice", http.StatusBadRequest},
			{"a limit that is no number", "repo=side/deploys&limit=x", "alice", http.StatusBadRequest},
			{"a negative offset", "repo=side/deploys&offset=-1", "alice", http.StatusBadRequest},
			{"an empty offset", "repo=side/deploys&offset=", "alice", http.StatusBadRequest},
			{"no repository", "", "alice", http.StatusBadRequest},
			{"an empty repository", "repo=", "alice", http.StatusBadRequest},
			{"a repository that is none", "repo=deploys", "alice", http.StatusBadRequest},
			{"two repositories", "repo=side/deploys&repo=side/deploys", "alice", http.StatusBadRequest},
			{"a NUL in the repository", "repo=side%00/deploys", "alice", http.StatusBadRequest},
			{"every part of the key empty", "repo=side/deploys&program=&origin_repository_id=&run_id=&run_attempt=&record_key=", "alice", http.StatusOK},
			{"an empty program", "repo=side/deploys&program=", "alice", http.StatusOK},
			{"the program alone", "repo=side/deploys&program=worker", "alice", http.StatusBadRequest},
			{"a key with an empty part", "repo=side/deploys&program=worker&origin_repository_id=5&run_id=6&run_attempt=&record_key=apply", "alice", http.StatusBadRequest},
			{"a whole key that holds no row", "repo=side/deploys&program=worker" + key, "alice", http.StatusOK},
			{"a whole key, paged", "repo=side/deploys&program=worker&limit=1&offset=0" + key, "alice", http.StatusOK},
			{"a whole key with a wrong program", "repo=side/deploys&program=No" + key, "alice", http.StatusBadRequest},
			{"a whole key with a wrong number", "repo=side/deploys&program=worker&origin_repository_id=05&run_id=6&run_attempt=1&record_key=apply", "alice", http.StatusBadRequest},
			{"an undeclared key", "repo=side/deploys&page_token=x", "alice", http.StatusBadRequest},
			{"a past time", "repo=side/deploys&as_of=2026-12-01T00:00:00Z", "alice", http.StatusBadRequest},
		} {
			steps = append(steps, testserver.TourStep{
				Method: http.MethodGet, Pattern: "/deploys", Name: "side by side: " + read.name, Status: read.status,
				Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
					if read.name == "a repository of three programs" {
						for _, program := range []string{"worker", "api", "renderer"} {
							store(t, tour, map[string]any{"repo": "side/deploys", "program": program, "commit": older, "url": "https://example.com/" + program})
						}
					}
					query, _ := url.ParseQuery(read.query)
					return testserver.TourRequest{Query: query, As: testserver.TourPerson(read.as)}
				},
			})
		}

		receipt := map[string]any{
			"origin_repository_id": "5", "run_id": "6", "run_attempt": "1", "record_key": "apply", "archive_digest": "sha256:" + strings.Repeat("a", 64),
		}
		for _, write := range []struct {
			name          string
			before, sends map[string]any
			raw           string
			header        http.Header
			status        int
		}{
			{name: "every member", sends: map[string]any{
				"commit": newer, "deployed_at": "2026-12-01T02:03:04.123456789+02:00", "url": "https://example.com/run", "generation": 3,
				"image_digest": "sha256:" + strings.Repeat("b", 64), "config_fingerprint": "config-1",
			}, status: http.StatusCreated},
			{name: "every optional member null", sends: map[string]any{
				"commit": newer, "deployed_at": nil, "url": nil, "generation": nil, "image_digest": nil, "config_fingerprint": nil, "apply_receipt": nil,
			}, status: http.StatusCreated},
			{name: "the current build again", before: map[string]any{"commit": older}, sends: map[string]any{"commit": older}, status: http.StatusOK},
			{name: "a newer build", before: map[string]any{"commit": older}, sends: map[string]any{"commit": newer}, status: http.StatusCreated},
			{name: "an older build", before: map[string]any{"commit": older}, sends: map[string]any{"commit": newer, "deployed_at": "2020-01-01T00:00:00Z"}, status: http.StatusConflict},
			{name: "a stored generation again", before: map[string]any{"commit": older, "generation": 4}, sends: map[string]any{"commit": older, "generation": 4}, status: http.StatusOK},
			{name: "a generation below the newest", before: map[string]any{"commit": older, "generation": 4}, sends: map[string]any{"commit": older, "generation": 3}, status: http.StatusConflict},
			{name: "a generation of 0", sends: map[string]any{"commit": newer, "generation": 0}, status: http.StatusBadRequest},
			{name: "a generation that is a text", sends: map[string]any{"commit": newer, "generation": "4"}, status: http.StatusBadRequest},
			{name: "a wrong image digest", sends: map[string]any{"commit": newer, "image_digest": "sha256:b"}, status: http.StatusBadRequest},
			{name: "an empty fingerprint", sends: map[string]any{"commit": newer, "config_fingerprint": ""}, status: http.StatusBadRequest},
			{name: "a fingerprint past its length", sends: map[string]any{"commit": newer, "config_fingerprint": strings.Repeat("c", 129)}, status: http.StatusBadRequest},
			{name: "a time in the future", sends: map[string]any{"commit": newer, "deployed_at": "2999-01-01T00:00:00Z"}, status: http.StatusBadRequest},
			{name: "a time that is none", sends: map[string]any{"commit": newer, "deployed_at": "yesterday"}, status: http.StatusBadRequest},
			{name: "an empty commit", sends: map[string]any{"commit": ""}, status: http.StatusBadRequest},
			{name: "a commit that is null", sends: map[string]any{"commit": nil}, status: http.StatusBadRequest},
			{name: "a wrong program", sends: map[string]any{"commit": newer, "program": "No Program"}, status: http.StatusBadRequest},
			{name: "a repository that is none", sends: map[string]any{"commit": newer, "repo": "deploys"}, status: http.StatusBadRequest},
			{name: "a receipt of a caller that is no recorder", sends: map[string]any{"commit": newer, "apply_receipt": receipt}, status: http.StatusForbidden},
			{name: "a receipt with no run", sends: map[string]any{"commit": newer, "apply_receipt": map[string]any{"origin_repository_id": "5"}}, status: http.StatusBadRequest},
			{name: "an undeclared member", sends: map[string]any{"commit": newer, "zone": "eu"}, status: http.StatusCreated},
			{name: "a NUL in the url", raw: `{"repo":"side/deploys","program":"nul","commit":"` + newer + `","url":"a\u0000b"}`, status: http.StatusBadRequest},
			{name: "a commit sent twice", raw: `{"repo":"side/deploys","program":"twice","commit":"x","commit":"` + newer + `"}`, status: http.StatusCreated},
			{name: "a member in capitals", raw: `{"Repo":"side/deploys","program":"capitals","commit":"` + newer + `"}`, status: http.StatusCreated},
			{name: "a null body", raw: `null`, status: http.StatusBadRequest},
			{name: "a list for a body", raw: `[]`, status: http.StatusBadRequest},
			{name: "a broken body", raw: `{`, status: http.StatusBadRequest},
			{name: "text after the body", raw: `{"repo":"side/deploys","program":"after","commit":"` + newer + `"} x`, status: http.StatusBadRequest},
			{name: "another JSON type", raw: `{"repo":"side/deploys","program":"merge-patch","commit":"` + newer + `"}`,
				header: http.Header{"Content-Type": {"application/merge-patch+json"}}, status: http.StatusCreated},
		} {
			steps = append(steps, testserver.TourStep{
				Method: http.MethodPost, Pattern: "/deploys", Name: "side by side: " + write.name, Status: write.status,
				Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
					program := "side-" + uuid.NewString()[:8]
					whole := func(body map[string]any) map[string]any {
						sent := map[string]any{"repo": "side/writes", "program": program}
						for name, value := range body {
							sent[name] = value
						}
						return sent
					}
					if write.before != nil {
						store(t, tour, whole(write.before))
					}
					request := testserver.TourRequest{As: testserver.TourPerson("alice"), Header: write.header}
					if write.raw != "" {
						request.Body = strings.NewReader(write.raw)
					} else {
						request.Body = whole(write.sends)
					}
					return request
				},
			})
		}
		return steps
	})
}

package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// tourSpecCommit is the commit every run the fixtures make tested, which its results name.
var tourSpecCommit = strings.Repeat("ab", 20)

func init() { addTourSteps("spec-check-results", specCheckResultsTourSteps) }

// tourSpecRun is what a step needs to write one result: a project of its own, whose default
// repository is the run's, and a results token of a CI run of that repository, which is the one
// credential that writes a result.
type tourSpecRun struct {
	project string
	as      tourCaller
}

// tourSpecCheckRun is the check run id of the run the fixtures mint tokens for.
const tourSpecCheckRun = "97"

// specRun makes a project of the tour's own whose default repository is a repository of its own,
// tells the tour's GitHub to answer the reads the write makes of that repository at the run's
// commit, and answers the project with a results token of that run. Each run has a repository of
// its own because the server keeps every successful read of GitHub for the life of the process
// (specresults.Reads), so a step that needs a read to fail needs a repository no step read before.
// breaking, where it is set, is the status GitHub answers for the read it names instead.
func (tour *routeTour) specRun(t *testing.T, breaking map[string]int) tourSpecRun {
	t.Helper()
	project := tour.project(t)
	repo := "tour/spec-" + uuid.NewString()[:8]
	commit := tourSpecCommit
	workflow := ".github/workflows/ci-results.yaml"
	answerJSON := func(status int, body any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("encode GitHub's answer: %v", err)
			}
		}
	}
	// A read the step wants to fail answers 500, which is GitHub not answering: the result was
	// not judged, and /api/v2 answers that 502 GITHUB_UNREADABLE whichever read it was.
	answerOr := func(read string, handler http.HandlerFunc) http.HandlerFunc {
		if status, broken := breaking[read]; broken {
			return answerJSON(status, map[string]any{"message": "Server Error"})
		}
		return handler
	}
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/installation", answerJSON(http.StatusOK, map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read", "checks": "read"},
	}))
	tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation),
		answerJSON(http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/check-runs/"+tourSpecCheckRun, answerOr("check-run",
		answerJSON(http.StatusOK, map[string]any{"id": 97, "name": "go-checks", "head_sha": commit, "status": "in_progress"})))

	// The spec files at the commit, listed as GitHub lists a subtree and served as blobs
	// (githubapp.Client.Dir, DirFiles), and the run's workflow file under the contents read.
	entries := make([]map[string]any, 0, len(specResultsFiles))
	for _, name := range slices.Sorted(maps.Keys(specResultsFiles)) {
		content := specResultsFiles[name]
		entries = append(entries, map[string]any{
			"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(content),
		})
		tour.github.answer(http.MethodGet, "/repos/"+repo+"/git/blobs/blob-"+name, answerJSON(http.StatusOK, map[string]string{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}))
	}
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/git/trees/"+commit+":"+specresults.Dir, answerOr("files",
		answerJSON(http.StatusOK, map[string]any{"sha": "tree-" + commit, "truncated": false, "tree": entries})))
	tour.github.answer(http.MethodGet, "/repos/"+repo+"/contents/"+workflow, answerOr("workflow",
		answerJSON(http.StatusOK, map[string]any{
			"type": "file", "path": workflow, "size": len(specResultsWorkflow),
			"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(specResultsWorkflow)),
		})))

	if set := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
		map[string]any{"repo": repo}, "alice"); set.Code != http.StatusOK {
		t.Fatalf("set %s's default repository to %s: %d %s", project, repo, set.Code, set.Body.String())
	}

	caller := newBrokerCaller(t)
	token := "a-tour-results-token-" + uuid.NewString()
	answer := resultsOnlyToken(caller.jkt, project)
	answer.Session = "ci-results:" + repo + "/" + workflow
	answer.CI.Repository = repo
	answer.CI.WorkflowRef = repo + "/" + workflow + "@refs/heads/topic"
	answer.CI.SHA, answer.CI.JobWorkflowSHA = commit, commit
	answer.CI.CheckRunID = tourSpecCheckRun
	tour.brokerTokens.Says(token, answer)
	return tourSpecRun{project: project, as: tourCaller{Token: token, Broker: caller}}
}

// specCheckResultsTourSteps are the route tour's steps of the spec check results: a CI job's
// write of one result under its run's results token, the read of a commit's results, and the read
// of a commit's reads of CI-results runs, one of which each send records first.
func specCheckResultsTourSteps() []tourStep {
	projectMissing := func(as tourCaller) []tourMissing {
		return []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound, As: as}}
	}
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/spec-check-results", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				run := tour.specRun(t, nil)
				return tourRequest{
					Path: map[string]string{"key": run.project},
					Body: map[string]any{
						"commit": tourSpecCommit, "check": probeCheck, "verdict": "pass",
						"observed": "ok  \texample.com/m/p\t0.01s",
					},
					As: run.as,
				}
			},
			// A results token of another project's path is 403 PROJECT_SCOPE, never a 404, so the
			// project that does not exist is sent as a person, whom the route refuses once it has
			// read that the project is not there (gateResultsScope).
			Missing: projectMissing(tourPerson("alice")),
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-results", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				run := tour.specRun(t, nil)
				return tourRequest{
					Path:  map[string]string{"key": run.project},
					Query: url.Values{"commit": {tourSpecCommit}},
					As:    tourPerson("alice"),
				}
			},
			Missing: projectMissing(tourCaller{}),
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/spec-check-run-reads", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				read := specresults.RunRead{
					RunKey:  specresults.RunKey{Repository: "tour/spec-" + uuid.NewString()[:8], RunID: 1, Attempt: 1},
					Project: project, WorkflowPath: ".github/workflows/ci-results-push.yaml", Event: "push", HeadSHA: tourSpecCommit,
				}
				if alreadyRead, err := specresults.RefuseRead(t.Context(), tour.database.Pool, read,
					"CALLER_SHAPE_REFUSED", "ci-results-push.yaml is not the shape Dispatch takes"); err != nil || alreadyRead {
					t.Fatalf("record a refused read of %s = already read %v, %v: want it recorded", read.Repository, alreadyRead, err)
				}
				return tourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"commit": {tourSpecCommit}},
					As:    tourPerson("alice"),
				}
			},
			Missing: projectMissing(tourCaller{}),
		},
	}
}

// refusalResultsRunThatGitHubDoesNotAnswer is a tourRefusal's change that sends its step's write
// as a run of a repository of its own whose check run GitHub does not answer: the result was not
// judged, and /api/v2 answers 502 GITHUB_UNREADABLE for every read of GitHub that did not answer.
// The repository is its own because the server keeps each successful read for the life of
// the process (specresults.Reads).
func refusalResultsRunThatGitHubDoesNotAnswer(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	run := tour.specRun(t, map[string]int{"check-run": http.StatusInternalServerError})
	request.Path = maps.Clone(request.Path)
	request.Path["key"] = run.project
	request.As = run.as
	return request
}

// refusalResultsOfAPerson is a tourRefusal's change that sends its step's write as a person, whom
// the route refuses 403 RESULTS_SCOPE_REQUIRED before it reads the body: only a CI job's results
// token writes a result.
func refusalResultsOfAPerson(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.As = tourPerson("alice")
	return request
}

//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func sightTourRig(tour *routeTour) *brokerTokenRig {
	return &brokerTokenRig{handler: tour.handler, deps: tour.served.deps, database: tour.database, broker: tour.brokerTokens, served: tour.served}
}

func seedHiddenReads(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	issue := tourIssue{Key: f.hidden.issue,
		Document: f.lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, f.hidden.issue)}
	writePullRequestHeads(t, tour.database, pullRequestHead{repo: "acme/hidden", number: 17, state: "open", issue: issue.Key})
	if second := createProjectDocument(t, tour.handler, sightHidden, "notes.md", "# Notes\n\nHIDDEN's second version.\n"); second.ID != f.hidden.document {
		t.Fatalf("a second notes.md of HIDDEN is the document %s, want a second version of %s", second.ID, f.hidden.document)
	}
	createReferenceAPIComment(t, tour.handler, issue.Key,
		"dispatch://"+sightHidden+"/artifact/"+f.lookup(`select slug from artifacts where id::text = $1`, f.hidden.document))
	seenDocument := "dispatch://" + sightSeen + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, f.seen.document)
	createReferenceAPIComment(t, tour.handler, issue.Key, "dispatch://"+f.seen.issue)
	createReferenceAPIComment(t, tour.handler, issue.Key, seenDocument)
	if reviewed := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews"}), tourRequest{
		Path: map[string]string{"id": issue.Document}, Body: map[string]any{"state": "approved"}, As: tourPerson("alice"),
	}, ""); reviewed.Code != http.StatusCreated {
		t.Fatalf("review HIDDEN's spec: %d %s", reviewed.Code, reviewed.Body.String())
	}
	f.hiddenHandoff = tour.handoff(t, issue)
	tour.subscribeToIssue(t, issue.Key)
	tour.subscribeToDocument(t, f.hidden.document)
	tour.documentAsk(t, f.hidden.document)
	tour.documentComment(t, f.hidden.document)
	tour.ask(t, issue)
	tour.decision(t, issue)
	tour.writeTwoTasks(t, issue)
	tour.publishRoleHolders(t, issue, tourHolders)
	tour.publishRoleHolderSessionSet(t, issue, tourSessionHolders(issue))
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": sightHidden, "title": "A finished HIDDEN issue", "spec": "# Spec\n\nHIDDEN's finished passage.",
		"labels": []string{"HIDDEN-area"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("file HIDDEN's finished issue: %d %s", created.Code, created.Body.String())
	}
	finished := decodeBody[tourIssue](t, created)
	awaitSettled(t, tour.database, finished.Document)
	tour.writePlan(t, finished, uuid.NewString(), tourDefaultPlan())
	closeIssue(t, tour.handler, finished.Key)
	repo := tour.architectureRepo(t)
	if saved := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+sightHidden+"/architecture-sources/"+repo,
		map[string]any{"branch": "main"}, "alice"); saved.Code != http.StatusOK {
		t.Fatalf("save HIDDEN's architecture source %s: %d %s", repo, saved.Code, saved.Body.String())
	}
	seedExec(t, tour.database, "sign "+sightControl+" in", `insert into people (email) values ($1) on conflict (email) do nothing`, sightControl)
	const hiddenLabel = "private-label-for-sight"
	f.walkMarkers = append(f.walkMarkers, hiddenLabel)
	for path, body := range map[string]map[string]any{
		"/api/v1/projects/" + sightHidden + "/spec-sources/" + repo: {"branch": "main"},
		"/api/v1/projects/" + sightHidden + "/legion/daemon":        {"state_url": sightHiddenDaemon(t)},
		"/api/v1/issues/" + issue.Key:                               {"assignee": sightControl, "labels": []string{hiddenLabel}},
	} {
		method := http.MethodPut
		if strings.HasPrefix(path, "/api/v1/issues/") {
			method = http.MethodPatch
		}
		if written := dispatchRequest(t, tour.handler, method, path, body, "alice"); written.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, written.Code, written.Body.String())
		}
	}
	seedExec(t, tour.database, "name HIDDEN's controller", `insert into project_controllers
		(project_key, session, written_at, publication_revision, published_session) values ($1, $2, now(), 1, $2)`,
		sightHidden, sightHiddenSession)
	if asked := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way for HIDDEN's work?", "options": []map[string]string{{"label": "North"}, {"label": "South"}},
	}, "alice"); asked.Code != http.StatusCreated {
		t.Fatalf("ask on HIDDEN's issue: %d %s", asked.Code, asked.Body.String())
	}
	if sub := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": sightHidden, "title": "A HIDDEN sub-issue", "parent": issue.Key,
	}, "alice"); sub.Code != http.StatusCreated {
		t.Fatalf("file HIDDEN's sub-issue: %d %s", sub.Code, sub.Body.String())
	}
	seedExec(t, tour.database, "observe HIDDEN's issue", `insert into legion_observations (project, issue_key, field, value)
		values ($1, $2, 'status', '"implementing"')`, sightHidden, issue.Key)
	seedExec(t, tour.database, "record HIDDEN's spec check", `insert into spec_check_results
		(project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
		values ($1, 'legion/arch', 'k1', $2, 'digest', 'spec', 'leg', 1, 1, 1, 'pass', '{}', $3)`, sightHidden, headCommit, sightHiddenSession)
	for _, proposed := range []bool{false, true} {
		written := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/constraints",
			map[string]any{"standard": "HIDDEN's rule", "reference": "HIDDEN's notes"}, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("write HIDDEN's constraint: %d %s", written.Code, written.Body.String())
		}
		if !proposed {
			continue
		}
		address := strings.TrimPrefix(decodeBody[constraintRead](t, written).Address, "dispatch://")
		if state := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+nodePath(address, "state"),
			map[string]any{"state": graphstore.StateProposed}, "alice"); state.Code != http.StatusOK {
			t.Fatalf("propose HIDDEN's constraint: %d %s", state.Code, state.Body.String())
		}
	}
	for path, body := range map[string]string{
		"/api/v1/comments/" + f.hidden.comment: "A remark on HIDDEN, corrected.",
		"/api/v1/messages/" + f.hidden.message: "A note on HIDDEN, corrected.",
	} {
		if edited := dispatchRequest(t, tour.handler, http.MethodPatch, path, map[string]any{"body": body}, brokerTestPerson); edited.Code != http.StatusOK {
			t.Fatalf("correct %s: %d %s", path, edited.Code, edited.Body.String())
		}
	}
	for _, seed := range sightWalkSeeds {
		seed(t, tour, f)
	}
}

var sightWalkSeeds []func(t *testing.T, tour *routeTour, f *sightFixture)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenSnippet, seedHiddenMuteMark) }

func seedHiddenMuteMark(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	if replied := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/comments",
		map[string]any{"body": "The control's reply on HIDDEN.", "reply_to": f.hidden.comment}, sightControl); replied.Code != http.StatusCreated {
		t.Fatalf("reply to HIDDEN's remark as %s: %d %s", sightControl, replied.Code, replied.Body.String())
	}
}

func seedHiddenSnippet(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "name the snippet's repository as HIDDEN's default",
		`update projects set default_repo = $1 where key = $2`, sightSnippetRepository, sightHidden)
	seedExec(t, tour.database, "record GitHub's decision that the snippet's repository is PUBLIC", `
		insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
		values ($1, 4242, 'PUBLIC', 0, now())`, sightSnippetRepository)
	content := "Notes of " + sightHidden + ".\n"
	seedExec(t, tour.database, "keep the snippet's file in the shared cache", `
		insert into github_snippet_files (cache_key, repository, commit_sha, path, content, undrawable, charge)
		values ($1, $2, $3, $4, $5, false, $6)`,
		store.GitHubCacheKey(sightSnippetRepository, sightSnippetCommit, sightSnippetPath), sightSnippetRepository,
		sightSnippetCommit, sightSnippetPath, content,
		len(sightSnippetRepository)+len(sightSnippetCommit)+len(sightSnippetPath)+len(content)+store.GitHubSnippetEntryBytes)
	owner, repo, _ := strings.Cut(sightSnippetRepository, "/")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		route := http.MethodGet + " " + version + "/repositories/{owner}/{repo}/snippet"
		f.walkValues[route+" {owner}"] = owner
		f.walkValues[route+" {repo}"] = repo
	}
}

func sightHiddenDaemon(t *testing.T) string {
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	return daemon.URL
}

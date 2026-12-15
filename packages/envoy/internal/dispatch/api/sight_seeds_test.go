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

// sightHiddenDaemon is the address of a Legion daemon HIDDEN names, which samples nothing.
func sightHiddenDaemon(t *testing.T) string {
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	return daemon.URL
}

// sightTourRig is the route tour's server as the sight fixture drives it: the tour's fakes (the
// Envoy listener a subscription reads, GitHub, the secrets broker) stand behind it, so each row the
// mounted walk reads can be given rows of HIDDEN's to read (seedHiddenReads).
func sightTourRig(tour *routeTour) *brokerTokenRig {
	return &brokerTokenRig{handler: tour.handler, deps: tour.served.deps, database: tour.database, broker: tour.brokerTokens, served: tour.served}
}

// seedHiddenReads writes into HIDDEN, through the tour's own fixtures and before HIDDEN turns
// private, what each row the mounted walk reads at HIDDEN's values reads: a second version of its
// document, a reference to that document, a review of its spec, a handoff, an issue's and a
// document's subscriber, a document's ask and comment, a session's waiting ask, a decision, a plan
// and its tasks, the role holders and their sessions, a finished issue with its plan, an
// architecture source, a spec source, a Legion daemon and its observation, a controller, a check
// of the spec files, a live and a proposed constraint, and a correction of the fixture's comment
// and message. EMPTY holds none of them, so a row that reads them answers HIDDEN's values
// otherwise than EMPTY's.
func seedHiddenReads(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedHiddenSessionReads(t, tour, f)
	issue := tourIssue{Key: f.hidden.issue,
		Document: f.lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, f.hidden.issue)}
	if second := createProjectDocument(t, tour.handler, sightHidden, "notes.md", "# Notes\n\nHIDDEN's second version.\n"); second.ID != f.hidden.document {
		t.Fatalf("a second notes.md of HIDDEN is the document %s, want a second version of %s", second.ID, f.hidden.document)
	}
	createReferenceAPIComment(t, tour.handler, issue.Key,
		"dispatch://"+sightHidden+"/artifact/"+f.lookup(`select slug from artifacts where id::text = $1`, f.hidden.document))
	// Mentions from HIDDEN into SEEN, which a references read of SEEN's issue and of SEEN's
	// document follows back: a HIDDEN comment citing SEEN's issue and one citing SEEN's document.
	// (A mention from SEEN into HIDDEN is SEEN's own text, which names HIDDEN itself;
	// TestAReferencesReadOfASeenRowNamesNoHiddenRow holds those reads.)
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
	// The rest of what a project's and an issue's rows read: a spec source on the repository the
	// tour's GitHub serves, a Legion daemon, a controller session, an ask that waits on the
	// control viewer, whom the issue is assigned to, a sub-issue on the issue's map, and the search
	// coverage counts.
	// The control viewer has signed in, so HIDDEN's issue may be assigned to it; sightFixtureOn
	// names it on HIDDEN's list afterwards.
	seedExec(t, tour.database, "sign "+sightControl+" in", `insert into people (email) values ($1) on conflict (email) do nothing`, sightControl)
	for path, body := range map[string]map[string]any{
		"/api/v1/projects/" + sightHidden + "/spec-sources/" + repo: {"branch": "main"},
		"/api/v1/projects/" + sightHidden + "/legion/daemon":        {"state_url": sightHiddenDaemon(t)},
		"/api/v1/issues/" + issue.Key:                               {"assignee": sightControl},
	} {
		method := http.MethodPut
		if strings.HasPrefix(path, "/api/v1/issues/") {
			method = http.MethodPatch
		}
		if written := dispatchRequest(t, tour.handler, method, path, body, "alice"); written.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, written.Code, written.Body.String())
		}
	}
	// Only the project's own Legion daemon publishes its controller, with a broker credential the
	// tour does not mint, so the row is stored as a publication leaves it.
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
	// A daemon's observation of the issue, and a check of the spec files at headCommit, each
	// stored as the daemon and a CI job's results token leave them.
	seedExec(t, tour.database, "observe HIDDEN's issue", `insert into legion_observations (project, issue_key, field, value)
		values ($1, $2, 'status', '"implementing"')`, sightHidden, issue.Key)
	seedExec(t, tour.database, "record HIDDEN's spec check", `insert into spec_check_results
		(project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
		values ($1, 'legion/arch', 'k1', $2, 'digest', 'spec', 'leg', 1, 1, 1, 'pass', '{}', $3)`, sightHidden, headCommit, sightHiddenSession)
	// Two constraints under the issue, the second proposed.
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
	seedHiddenRefsReads(t, tour, f)
	seedHiddenOrgReads(t, tour, f)
	seedHiddenOrgChain(t, f)
	seedSeenTreeAndBoard(t, f)
	for what, statement := range map[string]string{
		"SEEN's Legion daemon":  `update legion_settings set created_by = ` + hiddenWriter + ` where project = $2`,
		"the delivery settings": `update delivery_settings set updated_by = ` + hiddenWriter + ` where $2::text is not null`,
	} {
		seedExec(t, tour.database, "make HIDDEN's session the writer of "+what, statement, f.hiddenSession, sightSeen)
	}
	fillCoverageCounts(t, tour.database)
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

// sightWalkSeeds are seeds other files add to the mounted walk's fixture, as each group of the
// route tour adds its own steps (tourGroups): each writes rows of HIDDEN's that its rows read, and
// may set a value of HIDDEN's for a route's wildcard or a query key (walkValues) and markers an
// answer can name (walkMarkers). seedHiddenReads runs them last, before HIDDEN turns private.
var sightWalkSeeds []func(t *testing.T, tour *routeTour, f *sightFixture)

// sightSnippetRepository is the repository HIDDEN names as its default (seedHiddenSnippet), and
// sightSnippetCommit and sightSnippetPath the commit and the file of it the walk reads.
const (
	sightSnippetRepository = "example-org/hidden-snippets"
	sightSnippetCommit     = "0123456789abcdef0123456789abcdef01234567"
	sightSnippetPath       = "notes.md"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenSnippet) }

// seedHiddenSnippet makes the snippet read (GET /api/v1|v2/repositories/{owner}/{repo}/snippet)
// answer lines at HIDDEN's values, and only to a viewer that sees HIDDEN: HIDDEN names
// sightSnippetRepository as its default repository, which the read holds a repository to
// (projectsNameRepositoryQuery), GitHub's decision that the repository is PUBLIC stands as current,
// and the file the walk asks for is kept in the shared cache, so the read asks GitHub nothing. The
// file's one line names HIDDEN, so an answer of it to a viewer that does not see HIDDEN is a leak
// the walk reports, and the control's answer of it is what the walk reads as the row reading
// HIDDEN: at another project's values the path names a repository no project names, which answers
// no snippet. The query the walk sends at every project's values is rowQueries'.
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

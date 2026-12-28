package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func sightHiddenDaemon(t *testing.T) string {
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	return daemon.URL
}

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
	seedExec(t, tour.database, "place the role holders in HIDDEN", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		select distinct session, $1, true, array[$1::text] from issue_role_session_holders where issue_key = $2
		on conflict (id) do nothing`, sightHidden, issue.Key)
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

const (
	sightSnippetRepository = "example-org/hidden-snippets"
	sightSnippetCommit     = "0123456789abcdef0123456789abcdef01234567"
	sightSnippetPath       = "notes.md"
)

func init() {
	sightWalkSeeds = append(sightWalkSeeds, seedHiddenSnippet, seedHiddenSession, seedControlMarks, seedHiddenMergeBatches, seedCountedCIPass)
}

// seedCountedCIPass stores an ended pass, whose counts take in every project: sightControl reads them and sightOutsider
// does not.
func seedCountedCIPass(t *testing.T, tour *routeTour, _ *sightFixture) {
	t.Helper()
	endedCIPass(t, tour.database, uuid.NewString(), time.Minute, "complete")
}

// seedHiddenMergeBatches stores a merge batch and a read of the merge queue, each with a hidden pull request of its own.
// No row policy holds the two tables, since one row lists many pull requests: a route has to leave out the rows that its
// reader may not see, and this walk notices one that does not. Each number is long enough that no id, time or count of
// another answer holds it.
func seedHiddenMergeBatches(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	read, err := url.Parse(readRowDrives["GET /api/v2/merge-bot/groups"].target)
	if err != nil {
		t.Fatal(err)
	}
	repo := read.Query().Get("repo")
	day, err := time.Parse(time.DateOnly, read.Query().Get("day"))
	if err != nil {
		t.Fatal(err)
	}
	const batched, queued = 790017001, 790017002
	headOf := func(number int) string { return fmt.Sprintf("%040x", number) }
	for _, pull := range []struct {
		number        int
		title, branch string
	}{
		{batched, "The batch nobody outside may see", "unannounced/batch"},
		{queued, "The queue nobody outside may see", "unannounced/queue"},
	} {
		seedRelationshipHead(t, tour.database, repo, pull.number, headOf(pull.number), f.hiddenChild)
		seedExec(t, tour.database, "the title and branch of a hidden pull request in a batch",
			`update pull_request_heads set title = $3, head_ref = $4 where repo = $1 and number = $2`, repo, pull.number, pull.title, pull.branch)
		number := strconv.Itoa(pull.number)
		f.walkMarkers = append(f.walkMarkers, number, headOf(pull.number), pull.title, pull.branch)
		f.walkReads = append(f.walkReads, number)
	}
	if err := tour.database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	at := day.Add(2 * time.Hour)
	members := []mergebot.Member{{Number: batched, Head: headOf(batched),
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: f.hiddenChild, Project: sightHidden}}}
	group := mergebot.Group{
		Repo: repo, ID: uuid.Must(uuid.NewV7()), PassAt: at, Judgement: storetest.Judgement(t, tour.database.Pool, at),
		BaseSHA: "base", Members: members, Size: len(members), Mode: mergebot.ModePrint,
	}
	if recorded, err := mergebotstore.New(tour.database.Pool).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record the hidden batch: %t %v", recorded, err)
	}
	seedExec(t, tour.database, "a read of the merge queue that holds a hidden pull request", `
		insert into merge_bot_queue_reads (repo, read_at, groups)
		values ($1, $2, jsonb_build_array(jsonb_build_object('group_sha', 'queued', 'entries',
			jsonb_build_array(jsonb_build_object('number', $3::integer, 'head', $4::text, 'position', 1)))))`,
		repo, at, queued, headOf(queued))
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

func nameHiddenNearCopy(t *testing.T, f *sightFixture) {
	t.Helper()
	nearCopy := f.lookup(`select id::text from near_copy_checks where project_key = $1 order by created_at, id limit 1`, sightHidden)
	if nearCopy == "x" {
		t.Fatal("HIDDEN holds no near-copy check of the issues filed in it")
	}
	f.walkMarkers = append(f.walkMarkers, nearCopy)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		f.walkValues["GET "+version+"/near-copy-checks/{id} {id}"] = nearCopy
	}
}

func seedHiddenSession(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	tour.listener.mu.Lock()
	tour.listener.sessions = append(tour.listener.sessions,
		map[string]any{"session_id": f.hiddenSession, "title": "HIDDEN's session", "last_seen": 1800000000000})
	tour.listener.mu.Unlock()
	expireStoredRoster(t, tour.served)
	pods, faked := tour.served.deps.PodView.(*fakePodReader)
	if !faked {
		t.Fatalf("the tour reads pods through %T, want its fake", tour.served.deps.PodView)
	}
	pods.bindings = map[string]podview.Binding{f.hiddenSession: {Pod: "pod-of-hidden"}}
	uploaded := multipartRequest(t, tour.handler, "/api/v1/agents/"+f.hiddenSession+"/artifacts",
		map[string]string{"name": "HIDDEN.txt"}, "HIDDEN.txt", "text/plain", []byte("HIDDEN's session's notes."), sightControl)
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload HIDDEN's session's notes: %d %s", uploaded.Code, uploaded.Body.String())
	}
	slug := decodeBody[artifactUploadResponse](t, uploaded).Artifact.Slug
	for _, pattern := range []string{"/api/v1/agents/{session_id}/artifacts/{slug}", "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}"} {
		f.walkValues["GET "+pattern+" {slug}"] = slug
	}
	seedExec(t, tour.database, "write "+sightControl+"'s message to HIDDEN's session", `insert into messages (author, body, target)
		values (jsonb_build_object('kind', 'user', 'id', $1::text), 'A word to HIDDEN''s session.', 'session:' || $2::text)`,
		sightControl, f.hiddenSession)
}

func seedControlMarks(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	write := func(method, path string, body map[string]any, login string) {
		t.Helper()
		if written := dispatchRequest(t, tour.handler, method, path, body, login); written.Code != http.StatusOK {
			t.Fatalf("%s %s as %s: %d %s", method, path, login, written.Code, written.Body.String())
		}
	}
	write(http.MethodPut, "/api/v1/me/issues/"+f.hidden.issue+"/state", map[string]any{"pinned": true}, sightControl)
	write(http.MethodPut, "/api/v1/me/agents/"+f.hiddenSession+"/state", map[string]any{"pinned": true}, sightControl)
	write(http.MethodPut, "/api/v1/me/documents/"+f.hidden.document+"/read", map[string]any{"version": 1}, sightControl)
	const mark = "GET /api/v2/me/marks/{kind}/{id}"
	f.walkValues[mark+" {kind}"], f.walkValues[mark+" {id}"] = "issue", f.hidden.issue

	spec := f.lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, f.hidden.issue)
	if reviewed := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews"}), tourRequest{
		Path: map[string]string{"id": spec}, Body: map[string]any{"state": "approved"}, As: tourPerson(sightControl),
	}, ""); reviewed.Code != http.StatusCreated {
		t.Fatalf("review HIDDEN's spec as %s: %d %s", sightControl, reviewed.Code, reviewed.Body.String())
	}

	asked := createProjectDocument(t, tour.handler, sightHidden, "questions.md", "# Questions\n\n"+questionBlockText("hidden-question", "Which way for HIDDEN?"))
	awaitSettled(t, tour.database, asked.ID)
	question := f.lookup(`select id::text from asks where block_artifact_id::text = $1`, asked.ID)
	write(http.MethodPost, "/api/v1/asks/"+question+"/answer", map[string]any{"text": "The way HIDDEN went before."}, sightControl)
	f.walkValues["GET /api/v1/references/questions ?"] = url.Values{"kind": {"artifact"}, "id": {asked.ID}}.Encode()

	agreed := tour.ask(t, tourIssue{Key: f.hidden.issue})
	write(http.MethodPost, "/api/v1/asks/"+agreed+"/answer", map[string]any{"text": "Alice's answer on HIDDEN."}, "alice")
	answer := f.lookup(`select id::text from events where type = 'ask.answered' and payload->>'id' = $1`, agreed)
	write(http.MethodPut, "/api/v1/asks/"+agreed+"/agreement", map[string]any{"answer_event_id": json.RawMessage(answer), "agreed": true}, sightControl)
}

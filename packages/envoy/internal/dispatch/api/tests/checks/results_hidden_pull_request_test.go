//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	linkingOwnRepo    = "acme/widgets"
	linkingOpenRepo   = "acme/tools"
	linkingClosedRepo = "acme/closed"
	unpushedCommit    = "9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a"
)

var deployVersions = []string{"v1", "v2"}

type linkingRig struct {
	testserver.AccessFixture
	github  *apitest.LinkedGitHub
	broker  *ciphertokentest.StubBroker
	visible string
	hidden  string
}

func newLinkingRig(t *testing.T) linkingRig {
	t.Helper()
	github, broker := &apitest.LinkedGitHub{Held: map[string][]string{}, Pulls: map[string]string{}}, ciphertokentest.NewStubBroker(t)
	handler, database, deps := testserver.LinkedRepositoriesGitHubWith(t, github, testserver.TestServerOptions{
		DeployRecorderRows: testserver.MustDeployRecorderRows(t, apitest.DeploysTokenService+"="+apitest.DeploysTokenSession+"="+linkingOpenRepo+"=recorded"),
		BrokerTokens:       apitest.StubBrokerTokens(t, broker),
	})
	rig := linkingRig{AccessFixture: testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}, github: github, broker: broker}
	for email, kind := range map[string]string{apitest.AccessOwner: "full", apitest.AccessFull: "full", apitest.AccessRestricted: "restricted"} {
		testserver.SeedMember(t, database, deps, email, kind, "")
	}
	rig.visible, rig.hidden = rig.Project(t, "LINKOPEN"), rig.Project(t, "LINKHIDE")
	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "LINKOPEN")
	apitest.SeedExec(t, database, "the visible project's repository", `update projects set default_repo = $1 where key = 'LINKOPEN'`, linkingOwnRepo)
	apitest.SeedExec(t, database, "the repository of a visible issue", `update issues set repo = $1 where key = $2`, linkingOpenRepo, rig.visible)
	return rig
}

func (rig linkingRig) linking(t *testing.T, title string, urls ...string) string {
	t.Helper()
	issue := apitest.CreatedIssue(t, "file the issue "+title, rig.Send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LINKOPEN", "title": title, "force": true}, apitest.AccessOwner)).Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	for _, url := range urls {
		rig.link(t, issue, url)
	}
	return issue
}

func (rig linkingRig) link(t *testing.T, issue, url string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "link "+issue, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
}

func pullURL(repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
}

func hiddenLink(repo string, number int) string { return pullURL(repo, number) + "/files" }

func headOf(number int) string { return fmt.Sprintf("%040d", number) }

func (rig linkingRig) storeHead(t *testing.T, repo string, number int, attributed string) {
	t.Helper()
	source := "none"
	if attributed != "" {
		source = "branch"
	}
	apitest.SeedExec(t, rig.Database, "store a pull request's head", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at)
		values ($1, $2, $3, $4, 'main', 'open', nullif($5, ''), $6, 'Work', $7, now(), now())`,
		repo, number, headOf(number), fmt.Sprintf("work-%d", number), attributed, source, pullURL(repo, number))
	rig.github.Held[repo] = append(rig.github.Held[repo], headOf(number))
}

func (rig linkingRig) storeRead(t *testing.T, repo string, number int, attributed string, named ...string) {
	t.Helper()
	rig.storeHead(t, repo, number, attributed)
	apitest.StorePullRequestWords(t, rig.Database, repo, number, attributed, named...)
}

func (rig linkingRig) record(t *testing.T, version, issue, commit, login string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/" + version + "/issues/" + issue + "/results"
	if dryRun {
		target += "/dry-run"
	}
	return rig.Send(t, http.MethodPost, target, apitest.ResultBody("k1", "pass", commit, map[string]any{"role": ""}), login)
}

func wantUnknown(t *testing.T, what string, answer *httptest.ResponseRecorder, commit, ending string, repos ...string) {
	t.Helper()
	want := fmt.Sprintf("%s no commit %s: record the result once the commit is pushed, or link the issue to an open or merged pull request of the repository that holds it%s",
		api.RepositoriesHoldForTest(repos), commit, ending)
	if code, text := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" || text != want {
		t.Errorf("%s: %d %s, want 400 RESULT_COMMIT_UNKNOWN %q", what, answer.Code, answer.Body, want)
	}
}

func linkedWithoutTheApp(repo string, number int) string {
	return fmt.Sprintf("; Dispatch could not read the linked pull request %s#%d (%s): grant Dispatch's GitHub App %s, or link a readable pull request",
		repo, number, model.ReasonRepositoryUnreadable, repo)
}

func (rig linkingRig) askedSince(first int, part string) int {
	asked := 0
	for _, request := range rig.github.Requests()[first:] {
		if strings.Contains(request+"/", part) {
			asked++
		}
	}
	return asked
}

func TestARecordedResultTellsNothingOfAHiddenPullRequest(t *testing.T) {
	t.Parallel()
	rig := newLinkingRig(t)
	apitest.SeedExec(t, rig.Database, "the hidden project's repository", `update projects set default_repo = $1 where key = 'LINKHIDE'`, linkingClosedRepo)

	type linkedCase struct {
		name, repo string
		number     int
		issue      string
	}
	cases := []linkedCase{
		{name: "(a) that a hidden issue links", repo: linkingOpenRepo, number: 11},
		{name: "(a) that names a hidden issue", repo: linkingOpenRepo, number: 12},
		{name: "(b) whose words nobody has read", repo: linkingOpenRepo, number: 13},
		{name: "(b) that Dispatch has never stored", repo: linkingOpenRepo, number: 14},
		{name: "(c) that only the caller's own link names, in a repository that the hidden project alone opens", repo: linkingClosedRepo, number: 15},
		{name: "(d) of the caller's issue that also names a hidden one", repo: linkingOpenRepo, number: 16},
	}
	for index := range cases {
		linked := &cases[index]
		linked.issue = rig.linking(t, "Links a pull request "+linked.name, pullURL(linked.repo, linked.number))
		switch linked.number {
		case 11:
			rig.storeRead(t, linked.repo, linked.number, "")
			rig.link(t, rig.hidden, hiddenLink(linked.repo, linked.number))
		case 12:
			rig.storeRead(t, linked.repo, linked.number, "", rig.hidden)
		case 13:
			rig.storeHead(t, linked.repo, linked.number, "")
		case 15:
			rig.storeRead(t, linked.repo, linked.number, "")
		case 16:
			rig.storeRead(t, linked.repo, linked.number, linked.issue, rig.hidden)
		}
	}
	const readable, ownHidden, closedCommit = 31, 41, "8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a"
	beside := rig.linking(t, "Links a pull request that everybody may read", pullURL(linkingOpenRepo, readable))
	rig.storeRead(t, linkingOpenRepo, readable, beside)
	rig.storeRead(t, linkingOwnRepo, ownHidden, "", rig.hidden)
	rig.github.Held[linkingClosedRepo] = append(rig.github.Held[linkingClosedRepo], closedCommit)
	eleven := make([]string, api.LinkedPullRequestReadsForTest+1)
	for index := range eleven {
		eleven[index] = pullURL(linkingOpenRepo, 101+index)
		rig.link(t, rig.hidden, hiddenLink(linkingOpenRepo, 101+index))
	}
	many := rig.linking(t, "Links more pull requests than one record reads", eleven...)
	rig.SettleClaims(t)

	today := func(t *testing.T, login string) {
		t.Helper()
		for _, linked := range cases {
			for state, repos := range map[string][]string{
				"open": {linkingOwnRepo, linked.repo}, "merged": {linkingOwnRepo, linked.repo}, "closed": {linkingOwnRepo}, "missing": {linkingOwnRepo},
			} {
				rig.github.Pulls[fmt.Sprintf("%s#%d", linked.repo, linked.number)] = state
				for _, version := range deployVersions {
					wantUnknown(t, fmt.Sprintf("%s: %s links the %s pull request %s", version, login, state, linked.name),
						rig.record(t, version, linked.issue, unpushedCommit, login, false), unpushedCommit, "", repos...)
				}
			}
		}
	}
	t.Run("everybody while every project is public", func(t *testing.T) { today(t, apitest.AccessFull) })
	rig.MakePrivate(t, "LINKHIDE")
	rig.SettleClaims(t)
	t.Run("a member of the hidden project", func(t *testing.T) { today(t, apitest.AccessOwner) })

	unseen := func(linked linkedCase) (ending, part string) {
		if linked.repo == linkingClosedRepo {
			return linkedWithoutTheApp(linked.repo, linked.number), "/repos/" + linked.repo + "/"
		}
		return "", fmt.Sprintf("/repos/%s/pulls/%d/", linked.repo, linked.number)
	}
	for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
		for _, linked := range cases {
			t.Run(login+" links a pull request "+linked.name, func(t *testing.T) {
				ending, part := unseen(linked)
				first := len(rig.github.Requests())
				for _, state := range []string{"open", "merged", "closed", "missing"} {
					rig.github.Pulls[fmt.Sprintf("%s#%d", linked.repo, linked.number)] = state
					for _, version := range deployVersions {
						wantUnknown(t, version+": the pull request is "+state, rig.record(t, version, linked.issue, unpushedCommit, login, false),
							unpushedCommit, ending, linkingOwnRepo)
					}
				}
				if asked := rig.askedSince(first, part); asked != 0 {
					t.Errorf("GitHub was asked %d times for %s, want never", asked, part)
				}
			})
		}
	}

	rig.github.Pulls[fmt.Sprintf("%s#%d", linkingOpenRepo, readable)] = "open"
	rig.github.Pulls[fmt.Sprintf("%s#%d", linkingClosedRepo, 15)] = "open"
	type commitCase struct {
		name, issue, commit, holder string
		ending                      string
		repos                       []string
	}
	commits := []commitCase{
		{name: "the head of a hidden pull request in the issue's own repository", issue: beside, commit: headOf(ownHidden), holder: linkingOwnRepo,
			repos: []string{linkingOwnRepo, linkingOpenRepo}},
		{name: "a commit of the closed repository", issue: cases[4].issue, commit: closedCommit, holder: linkingClosedRepo,
			ending: linkedWithoutTheApp(linkingClosedRepo, 15), repos: []string{linkingOwnRepo}},
	}
	for _, number := range []int{11, 12, 13, 16} {
		commits = append(commits, commitCase{name: fmt.Sprintf("the head of %s#%d", linkingOpenRepo, number), issue: beside,
			commit: headOf(number), holder: linkingOpenRepo, repos: []string{linkingOwnRepo, linkingOpenRepo}})
	}
	for _, recorded := range commits {
		t.Run("a result at "+recorded.name, func(t *testing.T) {
			for _, version := range deployVersions {
				apitest.RequireTaken(t, version+": the hidden project's member previews it",
					rig.record(t, version, recorded.issue, recorded.commit, apitest.AccessOwner, true), http.StatusOK)
				first := len(rig.github.Requests())
				for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
					wantUnknown(t, version+": "+login+" records it", rig.record(t, version, recorded.issue, recorded.commit, login, false),
						recorded.commit, recorded.ending, recorded.repos...)
				}
				if asked := rig.askedSince(first, "/repos/"+recorded.holder+"/commits/"+recorded.commit+"/"); asked != 0 {
					t.Errorf("%s: GitHub was asked %d times whether %s holds the commit, want never", version, asked, recorded.holder)
				}
			}
		})
	}
	t.Run("a result at the head of a pull request that everybody may read", func(t *testing.T) {
		for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
			apitest.RequireTaken(t, login+" previews it", rig.record(t, "v2", beside, headOf(readable), login, true), http.StatusOK)
		}
	})

	t.Run("more links than one record reads", func(t *testing.T) {
		ending := fmt.Sprintf("; 1 linked pull request was left unread, past the %d one record reads", api.LinkedPullRequestReadsForTest)
		for _, login := range []string{apitest.AccessOwner, apitest.AccessFull, apitest.AccessRestricted} {
			wantUnknown(t, login, rig.record(t, "v2", many, unpushedCommit, login, false), unpushedCommit, ending, linkingOwnRepo)
		}
	})

	t.Run("a deploy", func(t *testing.T) {
		for _, number := range []int{11, 12, 13, 16} {
			body := map[string]any{"repo": linkingOpenRepo, "program": fmt.Sprintf("program-%d", number), "commit": headOf(number)}
			first := len(rig.github.Requests())
			for _, version := range deployVersions {
				refused := rig.Send(t, http.MethodPost, "/api/"+version+"/deploys", body, apitest.AccessFull)
				if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "DEPLOY_COMMIT_UNKNOWN" || text != "the repository holds no such commit" {
					t.Errorf("%s: the outsider's deploy of the head of #%d: %d %s, want 400 DEPLOY_COMMIT_UNKNOWN", version, number, refused.Code, refused.Body)
				}
				apitest.WantStatus(t, version+": a limited member's deploy", rig.Send(t, http.MethodPost, "/api/"+version+"/deploys", body, apitest.AccessRestricted), http.StatusForbidden)
			}
			if asked := rig.askedSince(first, headOf(number)); asked != 0 {
				t.Errorf("GitHub was asked %d times for the head of #%d, want never", asked, number)
			}
			apitest.WantStatus(t, "the member's deploy of a hidden head", rig.Send(t, http.MethodPost, "/api/v2/deploys", body, apitest.AccessOwner), http.StatusCreated)
		}
		apitest.WantStatus(t, "the outsider's deploy of a readable head", rig.Send(t, http.MethodPost, "/api/v2/deploys",
			map[string]any{"repo": linkingOpenRepo, "program": "readable", "commit": headOf(readable)}, apitest.AccessFull), http.StatusCreated)
		first := len(rig.github.Requests())
		apitest.WantStatus(t, "the outsider's deploy in the closed repository, taken as in one without the App", rig.Send(t, http.MethodPost, "/api/v2/deploys",
			map[string]any{"repo": linkingClosedRepo, "program": "closed", "commit": headOf(15)}, apitest.AccessFull), http.StatusCreated)
		if asked := rig.askedSince(first, "/repos/"+linkingClosedRepo+"/"); asked != 0 {
			t.Errorf("GitHub was asked %d times for the closed repository, want never", asked)
		}
	})
	t.Run("a deploy of the configured recorder", func(t *testing.T) {
		const token = "recorder-token"
		caller := testserver.NewBrokerCaller(t)
		rig.broker.Says(token, apitest.DeploysOnlyToken(caller.Jkt))
		for index, version := range deployVersions {
			commit, first, answer := headOf(11+index), len(rig.github.Requests()), httptest.NewRecorder()
			rig.Handler.ServeHTTP(answer, caller.Presenting(t, http.MethodPost, "/api/"+version+"/deploys", token,
				map[string]any{"repo": linkingOpenRepo, "program": "recorded", "commit": commit}))
			apitest.WantStatus(t, version+": the recorder's deploy of a hidden head", answer, http.StatusCreated)
			var stored bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from deploys where repo = $1 and program = 'recorded' and commit_sha = $2)`,
				linkingOpenRepo, commit).Scan(&stored); err != nil || !stored {
				t.Errorf("%s: the recorder's deploy is stored: %t (%v), want it stored", version, stored, err)
			}
			if asked := rig.askedSince(first, "/repos/"+linkingOpenRepo+"/commits/"+commit+"/"); asked != 1 {
				t.Errorf("%s: GitHub was asked %d times for the recorder's commit, want once", version, asked)
			}
		}
	})

	t.Run("where GitHub cannot be read", func(t *testing.T) {
		linked, first := cases[0], len(rig.github.Requests())
		rig.github.Refusing = []string{linkingOpenRepo}
		for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
			wantUnknown(t, login+" links a hidden pull request where the App has no access", rig.record(t, "v2", linked.issue, unpushedCommit, login, false),
				unpushedCommit, linkedWithoutTheApp(linked.repo, linked.number), linkingOwnRepo)
		}
		rig.github.Refusing, rig.github.Erroring = nil, []string{linkingOpenRepo}
		for _, login := range []string{apitest.AccessOwner, apitest.AccessFull} {
			failed := rig.record(t, "v2", linked.issue, unpushedCommit, login, false)
			if _, text := testserver.RefusalOf(t, failed); failed.Code != http.StatusBadGateway || !strings.Contains(text, fmt.Sprintf("PR #%d:", linked.number)) {
				t.Errorf("%s links a hidden pull request while GitHub fails: %d %s, want 502 with the number that the issue links", login, failed.Code, failed.Body)
			}
		}
		rig.github.Erroring, rig.github.Failing = nil, []string{linkingOwnRepo}
		for _, commit := range []string{unpushedCommit, headOf(ownHidden)} {
			apitest.RequireTaken(t, "preview a commit that GitHub cannot be asked for", rig.record(t, "v2", beside, commit, apitest.AccessFull, true), http.StatusOK)
		}
		rig.github.Failing = nil
		if asked := rig.askedSince(first, fmt.Sprintf("/repos/%s/commits/%s/", linkingOwnRepo, headOf(ownHidden))); asked != 0 {
			t.Errorf("GitHub was asked %d times for the head of a hidden pull request, want never", asked)
		}
	})
}

// The caller's own link names the old name, and only the stored rename says that the hidden project uses the repository.
func TestARecordedResultReadsARepositoryClosedByAStoredRenameAsOneWithoutTheApp(t *testing.T) {
	t.Parallel()
	const oldName, newName, number = "acme/renamed", "acme/gadgets", 7
	rig := newLinkingRig(t)
	apitest.SeedExec(t, rig.Database, "the hidden project's repository", `update projects set default_repo = $1 where key = 'LINKHIDE'`, newName)
	issue := rig.linking(t, "Links a pull request by the old name", pullURL(oldName, number))
	apitest.SeedExec(t, rig.Database, "store the rename", `insert into github_repository_observations
		(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
		values ('github_delivery', 'renamed', 9, $1, $2, 'renamed', now(), now())`, newName, oldName)
	rig.MakePrivate(t, "LINKHIDE")
	rig.SettleClaims(t)

	first := len(rig.github.Requests())
	for _, state := range []string{"open", "merged", "closed", "missing"} {
		rig.github.Pulls[fmt.Sprintf("%s#%d", oldName, number)] = state
		for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
			wantUnknown(t, login+": the pull request is "+state, rig.record(t, "v2", issue, unpushedCommit, login, false),
				unpushedCommit, linkedWithoutTheApp(oldName, number), linkingOwnRepo)
		}
	}
	if asked := rig.askedSince(first, "/repos/"+oldName+"/"); asked != 0 {
		t.Errorf("GitHub was asked %d times for the closed repository, want never", asked)
	}
	rig.github.Pulls[fmt.Sprintf("%s#%d", oldName, number)] = "open"
	wantUnknown(t, "a member of the hidden project", rig.record(t, "v2", issue, unpushedCommit, apitest.AccessOwner, false), unpushedCommit, "", linkingOwnRepo, oldName)
}

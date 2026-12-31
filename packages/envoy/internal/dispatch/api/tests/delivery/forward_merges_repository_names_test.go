//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type repositoriesGitHub struct {
	renamed map[string]string
	mu      sync.Mutex
	names   []string
}

func (g *repositoriesGitHub) idOf(name string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	for index, known := range g.names {
		if known == name {
			return index + 1
		}
	}
	g.names = append(g.names, name)
	return len(g.names)
}

func (g *repositoriesGitHub) nameOf(id int) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.names[id-1]
}

func (g *repositoriesGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/app/installations/77/access_tokens" {
		var asked struct {
			RepositoryIDs []int `json:"repository_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		answer := map[string]any{"token": "ghs_read", "expires_at": time.Now().Add(apitest.PastTheRun).UTC().Format(time.RFC3339),
			"permissions": map[string]string{"contents": "read", "metadata": "read"}}
		if len(asked.RepositoryIDs) == 1 {
			answer["repository_selection"] = "selected"
			answer["repositories"] = []any{map[string]any{"id": asked.RepositoryIDs[0], "full_name": g.nameOf(asked.RepositoryIDs[0])}}
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(answer)
		return
	}
	var id int
	var rest string
	if byID, found := strings.CutPrefix(r.URL.Path, "/repositories/"); found {
		_, _ = fmt.Sscanf(byID, "%d", &id)
		_, rest, _ = strings.Cut(byID, "/")
	} else {
		pieces := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/repos/"), "/", 3)
		name := strings.Join(pieces[:2], "/")
		if len(pieces) == 3 {
			rest = pieces[2]
		}
		if now, moved := g.renamed[name]; moved {
			http.Redirect(w, r, githubtest.URL(r, strings.TrimSuffix(fmt.Sprintf("/repositories/%d/%s", g.idOf(now), rest), "/")), http.StatusMovedPermanently)
			return
		}
		id = g.idOf(name)
	}
	switch rest {
	case "installation":
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","metadata":"read"}}`)
	case "":
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, id, g.nameOf(id))
	case "git/ref/heads/main":
		fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, hiddenForwardBase)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

type repositoriesRig struct {
	*namedRepositoryRig
	handler, absent http.Handler
}

func newRepositoriesRig(t *testing.T, renamed map[string]string) repositoriesRig {
	t.Helper()
	rig := repositoriesRig{namedRepositoryRig: newNamedRepositoryRig(t)}
	installed, absent := rig.serving, rig.serving
	installed.GithubAPIBase = githubtest.Server(t, githubtest.Spec{
		Record: func(*http.Request) { rig.githubAsked.Add(1) },
		Handle: (&repositoriesGitHub{renamed: renamed}).serve,
	})
	absent.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}})
	rig.handler, _, _ = testserver.NewTestServer(t, installed)
	rig.absent, _, _ = testserver.NewTestServer(t, absent)
	return rig
}

func (rig repositoriesRig) readOf(t *testing.T, handler http.Handler, repository, login string) *httptest.ResponseRecorder {
	t.Helper()
	owner, name, _ := strings.Cut(repository, "/")
	return apitest.DispatchRequest(t, handler, http.MethodGet, forwardMergePath(owner, name, "main", hiddenForwardFrom, hiddenForwardTo), nil, login)
}

// Each link is the only one of its repository, and its project is hidden from carol. alice, who owns the project, is
// answered through that same link, so a link that is counted for nobody fails here too.
func TestForwardMergeHidesARepositoryByEachKindOfHiddenLink(t *testing.T) {
	t.Parallel()
	const actor = `'{"kind":"user","id":"alice"}'`
	head := func(repository, issue, readVia string) string {
		return `insert into pull_request_heads (repo, number, head_sha, state, issue_key, read_via)
			values (` + repository + `, 5, repeat('c', 40), 'open', ` + issue + `, ` + readVia + `);`
	}
	staging := func(verdict string) string {
		return `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict, ended_at)
			values ('REPOSITORY', gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":9,"head":"head-9","rank":{"issue_key":"PROJECT-1"}}]', '[]', '` + verdict + `', now())`
	}
	lending := func(lower, lender string) string {
		return `insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
			values ('REPOSITORY', 1, '` + lower + `', 2, '` + lender + `', 3, 'main', now())`
	}
	linked := func(address string) string {
		return `insert into issue_external_links (issue_key, url, kind) values ('PROJECT-1', 'https://github.com/REPOSITORY` + address + `', 'url')`
	}
	rig := newRepositoriesRig(t, nil)
	apitest.SeedExec(t, rig.database, "a second private project, for the other end of a lending", `
		insert into projects (key, name, default_assignee, owner, visibility) values ('APART', 'Apart', 'alice', 'alice', 'private');
		insert into issues (key, project_key, number, title, status, created_by, rank) values ('APART-1', 'APART', 1, 'An issue', 'todo', `+actor+`, 'U1')`)

	for index, link := range []struct{ kind, insert string }{
		{"a project's default", `update projects set default_repo = 'REPOSITORY' where key = 'PROJECT'`},
		{"an architecture source", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ('PROJECT', 'REPOSITORY', 'main', 1, ` + actor + `)`},
		{"a spec source", `insert into spec_sources (project_key, repo, branch, created_by) values ('PROJECT', 'REPOSITORY', 'main', ` + actor + `)`},
		{"an issue's repository", `update issues set repo = 'REPOSITORY' where key = 'PROJECT-1'`},
		{"an attributed pull request", head(`'REPOSITORY'`, `'PROJECT-1'`, `null`)},
		{"the fork that a pull request was read through", head(`'upstream/PROJECT'`, `'PROJECT-1'`, `'REPOSITORY'`)},
		{"a merged pull request with no stored head", `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key)
			values ('REPOSITORY', 6, 'Merged', 'https://example.test/pull/6', 'alice', now(), 'PROJECT-1')`},
		{"an unfinished close", head(`'REPOSITORY'`, `null`, `null`) + `
			insert into pull_request_closes (repo, number, issue_key, rule, status, idle_since, entered_at)
			values ('REPOSITORY', 5, 'PROJECT-1', 'idle', 'todo', now(), now())`},
		{"the commit of a check's result", `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('PROJECT-1', 'PROJECT', 'checks', 'checks', 'doc', ` + actor + `);
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, commit_repo)
			select 'PROJECT-1', 'PROJECT-1', id, 'c1', 1, repeat('0', 64), 'tester', repeat('a', 40), 'pass', ` + actor + `, 'REPOSITORY'
			from artifacts where issue_key = 'PROJECT-1' and slug = 'checks'`},
		{"the lower layer of a lending", lending("PROJECT-1", "APART-1")},
		{"the lender of a lending", lending("APART-1", "PROJECT-1")},
		{"a departure that waits to be told", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
			values ('REPOSITORY', gen_random_uuid(), 9, 'head-9', 'PROJECT-1', 'own_failure', 1, '//pkg:test')`},
		{"an untold member of a batch with no verdict", staging("unknown")},
		{"an untold member of a stalled batch", staging("stalled")},
		{"a linked pull request", linked("/pull/8")},
		{"a linked GitHub issue", linked("/issues/8")},
		{"a link to the home page", linked("")},
		{"a link to a commit", linked("/commit/" + hiddenForwardFrom)},
		{"a link to a branch", linked("/tree/main")},
	} {
		t.Run(link.kind, func(t *testing.T) {
			project, repository := fmt.Sprintf("HIDE%c", 'A'+index), fmt.Sprintf("acme/link-%d", index)
			filled := strings.NewReplacer("PROJECT", project, "REPOSITORY", repository)
			apitest.SeedExec(t, rig.database, "a private project with one issue", filled.Replace(`
				insert into projects (key, name, default_assignee, owner, visibility) values ('PROJECT', 'Hidden', 'alice', 'alice', 'private');
				insert into issues (key, project_key, number, title, status, created_by, rank) values ('PROJECT-1', 'PROJECT', 1, 'An issue', 'todo', `+actor+`, 'U1')`))
			apitest.SeedExec(t, rig.database, link.kind, filled.Replace(link.insert))
			wantHidden := func(when string) {
				t.Helper()
				github, worker := rig.githubAsked.Load(), rig.workerAsked.Load()
				got := rig.readOf(t, rig.handler, repository, "carol")
				if asked, sent := rig.githubAsked.Load()-github, rig.workerAsked.Load()-worker; asked != 0 || sent != 0 {
					t.Errorf("%s: GitHub was asked %d times and the conflict worker %d, want neither", when, asked, sent)
				}
				wantSameForwardMerge(t, when+": carol's read", got, "a repository without the App", rig.readOf(t, rig.absent, repository, "alice"))
			}
			wantHidden("before any reader's read")
			rig.wantRead(t, "the owner's read", rig.readOf(t, rig.handler, repository, "alice"))
			wantHidden("after the owner's read")
		})
	}
}

// Dispatch stores nothing under a repository's old name, so its gate finds nothing hidden there. What stops the read is
// that GitHub answers for another repository than the one that was asked for.
func TestForwardMergeUnderAnOldRepositoryNameTellsNothingOfTheNewOne(t *testing.T) {
	t.Parallel()
	const oldHidden, oldSeen, newHidden, newSeen = "acme/old-a", "acme/old-b", "acme/secret-work", "acme/open-work"
	rig := newRepositoriesRig(t, map[string]string{oldHidden: newHidden, oldSeen: newSeen})
	apitest.SeedExec(t, rig.database, "a private and a public project, each naming a renamed repository", `
		insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
			('HIDE', 'Hidden', 'alice', 'alice', 'private', $1), ('SHOWN', 'Shown', 'alice', 'alice', 'public', $2)`, newHidden, newSeen)

	rig.wantRead(t, "control: the owner's read under the new name", rig.readOf(t, rig.handler, newHidden, "alice"))
	for _, login := range []string{"carol", "alice"} {
		asked := rig.workerAsked.Load()
		hidden, seen := rig.readOf(t, rig.handler, oldHidden, login), rig.readOf(t, rig.handler, oldSeen, login)
		if answer := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, hidden); hidden.Code != http.StatusOK || answer.Read || answer.Base != "" || answer.Reason == "" {
			t.Errorf("%s's read of %s answers %d %+v, want read=false with a reason and no base", login, oldHidden, hidden.Code, answer)
		}
		if strings.Contains(hidden.Body.String(), "secret") || strings.Contains(hidden.Body.String(), "/repositories/") {
			t.Errorf("%s's read of %s names the repository that it became: %s", login, oldHidden, hidden.Body)
		}
		if differences := apitest.AnswerDifferences(hidden, seen, strings.NewReplacer(oldSeen, oldHidden)); len(differences) > 0 {
			t.Errorf("%s tells the old name of a hidden repository from that of a visible one: %s", login, strings.Join(differences, "; "))
		}
		if sent := rig.workerAsked.Load() - asked; sent != 0 {
			t.Errorf("%s's reads under the old names asked the conflict worker %d times, want never", login, sent)
		}
	}
}

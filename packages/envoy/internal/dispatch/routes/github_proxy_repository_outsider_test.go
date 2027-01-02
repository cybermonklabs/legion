//go:build testhooks

package routes

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubfacts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheGitHubProxyHidesWhatAPrivateProjectLinksAndNames: VAULT is private and names one of two full
// members. The other one is answered, byte for byte, what GitHub answers for what it does not have:
//   - for an issue of GitHub's or a pull request that an issue of VAULT's links, also beside a link of
//     HUB's: by its own address, also with a slash or a query at its end, or by that of its files, of a
//     comment or of a review;
//   - for one that names a key of VAULT's in its title or branch, whichever issue holds or links it, also
//     where GitHub alone knows it and the listed member's read is kept, or where only the answer as an
//     issue still names the key;
//   - for the checks and the workflow runs of a commit that is, or was, the head of such pull requests
//     alone, also where the head is stored under a name that the repository had before;
//   - for a repository that only VAULT names, by an issue or as its default, also under the name that it
//     had before, to which GitHub answers with a redirect, and by one that HUB's issue names, which is
//     answered before GitHub is asked, and where VAULT names it by another name than the asked one alone
//     and nobody names the asked one.
//
// GitHub's own 404 comes instead for such a number under the name that its repository had before, and
// for an issue under the number that it had before, where both members see the repository. It also comes
// in a repository that only VAULT names, for a number that an issue of HUB's holds or links, where GitHub
// does not have the number or where only GitHub's title names VAULT's key. A pull request of HUB's under
// another name of the repository than the asked one opens no commit: neither where VAULT's has the commit
// under the asked name, nor in VAULT's repository.
//
// Beside each stands what both members go on reading: a number that an issue of HUB's holds or links, in
// VAULT's own repository too, also by the address of its files or of a comment, one that only begins a
// number that VAULT's issue links, one whose title names a key of HUB's or of no project, a commit that a
// pull request of HUB's also has, a repository that no project names, and one that HUB names by the asked name
// while VAULT names it by another and Dispatch stores no rename. The listed member reads it all, and so does
// the other one while VAULT is public. Where GitHub fails to answer the branch of a pull request read as an
// issue, the other one is told of the failure and not of the title.
func TestTheGitHubProxyHidesWhatAPrivateProjectLinksAndNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	app, base := proxyGitHub(t)
	handler := storeRouterWith(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
		return identity.HeaderIdentity{People: people}
	}, func(options *AppContextOptions) {
		options.App, options.GitHubAPIBase, options.GitHubFacts = app, base, githubfacts.Store{DB: database.Pool}
	})
	send := func(method, target, body, login, source string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "http://dispatch.test"+target, strings.NewReader(body))
		request.Header.Set("X-Dispatch-User", login)
		if source != "" {
			request.Header.Set(githubapi.SourceHeader, source)
		}
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, login := range []string{proxyListed, proxyOutside} {
		proxyExec(t, database, "make "+login+" a full member", `insert into people (email, member_kind) values ($1, 'full')`, login)
	}
	for _, project := range []string{"HUB", "VAULT"} {
		if created := send(http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":%q}`, project, project), proxyListed, ""); created.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", project, created.Code, created.Body)
		}
		if created := send(http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"A title"}`, project), proxyListed, ""); created.Code != http.StatusCreated {
			t.Fatalf("file %s's issue: %d %s", project, created.Code, created.Body)
		}
	}
	proxyExec(t, database, "name acme/web for HUB", `update projects set default_repo = 'acme/web' where key = 'HUB'`)
	proxyExec(t, database, "name acme/burrow for VAULT alone", `update projects set default_repo = 'acme/burrow' where key = 'VAULT'`)
	if created := send(http.MethodPost, "/api/v1/issues", `{"project":"VAULT","title":"Another one","force":true}`, proxyListed, ""); created.Code != http.StatusCreated {
		t.Fatalf("file VAULT's second issue: %d %s", created.Code, created.Body)
	}
	proxyExec(t, database, "name acme/web for VAULT's second issue", `update issues set repo = 'acme/web' where key = 'VAULT-2'`)
	proxyExec(t, database, "name acme/vault for VAULT's issue", `update issues set repo = 'acme/vault' where key = 'VAULT-1'`)
	for url, issue := range map[string]string{
		"https://github.com/Acme/Web/issues/807": "VAULT-1", "https://github.com/acme/web/pull/808": "VAULT-1", "https://github.com/acme/web/issues/809": "HUB-1",
		"https://github.com/acme/web/pull/816": "HUB-1", "https://github.com/acme/vault/issues/903": "HUB-1", "https://github.com/acme/vault/pull/905": "HUB-1",
		"https://github.com/acme/vault/pull/906": "HUB-1", "https://github.com/acme/vault/pull/907": "HUB-1",
		"https://github.com/acme/web/pull/834/files": "VAULT-1", "https://github.com/acme/web/pull/835#issuecomment-4001": "VAULT-1",
		"https://github.com/Acme/Web/pull/836#pullrequestreview-4002": "VAULT-1", "https://github.com/acme/web/pull/837/": "VAULT-1",
		"https://github.com/acme/web/issues/838#issuecomment-4003": "VAULT-1", "https://github.com/acme/web/pull/839?diff=split": "VAULT-1",
		"https://github.com/Acme/Web.git/pull/840/files": "VAULT-1",
		"https://github.com/acme/web/pull/8120/files":    "VAULT-1", "https://github.com/acme/web-next/pull/812#issuecomment-4004": "VAULT-1",
		"https://github.com/acme/vault/pull/918/files": "HUB-1", "https://github.com/acme/vault/issues/919#issuecomment-4005": "HUB-1",
		"http://github.com/acme/web/pull/822": "VAULT-1", "https://github.com/acme/web/pull/807": "HUB-1", "https://github.com/acme/web/issues/808": "HUB-1",
		"https://github.com/acme/vault/issues/902": "VAULT-1", "https://github.com/acme/vault/pull/902": "HUB-1",
		"https://github.com/acme/web/issues/825": "VAULT-1", "http://github.com/acme/web/issues/825": "HUB-1", "https://github.com/acme/web/pull/815": "HUB-1",
		"https://github.com/acme/vault/pull/888": "HUB-1",
	} {
		proxyExec(t, database, "link "+url, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
	}
	for number, issue := range map[int]string{801: "VAULT-1", 802: "HUB-1", 803: "VAULT-1", 808: "HUB-1", 812: "", 813: "", 815: "", 816: "HUB-1", 826: "HUB-1", 904: "HUB-1", 905: "HUB-1", 906: ""} {
		seedProxyHead(t, database, number, issue, true)
	}
	seedProxyHead(t, database, 908, "HUB-1", false)
	proxyExec(t, database, "put #908 in VAULT's repository, with the title it had before", `update pull_request_heads set repo = 'acme/vault', title = 'caracal draft' where number = 908`)
	proxyExec(t, database, "name VAULT-1 in two branches", `update pull_request_heads set head_ref = 'vault-1-gharial' where number in (816, 905)`)
	hiddenHead, sharedHead, visibleHead, linkedHead := "abcdef"+strings.Repeat("1", 34), "abcdee"+strings.Repeat("2", 34), strings.Repeat("4", 40), strings.Repeat("5", 40)
	hiddenFormer, sharedFormer, noHead, looseHead := strings.Repeat("6", 40), strings.Repeat("7", 40), strings.Repeat("3", 40), strings.Repeat("8", 40)
	proxyExec(t, database, "give #812 and #815, which no issue holds, one head", `update pull_request_heads set head_sha = $1 where number in (812, 815)`, looseHead)
	proxyExec(t, database, "give #801 a head of its own", `update pull_request_heads set head_sha = $1 where number = 801`, hiddenHead)
	proxyExec(t, database, "give #802 and #803 one head", `update pull_request_heads set head_sha = $1 where number in (802, 803)`, sharedHead)
	proxyExec(t, database, "give #801, #802 and #803 former heads", `insert into pull_request_former_heads (repo, number, head_sha, event_at)
		values ('acme/web', 801, $1, now()), ('acme/web', 802, $2, now()), ('acme/web', 803, $2, now())`, hiddenFormer, sharedFormer)
	proxyExec(t, database, "put #905 in VAULT's repository", `update pull_request_heads set repo = 'acme/vault' where number = 905`)
	proxyExec(t, database, "put #904 in VAULT's repository", `update pull_request_heads set repo = 'acme/vault', head_sha = $1 where number = 904`, visibleHead)
	proxyExec(t, database, "put #906 in VAULT's repository", `update pull_request_heads set repo = 'acme/vault', head_sha = $1 where number = 906`, linkedHead)

	proxyExec(t, database, "store the renames", `insert into github_repository_observations
		(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at) values
		('github_delivery', 'web', 51, 'acme/web', 'acme/was-web', 'renamed', now(), now()),
		('github_delivery', 'vault', 52, 'acme/vault', 'acme/was-vault', 'renamed', now(), now()),
		('github_delivery', 'burrow', 53, 'acme/burrow', 'acme/warren', 'renamed', now(), now()),
		('github_delivery', 'drey', 56, 'acme/drey', 'acme/sett', 'renamed', now(), now())`)
	proxyExec(t, database, "name acme/warren for HUB's issue", `update issues set repo = 'acme/warren' where key = 'HUB-1'`)
	proxyExec(t, database, "file an issue for each of four more repositories", `insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		select project || '-' || number, project, number, 'A title', 'todo', '{"kind":"system","id":"test"}', 'U' || number, repo
		from (values ('VAULT', 91, 'acme/den'), ('HUB', 92, 'acme/lair'), ('VAULT', 93, 'acme/hollow'), ('VAULT', 94, 'acme/sett')) filed (project, number, repo)`)
	proxyExec(t, database, "store two names of a repository, and no rename", `insert into github_repository_observations
		(source, source_key, repository_id, queried_repository, visibility, observed_at, last_observed_at) values
		('repository_authority_rest', 'den', 54, 'acme/den', 'PUBLIC', now(), now()), ('repository_authority_rest', 'lair', 54, 'acme/lair', 'PUBLIC', now(), now()),
		('repository_authority_rest', 'hollow', 55, 'acme/hollow', 'PUBLIC', now(), now()), ('repository_authority_rest', 'nest', 55, 'acme/nest', 'PUBLIC', now(), now())`)
	oldHead, oldFormer, twoNamesHead, oldVaultHead := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	for at, stored := range map[int]struct{ repo, commit, issue string }{
		830: {"acme/was-web", oldHead, "VAULT-1"}, 832: {"acme/web", twoNamesHead, "VAULT-1"}, 833: {"acme/was-web", twoNamesHead, "HUB-1"}, 903: {"acme/was-vault", oldVaultHead, "HUB-1"},
	} {
		seedProxyHead(t, database, at, stored.issue, false)
		proxyExec(t, database, fmt.Sprintf("move the head of #%d", at), `update pull_request_heads set repo = $2, head_sha = $3 where number = $1`, at, stored.repo, stored.commit)
	}
	proxyExec(t, database, "give #830 a former head", `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ('acme/was-web', 830, $1, now())`, oldFormer)

	number := func(repo, kind string, number int) string { return fmt.Sprintf("repos/%s/%s/%d", repo, kind, number) }
	checks := func(repo, commit string) string { return "repos/" + repo + "/commits/" + commit + "/check-runs" }
	runs := func(repo, commit string) string { return "repos/" + repo + "/actions/runs?head_sha=" + commit }
	const web, vault, burrow, warren, none, oldWeb, oldVault = "acme/web", "acme/vault", "acme/burrow", "acme/warren", "acme/none", "acme/old-web", "acme/old-vault"
	missing := map[proxyRead]string{}
	for _, at := range []int{801, 807, 808, 813, 815, 816, 817, 818, 822, 826, 834, 835, 836, 837, 838, 839, 840} {
		for _, kind := range []string{"pulls", "issues"} {
			missing[proxyRead{number(web, kind, at), ""}] = number(web, kind, 888)
		}
	}
	for _, kind := range []string{"pulls", "issues"} {
		missing[proxyRead{number(oldWeb, kind, 801), ""}] = number(oldWeb, kind, 888)
		missing[proxyRead{number(oldVault, kind, 901), ""}] = number(none, kind, 901)
		missing[proxyRead{number(vault, kind, 907), ""}] = number(web, kind, 888)
		missing[proxyRead{number(vault, kind, 908), ""}] = number(web, kind, 888)
		missing[proxyRead{number(burrow, kind, 901), ""}] = number(none, kind, 901)
		missing[proxyRead{number(warren, kind, 901), ""}] = number(none, kind, 901)
		missing[proxyRead{number("acme/nest", kind, 901), ""}] = number(none, kind, 901)
		missing[proxyRead{number("acme/drey", kind, 901), ""}] = number(none, kind, 901)
	}
	missing[proxyRead{checks(vault, oldVaultHead), ""}] = checks(none, oldVaultHead)
	missing[proxyRead{number(oldWeb, "issues", proxyTransferred), ""}] = number(oldWeb, "issues", 888)
	missing[proxyRead{number(web, "issues", 825), ""}] = number(web, "issues", 888)
	missing[proxyRead{number(web, "issues", 823), ""}] = number(web, "issues", 888)
	missing[proxyRead{number(web, "issues", 824), ""}] = number(web, "issues", 888)
	for _, commit := range []string{hiddenHead, hiddenFormer, hiddenHead[:9], strings.ToUpper(hiddenHead[:9])} {
		missing[proxyRead{checks(web, commit), ""}] = checks(web, proxyNoCommit[:len(commit)])
	}
	missing[proxyRead{checks(web, hiddenHead), githubapi.SourceGitHub}] = checks(web, proxyNoCommit)
	for _, at := range []int{808, 816, 826} {
		missing[proxyRead{checks(web, fmt.Sprintf("%040d", at)), ""}] = checks(web, proxyNoCommit)
		missing[proxyRead{runs(web, fmt.Sprintf("%040d", at)), ""}] = runs(web, proxyNoCommit)
	}
	for _, commit := range []string{oldHead, oldFormer, twoNamesHead} {
		missing[proxyRead{checks(web, commit), ""}] = checks(web, proxyNoCommit)
		missing[proxyRead{runs(web, commit), ""}] = runs(web, proxyNoCommit)
	}
	for _, commit := range []string{hiddenHead, hiddenFormer, strings.ToUpper(hiddenHead)} {
		missing[proxyRead{runs(web, commit), ""}] = runs(web, proxyNoCommit)
	}
	for _, repo := range []string{vault, "Acme/Vault", oldVault} {
		for _, path := range []func(repo string) string{
			func(repo string) string { return number(repo, "pulls", 901) }, func(repo string) string { return number(repo, "issues", 902) },
			func(repo string) string { return number(repo, "pulls", 905) },
			func(repo string) string { return checks(repo, noHead) }, func(repo string) string { return runs(repo, noHead) },
		} {
			missing[proxyRead{path(repo), ""}] = path(none)
		}
	}
	hidden := slices.Collect(maps.Keys(missing))
	open := []proxyRead{
		{number(web, "issues", 809), ""}, {number(web, "issues", 805), ""}, {number(web, "pulls", 812), ""}, {number(web, "pulls", 819), ""}, {number(web, "issues", 819), ""}, {number(web, "pulls", 823), ""},
		{checks(web, sharedHead), ""}, {checks(web, sharedFormer), ""}, {checks(web, noHead), ""}, {checks(web, looseHead), ""}, {runs(web, looseHead), ""}, {runs(web, sharedHead), ""}, {runs(web, noHead), ""},
		{number(vault, "issues", 903), ""}, {number(vault, "pulls", 918), ""}, {number(vault, "issues", 919), ""}, {number(vault, "pulls", 904), ""}, {checks(vault, visibleHead), ""}, {runs(vault, visibleHead), ""},
		{number(oldWeb, "pulls", 802), ""}, {number(oldWeb, "issues", 802), ""}, {number(oldVault, "issues", 903), ""}, {checks(oldVault, visibleHead), ""}, {runs(oldVault, visibleHead), ""},
		{number(vault, "pulls", 906), ""}, {checks(vault, linkedHead), ""}, {runs(vault, linkedHead), ""},
		{number("acme/lair", "pulls", 901), ""}, {number("acme/lair", "issues", 901), ""}, {"repos/acme/open/pulls/901", ""}, {checks("acme/open", noHead), ""}, {runs("acme/open", noHead), ""},
	}
	all := slices.Concat(hidden, open)
	answers := func(login string, reads []proxyRead) map[proxyRead]string {
		got := map[proxyRead]string{}
		for _, read := range reads {
			response := send(http.MethodGet, githubapi.Prefix+read.path, "", login, read.source)
			got[read] = fmt.Sprintf("%d %s %s %s", response.Code, response.Header().Get(githubapi.SourceHeader), response.Header().Get("Content-Type"), response.Body)
		}
		return got
	}
	unread := proxyRead{number(web, "issues", proxyUnreadPull), ""}
	var gone []proxyRead
	for _, repo := range []string{web, vault, oldWeb, oldVault} {
		gone = append(gone, proxyRead{number(repo, "pulls", 888), ""}, proxyRead{number(repo, "issues", 888), ""})
	}
	before := answers(proxyListed, slices.Concat(all, gone, []proxyRead{unread}))
	requireBefore := func(what, login string, reads []proxyRead) {
		t.Helper()
		for read, answer := range answers(login, reads) {
			if answer != before[read] {
				t.Errorf("%s: %s answers %q, want %q", what, read, answer, before[read])
			}
		}
	}
	for read, answer := range before {
		want := "200 "
		if slices.Contains(gone, read) {
			want = "404 "
		}
		if !strings.HasPrefix(answer, want) {
			t.Errorf("before VAULT is private: %s answers %q, want a %s", read, answer, want)
		}
	}
	if ofCommit := before[proxyRead{runs(web, hiddenHead), ""}]; !strings.Contains(ofCommit, hiddenHead+".yaml") {
		t.Errorf("before VAULT is private: the workflow runs of %s are %q, want one of the file that is named after it", hiddenHead, ofCommit)
	}

	setProxyVisibility(t, database, "VAULT", model.ProjectPrivate)
	requireBefore("the listed member once VAULT is private", proxyListed, all)
	requireBefore("the outsider once VAULT is private", proxyOutside, slices.Concat(open, gone))
	named := regexp.MustCompile(`acme/(vault|old-vault|burrow|warren|nest|drey|none)|no commit found for sha: [0-9a-f]+`)
	for read, answer := range answers(proxyOutside, hidden) {
		twin := proxyRead{missing[read], ""}
		if want := answers(proxyOutside, []proxyRead{twin})[twin]; named.ReplaceAllString(strings.ToLower(answer), "") != named.ReplaceAllString(strings.ToLower(want), "") {
			t.Errorf("the outsider's read of %s, VAULT's, answers %q, want what %s answers, %q", read, answer, twin, want)
		}
	}

	requireBefore("the listed member once VAULT is private", proxyListed, []proxyRead{unread})
	if response := send(http.MethodGet, githubapi.Prefix+unread.path, "", proxyOutside, ""); response.Code != http.StatusBadGateway || strings.Contains(response.Body.String(), "heron") {
		t.Errorf("the outsider's read of a pull request whose branch GitHub fails to answer = %d %s, want 502 without its title", response.Code, response.Body)
	}
	if response := send(http.MethodGet, githubapi.Prefix+number(warren, "pulls", proxyUnreadPull), "", proxyOutside, ""); response.Code == http.StatusBadGateway {
		t.Errorf("the outsider's read in VAULT's repository by the name that it had before = %d %s, which GitHub was asked for", response.Code, response.Body)
	}

	setProxyVisibility(t, database, "VAULT", model.ProjectPublic)
	requireBefore("the outsider once VAULT is public again", proxyOutside, all)
}

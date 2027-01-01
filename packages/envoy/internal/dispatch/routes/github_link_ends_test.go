package routes

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github/githubtest"
)

const linkOtherSubject = "subject-b"

func (r linkCompletionRig) exec(t *testing.T, what, statement string, args ...any) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (r linkCompletionRig) apiRequest(method, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, linkOrigin+target, nil)
	request.Header.Set("Origin", linkOrigin)
	for _, cookie := range r.cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response
}

func (r linkCompletionRig) linkBesideAnotherPrincipalOfTheSameGitHubUser(t *testing.T) {
	t.Helper()
	flow := r.startAt(t, linkOrigin, r.cookies)
	if completed := r.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, r.cookies...), "the-code", flow.state); completed.Code != http.StatusOK {
		t.Fatalf("link the account: %d %s", completed.Code, completed.Body.String())
	}
	connection, err := r.connections.Account(t.Context(), linkPrincipal)
	if err != nil {
		t.Fatalf("read the linked account: %v", err)
	}
	githubtest.CopyConnection(t, r.database.Pool, linkPrincipal.Issuer, linkPrincipal.Subject, linkOtherSubject)
	for _, subject := range []string{linkPrincipal.Subject, linkOtherSubject} {
		reader := connection.ReaderKey
		reader.Subject = subject
		githubtest.SeedProof(t, r.database.Pool, reader, "acme/widgets")
		githubtest.SeedPendingLink(t, r.database.Pool, reader)
	}
}

func (r linkCompletionRig) wantLeft(t *testing.T, want githubtest.Links) {
	t.Helper()
	got := githubtest.StoredLinks(t, r.database.Pool)
	for _, table := range []struct {
		name      string
		got, want map[string]map[string]any
	}{
		{"connections", got.Connections, want.Connections}, {"reader proofs", got.Proofs, want.Proofs}, {"pending links", got.PendingLinks, want.PendingLinks},
	} {
		if !reflect.DeepEqual(table.got, table.want) {
			t.Errorf("the %s:\n%v\nwant:\n%v", table.name, table.got, table.want)
		}
	}
}

func TestAnUnlinkClearsTheAccountOfItsPrincipalAloneAndAsksGitHubToRevokeItsToken(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	rig.linkBesideAnotherPrincipalOfTheSameGitHubUser(t)
	githubtest.HoldRefresh(t, rig.database.Pool, linkPrincipal.Issuer, linkPrincipal.Subject)
	want := githubtest.StoredLinks(t, rig.database.Pool)
	account := want.Connections[linkPrincipal.Subject]
	account["state"] = "unlinked"
	account["connection_generation"] = float64(2)
	for _, cleared := range []string{"github_user_id", "github_login", "access_token", "refresh_token", "access_expires_at",
		"refresh_expires_at", "refresh_claimant", "refresh_claim_until"} {
		account[cleared] = nil
	}
	delete(want.Proofs, linkPrincipal.Subject)
	delete(want.PendingLinks, linkPrincipal.Subject)

	unlinked := rig.apiRequest(http.MethodDelete, "/api/v2/me/github-account")
	if body := `{"state":"unlinked","github_user_id":null,"github_login":null,"connection_generation":"2","write_recipients":{"known":true,"items":[],"event_ids":[]}}` + "\n"; unlinked.Code != http.StatusOK || unlinked.Body.String() != body {
		t.Fatalf("the unlink: %d %s, want 200 %s", unlinked.Code, unlinked.Body.String(), body)
	}
	rig.wantLeft(t, want)
	revocations := rig.github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token")
	if len(revocations) != 1 || strings.TrimSpace(revocations[0].body) != `{"access_token":"`+linkGitHubAccess+`"}` {
		t.Errorf("revocations %+v, want the account's access token once", revocations)
	}
}

func TestARefreshGitHubRefusesKeepsTheAccountItsGenerationItsProofsAndItsPendingLinks(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	rig.linkBesideAnotherPrincipalOfTheSameGitHubUser(t)
	githubtest.LapseRefresh(t, rig.database.Pool, linkPrincipal.Issuer, linkPrincipal.Subject)
	rig.exec(t, "record the person", `insert into people (email) values ($1)`, linkEmail)
	rig.exec(t, "name the repository in a project", `insert into projects (key, name, default_assignee, default_repo) values ('LINK', 'Link', $1, 'acme/widgets')`, linkEmail)
	want := githubtest.StoredLinks(t, rig.database.Pool)
	account := want.Connections[linkPrincipal.Subject]
	account["state"] = "reconnect_required"
	for _, cleared := range []string{"access_token", "refresh_token", "refresh_claimant", "refresh_claim_until"} {
		account[cleared] = nil
	}

	read := rig.apiRequest(http.MethodGet, "/api/v2/repositories/acme/widgets/snippet?blob=main/main.go&from=1")
	if read.Code != http.StatusOK || read.Body.String() != `{"snippet":null}`+"\n" {
		t.Fatalf("the snippet of a reader whose refresh GitHub refuses: %d %s, want 200 with no snippet", read.Code, read.Body.String())
	}
	exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token")
	if len(exchanges) != 2 || exchanges[1].form.Get("grant_type") != "refresh_token" || exchanges[1].form.Get("refresh_token") != "ghr_linkrows_refresh_not_a_secret" {
		t.Fatalf("GitHub's token endpoint saw %+v, want the link's exchange and one refresh with its refresh token", exchanges)
	}
	rig.wantLeft(t, want)
	if revocations := rig.github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token"); len(revocations) != 0 {
		t.Errorf("revocations %+v, want none: GitHub answered no token to revoke", revocations)
	}
	status := rig.apiRequest(http.MethodGet, "/api/v2/me/github-account")
	if body := `{"state":"reconnect_required","github_user_id":"7100001","github_login":"octo-alice","connection_generation":"1"}` + "\n"; status.Code != http.StatusOK || status.Body.String() != body {
		t.Errorf("the account afterwards: %d %s, want 200 %s", status.Code, status.Body.String(), body)
	}
}

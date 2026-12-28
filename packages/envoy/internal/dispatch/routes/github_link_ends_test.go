package routes

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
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
	r.exec(t, "link another principal to the same GitHub user", `insert into github_connections
		(issuer, subject, state, github_user_id, github_login, access_token, refresh_token, access_expires_at, refresh_expires_at)
		select issuer, $1, state, github_user_id, github_login, access_token, refresh_token, access_expires_at, refresh_expires_at
		from github_connections`, linkOtherSubject)
	r.exec(t, "prove both principals' reads", `insert into github_reader_proofs
		(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
		select issuer, subject, github_user_id, connection_generation, token_generation, 'acme/widgets', 0, true, now() from github_connections`)
	r.exec(t, "start a link of each principal", `insert into github_pending_links (nonce, person, issuer, subject, connection_generation)
		select 'nonce of ' || subject, subject, issuer, subject, connection_generation from github_connections`)
}

func (r linkCompletionRig) accountRows(t *testing.T) map[string]map[string]any {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `select subject, to_jsonb(c) - 'updated_at' from github_connections c`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	accounts := map[string]map[string]any{}
	for rows.Next() {
		var subject string
		var account map[string]any
		if err := rows.Scan(&subject, &account); err != nil {
			t.Fatal(err)
		}
		accounts[subject] = account
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return accounts
}

func (r linkCompletionRig) wantLeft(t *testing.T, accounts map[string]map[string]any, proofs, pending string) {
	t.Helper()
	if got := r.accountRows(t); !reflect.DeepEqual(got, accounts) {
		t.Errorf("the connections:\n%v\nwant:\n%v", got, accounts)
	}
	for table, want := range map[string]string{"github_reader_proofs": proofs, "github_pending_links": pending} {
		var subjects string
		if err := r.database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(subject, ' ' order by subject), '') from `+table).Scan(&subjects); err != nil {
			t.Fatal(err)
		}
		if subjects != want {
			t.Errorf("%s holds the rows of %q, want %q", table, subjects, want)
		}
	}
}

func TestAnUnlinkClearsTheAccountOfItsPrincipalAloneAndAsksGitHubToRevokeItsToken(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	rig.linkBesideAnotherPrincipalOfTheSameGitHubUser(t)
	rig.exec(t, "hold a refresh of the account", `update github_connections
		set refresh_claimant = gen_random_uuid(), refresh_claim_until = now() + interval '1 minute' where subject = $1`, linkPrincipal.Subject)
	want := rig.accountRows(t)
	account := want[linkPrincipal.Subject]
	account["state"] = "unlinked"
	account["connection_generation"] = float64(2)
	for _, cleared := range []string{"github_user_id", "github_login", "access_token", "refresh_token", "access_expires_at",
		"refresh_expires_at", "refresh_claimant", "refresh_claim_until"} {
		account[cleared] = nil
	}

	unlinked := rig.apiRequest(http.MethodDelete, "/api/v2/me/github-account")
	if body := `{"state":"unlinked","github_user_id":null,"github_login":null,"connection_generation":"2","write_recipients":{"known":true,"items":[],"event_ids":[]}}` + "\n"; unlinked.Code != http.StatusOK || unlinked.Body.String() != body {
		t.Fatalf("the unlink: %d %s, want 200 %s", unlinked.Code, unlinked.Body.String(), body)
	}
	rig.wantLeft(t, want, linkOtherSubject, linkOtherSubject)
	revocations := rig.github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token")
	if len(revocations) != 1 || !strings.Contains(revocations[0].body, linkGitHubAccess) {
		t.Errorf("revocations %+v, want the account's access token once", revocations)
	}
}

func TestARefreshGitHubRefusesKeepsTheAccountItsGenerationItsProofsAndItsPendingLinks(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	rig.linkBesideAnotherPrincipalOfTheSameGitHubUser(t)
	rig.exec(t, "expire the account's access token behind a lapsed refresh", `update github_connections
		set access_expires_at = now() - interval '1 minute', refresh_claimant = gen_random_uuid(), refresh_claim_until = now() - interval '1 second'
		where subject = $1`, linkPrincipal.Subject)
	rig.exec(t, "record the person", `insert into people (email) values ($1)`, linkEmail)
	rig.exec(t, "name the repository in a project", `insert into projects (key, name, default_assignee, default_repo) values ('LINK', 'Link', $1, 'acme/widgets')`, linkEmail)
	want := rig.accountRows(t)
	account := want[linkPrincipal.Subject]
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
	both := linkPrincipal.Subject + " " + linkOtherSubject
	rig.wantLeft(t, want, both, both)
	if revocations := rig.github.seen(http.MethodDelete, "/applications/"+linkClientID+"/token"); len(revocations) != 0 {
		t.Errorf("revocations %+v, want none: GitHub answered no token to revoke", revocations)
	}
	status := rig.apiRequest(http.MethodGet, "/api/v2/me/github-account")
	if body := `{"state":"reconnect_required","github_user_id":"7100001","github_login":"octo-alice","connection_generation":"1"}` + "\n"; status.Code != http.StatusOK || status.Body.String() != body {
		t.Errorf("the account afterwards: %d %s, want 200 %s", status.Code, status.Body.String(), body)
	}
}

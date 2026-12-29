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

func (r linkCompletionRig) tableRows(t *testing.T, table string) map[string]map[string]any {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `select subject, to_jsonb(c) - 'updated_at' from `+table+` c`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	held := map[string]map[string]any{}
	for rows.Next() {
		var subject string
		var row map[string]any
		if err := rows.Scan(&subject, &row); err != nil {
			t.Fatal(err)
		}
		held[subject] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return held
}

type linkRows struct {
	accounts, proofs, pending map[string]map[string]any
}

func (r linkCompletionRig) linkRows(t *testing.T) linkRows {
	t.Helper()
	return linkRows{r.tableRows(t, "github_connections"), r.tableRows(t, "github_reader_proofs"), r.tableRows(t, "github_pending_links")}
}

func (r linkCompletionRig) wantLeft(t *testing.T, want linkRows) {
	t.Helper()
	got := r.linkRows(t)
	for _, table := range []struct {
		name      string
		got, want map[string]map[string]any
	}{
		{"connections", got.accounts, want.accounts}, {"reader proofs", got.proofs, want.proofs}, {"pending links", got.pending, want.pending},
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
	rig.exec(t, "hold a refresh of the account", `update github_connections
		set refresh_claimant = gen_random_uuid(), refresh_claim_until = now() + interval '1 minute' where subject = $1`, linkPrincipal.Subject)
	want := rig.linkRows(t)
	account := want.accounts[linkPrincipal.Subject]
	account["state"] = "unlinked"
	account["connection_generation"] = float64(2)
	for _, cleared := range []string{"github_user_id", "github_login", "access_token", "refresh_token", "access_expires_at",
		"refresh_expires_at", "refresh_claimant", "refresh_claim_until"} {
		account[cleared] = nil
	}
	delete(want.proofs, linkPrincipal.Subject)
	delete(want.pending, linkPrincipal.Subject)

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
	rig.exec(t, "expire the account's access token behind a lapsed refresh", `update github_connections
		set access_expires_at = now() - interval '1 minute', refresh_claimant = gen_random_uuid(), refresh_claim_until = now() - interval '1 second'
		where subject = $1`, linkPrincipal.Subject)
	rig.exec(t, "record the person", `insert into people (email) values ($1)`, linkEmail)
	rig.exec(t, "name the repository in a project", `insert into projects (key, name, default_assignee, default_repo) values ('LINK', 'Link', $1, 'acme/widgets')`, linkEmail)
	want := rig.linkRows(t)
	account := want.accounts[linkPrincipal.Subject]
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

//go:build testhooks

package github_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	githubrows "github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	linkOrigin       = "https://dispatch.example"
	linkEmail        = "alice@example.com"
	linkClientID     = "Iv1.link-rows"
	linkGitHubAccess = "ghu_linkrows_access_not_a_secret"
	linkOtherSubject = "subject-b"
)

var linkPrincipal = auth.Principal{Issuer: "https://issuer.example/pool", Subject: "subject-a"}

type linkGitHubRequest struct {
	method, path string
	form         url.Values
	body         string
}

type linkGitHub struct {
	mu       sync.Mutex
	requests []linkGitHubRequest
}

func (g *linkGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	g.mu.Lock()
	g.requests = append(g.requests, linkGitHubRequest{method: r.Method, path: r.URL.Path, form: form, body: string(body)})
	g.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "POST /login/oauth/access_token":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if form.Get("grant_type") == "refresh_token" {
			_, _ = io.WriteString(w, `{"error":"bad_refresh_token"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":28800,"refresh_token":"ghr_linkrows_refresh_not_a_secret",`+
			`"refresh_token_expires_in":15897600,"scope":"","token_type":"bearer"}`, linkGitHubAccess)
	case "GET /user":
		_, _ = io.WriteString(w, `{"login":"octo-alice","id":7100001}`)
	case "DELETE /applications/" + linkClientID + "/token":
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (g *linkGitHub) seen(method, path string) []linkGitHubRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(g.requests), func(request linkGitHubRequest) bool {
		return request.method != method || request.path != path
	})
}

type linkEndsRig struct {
	handler  http.Handler
	database *store.Store
	github   *linkGitHub
	cookies  []*http.Cookie
}

func newLinkEndsRig(t *testing.T) linkEndsRig {
	t.Helper()
	rig := linkEndsRig{database: storetest.Open(t), github: &linkGitHub{}}
	server := httptest.NewServer(rig.github)
	testcleanup.Add(t, server.Close)
	people, sessions := peoplestore.NewPgPeopleStore(rig.database.Pool, apitest.TestSigningKey, nil), peoplestore.NewPgSessionStore(rig.database.Pool)
	person := identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions, Principals: people}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: rig.database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	built, err := routes.BuildAppContext(routes.AppContextOptions{
		SigningKey: apitest.TestSigningKey, People: people, Sessions: sessions, Identity: person,
		ServerURL: linkOrigin, GitHubAPIBase: server.URL,
		GitHubLink: routes.GitHubLink{
			ClientID: linkClientID, ClientSecret: "github-link-not-a-secret", WebOrigin: server.URL, CallbackURL: linkOrigin + "/auth/github/callback",
		},
		Store: rig.database, Docs: documents, Events: broker, Lifetime: t.Context(),
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(built, app.MountAPI, roles.All)
	testcleanup.Add(t, background.Wait)
	rig.handler = handler

	run, err := people.SignInPrincipal(t.Context(), linkEmail, "fixture-refresh-token", "", linkPrincipal)
	if err != nil {
		t.Fatalf("sign the person in: %v", err)
	}
	generation, err := sessions.EnsureSession(t.Context(), linkEmail)
	if err != nil {
		t.Fatalf("start the person's session: %v", err)
	}
	session, principal := auth.IssuePrincipalSession(linkEmail, generation, run, apitest.TestSigningKey, true)
	for _, header := range []string{session, principal} {
		cookie, err := http.ParseSetCookie(header)
		if err != nil {
			t.Fatal(err)
		}
		rig.cookies = append(rig.cookies, cookie)
	}
	return rig
}

func (r linkEndsRig) send(method, target string, form io.Reader, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, linkOrigin+target, form)
	request.Header.Set("Origin", linkOrigin)
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, cookie := range append(cookies, r.cookies...) {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response
}

func (r linkEndsRig) apiRequest(method, target string) *httptest.ResponseRecorder {
	return r.send(method, target, nil)
}

var linkStartState = regexp.MustCompile(`[?&;]state=([^&"]+)`)

func (r linkEndsRig) linkBesideAnotherPrincipalOfTheSameGitHubUser(t *testing.T) {
	t.Helper()
	started := r.send(http.MethodPost, "/auth/github/start", nil)
	state := linkStartState.FindStringSubmatch(started.Body.String())
	if started.Code != http.StatusOK || state == nil {
		t.Fatalf("start the link: %d %s, want a page that goes on to GitHub with a state", started.Code, started.Body.String())
	}
	sent, err := url.QueryUnescape(state[1])
	if err != nil {
		t.Fatalf("read the state %q: %v", state[1], err)
	}
	form := url.Values{"code": {"the-code"}, "state": {sent}}.Encode()
	if completed := r.send(http.MethodPost, "/auth/github/complete", strings.NewReader(form), started.Result().Cookies()...); completed.Code != http.StatusOK {
		t.Fatalf("link the account: %d %s", completed.Code, completed.Body.String())
	}
	connection, err := dispatchgithub.NewConnections(r.database.Pool, apitest.TestSigningKey).Account(t.Context(), linkPrincipal)
	if err != nil {
		t.Fatalf("read the linked account: %v", err)
	}
	githubrows.CopyConnection(t, r.database.Pool, linkPrincipal.Issuer, linkPrincipal.Subject, linkOtherSubject)
	for _, subject := range []string{linkPrincipal.Subject, linkOtherSubject} {
		reader := connection.ReaderKey
		reader.Subject = subject
		githubrows.SeedProof(t, r.database.Pool, reader, "acme/widgets")
		githubrows.SeedPendingLink(t, r.database.Pool, reader)
	}
}

func (r linkEndsRig) wantLeft(t *testing.T, want githubrows.Links) {
	t.Helper()
	got := githubrows.StoredLinks(t, r.database.Pool)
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
	rig := newLinkEndsRig(t)
	rig.linkBesideAnotherPrincipalOfTheSameGitHubUser(t)
	githubrows.HoldRefresh(t, rig.database.Pool, linkPrincipal.Issuer, linkPrincipal.Subject)
	want := githubrows.StoredLinks(t, rig.database.Pool)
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
	rig := newLinkEndsRig(t)
	rig.linkBesideAnotherPrincipalOfTheSameGitHubUser(t)
	githubrows.LapseRefresh(t, rig.database.Pool, linkPrincipal.Issuer, linkPrincipal.Subject)
	apitest.SeedExec(t, rig.database, "name the repository in a project", `insert into projects (key, name, default_assignee, default_repo) values ('LINK', 'Link', $1, 'acme/widgets')`, linkEmail)
	want := githubrows.StoredLinks(t, rig.database.Pool)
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

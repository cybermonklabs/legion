//go:build testhooks

package rest_test

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	issueReadText = "coalesce(i.closed_at is null, true)"
)

// If this test fails because it is brittle, delete it.
func TestASocketOpenReadsTheIssueAndTheCallerOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	counter := &apitest.StatementCounter{}
	counted := storetest.TracedStore(t, storetest.Open(t), counter)
	handler, _, cookie, request, documentService := testserver.NewCookieServerOn(t, counted, time.Hour)
	if response := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := request(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Socket admission", "spec": "Before.\n"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	room := issue.PrimaryArtifactID
	if err := documentService.Evict(ctx, room); err != nil {
		t.Fatalf("evict the document's room: %v", err)
	}

	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	schemaVersion := strconv.Itoa(pmdoc.SchemaVersion())
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + room + "?" + schemapage.Query()
	header := http.Header{"Cookie": []string{cookie.Name + "=" + cookie.Value}}
	for _, open := range []string{"a cold open", "a warm open"} {
		since := counter.Mark()
		peer := docstest.Dial(t, url, header, room, crdt.New())
		type authenticated struct {
			scope string
			err   error
		}
		answered := make(chan authenticated, 1)
		go func() {
			scope, err := peer.Authenticate(schemaVersion, math.MaxInt64)
			answered <- authenticated{scope, err}
		}()
		reply := testwait.Receive(t, open+": the room's answer to the socket's auth token", answered)
		scope, err := reply.scope, reply.err
		if err != nil || scope != "read-write" {
			t.Fatalf("%s: the socket is authenticated %q (%v), want read-write", open, scope, err)
		}
		if reads := counter.Count(since, issueReadText, room); reads != 1 {
			t.Errorf("%s read the document's issue %d times, want once", open, reads)
		}
		if reads := counter.Count(since, apitest.ActorReadText, apitest.SignedInLogin); reads != 1 {
			t.Errorf("%s resolved the caller %d times, want once: the credential rule's", open, reads)
		}
		if resolves := counter.CountResolves(since); resolves != 1 {
			t.Errorf("%s resolved what the caller sees %d times, want once: the upgrade's, which the room's check reads", open, resolves)
		}
	}
}

func TestALimitedMemberOpensEitherSocket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, sessions, _, request, _ := testserver.NewCookieServerOn(t, database, 0)
	rooms := map[string]string{}
	for _, project := range []string{"TEST", "OTHER"} {
		if response := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
		created := request(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "A socket of " + project})
		if created.Code != http.StatusCreated {
			t.Fatalf("create an issue in %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
		rooms[project] = apitest.DecodeBody[struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, created).PrimaryArtifactID
	}
	const limited = "rita@d.example"
	testserver.SeedMember(t, database, core.Deps{Events: events.NewBroker()}, limited, "restricted", "TEST")
	generation, err := sessions.EnsureSession(context.Background(), limited)
	if err != nil {
		t.Fatalf("establish %s's session: %v", limited, err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(limited, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse %s's session cookie: %v", limited, err)
	}
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	open := func(path string) (status int, heard string) {
		t.Helper()
		status, heard, _ = apitest.DocumentSocketAnswer(t, "ws"+strings.TrimPrefix(server.URL, "http")+path, http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}})
		return status, heard
	}
	document := func(room string) string {
		return "/ws/doc/" + room + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	}
	for _, path := range []string{"/ws/live?" + contracts.LiveSocketWebBuildParam + "=dev", document(rooms["TEST"])} {
		if status, heard := open(path); status != http.StatusSwitchingProtocols {
			t.Errorf("GET %s as a limited member answered %d %s, want 101", path, status, heard)
		}
	}
	hiddenStatus, hidden := open(document(rooms["OTHER"]))
	missingStatus, missing := open(document(apitest.MissingDocument))
	if hiddenStatus != http.StatusNotFound || hiddenStatus != missingStatus || hidden != missing {
		t.Errorf("the socket of a document that the limited member does not see answered %d %s, and of one that does not exist %d %s, want one 404",
			hiddenStatus, hidden, missingStatus, missing)
	}
}

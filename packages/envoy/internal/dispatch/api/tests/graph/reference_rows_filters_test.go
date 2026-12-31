//go:build testhooks

package graph_test

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var referenceRowsRoutes = []string{"/api/v1/reference-rows", "/api/v2/reference-rows", "/api/v1/reference-row-count", "/api/v2/reference-row-count"}

func readReferenceRowsKinds(t *testing.T, handler http.Handler, route, issue string, kinds, nodeKinds []string) (int, []byte) {
	t.Helper()
	query := apitest.ReferenceRowsQuery("dispatch://"+issue, "header")
	query["kind"], query["node_kind"] = kinds, nodeKinds
	response := testserver.ListRead(t, handler, route+"?"+query.Encode(), apitest.ListReadOptions{})
	return response.Code, slices.Clone(response.Body.Bytes())
}

func requireReferenceRowsHold(t *testing.T, route string, status int, body []byte, want ...string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("GET %s: %d %s, want 200", route, status, body)
	}
	if !strings.HasSuffix(route, "/reference-rows") {
		if count := apitest.DecodeAnswer[graph.ReferencedByCountV2ForTest](t, body).Count; count != len(want) {
			t.Fatalf("GET %s answers %s, want a count of %d", route, body, len(want))
		}
		return
	}
	page := apitest.DecodeAnswer[referenceRowsPage](t, body)
	held := []string{}
	for _, edge := range decodeReferenceRowsEdges(t, page.Items) {
		held = append(held, edge.name())
	}
	if !slices.Equal(held, want) || page.More || (len(page.Sources) == 0) != (len(want) == 0) {
		t.Fatalf("GET %s answers %s, want the rows %v and no row after them", route, body, want)
	}
}

func newReferenceRowsKindsSeed(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	issue := apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Kinds read"}, "alice").Key
	child := apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Its child", "parent": issue}, "alice").Key
	return handler, issue, "child_of issue/" + child
}

func TestReferencedByRoutesSkipAKindTheBuildDoesNotRead(t *testing.T) {
	t.Parallel()
	handler, issue, row := newReferenceRowsKindsSeed(t)
	for _, route := range referenceRowsRoutes {
		status, known := readReferenceRowsKinds(t, handler, route, issue, []string{"child_of"}, []string{"issue"})
		requireReferenceRowsHold(t, route, status, known, row)
		status, mixed := readReferenceRowsKinds(t, handler, route, issue, []string{"unknown_kind,child_of,other_unknown"}, []string{"issue,unknown_kind"})
		if status != http.StatusOK || !bytes.Equal(mixed, known) {
			t.Errorf("GET %s naming unknown kinds beside child_of and issue answers %d\n  %s\nand naming child_of and issue alone\n  %s", route, status, mixed, known)
		}
		for _, kinds := range [][2][]string{
			{{"unknown_kind"}, {"issue"}},
			{{"child_of"}, {"unknown_kind"}},
			{{"unknown_kind", "other_unknown"}, {"unknown_kind"}},
		} {
			status, body := readReferenceRowsKinds(t, handler, route, issue, kinds[0], kinds[1])
			requireReferenceRowsHold(t, route, status, body)
		}
		for _, kinds := range [][2][]string{{{" , "}, {"issue"}}, {{"child_of"}, {","}}} {
			query := apitest.ReferenceRowsQuery("dispatch://"+issue, "header")
			query["kind"], query["node_kind"] = kinds[0], kinds[1]
			response := testserver.ListRead(t, handler, route+"?"+query.Encode(), apitest.ListReadOptions{})
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("GET %s naming only blank kinds %v: %d %s, want 400 INVALID_QUERY", route, kinds, response.Code, response.Body.String())
			}
		}
	}
}

func TestReferencedByRoutesReadTheInstalledSchemasLinkKinds(t *testing.T) {
	handler, issue, row := newReferenceRowsKindsSeed(t)
	read := func(installed string) {
		t.Helper()
		for _, route := range referenceRowsRoutes {
			status, known := readReferenceRowsKinds(t, handler, route, issue, []string{"child_of"}, []string{"issue"})
			requireReferenceRowsHold(t, route, status, known, row)
			if status, mixed := readReferenceRowsKinds(t, handler, route, issue, []string{"child_of,supports"}, []string{"issue"}); status != http.StatusOK || !bytes.Equal(mixed, known) {
				t.Errorf("GET %s naming child_of and supports %s answers %d\n  %s\nand naming child_of alone\n  %s", route, installed, status, mixed, known)
			}
			status, alone := readReferenceRowsKinds(t, handler, route, issue, []string{"supports"}, []string{"issue"})
			requireReferenceRowsHold(t, route, status, alone)
		}
	}
	read("before any installed type declares it")
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(pmdoc.BlockAttributes{
		{Name: "supports", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList}},
	}))
	read("once the installed claim declares it")
}

func TestReferencedByRoutesReadARepeatedKindAsOneMember(t *testing.T) {
	t.Parallel()
	handler, issue, row := newReferenceRowsKindsSeed(t)
	for _, route := range referenceRowsRoutes {
		status, once := readReferenceRowsKinds(t, handler, route, issue, []string{"child_of"}, []string{"issue"})
		requireReferenceRowsHold(t, route, status, once, row)
		status, repeated := readReferenceRowsKinds(t, handler, route, issue,
			[]string{strings.Repeat("child_of,unknown_kind,", 4096), " child_of "}, []string{strings.Repeat("issue,,", 4096), " issue "})
		if status != http.StatusOK || !bytes.Equal(repeated, once) {
			t.Errorf("GET %s naming child_of and issue thousands of times answers %d\n  %s\nand naming each once\n  %s", route, status, repeated, once)
		}
	}
}

func TestReferencedByRoutesRefuseASessionOtherThanTheCredentialProved(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, rig.Handler, "ACME")
	reference := "dispatch://" + apitest.CreateAdvancingIssue(t, rig.Handler, map[string]any{"project": "ACME", "title": "Session read"}, "alice").Key
	caller := testserver.NewBrokerCaller(t)
	for _, person := range []bool{false, true} {
		token := fmt.Sprintf("a-token-that-reads-the-list-as-a-person-%t", person)
		answer := apitest.LiveJobPublicToken(caller.Jkt)
		if person {
			answer = apitest.PersonScopedTokenAnswer(caller.Jkt)
		}
		rig.Broker.Says(token, answer)
		for _, route := range referenceRowsRoutes {
			for _, session := range []string{"", " " + apitest.BrokerTestSession + " ", "another-session"} {
				query := apitest.ReferenceRowsQuery(reference, "header")
				if session != "" {
					query.Set("session", session)
				}
				response := rig.Serve(caller.Presenting(t, http.MethodGet, route+"?"+query.Encode(), token, nil))
				if session != "another-session" {
					if response.Code != http.StatusOK {
						t.Errorf("GET %s on the token of a person %t naming the session %q: %d %s, want 200", route, person, session, response.Code, response.Body.String())
					}
					continue
				}
				if code, words := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" ||
					!strings.Contains(words, "/api/v1/whoami") || strings.Contains(words, apitest.BrokerTestSession) {
					t.Errorf("GET %s on the token of a person %t naming another session: %d %s, want 403 ACTOR_SESSION_MISMATCH pointing at whoami",
						route, person, response.Code, response.Body.String())
				}
			}
		}
	}
	for _, route := range referenceRowsRoutes {
		query := apitest.ReferenceRowsQuery(reference, "header")
		query.Set("session", "another-session")
		if response := testserver.ListRead(t, rig.Handler, route+"?"+query.Encode(), apitest.ListReadOptions{}); response.Code != http.StatusOK {
			t.Errorf("GET %s from alice's browser naming a session: %d %s, want 200", route, response.Code, response.Body.String())
		}
	}
}

func TestReferencedByCountReadsTheIssuesRowAndNotItsNode(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	handler, _, _, _ := referenceRowsParentFixture(t, testserver.TestServerOptions{Tracer: counter})
	loadsTheIssuesNode := func(statements []string) bool {
		return slices.ContainsFunc(statements, func(statement string) bool {
			return strings.Contains(statement, "select "+refs.IssueNodesTag)
		})
	}
	traced := func(target, login string) ([]string, int, string) {
		t.Helper()
		counter.Take()
		response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Login: login, Counted: true})
		trips, batched := counter.TakeBatched()
		return append(trips, batched...), response.Code, response.Body.String()
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, surface := range []string{"header", "details"} {
			for _, read := range []struct {
				issue, login string
				status       int
			}{
				{"ACME-1", "bob", http.StatusOK},
				{"ACME-404", "bob", http.StatusNotFound},
				{"PRIV-1", "bob", http.StatusNotFound},
				{"PRIV-1", "alice", http.StatusOK},
			} {
				target := prefix + "/reference-row-count?" + apitest.ReferenceRowsQuery("dispatch://"+read.issue, surface).Encode()
				statements, status, body := traced(target, read.login)
				if status != read.status {
					t.Errorf("GET %s as %s: %d %s, want %d", target, read.login, status, body, read.status)
				}
				if len(statements) == 0 {
					t.Fatalf("GET %s as %s recorded no statement", target, read.login)
				}
				if loadsTheIssuesNode(statements) {
					t.Errorf("GET %s as %s loaded the issue's node:\n%s", target, read.login, strings.Join(statements, "\n----\n"))
				}
			}
		}
		target := prefix + "/reference-rows?" + apitest.ReferenceRowsQuery("dispatch://ACME-1", "header").Encode()
		if statements, status, body := traced(target, "bob"); status != http.StatusOK || !loadsTheIssuesNode(statements) {
			t.Fatalf("control: GET %s as bob: %d %s, and loaded the issue's node %t; want 200 and the node read", target, status, body, loadsTheIssuesNode(statements))
		}
	}
}

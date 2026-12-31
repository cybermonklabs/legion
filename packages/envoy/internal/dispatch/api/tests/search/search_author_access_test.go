//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	vaultOnlyAuthor = "carol@example.com"
	noSuchAuthor    = "nobody@example.com"
	publicAuthor    = "alice"
)

type authorRead struct{ name, target string }

func authorReads(route string) []authorRead {
	word := url.QueryEscape(apitest.ProjectAccessWord)
	return []authorRead{
		{route + " the word", route + "?q=" + word},
		{route + " the word, keywords only", route + "?q=" + word + "&keywords_only=true"},
		{route + " a phrase no item holds", route + "?q=" + url.QueryEscape(`"nowhere `+apitest.ProjectAccessWord+`"`)},
	}
}

type authorAsk struct{ target, reader, author string }

func authorAsks(target string) []authorAsk {
	var asks []authorAsk
	for _, reader := range []string{"bob", "agent"} {
		asks = append(asks, authorAsk{target, reader, vaultOnlyAuthor}, authorAsk{target, reader, noSuchAuthor}, authorAsk{target, reader, publicAuthor})
	}
	return append(asks, authorAsk{target, "alice", vaultOnlyAuthor}, authorAsk{target, "alice", publicAuthor}, authorAsk{target, "agent-wide", vaultOnlyAuthor})
}

func seedAuthorOfOnlyVault(t *testing.T) (testserver.ProjectAccessFixture, []string) {
	t.Helper()
	f := testserver.SeedProjectAccess(t, true)
	deps := *api.ServerDepsForTest(f.Served)
	testserver.SeedMember(t, f.Database, deps, vaultOnlyAuthor, "full", "VAULT")
	title, spec := "The "+apitest.ProjectAccessWord+" ledger", "Who keeps the "+apitest.ProjectAccessWord+" ledger."
	created := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "VAULT", "title": title, "spec": spec, "force": true}, vaultOnlyAuthor)
	if created.Code != http.StatusCreated {
		t.Fatalf("carol creates an issue in VAULT: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	comment := apitest.CreateThreadComment(t, f.Handler, "VAULT-1", map[string]any{"body": "Carol counted the " + apitest.ProjectAccessWord + "."}, vaultOnlyAuthor)
	message := apitest.CreateIssueMessage(t, f.Handler, "VAULT-1", map[string]any{"body": "The " + apitest.ProjectAccessWord + " left with carol."}, vaultOnlyAuthor)
	asked := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/VAULT-1/asks",
		map[string]any{"question": "Who moved the " + apitest.ProjectAccessWord + "?"}, vaultOnlyAuthor)
	if asked.Code != http.StatusCreated {
		t.Fatalf("carol asks on VAULT-1: status=%d body=%s", asked.Code, asked.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, asked).ID
	f.Embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = apitest.AngledVector(0.9, 40)
	testserver.WindowOwedOwners(t, deps)
	for at, window := range [][2]string{{"comment_block", "comment/" + comment.ID}, {"message_block", "message/" + message.ID}, {"ask_part", "ask/" + ask}} {
		apitest.EmbedWindowsAs(t, f.Database, f.Embedder, window[0], window[1], apitest.AngledVector(0.9, 41+at))
	}
	apitest.ProcessAllPending(t, f.Database, f.Embedder)
	apitest.DrainSearchItems(t, context.Background(), f.Database)
	testserver.AwaitBackgroundWrites(t, f.Served)
	testserver.SafeHorizon(t, f.Served)
	return f, []string{"issue " + issue.Key, "comment " + comment.ID, "message " + message.ID, "ask " + ask}
}

func requireAuthorOfOnlyVaultIsNobody(t *testing.T, f testserver.ProjectAccessFixture, carols []string, reads []authorRead) {
	t.Helper()
	var asks []authorAsk
	var calls []testserver.ProjectAccessCall
	for _, read := range reads {
		for _, ask := range authorAsks(read.target) {
			asks = append(asks, ask)
			calls = append(calls, testserver.ProjectAccessCall{Method: http.MethodGet, Target: ask.target + "&author=" + url.QueryEscape(ask.author), Login: ask.reader})
		}
	}
	const asksAtOnce = 8
	readings := map[authorAsk]testserver.SearchReading{}
	for at, response := range f.ServeAtOnce(t, asksAtOnce, calls) {
		readings[asks[at]] = testserver.ReadSearchAnswer(t, calls[at].Target, response)
	}
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			for _, ask := range authorAsks(read.target) {
				reading := readings[ask]
				if reading.Status != http.StatusOK {
					t.Fatalf("%s's search by %s answers %d %v", ask.reader, ask.author, reading.Status, reading.Body)
				}
				filters, _ := reading.Body["filters"].(map[string]any)
				if filters["author"] != ask.author {
					t.Errorf("%s's search by %s answers the filters %v, want the author asked", ask.reader, ask.author, filters)
				}
				delete(filters, "author")
			}
			for _, reader := range []string{"bob", "agent", "alice"} {
				public := readings[authorAsk{read.target, reader, publicAuthor}]
				if !slices.ContainsFunc(public.Hits, func(hit testserver.SearchReadingHit) bool { return hit.Project == "OPEN" }) {
					t.Errorf("%s's search by alice reads %v, want a hit of OPEN: this search answers %s nothing at all", reader, public.Hits, reader)
				}
			}
			for _, reader := range []string{"bob", "agent"} {
				carol, nobody := readings[authorAsk{read.target, reader, vaultOnlyAuthor}], readings[authorAsk{read.target, reader, noSuchAuthor}]
				if len(nobody.Hits) != 0 || nobody.Body["total"] != float64(0) || nobody.Body["reachable"] != float64(0) {
					t.Errorf("%s's search by a login nobody has reads %v, total %v, reachable %v; want no hit and 0 for both", reader, nobody.Hits, nobody.Body["total"], nobody.Body["reachable"])
				}
				if !reflect.DeepEqual(carol.Body, nobody.Body) {
					t.Errorf("%s's search by carol answers\n%v\nand by a login nobody has\n%v", reader, carol.Body, nobody.Body)
				}
				if !reflect.DeepEqual(carol.Header, nobody.Header) {
					t.Errorf("%s's search by carol answers the headers\n%v\nand by a login nobody has\n%v", reader, carol.Header, nobody.Header)
				}
			}
			for _, reader := range []string{"alice", "agent-wide"} {
				member := readings[authorAsk{read.target, reader, vaultOnlyAuthor}]
				for _, item := range carols {
					if !slices.ContainsFunc(member.Hits, func(hit testserver.SearchReadingHit) bool { return hit.Kind+" "+hit.ID == item }) {
						t.Errorf("%s's search by carol reads %v, want carol's %s among them", reader, member.Hits, item)
					}
				}
			}
		})
	}
}

// TestAnAuthorWhoWroteOnlyInAPrivateProjectIsNobodyToAnOutsider: the author filter is a name whose
// form alone the request checks (parseSearchFilters, searchParametersV2), so carol, who wrote only in
// VAULT, is nobody to those who may not read VAULT: bob, a full member, and alice's agent, whose token
// names OPEN alone. A search by carol answers each of them what a search by a login nobody has answers,
// in the status, the headers and every field of the body (hits, counts, reachable, marks, the query's
// reading, the filters), in each route, at the present, by keywords alone, for a phrase no item holds
// (the wider second read) and, on the routes that take as_of, at a past time. Only what differs by
// nature differs: the fields testserver.SearchAnswerOwnFields names and the author the answer names as
// asked. The same search by alice answers each of the three a hit of OPEN, so the equal answers are no
// two empty ones from a search that answers nothing, and alice, and her agent whose token names VAULT
// too, read each of carol's items in the search by carol.
// If this test fails because it is brittle, delete it.
func TestAnAuthorWhoWroteOnlyInAPrivateProjectIsNobodyToAnOutsider(t *testing.T) {
	t.Parallel()
	f, carols := seedAuthorOfOnlyVault(t)
	cut := apitest.DatabaseCut(t, f.Database)
	apitest.FillTextVersionsPast(t, f.Database, cut)
	var reads []authorRead
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		reads = append(reads, authorReads(route)...)
	}
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
		for _, read := range authorReads(route)[:2] {
			reads = append(reads, authorRead{"at the cut: " + read.name, testserver.WithAsOf(t, read.target, cut)})
		}
	}
	requireAuthorOfOnlyVaultIsNobody(t, f, carols, reads)
}

// TestAnAuthorWhoWroteOnlyInAPrivateProjectIsNobodyToAnOutsiderWithoutTheAuthorIndex: while no index
// of authors is built (search_items_author, and search_items_project_kind_author where the server has
// one), a search by an author counts and reads that author's items with no index of authors, and carol
// is still nobody to bob and to alice's agent in each route, as
// TestAnAuthorWhoWroteOnlyInAPrivateProjectIsNobodyToAnOutsider holds with the index.
// If this test fails because it is brittle, delete it.
func TestAnAuthorWhoWroteOnlyInAPrivateProjectIsNobodyToAnOutsiderWithoutTheAuthorIndex(t *testing.T) {
	t.Parallel()
	f, carols := seedAuthorOfOnlyVault(t)
	dropSearchIndex(t, f.Database, store.SearchAuthorIndex)
	apitest.SeedExec(t, f.Database, "drop the index of authors by project and kind", "drop index if exists search_items_project_kind_author")
	f.Served.SearchReadSettled.Store(nil)
	if read, err := f.Database.SearchRead(context.Background(), f.Database.Pool); err != nil || !read.Missing.Has(store.SearchAuthorIndex) {
		t.Fatalf("the search's read of its indexes answers %+v, %v; want %s missing", read, err, store.SearchAuthorIndex)
	}
	var reads []authorRead
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		reads = append(reads, authorReads(route)...)
	}
	requireAuthorOfOnlyVaultIsNobody(t, f, carols, reads)
}

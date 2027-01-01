//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	vaultOnlyAuthor = "carol@example.com"
	noSuchAuthor    = "nobody@example.com"
	publicAuthor    = "alice"
)

type authorRead struct{ name, target string }

type authorReadsOfRoute struct{ word, keywordsOnly, phrase authorRead }

func authorReads(route string) authorReadsOfRoute {
	word := url.QueryEscape(apitest.ProjectAccessWord)
	return authorReadsOfRoute{
		word:         authorRead{route + " the word", route + "?q=" + word},
		keywordsOnly: authorRead{route + " the word, keywords only", route + "?q=" + word + "&keywords_only=true"},
		phrase:       authorRead{route + " a phrase no item holds", route + "?q=" + url.QueryEscape(`"nowhere `+apitest.ProjectAccessWord+`"`)},
	}
}

func (reads authorReadsOfRoute) all() []authorRead {
	return []authorRead{reads.word, reads.keywordsOnly, reads.phrase}
}

type authorAsk struct{ target, reader, author string }

func authorAsks(target string) []authorAsk {
	var asks []authorAsk
	for _, reader := range []string{"bob", "agent"} {
		asks = append(asks, authorAsk{target, reader, vaultOnlyAuthor}, authorAsk{target, reader, noSuchAuthor}, authorAsk{target, reader, publicAuthor})
	}
	return append(asks, authorAsk{target, "alice", vaultOnlyAuthor}, authorAsk{target, "alice", publicAuthor}, authorAsk{target, "agent-wide", vaultOnlyAuthor})
}

func (ask authorAsk) path() string { return ask.target + "&author=" + url.QueryEscape(ask.author) }

const authorAsksServedAtOnce = 8

func serveAuthorAsks(t *testing.T, f testserver.ProjectAccessFixture, asks []authorAsk) []*httptest.ResponseRecorder {
	t.Helper()
	responses := make([]*httptest.ResponseRecorder, len(asks))
	free := make(chan struct{}, authorAsksServedAtOnce)
	for range authorAsksServedAtOnce {
		free <- struct{}{}
	}
	done := make(chan struct{}, len(asks))
	for at, ask := range asks {
		testwait.Receive(t, "a place to serve one more of the searches side by side", free)
		request, response := f.Request(t, http.MethodGet, ask.path(), ask.reader, nil), httptest.NewRecorder()
		responses[at] = response
		go func() {
			f.Handler.ServeHTTP(response, request)
			done <- struct{}{}
			free <- struct{}{}
		}()
	}
	for range asks {
		testwait.Receive(t, "the answer to one of the searches served side by side", done)
	}
	return responses
}

type authorReading struct {
	status int
	header http.Header
	body   map[string]any
	answer apitest.ProjectAccessAnswer
}

func readAuthorAnswer(t *testing.T, ask authorAsk, response *httptest.ResponseRecorder) authorReading {
	t.Helper()
	reading := authorReading{status: response.Code, header: response.Header().Clone()}
	if err := json.Unmarshal(response.Body.Bytes(), &reading.body); err != nil {
		t.Fatalf("decode %s's search by %s: %v\n%s", ask.reader, ask.author, err, response.Body.String())
	}
	apitest.DropFreshSearchMembers(reading.body)
	if response.Code == http.StatusOK {
		reading.answer = testserver.SearchAnswerOf(t, ask.target, response)
	}
	return reading
}

func (reading authorReading) hitProjects() []string {
	var projects []string
	for named := range slices.Chunk(reading.answer.Named, 3) {
		prefix, _, _ := strings.Cut(named[1], "-")
		projects = append(projects, cmp.Or(named[0], prefix))
	}
	return projects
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
	for _, read := range reads {
		asks = append(asks, authorAsks(read.target)...)
	}
	readings := map[authorAsk]authorReading{}
	for at, response := range serveAuthorAsks(t, f, asks) {
		readings[asks[at]] = readAuthorAnswer(t, asks[at], response)
	}
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			for _, ask := range authorAsks(read.target) {
				reading := readings[ask]
				if reading.status != http.StatusOK {
					t.Fatalf("%s's search by %s answers %d %v", ask.reader, ask.author, reading.status, reading.body)
				}
				if degraded, _ := reading.body["degraded"].(string); degraded != "" {
					t.Errorf("%s's search by %s is marked degraded %q, want a full read", ask.reader, ask.author, degraded)
				}
				filters, _ := reading.body["filters"].(map[string]any)
				if filters["author"] != ask.author {
					t.Errorf("%s's search by %s answers the filters %v, want the author asked", ask.reader, ask.author, filters)
				}
				delete(filters, "author")
			}
			for _, reader := range []string{"bob", "agent", "alice"} {
				public := readings[authorAsk{read.target, reader, publicAuthor}]
				projects := public.hitProjects()
				if !slices.Contains(projects, "OPEN") {
					t.Errorf("%s's search by alice reads %v, want a hit of OPEN: this search answers %s nothing at all", reader, public.answer.Hits, reader)
				}
				for at, project := range projects {
					if reader != "alice" && project != "OPEN" {
						t.Errorf("%s's search by alice reads %s of %q, want hits of OPEN alone", reader, public.answer.Hits[at], project)
					}
				}
			}
			for _, reader := range []string{"bob", "agent"} {
				carol, nobody := readings[authorAsk{read.target, reader, vaultOnlyAuthor}], readings[authorAsk{read.target, reader, noSuchAuthor}]
				if len(nobody.answer.Hits) != 0 || nobody.body["total"] != float64(0) || nobody.body["reachable"] != float64(0) {
					t.Errorf("%s's search by a login nobody has reads %v, total %v, reachable %v; want no hit and 0 for both", reader, nobody.answer.Hits, nobody.body["total"], nobody.body["reachable"])
				}
				if !reflect.DeepEqual(carol.body, nobody.body) {
					t.Errorf("%s's search by carol answers\n%v\nand by a login nobody has\n%v", reader, carol.body, nobody.body)
				}
				if !reflect.DeepEqual(carol.header, nobody.header) {
					t.Errorf("%s's search by carol answers the headers\n%v\nand by a login nobody has\n%v", reader, carol.header, nobody.header)
				}
			}
			for _, reader := range []string{"alice", "agent-wide"} {
				member := readings[authorAsk{read.target, reader, vaultOnlyAuthor}]
				for _, item := range carols {
					if !slices.Contains(member.answer.Hits, item) {
						t.Errorf("%s's search by carol reads %v, want carol's %s among them", reader, member.answer.Hits, item)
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
// no hit and counts of 0, in the status, the headers and every field of the body (hits, counts,
// reachable, marks, the query's reading, the filters), in each route, at the present, by keywords
// alone, for a phrase no item holds (the wider second read) and, on the routes that take as_of, at a
// past time. Only what differs by nature differs: the fields apitest.DropFreshSearchMembers drops and
// the author the answer names as asked. No read is marked degraded. The same search by alice answers
// each of the three a hit of OPEN, so the equal answers are no two empty ones from a search that
// answers nothing; it answers bob and the agent hits of OPEN alone, though alice wrote in VAULT too.
// Alice, and her agent whose token names VAULT too, read each of carol's items in the search by carol.
// If this test fails because it is brittle, delete it.
func TestAnAuthorWhoWroteOnlyInAPrivateProjectIsNobodyToAnOutsider(t *testing.T) {
	t.Parallel()
	f, carols := seedAuthorOfOnlyVault(t)
	cut := apitest.DatabaseCut(t, f.Database)
	apitest.FillTextVersionsPast(t, f.Database, cut)
	var reads []authorRead
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		reads = append(reads, authorReads(route).all()...)
	}
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results"} {
		present := authorReads(route)
		for _, read := range []authorRead{present.word, present.keywordsOnly} {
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
	requireAuthorIndexMissing := func(when string) {
		t.Helper()
		if read, err := f.Database.SearchRead(context.Background(), f.Database.Pool); err != nil || !read.Missing.Has(store.SearchAuthorIndex) {
			t.Fatalf("%s, the search's read of its indexes answers %+v, %v; want %s missing", when, read, err, store.SearchAuthorIndex)
		}
		var built bool
		if err := f.Database.Pool.QueryRow(context.Background(), `select to_regclass('public.search_items_project_kind_author') is not null`).Scan(&built); err != nil || built {
			t.Fatalf("%s, search_items_project_kind_author is built: %t, %v; want it missing", when, built, err)
		}
	}
	requireAuthorIndexMissing("before the searches")
	var reads []authorRead
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		reads = append(reads, authorReads(route).all()...)
	}
	requireAuthorOfOnlyVaultIsNobody(t, f, carols, reads)
	requireAuthorIndexMissing("after the searches")
}

// TestAnAuthorFilterOfASearchFollowsTheAuthorShown reads by keywords and by meaning, with one keyword list and with one of each
// kind, with an index of authors and without one, since each of these reads takes the author by a path of its own.
func TestAnAuthorFilterOfASearchFollowsTheAuthorShown(t *testing.T) {
	t.Parallel()
	for name, searching := range map[string]apitest.SearchTestOptions{
		"a keyword list of each kind": {}, "one keyword list": {SearchOneKeywordList: true, SearchOneListRestricted: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			anAuthorFilterOfASearchFollowsTheAuthorShown(t, searching)
		})
	}
}

func anAuthorFilterOfASearchFollowsTheAuthorShown(t *testing.T, searching apitest.SearchTestOptions) {
	t.Helper()
	f := testserver.SeedProjectAccessOn(t, true, searching)
	daemon, noSuchDaemon := contracts.LegionDaemonSessionPrefix+"VAULT", contracts.LegionDaemonSessionPrefix+"NOPE"
	var entries []string
	for at, entry := range []struct{ kind, list, member, window string }{
		{"comment", "comments", "body", "comment_block"}, {"message", "messages", "body", "message_block"}, {"ask", "asks", "question", "ask_part"},
	} {
		written := apitest.BearerRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/OPEN-1/"+entry.list, map[string]any{
			entry.member: "The daemon's " + entry.kind + " on the " + apitest.ProjectAccessWord + ".", "actor": map[string]any{"kind": "session", "id": daemon},
		})
		if written.Code != http.StatusCreated {
			t.Fatalf("the daemon writes a %s in OPEN: status=%d body=%s", entry.kind, written.Code, written.Body.String())
		}
		id, _ := apitest.DecodeBody[map[string]any](t, written)["id"].(string)
		entries = append(entries, entry.kind+" "+id)
		testserver.WindowOwedOwners(t, *api.ServerDepsForTest(f.Served))
		apitest.EmbedWindowsAs(t, f.Database, f.Embedder, entry.window, entry.kind+"/"+id, apitest.AngledVector(0.9, 50+at))
	}
	apitest.ProcessAllPending(t, f.Database, f.Embedder)
	apitest.DrainSearchItems(t, t.Context(), f.Database)
	testserver.AwaitBackgroundWrites(t, f.Served)
	testserver.SafeHorizon(t, f.Served)
	hold := func(index string) {
		for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
			conditioned := authorRead{route + " the word and a phrase", route + "?q=" + url.QueryEscape(apitest.ProjectAccessWord+` "the `+apitest.ProjectAccessWord+`"`)}
			for _, read := range append(authorReads(route).all(), conditioned) {
				t.Run(read.name+index, func(t *testing.T) {
					var asks []authorAsk
					for _, reader := range []string{"bob", "agent", "alice", "agent-wide"} {
						asks = append(asks, authorAsk{read.target, reader, daemon}, authorAsk{read.target, reader, noSuchDaemon}, authorAsk{read.target, reader, noSuchAuthor})
					}
					readings, echoes := map[authorAsk]authorReading{}, map[authorAsk]any{}
					for at, response := range serveAuthorAsks(t, f, asks) {
						reading := readAuthorAnswer(t, asks[at], response)
						if reading.status != http.StatusOK || reading.answer.Degraded != "" {
							t.Fatalf("%s's search by %s answers %d %v, want a full read", asks[at].reader, asks[at].author, reading.status, reading.body)
						}
						filters, _ := reading.body["filters"].(map[string]any)
						echoes[asks[at]] = filters["author"]
						delete(filters, "author")
						readings[asks[at]] = reading
					}
					for _, reader := range []string{"bob", "agent"} {
						asked, unplaced := authorAsk{read.target, reader, daemon}, authorAsk{read.target, reader, noSuchDaemon}
						if by, nobody := readings[asked], readings[authorAsk{read.target, reader, noSuchAuthor}]; !reflect.DeepEqual(by, nobody) {
							t.Errorf("%s's search by the daemon answers\n%v\nand by a login that wrote nothing\n%v", reader, by, nobody)
						}
						if !reflect.DeepEqual(readings[asked], readings[unplaced]) || echoes[asked] != echoes[unplaced] {
							t.Errorf("%s's search by the daemon of another project answers\n%v %v\nand by one that does not exist\n%v %v", reader, echoes[asked], readings[asked], echoes[unplaced], readings[unplaced])
						}
					}
					for _, reader := range []string{"alice", "agent-wide"} {
						hits := readings[authorAsk{read.target, reader, daemon}].answer.Hits
						for _, entry := range entries {
							if !slices.Contains(hits, entry) {
								t.Errorf("%s's search by the daemon reads %v, want %s among them", reader, hits, entry)
							}
						}
					}
				})
			}
		}
	}
	hold("")
	dropSearchIndex(t, f.Database, store.SearchAuthorIndex)
	apitest.SeedExec(t, f.Database, "drop the index of authors by project and kind", "drop index if exists search_items_project_kind_author")
	f.Served.SearchReadSettled.Store(nil)
	hold(", without the index of authors")
}

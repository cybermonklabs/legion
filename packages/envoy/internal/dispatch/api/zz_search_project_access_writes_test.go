package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotReadInItsChecksAndWrites: the meaning
// statement no route sends, a keyword search over issues written after the seed, search coverage,
// the related-item check, the answerer and the checks of a new ask and a new ask block hold every
// item to the projects their caller may read now, on the fixture of
// TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead. It seeds a fixture of its own, since its
// subtests write issues, asks and ask blocks, which would change the counts the reads there compare
// with the counts of a fixture where VAULT was never written.
// It is the one test of this file, whose name sorts after every other test file of the package: the
// api_test shards place each test by its index in -test.list (bazel/go/wrapper.sh), which follows
// the file order, so a test added here moves no other test to another shard.
// If this test fails because it is brittle, delete it.
func TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotReadInItsChecksAndWrites(t *testing.T) {
	t.Parallel()
	held := seedProjectAccess(t, true)
	absent := seedProjectAccess(t, false)
	vault := held.items["VAULT"]
	requireVaultWalkCrowd(t, held.database)

	t.Run("the filtered branch no route sends", func(t *testing.T) {
		ctx := context.Background()
		bob := model.Actor{Kind: "user", ID: "bob"}
		answer := func(fixture projectAccessFixture, project string, scoped bool) statementAnswer {
			t.Helper()
			viewer, err := access.Resolve(ctx, fixture.database.Pool, model.BrowserActor("bob"))
			if err != nil {
				t.Fatalf("resolve what bob may read: %v", err)
			}
			parameters := searchParameters{text: projectAccessWord, project: project, status: "triage",
				limit: searchMaxLimit, who: bob, viewer: viewer}
			statement := parameters.kinds.statements().meaningEvery
			if scoped {
				statement = parameters.kinds.statements().meaningScoped
			}
			arguments := presentMeaningArguments(t, ctx, fixture.database, parameters, queryVector(), fixture.served.deps.Embedder.Identity())
			return readStatementAnswer(t, ctx, fixture.database, statement, arguments, nil)
		}
		vaultItems := make([]string, 0, len(vault))
		for _, item := range vault {
			vaultItems = append(vaultItems, strings.Replace(item, " ", "/", 1))
		}
		every, never := answer(held, "", false), answer(absent, "", false)
		if leaked := slices.DeleteFunc(slices.Clone(every.items), func(item string) bool { return !slices.Contains(vaultItems, item) }); len(leaked) > 0 {
			t.Errorf("the statement of every project, filtered by status, answers bob VAULT's %v", leaked)
		}
		if every.total != never.total || every.reachable != never.reachable || len(every.items) != len(never.items) {
			t.Errorf("the statement of every project, filtered by status, answers bob %d items, total %d, reachable %d; where VAULT was never written %d, %d, %d",
				len(every.items), every.total, every.reachable, len(never.items), never.total, never.reachable)
		}
		if scoped := answer(held, "VAULT", true); len(scoped.items) != 0 || scoped.total != 0 {
			t.Errorf("the statement of VAULT, filtered by status, answers bob %v, total %d, want nothing", scoped.items, scoped.total)
		}
	})

	t.Run("any query word", func(t *testing.T) {
		open := createSearchIssue(t, held.handler, "OPEN", "grelk", "")
		secret := createSearchIssue(t, held.handler, "VAULT", "zarvex", "")
		target := "/api/v1/search?q=zarvex+grelk&keywords_only=true"
		bob, alice := held.search(t, target, "bob"), held.search(t, target, "alice")
		if !slices.Contains(bob.hits, "issue "+open) || slices.Contains(bob.hits, "issue "+secret) || namesVault(bob.named) {
			t.Errorf("bob's BM25 answer = %+v; want OPEN's matching issue and no VAULT item", bob)
		}
		if !slices.Contains(alice.hits, "issue "+open) || !slices.Contains(alice.hits, "issue "+secret) || alice.total <= bob.total {
			t.Errorf("alice's BM25 answer = %+v, bob's = %+v; want both issues and a greater total", alice, bob)
		}
	})

	t.Run("search coverage", func(t *testing.T) {
		for _, target := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
			if refused := dispatchRequest(t, held.handler, http.MethodGet, target, nil, "bob"); refused.Code != http.StatusNotFound ||
				!strings.Contains(refused.Body.String(), `"code":"NOT_FOUND"`) {
				t.Errorf("bob reads %s: status=%d body=%s, want 404 NOT_FOUND", target, refused.Code, refused.Body.String())
			}
			if answered := dispatchRequest(t, held.handler, http.MethodGet, target, nil, "alice"); answered.Code != http.StatusOK {
				t.Errorf("alice reads %s: status=%d body=%s, want 200", target, answered.Code, answered.Body.String())
			}
			if answered := dispatchRequest(t, absent.handler, http.MethodGet, target, nil, "bob"); answered.Code != http.StatusOK {
				t.Errorf("bob reads %s where no project is private: status=%d body=%s, want 200", target, answered.Code, answered.Body.String())
			}
		}
	})

	for _, route := range []string{"GET v1", "POST v1", "POST v2"} {
		t.Run("related "+route, func(t *testing.T) {
			refused, nobody := held.related(t, route, "VAULT", "bob"), held.related(t, route, "NOSUCH", "bob")
			if refused.Code != http.StatusNotFound || refused.Code != nobody.Code || refused.Body.String() != nobody.Body.String() {
				t.Errorf("bob's check of VAULT answers %d %s; of a project nobody holds %d %s",
					refused.Code, refused.Body.String(), nobody.Code, nobody.Body.String())
			}
			if own := held.related(t, route, "VAULT", "alice"); own.Code != http.StatusOK {
				t.Errorf("alice's check of VAULT: status=%d body=%s", own.Code, own.Body.String())
			} else if items := suggestionItems(decodeBody[displaymodel.Suggestions](t, own)); !namesVault(items) {
				t.Errorf("alice's check of VAULT offers %v, want VAULT's items", items)
			}
			bob := held.related(t, route, "OPEN", "bob")
			if bob.Code != http.StatusOK {
				t.Fatalf("bob's check of OPEN: status=%d body=%s", bob.Code, bob.Body.String())
			}
			offered := decodeBody[displaymodel.Suggestions](t, bob)
			if items := suggestionItems(offered); namesVault(items) {
				t.Errorf("bob's check of OPEN offers %v, which names VAULT", items)
			}
			if never := decodeBody[displaymodel.Suggestions](t, absent.related(t, route, "OPEN", "bob")); len(offered.Related) != len(never.Related) ||
				len(offered.OtherProjects) != len(never.OtherProjects) || offered.Search != never.Search {
				t.Errorf("bob's check of OPEN offers %v by %s; where VAULT was never written %v by %s",
					suggestionItems(offered), offered.Search, suggestionItems(never), never.Search)
			}
			if route == "GET v1" {
				return
			}
			alice := decodeBody[displaymodel.Suggestions](t, held.related(t, route, "OPEN", "alice"))
			if !slices.ContainsFunc(alice.OtherProjects, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Project == "VAULT" }) {
				t.Errorf("alice's check of OPEN offers the other projects' %v by %s, want VAULT's answered question",
					suggestionItems(alice), alice.Search)
			}
		})
	}

	t.Run("answerer", func(t *testing.T) {
		never := absent.asked(t, "bob")
		for _, reader := range []string{"bob", "token"} {
			hits := held.asked(t, reader)
			if len(hits) != len(never) {
				t.Errorf("the answerer's search for %s finds %d hits; where VAULT was never written %d", reader, len(hits), len(never))
			}
			for _, hit := range hits {
				if slices.Contains(vault, hit.Kind+" "+hit.ID) || strings.Contains(hit.Href, "VAULT") {
					t.Errorf("the answerer's search for %s finds VAULT's %s %s at %s", reader, hit.Kind, hit.ID, hit.Href)
				}
			}
		}
		alice := held.asked(t, "alice")
		for _, item := range vault {
			if !slices.ContainsFunc(alice, func(hit going.Hit) bool { return hit.Kind+" "+hit.ID == item }) {
				t.Errorf("the answerer's search for alice finds %v, want VAULT's %s among them", alice, item)
			}
		}
	})

	t.Run("an ask's check", func(t *testing.T) {
		for _, writer := range []string{"bob", "alice"} {
			response := dispatchRequest(t, held.handler, http.MethodPost, "/api/v1/issues/OPEN-1/asks",
				map[string]any{"question": projectAccessWord}, writer)
			if response.Code != http.StatusCreated {
				t.Fatalf("%s asks on OPEN-1: status=%d body=%s", writer, response.Code, response.Body.String())
			}
			offered := decodeBody[struct {
				Advice struct {
					Suggestions displaymodel.Suggestions `json:"suggestions"`
				} `json:"advice"`
			}](t, response).Advice.Suggestions
			if vaultOffered := namesVault(suggestionItems(offered)); vaultOffered != (writer == "alice") {
				t.Errorf("%s's ask on OPEN is offered %v by %s; want VAULT's answered question offered to alice alone",
					writer, suggestionItems(offered), offered.Search)
			}
		}
	})
	t.Run("an ask block's check", func(t *testing.T) {
		spec := strings.TrimPrefix(held.items["OPEN"][1], "document ")
		for _, writer := range []string{"bob", "alice"} {
			response := dispatchRequest(t, held.handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits",
				insertAtEnd(":::ask{#asked-by-"+writer+"}\n"+projectAccessWord+"\n:::"), writer)
			if response.Code != http.StatusOK {
				t.Fatalf("%s adds an ask block to OPEN-1's spec: status=%d body=%s", writer, response.Code, response.Body.String())
			}
			checks, present := decisionBlockChecksOf(t, response)
			if !present || len(checks) != 1 || checks[0].Suggestions == nil {
				t.Fatalf("%s's edit answers decision_block_checks %+v (present %t), want one with its suggestions", writer, checks, present)
			}
			offered := *checks[0].Suggestions
			if vaultOffered := namesVault(suggestionItems(offered)); vaultOffered != (writer == "alice") {
				t.Errorf("%s's ask block on OPEN-1's spec is offered %v by %s; want VAULT's answered question offered to alice alone",
					writer, suggestionItems(offered), offered.Search)
			}
		}
	})
}

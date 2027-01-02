//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type storedOpenedHit struct {
	Rank   int
	Kind   string
	ItemID string
}

func openedHitsOf(t *testing.T, database *store.Store, search string) []storedOpenedHit {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select rank, kind, item_id from search_opened_hits where search_id = $1::uuid order by opened_at, id`, search)
	if err != nil {
		t.Fatalf("read the opened hits of %s: %v", search, err)
	}
	defer rows.Close()
	var hits []storedOpenedHit
	for rows.Next() {
		var hit storedOpenedHit
		if err := rows.Scan(&hit.Rank, &hit.Kind, &hit.ItemID); err != nil {
			t.Fatalf("scan an opened hit: %v", err)
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the opened hits of %s: %v", search, err)
	}
	return hits
}

func requireOpenedHits(t *testing.T, database *store.Store, what, search string, want ...storedOpenedHit) {
	t.Helper()
	if got := openedHitsOf(t, database, search); !slices.Equal(got, want) {
		t.Fatalf("%s: the opened hits of the search are %+v, want %+v", what, got, want)
	}
}

func openedHitOf(hit displaymodel.SearchResult, rank int) map[string]any {
	return map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": rank}
}

func openHit(t *testing.T, handler http.Handler, search, login, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits", body, login, key)
}

func requireOpenedHitRefused(t *testing.T, what string, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if got, _ := testserver.RefusalOf(t, response); response.Code != code.Status() || got != code.Name() {
		t.Fatalf("%s answered %d %s, want %d %s", what, response.Code, response.Body.String(), code.Status(), code.Name())
	}
}

func openPageHit(t *testing.T, handler http.Handler, search string, page []displaymodel.SearchResult, kind, id string) *httptest.ResponseRecorder {
	t.Helper()
	return openHit(t, handler, search, "alice", uuid.NewString(), openedHitOf(displaymodel.SearchResult{Kind: kind, ID: id}, rankOnPage(t, page, kind, id)))
}

func rankOnPage(t *testing.T, page []displaymodel.SearchResult, kind, id string) int {
	t.Helper()
	place := slices.IndexFunc(page, func(hit displaymodel.SearchResult) bool { return hit.Kind == kind && hit.ID == id })
	if place < 0 {
		t.Fatalf("the search answered %v, want %s %s among its hits", resultKinds(page), kind, id)
	}
	return place + 1
}

func createSixIssuesNaming(t *testing.T, handler http.Handler, project, word string) {
	t.Helper()
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	for _, topic := range []string{"harbour wall", "tide tables", "pelican census", "storm shutters", "lamp oil", "fog signal"} {
		title := word + " " + topic
		if issue := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "spec": "Notes on " + strings.ToLower(title) + "."}, "alice"); issue.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, issue.Code, issue.Body.String())
		}
	}
}

func searchPage(t *testing.T, handler http.Handler, target string, want int) (string, []displaymodel.SearchResult) {
	t.Helper()
	response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", ""))
	id := apitest.SearchIDOf(t, target, response)
	page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if len(page.Results) < want {
		t.Fatalf("%s answered %d hits, want %d at least", target, len(page.Results), want)
	}
	return id, page.Results
}

func TestAnOpenedHitIsStoredOnlyForTheCallersOwnSearchAtItsRank(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "OPENED", "Lanternwick")
	search, hits := searchPage(t, handler, "/api/v1/search?q=lanternwick&limit=3", 3)
	later, laterHits := searchPage(t, handler, "/api/v1/search?q=lanternwick&offset=3&limit=3", 1)
	api.ServerDetachedForTest(served).Wait()

	opened := openHit(t, handler, search, "alice", uuid.NewString(), openedHitOf(hits[1], 2))
	if opened.Code != http.StatusCreated {
		t.Fatalf("alice's own second hit at rank 2 answered %d %s, want 201", opened.Code, opened.Body.String())
	}
	answer := apitest.DecodeBody[apisearch.SearchOpenedHitForTest](t, opened)
	if answer.SearchID != search || answer.Rank != 2 || answer.Kind != hits[1].Kind || answer.ID != hits[1].ID || answer.OpenedAt.IsZero() {
		t.Errorf("the stored hit is answered %+v, want search %s, rank 2, %s %s and the time it was opened", answer, search, hits[1].Kind, hits[1].ID)
	}
	stored := storedOpenedHit{Rank: 2, Kind: hits[1].Kind, ItemID: hits[1].ID}
	requireOpenedHits(t, database, "alice's own hit at its rank", search, stored)

	for _, row := range []struct {
		name   string
		search string
		login  string
		body   map[string]any
		code   apicode.Code
	}{
		{"another person's search", search, "bob", openedHitOf(hits[1], 2), apicode.SearchRecordNotYours},
		{"a kind and id not at that rank", search, "alice", openedHitOf(hits[0], 2), apicode.OpenedHitNotAtRank},
		{"a rank past the page", search, "alice", openedHitOf(laterHits[0], 4), apicode.OpenedHitNotAtRank},
		{"an id no search record has", uuid.NewString(), "alice", openedHitOf(hits[1], 2), apicode.SearchRecordNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := openHit(t, handler, row.search, row.login, uuid.NewString(), row.body)
			requireOpenedHitRefused(t, row.name, response, row.code)
			requireOpenedHits(t, database, "after "+row.name, search, stored)
			if row.search != search {
				requireOpenedHits(t, database, "after "+row.name, row.search)
			}
		})
	}

	t.Run("a search read at offset 3", func(t *testing.T) {
		requireOpenedHitRefused(t, "its first hit at rank 1, its place on the page",
			openHit(t, handler, later, "alice", uuid.NewString(), openedHitOf(laterHits[0], 1)), apicode.OpenedHitNotAtRank)
		requireOpenedHits(t, database, "its first hit at rank 1", later)
		if response := openHit(t, handler, later, "alice", uuid.NewString(), openedHitOf(laterHits[0], 4)); response.Code != http.StatusCreated {
			t.Fatalf("its first hit at rank 4 answered %d %s, want 201", response.Code, response.Body.String())
		}
		requireOpenedHits(t, database, "its first hit at rank 4", later, storedOpenedHit{Rank: 4, Kind: laterHits[0].Kind, ItemID: laterHits[0].ID})
	})
}

func TestAnOpenedHitBeforeItsSearchIsStoredIsStoredOnTheRetry(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "EARLY", "Lanternwick")
	release := apitest.HoldLock(t, database, "lock table search_records in share mode")
	search, hits := searchPage(t, handler, "/api/v1/search?q=lanternwick&limit=3", 1)
	apitest.AwaitLockWaiters(t, database, 1)
	body := openedHitOf(hits[0], 1)

	first := uuid.NewString()
	requireOpenedHitRefused(t, "the hit opened while the record waits", openHit(t, handler, search, "alice", first, body), apicode.SearchRecordNotFound)
	requireOpenedHits(t, database, "the hit opened while the record waits", search)

	release()
	api.ServerDetachedForTest(served).Wait()
	oneSearchRecord(t, database, "id = $1::uuid", search)

	retry := uuid.NewString()
	stored := storedOpenedHit{Rank: 1, Kind: hits[0].Kind, ItemID: hits[0].ID}
	for attempt := range 2 {
		what := fmt.Sprintf("the retry under a new key, sent %d time(s)", attempt+1)
		response := openHit(t, handler, search, "alice", retry, body)
		if response.Code != http.StatusCreated || apitest.Replayed(response) != (attempt > 0) {
			t.Fatalf("%s answered %d %s (replayed %v), want 201", what, response.Code, response.Body.String(), apitest.Replayed(response))
		}
		requireOpenedHits(t, database, what, search, stored)
	}

	again := openHit(t, handler, search, "alice", first, body)
	requireOpenedHitRefused(t, "the same body under the first key", again, apicode.SearchRecordNotFound)
	if !apitest.Replayed(again) {
		t.Errorf("the same body under the first key answered its 404 afresh, want the first answer replayed")
	}
	requireOpenedHits(t, database, "the same body under the first key", search, stored)
}

type sendAs func(method, target string, body any) *httptest.ResponseRecorder

func holderOf(t *testing.T, rig *testserver.BrokerTokenRig, machine *testserver.BrokerCaller, token string) sendAs {
	t.Helper()
	return func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		request := machine.Presenting(t, method, target, token, body)
		if method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		return rig.Serve(request)
	}
}

func signedInAs(t *testing.T, rig *testserver.BrokerTokenRig, login string) sendAs {
	t.Helper()
	return func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		if method != http.MethodGet {
			return apitest.KeyedRequest(t, rig.Handler, method, target, body, login, uuid.NewString())
		}
		return apitest.DispatchRequest(t, rig.Handler, method, target, body, login)
	}
}

type hitAddress struct{ internal bool }

func atEachHitAddress(t *testing.T, test func(t *testing.T, at hitAddress)) {
	t.Helper()
	for name, at := range map[string]hitAddress{"public": {}, "internal": {internal: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, at)
		})
	}
}

func (at hitAddress) sending(send sendAs) sendAs {
	if !at.internal {
		return send
	}
	return func(method, target string, body any) *httptest.ResponseRecorder {
		if record, opens := strings.CutSuffix(target, "/opened-hits"); opens {
			method, target = http.MethodPatch, strings.Replace(record, "/api/v2/", "/api/internal/", 1)
		}
		return send(method, target, body)
	}
}

func (at hitAddress) storedOfTwo(hit storedOpenedHit) []storedOpenedHit {
	if at.internal {
		return []storedOpenedHit{hit}
	}
	return []storedOpenedHit{hit, hit}
}

func searchPageAs(t *testing.T, rig *testserver.BrokerTokenRig, send sendAs, target string) (string, []displaymodel.SearchResult) {
	t.Helper()
	response := send(http.MethodGet, target, nil)
	search := apitest.SearchIDOf(t, target, response)
	api.ServerDetachedForTest(rig.Served).Wait()
	return search, apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results
}

func requireRefusedAsAWrongGuess(t *testing.T, rig *testserver.BrokerTokenRig, send sendAs, search, kind, id string, rank int) {
	t.Helper()
	hits := "/api/v2/search-records/" + search + "/opened-hits"
	wrong := send(http.MethodPost, hits, map[string]any{"kind": kind, "id": id + "-other", "rank": rank})
	requireOpenedHitRefused(t, "a wrong guess at the hidden hit's rank", wrong, apicode.OpenedHitNotAtRank)
	right := send(http.MethodPost, hits, map[string]any{"kind": kind, "id": id, "rank": rank})
	requireOpenedHitRefused(t, "the hidden hit at its rank", right, apicode.OpenedHitNotAtRank)
	_, wrongText := testserver.RefusalOf(t, wrong)
	if _, text := testserver.RefusalOf(t, right); text != wrongText {
		t.Errorf("the hidden hit is refused %q, want a wrong guess's %q", text, wrongText)
	}
	requireOpenedHits(t, rig.Database, "after a session that may not read the hit guessed twice", search)
}

func requireOpenedBy(t *testing.T, what string, send sendAs, search, kind, id string, rank int) {
	t.Helper()
	opened := send(http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits", map[string]any{"kind": kind, "id": id, "rank": rank})
	if opened.Code != http.StatusCreated {
		t.Fatalf("%s answered %d %s, want 201", what, opened.Code, opened.Body.String())
	}
}

func requireAnsweredAsNoRecord(t *testing.T, rig *testserver.BrokerTokenRig, send sendAs, what, search, kind, id string, rank int) {
	t.Helper()
	requireRefusedAsNoRecord(t, send, what, search, kind, id, rank)
	requireOpenedHits(t, rig.Database, what+": after its guesses", search)
}

func requireRefusedAsNoRecord(t *testing.T, send sendAs, what, search, kind, id string, rank int) {
	t.Helper()
	missing := uuid.NewString()
	none := send(http.MethodPost, "/api/v2/search-records/"+missing+"/opened-hits", map[string]any{"kind": kind, "id": id, "rank": rank})
	requireOpenedHitRefused(t, what+": an id no record has", none, apicode.SearchRecordNotFound)
	_, noneText := testserver.RefusalOf(t, none)
	for guess, body := range map[string]map[string]any{
		"the hit at its rank": {"kind": kind, "id": id, "rank": rank},
		"a wrong guess":       {"kind": kind, "id": id + "-other", "rank": rank},
		"a wrong rank":        {"kind": kind, "id": id, "rank": rank + 1},
	} {
		response := send(http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits", body)
		requireOpenedHitRefused(t, what+": "+guess, response, apicode.SearchRecordNotFound)
		if _, text := testserver.RefusalOf(t, response); strings.ReplaceAll(text, search, missing) != noneText {
			t.Errorf("%s: %s is refused %q, want the words of an id no record has, %q, but for the id", what, guess, text, noneText)
		}
	}
	unranked := map[string]any{"kind": kind, "id": id}
	its, absent := send(http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits", unranked), send(http.MethodPost, "/api/v2/search-records/"+missing+"/opened-hits", unranked)
	if its.Code < http.StatusBadRequest || its.Code != absent.Code || strings.ReplaceAll(its.Body.String(), search, missing) != absent.Body.String() {
		t.Errorf("%s: a hit without a rank answered %d %s, want the refusal of an id no record has, %d %s", what, its.Code, its.Body.String(), absent.Code, absent.Body.String())
	}
}

func TestAnOpenedHitTheCallersTokenMayNotReadIsRefusedAsAWrongGuess(t *testing.T) {
	t.Parallel()
	atEachHitAddress(t, func(t *testing.T, at hitAddress) {
		rig := testserver.NewBrokerTokenRig(t)
		seen := apitest.CreateInteractionIssue(t, rig.Handler, "SEEN", "Lanternwick harbour wall", "Notes on the harbour wall.")
		hidden := apitest.CreateInteractionIssue(t, rig.Handler, "HIDDEN", "Lanternwick tide tables", "Notes on the tide tables.")
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HIDDEN")
		machine := testserver.NewBrokerCaller(t)
		const session = "ses_a1a1a1a1a1a1"
		listing := func(token, project string) sendAs {
			answer := apitest.PersonScopedTokenAnswer(machine.Jkt)
			answer.Session, answer.Projects = session, []string{project}
			rig.Broker.Says(token, answer)
			return at.sending(holderOf(t, rig, machine, token))
		}
		reads, readsNot := listing("a-token-of-the-session-for-HIDDEN", "HIDDEN"), listing("a-token-of-the-session-for-SEEN", "SEEN")
		search, page := searchPageAs(t, rig, reads, "/api/v1/search?q=lanternwick")
		hiddenRank, seenRank := rankOnPage(t, page, "issue", hidden.Key), rankOnPage(t, page, "issue", seen.Key)

		requireRefusedAsAWrongGuess(t, rig, readsNot, search, "issue", hidden.Key, hiddenRank)
		requireOpenedBy(t, "the hit of SEEN, for the session's token that may not read HIDDEN,", readsNot, search, "issue", seen.Key, seenRank)
		requireOpenedBy(t, "the hit of HIDDEN, for the session's token that reads it,", reads, search, "issue", hidden.Key, hiddenRank)
		requireOpenedHits(t, rig.Database, "each hit opened by a token that may read it", search,
			storedOpenedHit{Rank: seenRank, Kind: "issue", ItemID: seen.Key}, storedOpenedHit{Rank: hiddenRank, Kind: "issue", ItemID: hidden.Key})
	})
}

func TestAnOpenedHitSentAtBothItsAddressesIsStoredOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	seen := apitest.CreateInteractionIssue(t, rig.Handler, "SEEN", "Lanternwick harbour wall", "Notes on the harbour wall.")
	hidden := apitest.CreateInteractionIssue(t, rig.Handler, "HIDDEN", "Lanternwick tide tables", "Notes on the tide tables.")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HIDDEN")
	machine := testserver.NewBrokerCaller(t)
	const reads, readsNot = "a-token-of-the-session-for-HIDDEN", "a-token-of-the-session-for-SEEN"
	for token, project := range map[string]string{reads: "HIDDEN", readsNot: "SEEN"} {
		answer := apitest.PersonScopedTokenAnswer(machine.Jkt)
		answer.Session, answer.Projects = "ses_a1a1a1a1a1a1", []string{project}
		rig.Broker.Says(token, answer)
	}
	search, page := searchPageAs(t, rig, holderOf(t, rig, machine, reads), "/api/v1/search?q=lanternwick")
	opens := func(token string, internal bool, id, key string) *httptest.ResponseRecorder {
		method, target := http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits"
		if internal {
			method, target = http.MethodPatch, "/api/internal/search-records/"+search
		}
		request := machine.Presenting(t, method, target, token, openedHitOf(displaymodel.SearchResult{Kind: "issue", ID: id}, rankOnPage(t, page, "issue", id)))
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}

	refused, again := opens(readsNot, false, hidden.Key, uuid.NewString()), opens(readsNot, true, hidden.Key, uuid.NewString())
	requireOpenedHitRefused(t, "the hit of HIDDEN, for a token that may not read it, at the internal address", again, apicode.OpenedHitNotAtRank)
	if again.Body.String() != refused.Body.String() {
		t.Errorf("the internal address refuses it with %s, want the public one's %s", again.Body.String(), refused.Body.String())
	}
	for _, hit := range []struct {
		token, id     string
		firstInternal bool
	}{{readsNot, seen.Key, false}, {reads, hidden.Key, true}} {
		key := uuid.NewString()
		first := opens(hit.token, hit.firstInternal, hit.id, key)
		if first.Code != http.StatusCreated || apitest.Replayed(first) {
			t.Errorf("the hit %s, first at the internal address: %t, answered %d %s (replayed: %t), want 201", hit.id, hit.firstInternal, first.Code, first.Body.String(), apitest.Replayed(first))
		}
		for _, internal := range []bool{hit.firstInternal, !hit.firstInternal} {
			apitest.RequireAnswerAgain(t, fmt.Sprintf("the hit %s again, at the internal address: %t,", hit.id, internal), first, opens(hit.token, internal, hit.id, key))
		}
	}
	requireOpenedHits(t, rig.Database, "two hits, each sent at both addresses", search,
		storedOpenedHit{Rank: rankOnPage(t, page, "issue", seen.Key), Kind: "issue", ItemID: seen.Key},
		storedOpenedHit{Rank: rankOnPage(t, page, "issue", hidden.Key), Kind: "issue", ItemID: hidden.Key})
}

func TestAnOpenedHitOfAConversationsCommentIsStoredForItsOwnSessionAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	for _, project := range []string{"HOME", "AWAY"} {
		apitest.CreateInteractionIssue(t, rig.Handler, project, project+" notes", "Notes.")
	}
	comment := apitest.SeedConversationFileComment(t, rig.Database)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HOME")
	machine := testserver.NewBrokerCaller(t)
	naming := func(session, project string) sendAs {
		answer := apitest.LiveNamedToken(machine.Jkt)
		answer.Session, answer.Projects = session, []string{project}
		rig.Broker.Says("a-token-of-"+session, answer)
		return holderOf(t, rig, machine, "a-token-of-"+session)
	}
	own, other := naming(apitest.ConversationSession, "HOME"), naming("ses_b2b2b2b2b2b2", "AWAY")
	search, page := searchPageAs(t, rig, own, "/api/v1/search?q=zebraquill&keywords_only=true")
	rank := rankOnPage(t, page, "comment", comment)

	requireAnsweredAsNoRecord(t, rig, other, "another session of the person", search, "comment", comment, rank)
	requireOpenedBy(t, "the comment on the conversation's file, for the conversation's session,", own, search, "comment", comment, rank)
	requireOpenedHits(t, rig.Database, "the hit opened by the conversation's session", search,
		storedOpenedHit{Rank: rank, Kind: "comment", ItemID: comment})
}

func TestAnOpenedHitOfASearchTheCallerMayNotListIsAnsweredAsNoRecord(t *testing.T) {
	t.Parallel()
	atEachHitAddress(t, func(t *testing.T, at hitAddress) {
		rig := testserver.NewBrokerTokenRig(t)
		open := apitest.CreateInteractionIssue(t, rig.Handler, "OPEN", "Lanternwick harbour wall", "Notes on the harbour wall.")
		apitest.CreateInteractionIssue(t, rig.Handler, "VAULT", "Lanternwick tide tables", "Notes on the tide tables.")
		apitest.SeedExec(t, rig.Database, "alice, a full member",
			`insert into people (email, member_kind) values ('alice', 'full') on conflict (email) do update set member_kind = excluded.member_kind`)
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
		machine := testserver.NewBrokerCaller(t)
		maker, other := at.sending(listingAgent(t, rig, machine, "ses_c3c3c3c3c3c3")), at.sending(listingAgent(t, rig, machine, "ses_b2b2b2b2b2b2", "OPEN"))
		alice := at.sending(signedInAs(t, rig, "alice"))
		search, page := searchPageAs(t, rig, maker, "/api/v1/search?q=lanternwick")
		rank := rankOnPage(t, page, "issue", open.Key)
		own, ownPage := searchPageAs(t, rig, alice, "/api/v1/search?q=lanternwick")
		ownRank := rankOnPage(t, ownPage, "issue", open.Key)

		requireAnsweredAsNoRecord(t, rig, other, "while VAULT is private, another agent of the person", search, "issue", open.Key, rank)
		requireOpenedBy(t, "while VAULT is private, the agent's hit on its own search", maker, search, "issue", open.Key, rank)
		requireOpenedBy(t, "while VAULT is private, alice's hit at her sign-in on her own search", alice, own, "issue", open.Key, ownRank)
		apitest.AccessWrite(t, rig.Database, "make VAULT public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(context.Background(), tx, rig.Deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		requireOpenedBy(t, "once VAULT is public, the other agent's hit", other, search, "issue", open.Key, rank)
		stored := storedOpenedHit{Rank: rank, Kind: "issue", ItemID: open.Key}
		requireOpenedHits(t, rig.Database, "the hits of the agent's search", search, at.storedOfTwo(stored)...)
		requireOpenedHits(t, rig.Database, "the hits of alice's search", own, storedOpenedHit{Rank: ownRank, Kind: "issue", ItemID: open.Key})
	})
}

// TestAPersonalTokenOrAServiceAccountOpensAHitOfItsOwnSearchWhileAProjectIsHiddenFromIt: VAULT is
// private and alice's, so bob, a full member, and a service account may not read it. bob's personal
// token, whose list names no project, and the service account each search over every project. A
// broker agent of bob is answered for a hit of the token's search as for a search id no record has,
// and so is bob's token for a hit of the service account's search; each stores none. The token and
// the service account each store their hit of their own search.
func TestAPersonalTokenOrAServiceAccountOpensAHitOfItsOwnSearchWhileAProjectIsHiddenFromIt(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	open := apitest.CreateInteractionIssue(t, rig.Handler, "OPEN", "Ferngallow harbour wall", "Notes on the harbour wall.")
	apitest.CreateInteractionIssue(t, rig.Handler, "VAULT", "Ferngallow tide tables", "Notes on the tide tables.")
	apitest.SeedExec(t, rig.Database, "alice and bob, full members",
		`insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full') on conflict (email) do update set member_kind = excluded.member_kind`)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
	bobToken := bearerOf(t, rig, apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's reader", nil).Token)
	service := bearerOf(t, rig, issuer.MintMethod(t, apitest.ServiceTokenAudience))
	machine := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(machine.Jkt)
	answer.Person, answer.Session = "bob", "ses_d4d4d4d4d4d4"
	rig.Broker.Says("a-token-of-bob", answer)
	bobAgent := holderOf(t, rig, machine, "a-token-of-bob")
	search, page := searchPageAs(t, rig, bobToken, "/api/v1/search?q=ferngallow")
	rank := rankOnPage(t, page, "issue", open.Key)
	serviceSearch, servicePage := searchPageAs(t, rig, service, "/api/v1/search?q=ferngallow")
	serviceRank := rankOnPage(t, servicePage, "issue", open.Key)
	if record := oneSearchRecord(t, rig.Database, "id = $1::uuid", serviceSearch); record.CallerKind != "service" {
		t.Fatalf("the service account's search is recorded for a caller of kind %s, want service", record.CallerKind)
	}

	requireAnsweredAsNoRecord(t, rig, bobAgent, "while VAULT is private, a broker agent of bob on his token's search", search, "issue", open.Key, rank)
	requireAnsweredAsNoRecord(t, rig, bobToken, "while VAULT is private, bob's token on the service account's search", serviceSearch, "issue", open.Key, serviceRank)
	requireOpenedBy(t, "while VAULT is private, bob's token on its own search", bobToken, search, "issue", open.Key, rank)
	requireOpenedBy(t, "while VAULT is private, the service account on its own search", service, serviceSearch, "issue", open.Key, serviceRank)
	requireOpenedHits(t, rig.Database, "the hits of bob's token's search", search, storedOpenedHit{Rank: rank, Kind: "issue", ItemID: open.Key})
	requireOpenedHits(t, rig.Database, "the hits of the service account's search", serviceSearch, storedOpenedHit{Rank: serviceRank, Kind: "issue", ItemID: open.Key})
}

func bearerOf(t *testing.T, rig *testserver.BrokerTokenRig, token string) sendAs {
	t.Helper()
	return func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewAgentRequest(t, method, target, body, token)
		if method == http.MethodPost {
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		return rig.Serve(request)
	}
}

func TestALimitedMemberOpensAHitOfTheirOwnSearch(t *testing.T) {
	t.Parallel()
	atEachHitAddress(t, func(t *testing.T, at hitAddress) {
		rig := testserver.NewBrokerTokenRig(t)
		const frank, carol, erin = "frank@example.com", "carol@example.com", "erin@example.com"
		roster := apitest.CreateInteractionIssue(t, rig.Handler, "ROSTER", "Quillmarsh roster notes", "Notes on the roster.")
		lost := apitest.CreateInteractionIssue(t, rig.Handler, "LOST", "Quillmarsh lost notes", "Notes on the lost things.")
		apitest.CreateInteractionIssue(t, rig.Handler, "VAULT", "Quillmarsh vault notes", "Notes on the vault.")
		apitest.SeedExec(t, rig.Database, "alice and erin, full members, and frank and carol, restricted members",
			`insert into people (email, member_kind) values ('alice', 'full'), ($1, 'restricted'), ($2, 'restricted'), ($3, 'full')
			on conflict (email) do update set member_kind = excluded.member_kind`, frank, carol, erin)
		by := model.Actor{Kind: "user", ID: "alice"}
		apitest.AccessWrite(t, rig.Database, "name frank on ROSTER and LOST, and carol on ROSTER", func(tx pgx.Tx) error {
			for _, listed := range []struct{ project, person string }{{"ROSTER", frank}, {"LOST", frank}, {"ROSTER", carol}} {
				if _, _, err := access.AddPrincipal(context.Background(), tx, rig.Deps.Events, listed.project, access.PrincipalPerson, listed.person, by); err != nil {
					return err
				}
			}
			return nil
		})
		maker, other, full := at.sending(signedInAs(t, rig, frank)), at.sending(signedInAs(t, rig, carol)), at.sending(signedInAs(t, rig, erin))
		bar, barPage := searchPageAs(t, rig, maker, "/api/v1/search?q=quillmarsh")
		barRank := rankOnPage(t, barPage, "issue", roster.Key)
		named, namedPage := searchPageAs(t, rig, maker, "/api/v1/search?q=quillmarsh&project=LOST")
		namedRank := rankOnPage(t, namedPage, "issue", lost.Key)
		keyed, keyedPage := searchPageAs(t, rig, maker, "/api/v1/search?kind=issue&q="+roster.Key)
		keyedRank := rankOnPage(t, keyedPage, "issue", roster.Key)
		lostKey, lostKeyPage := searchPageAs(t, rig, maker, "/api/v1/search?kind=issue&q="+lost.Key)
		lostKeyRank := rankOnPage(t, lostKeyPage, "issue", lost.Key)
		for _, id := range []string{keyed, lostKey} {
			if record := oneSearchRecord(t, rig.Database, "id = $1::uuid", id); record.Shape != searchkit.SearchShapeIssueKey {
				t.Fatalf("frank's search for an issue key has the shape %s, want %s", record.Shape, searchkit.SearchShapeIssueKey)
			}
		}

		requireAnsweredAsNoRecord(t, rig, other, "while every project is public, another restricted member on frank's search from the command bar", bar, "issue", roster.Key, barRank)
		hits := "/api/v2/search-records/" + bar + "/opened-hits"
		requireOpenedHitRefused(t, "while every project is public, a full member on frank's search from the command bar",
			full(http.MethodPost, hits, map[string]any{"kind": "issue", "id": roster.Key, "rank": barRank}), apicode.SearchRecordNotYours)
		requireOpenedBy(t, "while every project is public, frank's hit on his own search from the command bar", maker, bar, "issue", roster.Key, barRank)
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
		requireOpenedBy(t, "while VAULT is private, frank's hit on his own search from the command bar", maker, bar, "issue", roster.Key, barRank)
		requireOpenedBy(t, "while VAULT is private, frank's hit on his own search for ROSTER's key, with no project", maker, keyed, "issue", roster.Key, keyedRank)
		requireRefusedAsNoRecord(t, full, "while VAULT is private, a full member who may not see VAULT on frank's search from the command bar", bar, "issue", roster.Key, barRank)
		apitest.AccessWrite(t, rig.Database, "take LOST from frank", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(context.Background(), tx, rig.Deps.Events, "LOST", access.PrincipalPerson, frank, by)
			return err
		})
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "LOST")
		requireAnsweredAsNoRecord(t, rig, maker, "once frank has lost LOST, frank on his own search of LOST", named, "issue", lost.Key, namedRank)
		requireAnsweredAsNoRecord(t, rig, maker, "once frank has lost LOST, frank on his own search for LOST's key, with no project", lostKey, "issue", lost.Key, lostKeyRank)
		stored := storedOpenedHit{Rank: barRank, Kind: "issue", ItemID: roster.Key}
		requireOpenedHits(t, rig.Database, "the hits of frank's search from the command bar", bar, at.storedOfTwo(stored)...)
		requireOpenedHits(t, rig.Database, "the hits of frank's search for ROSTER's key", keyed, storedOpenedHit{Rank: keyedRank, Kind: "issue", ItemID: roster.Key})
	})
}

func TestAnOpenedHitOfEachKindIsStoredUntilItsItemIsGone(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")
	onNoProject := apitest.SeedConversationFileComment(t, database)
	search, page := searchPage(t, handler, "/api/v1/search?q=astrolabe", 5)
	projectless, projectlessPage := searchPage(t, handler, "/api/v1/search?q=zebraquill&keywords_only=true", 1)
	api.ServerDetachedForTest(served).Wait()

	for kind, ids := range kindOf(corpus) {
		if kind == "message" {
			continue
		}
		for _, id := range ids {
			if opened := openPageHit(t, handler, search, page, kind, id); opened.Code != http.StatusCreated {
				t.Errorf("the hit %s %s answered %d %s, want 201", kind, id, opened.Code, opened.Body.String())
			}
		}
	}
	if opened := openPageHit(t, handler, projectless, projectlessPage, "comment", onNoProject); opened.Code != http.StatusCreated {
		t.Errorf("a comment on a conversation's file, which belongs to no project, answered %d %s, want 201", opened.Code, opened.Body.String())
	}
	now := time.Now().UTC()
	listed := readSearchRecords(t, handler, "/api/v2/search-records?"+url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode(), "alice")
	place := slices.Index(searchRecordIDs(listed), projectless)
	if place < 0 {
		t.Fatalf("alice reads the records %v, want her search %s among them", searchRecordIDs(listed), projectless)
	}
	record, rank := listed.Items[place], rankOnPage(t, projectlessPage, "comment", onNoProject)
	if len(record.Results) != len(projectlessPage) || len(record.OpenedHits) != 1 {
		t.Fatalf("her search is listed with %d results and %d opened hits, want %d and 1", len(record.Results), len(record.OpenedHits), len(projectlessPage))
	}
	if result, opened := memberNames(record.Results[rank-1]), memberNames(record.OpenedHits[0]); !slices.Equal(result, []string{"rank"}) || !slices.Equal(opened, []string{"opened_at", "rank"}) {
		t.Errorf("the list shows the comment that belongs to no project with %v, and its opened hit with %v, want its rank alone and the time it was opened", result, opened)
	}

	if removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+corpus.commentID, nil, "alice"); removed.Code != http.StatusOK {
		t.Fatalf("alice deletes her comment: %d %s", removed.Code, removed.Body.String())
	}
	stored := openedHitsOf(t, database, search)
	requireOpenedHitRefused(t, "the comment, deleted since the search",
		openPageHit(t, handler, search, page, "comment", corpus.commentID), apicode.OpenedHitNotAtRank)
	requireOpenedHits(t, database, "after the deleted comment", search, stored...)
}

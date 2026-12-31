//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAMoveOfAProjectsVectorsShowsOnlyToItsReaders holds each search, while VAULT's vectors move
// out of its partition or back, to two rules. A reader who may not read VAULT is answered byte for
// byte as before the move, but for the search's id and the time it took. A reader who may is
// answered marked meaning_partial by each search that reaches a slice of VAULT the move takes
// apart, byte for byte as before the move by every other search, and unmarked once the move has
// ended. A search at a past time is of the other kind: its arms read embeddings, which no move
// touches. A search that names VAULT for a reader who may not read it is answered by keywords
// alone, so it runs no arm.
//
// rita may read OPEN alone, so VAULT stays hidden from her when it is public again; bob may read
// every public project; alice owns VAULT.
//
// The searches of one read go out searchesAtOnce at a time. That is below the server's meaning slots
// (core.DefaultMeaningSlots), so no search waits for another's, and three searches with their
// helpers and the writes of their records stay within one slot of the test connection budget
// (testdb.SlotConnections). One form alone filters, so the server's one place for a filtered search
// is free when it asks.
func TestAMoveOfAProjectsVectorsShowsOnlyToItsReaders(t *testing.T) {
	t.Parallel()
	const alice, bob, rita = "alice", "bob", "rita@example.com"
	f := testserver.SeedProjectAccess(t, true)
	deps := api.ServerDepsForTest(f.Served)
	testserver.SeedMember(t, f.Database, *deps, rita, "restricted", "OPEN")
	apitest.SeedExec(t, f.Database, "the meaning vector fill done",
		`update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	deps.MeaningVectorArms = true
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	graphs(t, f.Database)

	word := "?q=" + url.QueryEscape(apitest.ProjectAccessWord)
	forms := []struct {
		target string
		marked bool
	}{
		{"/api/v1/search" + word, true},
		{"/api/v1/search/results" + word, true},
		{"/api/v2/search-results" + word, true},
		{"/api/v1/search/results" + word + "&kind=issue", true},
		{"/api/v1/search/results" + word + "&kind=document", true},
		{"/api/v1/search/results" + word + "&author=alice", true},
		{"/api/v1/search/results" + word + "&project=VAULT", true},
		{"/api/v1/search/results" + word + "&project=OPEN", false},
		{testserver.WithAsOf(t, "/api/v1/search/results"+word, f.Cut), false},
		{testserver.WithAsOf(t, "/api/v1/search/results"+word+"&kind=issue", f.Cut), false},
	}
	took := regexp.MustCompile(`"took_ms":[0-9]+`)
	type answer struct{ body, degraded string }
	const searchesAtOnce = 3
	read := func(login string, readsVault bool) []answer {
		t.Helper()
		next := make(chan int, len(forms))
		for index := range forms {
			next <- index
		}
		close(next)
		responses := make([]*httptest.ResponseRecorder, len(forms))
		var searching sync.WaitGroup
		for range searchesAtOnce {
			searching.Go(func() {
				for index := range next {
					responses[index] = apitest.DispatchRequest(t, f.Handler, http.MethodGet, forms[index].target, nil, login)
				}
			})
		}
		searching.Wait()
		api.ServerDetachedForTest(f.Served).Wait()
		answers := make([]answer, len(forms))
		for index, form := range forms {
			response := responses[index]
			id := apitest.SearchIDOf(t, form.target+" as "+login, response)
			body := took.ReplaceAllString(response.Body.String(), `"took_ms":0`)
			mark := apitest.DecodeBody[struct {
				Degraded string `json:"degraded"`
			}](t, response)
			answers[index] = answer{strings.Replace(body, id, "", 1), mark.Degraded}
			api.ServerDetachedForTest(f.Served).Wait()
			shape := oneSearchRecord(t, f.Database, "id = $1::uuid", id).Shape
			if !readsVault && strings.HasSuffix(form.target, "&project=VAULT") {
				if shape != core.SearchShapeKeywordForTest {
					t.Fatalf("%s as %s, who may not read VAULT, ran as %q, want %q", form.target, login, shape, core.SearchShapeKeywordForTest)
				}
			} else if !strings.HasSuffix(shape, core.SearchShapeVectorsForTest) {
				t.Fatalf("%s as %s ran as %q, want the arms over meaning_vectors", form.target, login, shape)
			}
		}
		return answers
	}
	before := map[string][]answer{}
	unchanged := func(stage, login string) {
		t.Helper()
		for index, got := range read(login, false) {
			if want := before[login][index]; got != want {
				t.Errorf("%s: %s as %s, who may not read VAULT, is answered\n%s\nwhere before the move it was\n%s", stage, forms[index].target, login, got.body, want.body)
			}
		}
	}
	marked := func(stage, login string, moving bool) {
		t.Helper()
		for index, got := range read(login, true) {
			want := ""
			if moving && forms[index].marked {
				want = "meaning_partial"
			}
			if got.degraded != want {
				t.Errorf("%s: %s as %s, who may read VAULT, is marked %q, want %q", stage, forms[index].target, login, got.degraded, want)
			}
			if whole := before[login][index]; moving && login == alice && !forms[index].marked && got != whole {
				t.Errorf("%s: %s as %s, which no move touches, is answered\n%s\nwhere before the move it was\n%s", stage, forms[index].target, login, got.body, whole.body)
			}
		}
	}
	const partition = "public.meaning_vectors_p_vault"
	moveHalf := func() {
		t.Helper()
		apitest.SeedExec(t, f.Database, "move half of the vectors of each kind out", `with half as (
				select kind, id from (select kind, id, row_number() over (partition by kind order by id) as place from `+partition+`) v where place % 2 = 1
			), moved as (
				delete from `+partition+` v using half where v.kind = half.kind and v.id = half.id
				returning v.project_key, v.kind, v.id, v.owner_id, v.author_kind, v.model, v.embedding, v.text_repeat
			)
			insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat) select * from moved`)
	}

	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	for _, login := range []string{alice, bob, rita} {
		before[login] = read(login, login == alice)
		for index, got := range before[login] {
			if got.degraded != "" {
				t.Fatalf("control: before the move %s as %s is marked %q", forms[index].target, login, got.degraded)
			}
		}
	}

	apitest.SeedExec(t, f.Database, "detach VAULT's partition", `alter table public.meaning_vectors detach partition `+partition)
	for _, stage := range []string{"detached", "half moved out"} {
		if stage != "detached" {
			moveHalf()
		}
		unchanged(stage, bob)
		unchanged(stage, rita)
		marked(stage, alice, true)
	}
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	unchanged("public again, half moved", rita)
	marked("public again, half moved", bob, true)
	marked("public again, half moved", alice, true)

	if err := f.Database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("end the move back: %v", err)
	}
	unchanged("moved back", rita)
	marked("moved back", bob, false)
	marked("moved back", alice, false)

	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	if err := f.Database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("make the whole move out: %v", err)
	}
	unchanged("moved out", bob)
	unchanged("moved out", rita)
	marked("moved out", alice, false)
}

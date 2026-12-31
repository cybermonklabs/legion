//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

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
func TestAMoveOfAProjectsVectorsShowsOnlyToItsReaders(t *testing.T) {
	t.Parallel()
	phase := func(name string) func() {
		start := time.Now()
		return func() {
			t.Logf("move-vector-phase phase=%s start_ns=%d elapsed_ns=%d", name, start.UnixNano(), time.Since(start).Nanoseconds())
		}
	}
	const alice, bob, rita = "alice", "bob", "rita@example.com"
	finishSetup := phase("fixture_setup")
	f := testserver.SeedTracedProjectAccess(t, true, expertPressTracer{})
	deps := api.ServerDepsForTest(f.Served)
	testserver.SeedMember(t, f.Database, *deps, rita, "restricted", "OPEN")
	apitest.SeedExec(t, f.Database, "the meaning vector fill done",
		`update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	deps.MeaningVectorArms = true
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	finishSetup()
	finishGraphs := phase("initial_index_builds")
	graphs(t, f.Database)
	finishGraphs()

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
	traces := make([]moveSearchTrace, 0, 180)
	defer func() { logMoveSearchTraces(t, traces) }()
	read := func(login string, readsVault bool) []answer {
		t.Helper()
		answers := make([]answer, len(forms))
		for index, form := range forms {
			finishRequest := phase("walk_request")
			request := apitest.NewDispatchRequest(t, http.MethodGet, form.target, nil, login)
			trace := &expertPressRequestTrace{includeUnmetered: true}
			request = request.WithContext(context.WithValue(request.Context(), expertPressTraceKey{}, trace))
			response := httptest.NewRecorder()
			timing := moveSearchTrace{caller: login, target: form.target, started: time.Now(), trace: trace}
			traces = append(traces, timing)
			f.Handler.ServeHTTP(response, request)
			traces[len(traces)-1].elapsed = time.Since(timing.started)
			finishRequest()
			id := apitest.SearchIDOf(t, form.target+" as "+login, response)
			body := took.ReplaceAllString(response.Body.String(), `"took_ms":0`)
			mark := apitest.DecodeBody[struct {
				Degraded string `json:"degraded"`
			}](t, response)
			answers[index] = answer{strings.Replace(body, id, "", 1), mark.Degraded}
			finishWait := phase("detached_wait")
			api.ServerDetachedForTest(f.Served).Wait()
			finishWait()
			finishRecord := phase("search_record")
			shape := oneSearchRecord(t, f.Database, "id = $1::uuid", id).Shape
			finishRecord()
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
		defer phase("move_half")()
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

	finishDetach := phase("partition_detach")
	apitest.SeedExec(t, f.Database, "detach VAULT's partition", `alter table public.meaning_vectors detach partition `+partition)
	finishDetach()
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

	finishMoveBack := phase("move_back")
	if err := f.Database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("end the move back: %v", err)
	}
	finishMoveBack()
	unchanged("moved back", rita)
	marked("moved back", bob, false)
	marked("moved back", alice, false)

	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	finishMoveOut := phase("move_out")
	if err := f.Database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("make the whole move out: %v", err)
	}
	finishMoveOut()
	unchanged("moved out", bob)
	unchanged("moved out", rita)
	marked("moved out", alice, false)
}

type moveSearchTrace struct {
	caller, target string
	started        time.Time
	elapsed        time.Duration
	trace          *expertPressRequestTrace
}

func logMoveSearchTraces(t *testing.T, traces []moveSearchTrace) {
	t.Helper()
	statements := make(map[string]int)
	for index, trace := range traces {
		trace.trace.mu.Lock()
		t.Logf("move-search-request number=%d caller=%s target=%q elapsed_ns=%d events=%d",
			index+1, trace.caller, trace.target, trace.elapsed.Nanoseconds(), len(trace.trace.events))
		for _, event := range trace.trace.events {
			if _, found := statements[event.sql]; !found {
				statements[event.sql] = len(statements)
				t.Logf("move-search-statement number=%d text=%q", statements[event.sql], event.sql)
			}
			t.Logf("move-search-span request=%d statement=%d kind=%s offset_ns=%d elapsed_ns=%d pid=%d failed=%t",
				index+1, statements[event.sql], event.kind, event.start.Sub(trace.started).Nanoseconds(),
				event.elapsed.Nanoseconds(), event.pid, event.failed)
		}
		trace.trace.mu.Unlock()
	}
}

//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A step's Setup can give back what it changed in a cleanup of the step's subtest, so its write
// lands after the step's request, once the subtest ends: the recorder records that write as a
// replay after the request, in the step's name, so each side gets it at the same place.
func TestTheRecorderReplaysAStepsCleanupWriteAfterItsRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `create table side_by_side_marks (id int primary key, mark text not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sidebyside.InstallChangeLog(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	var written bytes.Buffer
	rec := &sideBySideRecording{world: sidebyside.World{Name: "writes"}, lines: json.NewEncoder(&written), database: database.Pool,
		settle: func(*testing.T) {}}
	if _, err := rec.logged.Next(ctx, rec.database); err != nil {
		t.Fatal(err)
	}
	served := httptest.NewServer(rec.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := database.Pool.Exec(r.Context(), `insert into side_by_side_marks values (1, 'the request')`); err != nil {
			t.Errorf("the request's write: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
	}), ""))
	testcleanup.Add(t, served.Close)
	t.Run("a step", func(t *testing.T) {
		rec.drive(t, "POST /marks", "a step", true)
		rec.Setup("")
		testcleanup.Add(t, func() {
			if _, err := database.Pool.Exec(context.Background(), `insert into side_by_side_marks values (2, 'given back')`); err != nil {
				t.Errorf("the step's cleanup write: %v", err)
			}
		})
		rec.sends("the person alice")
		response, err := served.Client().Post(served.URL+"/marks", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	})
	rec.End(t)
	var lines []sidebyside.Request
	for decoder := json.NewDecoder(&written); decoder.More(); {
		var line sidebyside.Request
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode a recorded line: %v", err)
		}
		lines = append(lines, line)
	}
	if len(lines) != 2 || lines[0].Answer == nil || lines[0].Answer.Status != http.StatusCreated || len(lines[0].Replay) != 0 {
		t.Fatalf("the recorder wrote %+v, want the step's request answered 201, then one replay", lines)
	}
	replay := lines[1]
	if replay.Mount != "POST /marks" || replay.Step != "a step" || len(replay.Replay) != 1 ||
		replay.Replay[0].Table != "side_by_side_marks" || !strings.Contains(string(replay.Replay[0].New), `"given back"`) {
		t.Fatalf("the recorder's line after the request is %+v, want the step's replay of the cleanup's one row", replay)
	}
}

func recordStep(t *testing.T, schema string, serve func(database *store.Store) http.HandlerFunc,
	drive func(t *testing.T, rec *sideBySideRecording, send func(method, target string, body io.Reader))) []sidebyside.Request {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), schema); err != nil {
		t.Fatal(err)
	}
	if _, err := sidebyside.InstallChangeLog(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	var written bytes.Buffer
	rec := &sideBySideRecording{world: sidebyside.World{Name: "writes"}, lines: json.NewEncoder(&written), database: apitest.ConnectOwn(t, database),
		settle: func(*testing.T) {}}
	if _, err := rec.logged.Next(t.Context(), rec.database); err != nil {
		t.Fatal(err)
	}
	handler := rec.Handler(serve(database), "")
	t.Run("a step", func(t *testing.T) {
		rec.drive(t, "POST /marks", "a step", false)
		drive(t, rec, func(method, target string, body io.Reader) {
			t.Helper()
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(method, target, body))
			if response.Code >= http.StatusBadRequest {
				t.Errorf("%s %s: status=%d body=%s", method, target, response.Code, response.Body)
			}
		})
	})
	rec.End(t)
	var lines []sidebyside.Request
	for decoder := json.NewDecoder(&written); decoder.More(); {
		var line sidebyside.Request
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode a recorded line: %v", err)
		}
		lines = append(lines, line)
	}
	return lines
}

// A route that takes no body refuses a request that carries one, even an empty one, so the recorder
// hands its handler the request as it came: with no body where it had none.
func TestTheRecorderHandsItsHandlerARequestWithNoBodyAsItCame(t *testing.T) {
	t.Parallel()
	recordStep(t, "", func(*store.Store) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			going.RequireAbsentReversalBodyForTest(w, r)
		}
	}, func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
		send(http.MethodPut, "/reversal", nil)
	})
}

// A server writes a row as it opens a socket, such as the first use of the session that asks for it.
// Each side writes that row itself, so a Setup that held it would write it a second time.
func TestTheRecorderKeepsWhatASocketWroteOutOfTheNextSetup(t *testing.T) {
	t.Parallel()
	var marks func(mark int)
	lines := recordStep(t, `create table side_by_side_marks (id int primary key)`, func(database *store.Store) http.HandlerFunc {
		marks = func(mark int) {
			if _, err := database.Pool.Exec(t.Context(), `insert into side_by_side_marks values ($1)`, mark); err != nil {
				t.Errorf("write the mark %d: %v", mark, err)
			}
		}
		return func(http.ResponseWriter, *http.Request) {}
	}, func(t *testing.T, rec *sideBySideRecording, send func(string, string, io.Reader)) {
		marks(1)
		opening := httptest.NewRequest(http.MethodGet, "/ws/marks", nil)
		opening.Header.Set("Upgrade", "websocket")
		rec.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { marks(2) }), "").ServeHTTP(httptest.NewRecorder(), opening)
		rec.socketServed(t)
		marks(3)
		send(http.MethodGet, "/marks", nil)
	})
	var got []string
	for _, line := range lines {
		said := line.Target
		if line.Socket {
			said += " opens a socket"
		}
		if line.Writes {
			said += " writes"
		}
		for _, row := range line.Replay {
			said += "replay " + string(row.New)
		}
		got = append(got, said)
	}
	if want := []string{`replay {"id":1}`, "/ws/marks opens a socket writes", `replay {"id":3}`, "/marks"}; !slices.Equal(got, want) {
		t.Fatalf("the recorder wrote %q, want %q", got, want)
	}
}

// A read can write once it has answered, as a search stores its record. The recorder saw the row, so
// it marks the read as one that writes, and the run settles each side after it.
func TestTheRecorderMarksAReadThatWroteARow(t *testing.T) {
	t.Parallel()
	lines := recordStep(t, `create table side_by_side_marks (id int primary key)`, func(database *store.Store) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/search" {
				return
			}
			if _, err := database.Pool.Exec(r.Context(), `insert into side_by_side_marks values (1)`); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		}
	}, func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
		send(http.MethodGet, "/search", nil)
		send(http.MethodGet, "/health", nil)
	})
	if len(lines) != 2 || !lines[0].Writes || lines[1].Writes {
		t.Fatalf("the recorder wrote %+v, want the search marked as a write and the health read not", lines)
	}
}

// A refused write keeps its target only where the recorder saw it write no row but its key, its proof
// and the relay's and the search index's queues. A refusal that wrote any other row, or a 2xx or a 5xx,
// spends the target, and so does a refusal whose rows the recorder did not see. What the Setup before
// the request wrote is not the refusal's.
func TestTheRecorderKeepsATargetOnlyWhereARefusalWroteNoRowOfIt(t *testing.T) {
	t.Parallel()
	var database *store.Store
	recordStep(t, `create table side_by_side_marks (id int primary key)`, func(opened *store.Store) http.HandlerFunc {
		database = opened
		return func(http.ResponseWriter, *http.Request) {}
	}, func(t *testing.T, rec *sideBySideRecording, _ func(string, string, io.Reader)) {
		writes := map[string]string{
			"key":   `insert into request_keys (login, idempotency_key, request_digest, method, path) values ('alice', gen_random_uuid()::text, 'digest', 'POST', '/refused')`,
			"proof": `insert into dpop_proofs (jti, htu, expires_at) values (gen_random_uuid()::text, '/refused', now() + interval '1 minute')`,
			"mark":  `insert into side_by_side_marks select coalesce(max(id), 0) + 1 from side_by_side_marks`,
		}
		serving := func(status int, wrote []string) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, name := range wrote {
					if _, err := database.Pool.Exec(r.Context(), writes[name]); err != nil {
						t.Errorf("write the %s: %v", name, err)
					}
				}
				w.WriteHeader(status)
			})
		}
		for _, refusal := range []struct {
			status       int
			setup, wrote []string
			seen, keeps  bool
		}{
			{http.StatusConflict, []string{"mark"}, []string{"key"}, true, true},
			{http.StatusRequestEntityTooLarge, nil, []string{"proof"}, true, true},
			{http.StatusUnsupportedMediaType, nil, nil, true, true},
			{http.StatusNotFound, nil, []string{"mark"}, true, true},
			{http.StatusConflict, nil, []string{"mark"}, true, false},
			{http.StatusGone, nil, []string{"key", "mark"}, true, false},
			{http.StatusConflict, nil, []string{"key"}, false, false},
			{http.StatusOK, nil, nil, true, false},
			{http.StatusInternalServerError, nil, nil, true, false},
		} {
			rec.Setup("cookie")
			rec.Handler(serving(http.StatusCreated, refusal.setup), "").ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/setup", nil))
			rec.sends("cookie")
			own := serving(refusal.status, refusal.wrote)
			if refusal.seen {
				own = rec.Handler(own, "")
			}
			own.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/refused", nil))
			if keeps := rec.leftItsTarget(callerfixture.CallerReply{Status: refusal.status}); keeps != refusal.keeps {
				t.Errorf("a %d that wrote %q after a Setup that wrote %q (seen by the recorder: %t) keeps its target: %t, want %t",
					refusal.status, refusal.wrote, refusal.setup, refusal.seen, keeps, refusal.keeps)
			}
		}
	})
}

// A drive writes a row through the store, gives the fake secrets broker an answer, reads the id of a
// row a request wrote, and sets the answer back in its cleanup: the recorder writes the row, then the
// answer, then the request with the row whose id it names, then the answer set back.
func TestTheRecorderWritesWhatASetupSetAndReadInItsPlace(t *testing.T) {
	t.Parallel()
	secrets := apitest.NewTourSecretsBroker(t)
	var made string
	lines := recordStep(t, `create table side_by_side_marks (id uuid primary key default gen_random_uuid(), mark text not null)`,
		func(database *store.Store) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					return
				}
				if err := database.Pool.QueryRow(r.Context(), `insert into side_by_side_marks (mark) values ('the request') returning id::text`).Scan(&made); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			}
		}, func(t *testing.T, rec *sideBySideRecording, send func(string, string, io.Reader)) {
			secrets.Note = rec.noteState
			send(http.MethodPost, "/marks", strings.NewReader(`{}`))
			if _, err := rec.database.Exec(t.Context(), `insert into side_by_side_marks (mark) values ('the store')`); err != nil {
				t.Fatal(err)
			}
			secrets.Answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []string{}})
			send(http.MethodGet, "/marks/"+made, nil)
			testcleanup.Add(t, func() { secrets.Answer(http.MethodGet, "/v1/pending", http.StatusNotFound, nil) })
		})
	if len(lines) != 5 || len(lines[1].Replay) != 1 || lines[2].State == nil || lines[2].State.Secret == nil || !lines[3].Sent() || lines[4].State == nil {
		t.Fatalf("the recorder wrote %+v, want a request, a replay, a state, a request, and the state the step's cleanup set back", lines)
	}
	if set := *lines[2].State.Secret; set.Path != "/v1/pending" || set.Status != http.StatusOK || set.Body != `{"pending":[]}` {
		t.Errorf("the state sets %+v, want the broker's answer to GET /v1/pending", set)
	}
	if names := lines[3].Names; len(names) != 1 || names[0].Value != made || names[0].Table != "side_by_side_marks" || !strings.Contains(string(names[0].Row), "the request") {
		t.Errorf("the read names %+v, want the row %s the first request wrote", names, made)
	}
}

// A server writes a personal token's use at most once a minute, so on two sides it falls to two
// requests. Once a request wrote it, the recorder puts it past the run, for the run to replay.
func TestTheRecorderHoldsATokensUseOnceARequestWroteIt(t *testing.T) {
	t.Parallel()
	lines := recordStep(t, `insert into agent_tokens (owner, name, token_hash, prefix, scopes) values ('alice', 'probe', '\x01', 'probeprb', '{}')`,
		func(database *store.Store) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if _, err := database.Pool.Exec(r.Context(), `update agent_tokens `+core.AgentTokenUseForTest, []byte{1}); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			}
		}, func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
			send(http.MethodGet, "/first", nil)
			send(http.MethodGet, "/second", nil)
		})
	if len(lines) != 3 || !lines[0].Writes || len(lines[1].Replay) != 1 || lines[2].Writes {
		t.Fatalf("the recorder wrote %+v, want the first use, its hold as a replay, and a second request that writes nothing", lines)
	}
	var held struct {
		Used time.Time `json:"last_used_at"`
	}
	if err := json.Unmarshal(lines[1].Replay[0].New, &held); err != nil || time.Until(held.Used) < apitest.PastTheRun/2 {
		t.Errorf("the replay holds the last use at %v (%v), want it past the run", held.Used, err)
	}
	if !slices.ContainsFunc(lines[1].Clock, func(deadline sidebyside.ClockTime) bool {
		at, err := time.Parse(deadline.Layout, deadline.Text)
		return err == nil && at.Equal(held.Used)
	}) {
		t.Errorf("the replay marks the deadlines %+v, want the held use %v among them", lines[1].Clock, held.Used)
	}
}

// The recorder puts its search_items in the order they were written before a search, as the run does
// on each side, so a recorded search names the items a side's own does.
func TestTheRecorderSearchesItsItemsInTheOrderTheyWereWritten(t *testing.T) {
	t.Parallel()
	var first string
	recordStep(t, `insert into search_items (kind, id, written_at, node_kind, node_id, name, text, search)
		select 'issue', 'A-' || n, '2026-12-27T10:00:00Z'::timestamptz + n * interval '1 second', 'issue', 'A-' || n, 'A toured issue', 'A toured issue', ''
		from generate_series(9, 1, -1) n`,
		func(database *store.Store) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if err := database.Pool.QueryRow(r.Context(), `select id from search_items order by ctid limit 1`).Scan(&first); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			}
		}, func(_ *testing.T, _ *sideBySideRecording, send func(string, string, io.Reader)) {
			send(http.MethodGet, "/api/v2/search-results?q=toured+issue", nil)
		})
	if first != "A-1" {
		t.Errorf("the first item in the table is %s once the recorder searched, want A-1, the first written", first)
	}
}

// A world's server answers alike on both sides for a part that it is built without, whatever a head
// did to that part, so the recording names each.
func TestTheRecordingNamesThePartsItsServerIsBuiltWithout(t *testing.T) {
	t.Parallel()
	_, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{"alice"}})
	bare := sideBySideUnset(deps)
	for _, part := range []string{"SpecForm", "Answerer", "Files"} {
		if !slices.Contains(bare, part) {
			t.Errorf("a server without %s names %q as unset", part, bare)
		}
	}
	for _, held := range []string{"Admins", "Docs", "Store", "Clock", "EmbedKeepWarmInterval"} {
		if slices.Contains(bare, held) {
			t.Errorf("a server names %s among what it has unset, %q", held, bare)
		}
	}
	deps.SpecForm = *testserver.SpecFormOn(t, "ACME-1", apitest.TestOrigins, deps.Docs)
	if formed := sideBySideUnset(deps); slices.Contains(formed, "SpecForm") {
		t.Errorf("a server with a spec's root names SpecForm among what it has unset, %q", formed)
	}
}

// A relation that names the run a write was made for is stored only by a write sent within a run,
// which no step of the tour is.
func TestTheRecorderSendsAWriteWithinARunToo(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	steps := withinRuns(testserver.WrittenSteps())
	for _, sent := range []struct {
		step   string
		status int
	}{
		{"POST /api/v2/issues/{key}/comments: within a run", http.StatusCreated},
		{"POST /api/v2/issues/{key}/parent-approvals: within a run", http.StatusCreated},
		{"PUT /api/v2/issues/{key}/workflow/waits/{id}: within a run", http.StatusOK},
	} {
		at := slices.IndexFunc(steps, func(step testserver.TourStep) bool { return step.NameMethod() == sent.step })
		if at < 0 {
			t.Errorf("no step is %q", sent.step)
			continue
		}
		request := steps[at].Setup(t, tour)
		response := tour.Send(t, tour.StepRoute(t, steps[at]), request, "")
		if response.Code != sent.status {
			t.Errorf("%s: %d %s, want %d", sent.step, response.Code, response.Body.String(), sent.status)
			continue
		}
		var marks int
		if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3`,
			graphstore.TupleChangedByRun, graphstore.KindInteraction, request.Header.Get(contracts.GoingRunHeader)).Scan(&marks); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d relations name its run", sent.step, marks)
		if strings.HasPrefix(sent.step, "POST /api/v2/issues/{key}/comments") && marks != 1 {
			t.Errorf("%s: %d relations name its run, want 1", sent.step, marks)
		}
	}
}

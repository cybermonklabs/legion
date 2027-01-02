//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	stopRepo      = "acme/widgets"
	stopOtherRepo = "acme/gadgets"
	settingsPath  = "/api/v2/settings"
	stopsPath     = "/api/internal/merge-bot/stops"
)

type stopSetting struct {
	Stopped   bool         `json:"stopped"`
	Reason    *string      `json:"reason"`
	UpdatedBy *model.Actor `json:"updated_by"`
	UpdatedAt *string      `json:"updated_at"`
	Removed   *stopRemoval `json:"removed_sends"`
}

type stopRemoval struct {
	Unanswered    int    `json:"unanswered"`
	Gone          int    `json:"gone"`
	LastRemovedAt string `json:"last_removed_at"`
}

type stopSettings struct {
	MergeBot map[string]stopSetting `json:"merge_bot"`
}

type stopRecords struct {
	Items []struct {
		Repo          string       `json:"repo"`
		StoppedBy     model.Actor  `json:"stopped_by"`
		Reason        string       `json:"reason"`
		ClearedBy     *model.Actor `json:"cleared_by"`
		ClearedReason *string      `json:"cleared_reason"`
		Removed       *stopRemoval `json:"removed_sends"`
	} `json:"items"`
	Total int     `json:"total"`
	Next  *string `json:"next"`
}

func newStopServer(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	return stopServer(t, false)
}

func stopServer(t *testing.T, testHooks bool) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		TestHooks:           testHooks,
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo, stopOtherRepo}},
	})
	apitest.SeedPeople(t, database, "alice")
	apitest.SeedExec(t, database, "a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, apitest.SightRestricted)
	return handler, database
}

func stopBody(repo string, stopped bool, reason string) map[string]any {
	return map[string]any{"merge_bot": map[string]any{repo: map[string]any{"stopped": stopped, "reason": reason}}}
}

func readStopRecords(t *testing.T, handler http.Handler, query string) stopRecords {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, stopsPath+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s%s = %d %s", stopsPath, query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[stopRecords](t, response)
}

func requireStopSettings(t *testing.T, response *httptest.ResponseRecorder, what string, repos ...string) map[string]stopSetting {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s = %d %s, want 200", what, response.Code, response.Body.String())
	}
	settings := apitest.DecodeBody[stopSettings](t, response).MergeBot
	if got := slices.Sorted(maps.Keys(settings)); !slices.Equal(got, slices.Sorted(slices.Values(repos))) {
		t.Fatalf("%s answers merge_bot %v, want one entry for each of %v", what, settings, repos)
	}
	return settings
}

func holdASend(t *testing.T, bot *mergebotstore.Store, pool *store.Pool) (release func()) {
	t.Helper()
	bot = bot.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: clocktest.New(time.Now())}).
		WithProcess(processestest.RegisterProcess(t, pool, processes.MergeBotStopProtocol))
	entered, held, returned := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	let := func() { once.Do(func() { close(held) }) }
	t.Cleanup(let)
	go func() {
		_, err := bot.SendUnlessStopped(context.WithoutCancel(t.Context()), stopRepo, func(context.Context) error {
			close(entered)
			<-held
			return nil
		})
		returned <- err
	}()
	testwait.Receive(t, "the held send to begin", entered)
	return func() {
		let()
		if err := testwait.Receive(t, "the held send to return", returned); err != nil {
			t.Fatalf("the held send failed: %v", err)
		}
	}
}

func listenForStops(t *testing.T, pool *store.Pool, bot *mergebotstore.Store) (stands func(reason string)) {
	t.Helper()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	if _, err := conn.Exec(t.Context(), "listen "+mergebotstore.OperatorStopsChannel); err != nil {
		t.Fatal(err)
	}
	return func(reason string) {
		t.Helper()
		for {
			stop, err := bot.OperatorStop(t.Context(), stopRepo)
			if err != nil {
				t.Fatal(err)
			}
			if stop.Stopped && stop.Reason == reason {
				return
			}
			if _, err := conn.Conn().WaitForNotification(testwait.Context(t)); err != nil {
				t.Fatalf("wait for the stop for %s to commit: %v", reason, err)
			}
		}
	}
}

// TestAPersonStopsAndResumesTheMergeBotThroughTheSettings stops the landings of one repository with
// PATCH /api/v2/settings, named in another case and with .git, reads the stop as the merge bot reads it before
// each merge call, repeats the stop, and resumes with the owner proxy's token. The settings read,
// and the record of the stops, say who changed what, when and why, and the repeat records nothing.
//
// Fails where the write does not reach the stop that the merge bot reads.
func TestAPersonStopsAndResumesTheMergeBotThroughTheSettings(t *testing.T) {
	t.Parallel()
	handler, database := newStopServer(t)
	bot := mergebotstore.New(database.Pool)

	if response := apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath, nil, "alice"); response.Code != http.StatusOK ||
		strings.TrimSpace(response.Body.String()) != "{}" {
		t.Fatalf("GET %s with no part = %d %s, want 200 {}", settingsPath, response.Code, response.Body.String())
	}
	before := requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath+"?include=merge_bot", nil, "alice"), "the read before any stop", stopRepo, stopOtherRepo)
	if got := before[stopRepo]; got.Stopped || got.Reason != nil || got.UpdatedBy != nil || got.UpdatedAt != nil {
		t.Fatalf("before any stop %s reads %+v, want stopped false and null reason, updated_by and updated_at", stopRepo, got)
	}

	stopped := requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, stopBody("Acme/Widgets.git", true, "main is red"), "alice"), "the stop", stopRepo)
	got := stopped[stopRepo]
	if !got.Stopped || got.Reason == nil || *got.Reason != "main is red" || got.UpdatedBy == nil || got.UpdatedBy.Kind != "user" || got.UpdatedAt == nil {
		t.Fatalf("after the stop %s reads %+v, want stopped by alice for main is red", stopRepo, got)
	}
	after := requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath+"?include=merge_bot", nil, "alice"), "the read after the stop", stopRepo, stopOtherRepo)
	if after[stopOtherRepo].Stopped || !after[stopRepo].Stopped || *after[stopRepo].UpdatedAt != *got.UpdatedAt {
		t.Fatalf("after the stop of %s the read answers %+v, want %s stopped as the write answered and %s running", stopRepo, after, stopRepo, stopOtherRepo)
	}
	if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || !stop.Stopped || stop.Reason != "main is red" {
		t.Fatalf("the merge bot reads the stop of %s as %+v (error %v), want it standing", stopRepo, stop, err)
	}

	again := requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, true, "still red"), "alice"), "the repeat", stopRepo)
	if again[stopRepo].Reason == nil || *again[stopRepo].Reason != "main is red" || *again[stopRepo].UpdatedAt != *got.UpdatedAt {
		t.Fatalf("the repeat changed the stop: %+v, want the first %+v", again[stopRepo], got)
	}
	if records := readStopRecords(t, handler, ""); records.Total != 1 {
		t.Fatalf("after the repeat the record holds %d stops, want 1", records.Total)
	}

	proxy := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson, model.ScopeApprove)
	resumed := requireStopSettings(t, apitest.TokenRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, false, "main is green"), proxy, uuid.NewString()), "the resume", stopRepo)
	if got := resumed[stopRepo]; got.Stopped || got.Reason == nil || *got.Reason != "main is green" || got.UpdatedBy == nil {
		t.Fatalf("after the resume %s reads %+v, want stopped false for main is green", stopRepo, got)
	}
	if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || stop.Stopped {
		t.Fatalf("the merge bot reads the stop of %s as %+v (error %v) after the resume, want it cleared", stopRepo, stop, err)
	}

	records := readStopRecords(t, handler, "?repo=ACME/widgets")
	if records.Total != 1 || len(records.Items) != 1 || records.Next != nil {
		t.Fatalf("the record of %s = %+v, want one stop and no next page", stopRepo, records)
	}
	record := records.Items[0]
	if record.Repo != stopRepo || record.Reason != "main is red" || record.ClearedBy == nil || record.ClearedReason == nil || *record.ClearedReason != "main is green" {
		t.Fatalf("the record of the stop = %+v, want stopped for main is red and cleared for main is green", record)
	}
}

// TestEveryPersonReadsTheSameStopsWhateverProjectsTheySee stops one repository while VAULT is private
// to alice, and reads the settings and the record of the stops as alice and as bob, whom VAULT's list
// does not name. A stop belongs to a repository and names no project, so both are answered the same
// bytes, which hold the stop; the restricted member is refused both reads. The control reads the
// projects: alice gets VAULT and bob does not, so the readers see different projects.
//
// Fails where a read of the stops answers a person by the projects that the person sees.
func TestEveryPersonReadsTheSameStopsWhateverProjectsTheySee(t *testing.T) {
	t.Parallel()
	handler, database := newStopServer(t)
	apitest.SeedPeople(t, database, "bob")
	apitest.CreateTestProject(t, handler, "VAULT")
	apitest.SeedExec(t, database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	if alice, bob := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects", nil, "alice"),
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects", nil, "bob"); !strings.Contains(alice.Body.String(), `"VAULT"`) || strings.Contains(bob.Body.String(), `"VAULT"`) {
		t.Fatalf("control: the projects answer alice %d %s and bob %d %s, want VAULT in alice's alone", alice.Code, alice.Body, bob.Code, bob.Body)
	}
	requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, true, "main is red"), "alice"), "the stop", stopRepo)
	for _, path := range []string{settingsPath + "?include=merge_bot", stopsPath} {
		answers := map[string]string{}
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, apitest.SightRestricted), http.StatusForbidden, "RESTRICTED_MEMBER")
		for _, login := range []string{"alice", "bob"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s = %d %s, want 200", path, login, response.Code, response.Body.String())
			}
			answers[login] = response.Body.String()
		}
		if !strings.Contains(answers["alice"], `"main is red"`) {
			t.Fatalf("control: GET %s answers alice %s, want the stop", path, answers["alice"])
		}
		for login, answer := range answers {
			if answer != answers["alice"] {
				t.Errorf("GET %s answers %s %s, and alice %s: want the same bytes", path, login, answer, answers["alice"])
			}
		}
	}
}

// TestAStopAnswersTheStopThatItWaitedFor holds a send of the merge bot while a stop waits it out, and
// meanwhile resumes and stops again. Each stop reads the held send, and reads it again at a notice while
// the send runs, so neither has answered; once it returns, each answers the stop that it made, the first
// its own and not the second that replaced it.
//
// Fails where a stop answers the settings as they stand after its wait rather than as it left them, and
// where a stop answers without waiting out the send that it read.
func TestAStopAnswersTheStopThatItWaitedFor(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo, stopOtherRepo}},
	})
	apitest.SeedPeople(t, database, "alice")
	bot := mergebotstore.New(database.Pool)
	rechecked := make(chan int, 16)
	api.ServerDepsForTest(served).MergeBotStops = bot.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{
		Clock:     clocktest.New(time.Now()),
		Rechecked: func(pending int) { rechecked <- pending },
	})
	release := holdASend(t, bot, database.Pool)
	classified := func(what string, times int) {
		t.Helper()
		for range times {
			if pending := testwait.Receive(t, what, rechecked); pending != 1 {
				t.Fatalf("%s: %d sends pending, want the held send", what, pending)
			}
		}
	}
	readAgain := func(what string, stops int) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `select pg_notify($1, $2)`, mergebotstore.OperatorStopSendsChannel, stopRepo); err != nil {
			t.Fatal(err)
		}
		classified(what, stops)
	}
	first := apitest.ServeRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, true, "first stop"), "alice")
	classified("the first stop to read the held send", 1)
	readAgain("the first stop to read the held send again while it waits", 1)
	requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, false, "resumed"), "alice"), "the resume", stopRepo)
	second := apitest.ServeRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, true, "second stop"), "alice")
	classified("the second stop to read the held send", 1)
	readAgain("both stops to read the held send again while they wait", 2)
	if len(first) != 0 || len(second) != 0 {
		t.Fatalf("a stop answered while the send that it waits out still runs: first=%d second=%d", len(first), len(second))
	}
	release()
	for _, want := range []struct {
		answered <-chan *httptest.ResponseRecorder
		reason   string
	}{{first, "first stop"}, {second, "second stop"}} {
		got := requireStopSettings(t, testwait.Receive(t, "the stop for "+want.reason+" to answer", want.answered), "the stop for "+want.reason, stopRepo)[stopRepo]
		if !got.Stopped || got.Reason == nil || *got.Reason != want.reason {
			t.Fatalf("the stop for %s answers %+v, want the stop that it made", want.reason, got)
		}
	}
}

// TestAStopWhoseRequestEndsWhileItWaitsSaysThatItStands ends the request while it waits out a send.
// The stop may still stand or a newer resume may have cleared it.
func TestAStopWhoseRequestEndsWhileItWaitsSaysThatItStands(t *testing.T) {
	t.Parallel()
	for _, resumed := range []bool{false, true} {
		name := "the stop still stands"
		if resumed {
			name = "a concurrent resume cleared the stop"
		}
		t.Run(name, func(t *testing.T) {
			handler, database := newStopServer(t)
			bot := mergebotstore.New(database.Pool)
			release := holdASend(t, bot, database.Pool)
			stands := listenForStops(t, database.Pool, bot)
			ctx, end := context.WithCancel(t.Context())
			defer end()
			request := apitest.NewDispatchRequest(t, http.MethodPatch, settingsPath, stopBody(stopRepo, true, "main is red"), "alice").WithContext(ctx)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- apitest.ServedBy(handler, request) }()
			stands("main is red")
			if resumed {
				requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, false, "main is green"), "alice"), "the resume", stopRepo)
			}
			end()
			response := testwait.Receive(t, "the stop to answer once its request ended", answered)
			apitest.RequireRefused(t, response, http.StatusServiceUnavailable, "MERGE_BOT_STOP_UNCONFIRMED")
			if _, text := testserver.RefusalOf(t, response); !strings.Contains(text, "Dispatch saved the stop of "+stopRepo) ||
				!strings.Contains(text, "request ended before confirmation") || strings.Contains(text, "saved and stands") {
				t.Fatalf("the refusal says %q, want it to report the saved stop of %s and leave the current state to a settings read", text, stopRepo)
			}
			release()
			if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || stop.Stopped == resumed {
				t.Fatalf("after the request ended the merge bot reads %+v (error %v), want stopped=%t", stop, err, !resumed)
			}
		})
	}
}

// TestStopSettingsReplaysTheUnconfirmedAnswer fails if a keyed 503 is dropped and the repeat
// executes again or returns KEY_COMMITTED instead of the original refusal.
func TestStopSettingsReplaysTheUnconfirmedAnswer(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Clock: fake, DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo, stopOtherRepo}},
	})
	apitest.SeedPeople(t, database, "alice")
	bot := mergebotstore.New(database.Pool)
	waits := make(chan int, 1)
	api.ServerDepsForTest(served).MergeBotStops = bot.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{
		Clock: clocktest.New(time.Now()),
		Waits: func(_ []string, sends int) { waits <- sends },
	})
	release := holdASend(t, bot, database.Pool)
	body := stopBody(stopRepo, true, "stop before a replay")
	key := uuid.NewString()
	request := func(key string) *http.Request {
		r := apitest.NewDispatchRequest(t, http.MethodPatch, settingsPath, body, "alice")
		r.Header.Set("Idempotency-Key", key)
		return r
	}
	firstRequest := request(key)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.ServedBy(handler, firstRequest) }()
	if got := testwait.Receive(t, "the keyed stop to read the held send", waits); got != 1 {
		t.Fatalf("the keyed stop read %d sends, want 1", got)
	}
	fake.Advance(contracts.IdempotencyRunLimit)
	first := testwait.Receive(t, "the keyed stop's run to end at its deadline", answered)
	apitest.RequireRefused(t, first, http.StatusServiceUnavailable, "MERGE_BOT_STOP_UNCONFIRMED")
	release()

	replay := apitest.ServedBy(handler, request(key))
	apitest.RequireRefused(t, replay, http.StatusServiceUnavailable, "MERGE_BOT_STOP_UNCONFIRMED")
	_, firstText := testserver.RefusalOf(t, first)
	if _, text := testserver.RefusalOf(t, replay); text != firstText {
		t.Fatalf("replayed refusal says %q, want %q", text, firstText)
	}
	requireStopSettings(t, apitest.ServedBy(handler, request(uuid.NewString())), "a stop under a fresh key", stopRepo)
}

// TestAStopChangeUnderOneKeyIsMadeOnce sends a stop under a key, then a resume under another key,
// then the stop again under the first key, as a client does that lost the stop's reply. The repeat
// answers the first answer again, marked Idempotency-Replayed, and changes nothing: the resume
// stands and the record holds one stop. The control sends the same stop under a new key, which
// stops the landings again.
//
// Then the first try of a stop's insert fails, once, with connection_failure, as a lost reply does:
// the request tries once, saves nothing and answers a 5xx, and its repeat under the same key makes
// the stop once. Last, the first try fails, once, with serialization_failure: the route runs the
// write again within the request, since Postgres ended its transaction, and the stop is made at the
// route's second attempt. A sequence counts each try of the insert, outside the transactions, and
// the write's attempt trace shows which layer ran it again.
//
// Fails where a repeat under the key of a change that committed makes the change again, so that a
// client that lost the reply of a stop undoes a later resume; where the server tries a change
// again after a failure that may follow a commit, as a retry inside the store does; or where the
// store, not the route, runs the change again after a serialization failure.
//
// A second case sends a stop under a key whose commit reaches PostgreSQL but whose reply the
// server does not get. The stop stands. A resume under another key clears it, and the stop again
// under the first key leaves the resume standing, as the key's mark committed with the stop. It
// fails where the stop's transaction commits without its request's key mark, so that a client that
// lost the reply of a stop that committed makes it again and undoes a later resume.
func TestAStopChangeUnderOneKeyIsMadeOnce(t *testing.T) {
	t.Parallel()
	t.Run("a repeat under the key of a change", func(t *testing.T) {
		t.Parallel()
		handler, database := stopServer(t, true)
		bot := mergebotstore.New(database.Pool)
		keyed := func(key string, stopped bool, reason string) *httptest.ResponseRecorder {
			r := apitest.NewDispatchRequest(t, http.MethodPatch, settingsPath, stopBody(stopRepo, stopped, reason), "alice")
			r.Header.Set("Idempotency-Key", key)
			return apitest.ServedBy(handler, r)
		}
		stands := func(what string, stopped bool, reason string, stops int) {
			t.Helper()
			stop, err := bot.OperatorStop(t.Context(), stopRepo)
			if err != nil || stop.Stopped != stopped || stop.Reason != reason {
				t.Fatalf("%s the merge bot reads %+v (error %v), want stopped=%t for %q", what, stop, err, stopped, reason)
			}
			if records := readStopRecords(t, handler, ""); records.Total != stops {
				t.Fatalf("%s the record holds %d stops, want %d", what, records.Total, stops)
			}
		}
		key := uuid.NewString()
		first := keyed(key, true, "main is red")
		requireStopSettings(t, first, "the keyed stop", stopRepo)
		requireStopSettings(t, keyed(uuid.NewString(), false, "main is green"), "the resume", stopRepo)
		repeat := keyed(key, true, "main is red")
		requireStopSettings(t, repeat, "the repeat under the stop's key", stopRepo)
		if repeat.Header().Get("Idempotency-Replayed") != "?1" || repeat.Body.String() != first.Body.String() {
			t.Fatalf("the repeat under the stop's key answers %s (Idempotency-Replayed %q), want the first answer %s replayed",
				repeat.Body.String(), repeat.Header().Get("Idempotency-Replayed"), first.Body.String())
		}
		stands("after the repeat under the stop's key", false, "main is green", 1)
		requireStopSettings(t, keyed(uuid.NewString(), true, "main is red"), "control: the same stop under a new key", stopRepo)
		stands("control: after the same stop under a new key", true, "main is red", 2)
		requireStopSettings(t, keyed(uuid.NewString(), false, "main is green"), "the second resume", stopRepo)

		failFirstTry := func(code string) {
			t.Helper()
			apitest.SeedExec(t, database, "a trigger that fails the first try of a stop's insert with "+code, `drop trigger if exists fail_first_operator_stop on merge_bot_operator_stops;
				drop sequence if exists stop_insert_tries;
				create sequence stop_insert_tries;
				create or replace function fail_first_operator_stop() returns trigger language plpgsql as $$
				begin
					if nextval('stop_insert_tries') = 1 then
						raise exception 'the first try of the stop fails here' using errcode = tg_argv[0];
					end if;
					return new;
				end $$;
				create trigger fail_first_operator_stop before insert on merge_bot_operator_stops
				for each row execute function fail_first_operator_stop('`+code+`')`)
		}
		tries := func() int64 {
			t.Helper()
			var n int64
			if err := database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end from stop_insert_tries`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}

		failFirstTry("connection_failure")
		failing := uuid.NewString()
		if response := keyed(failing, true, "main is red again"); response.Code < http.StatusInternalServerError {
			t.Fatalf("a stop whose first try failed with connection_failure = %d %s, want a 5xx", response.Code, response.Body.String())
		}
		if got := tries(); got != 1 {
			t.Fatalf("a stop whose first try failed with connection_failure tried its insert %d times, want once", got)
		}
		stands("after the failed stop", false, "main is green", 2)
		again := keyed(failing, true, "main is red again")
		requireStopSettings(t, again, "the repeat of the failed stop under its key", stopRepo)
		if again.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("the repeat of the failed stop was answered from the key (Idempotency-Replayed %q), want it made", again.Header().Get("Idempotency-Replayed"))
		}
		if got := tries(); got != 2 {
			t.Fatalf("after the repeat the stop's insert was tried %d times, want twice", got)
		}
		stands("after the repeat of the failed stop", true, "main is red again", 3)
		requireStopSettings(t, keyed(uuid.NewString(), false, "main is green"), "the third resume", stopRepo)

		apitest.ExpectConflict(t)
		failFirstTry("serialization_failure")
		before := len(testserver.AttemptsOf(t, handler, http.MethodPatch, settingsPath))
		requireStopSettings(t, keyed(uuid.NewString(), true, "a stop that met a conflict"), "a stop whose first try Postgres ended as a serialization failure", stopRepo)
		if got := tries(); got != 2 {
			t.Fatalf("a stop whose first try Postgres ended tried its insert %d times, want twice, the second within the same request", got)
		}
		attempts := testserver.AttemptsOf(t, handler, http.MethodPatch, settingsPath)[before:]
		if len(attempts) != 2 || attempts[0].RequestID != attempts[1].RequestID || attempts[0].Attempt != 1 || attempts[1].Attempt != 2 ||
			attempts[0].Status < http.StatusInternalServerError || attempts[1].Status != http.StatusOK ||
			!slices.ContainsFunc(attempts[0].Refusals, func(refused store.Refusal) bool { return refused.SQLState == "40001" }) {
			t.Fatalf("the stop that met a conflict ran as %+v, want two attempts of one request: the first ended by 40001, the second answering 200", attempts)
		}
		stands("after the stop that met a conflict", true, "a stop that met a conflict", 4)
	})
	t.Run("a stop whose commit reply was lost", func(t *testing.T) {
		t.Parallel()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo, stopOtherRepo}},
		})
		apitest.SeedPeople(t, database, "alice")
		fault := commitfaulttest.New()
		api.ServerDepsForTest(served).MergeBotStops = mergebotstore.New(storetest.Reopened(t, database, fault.Configure).Pool)
		bot := mergebotstore.New(database.Pool)
		keyed := func(key string, stopped bool, reason string) *httptest.ResponseRecorder {
			r := apitest.NewDispatchRequest(t, http.MethodPatch, settingsPath, stopBody(stopRepo, stopped, reason), "alice")
			r.Header.Set("Idempotency-Key", key)
			return apitest.ServedBy(handler, r)
		}
		stands := func(what string, stopped bool, reason string, stops int) {
			t.Helper()
			stop, err := bot.OperatorStop(t.Context(), stopRepo)
			if err != nil || stop.Stopped != stopped || stop.Reason != reason {
				t.Fatalf("%s the merge bot reads %+v (error %v), want stopped=%t for %q", what, stop, err, stopped, reason)
			}
			if records := readStopRecords(t, handler, ""); records.Total != stops {
				t.Fatalf("%s the record holds %d stops, want %d", what, records.Total, stops)
			}
		}
		fault.Arm(commitfaulttest.LostAnswer, "insert into merge_bot_operator_stops")
		key := uuid.NewString()
		if lost := keyed(key, true, "main is red"); lost.Code < http.StatusInternalServerError {
			t.Fatalf("the stop whose commit reply was lost answered %d %s, want a 5xx", lost.Code, lost.Body.String())
		}
		stands("after the stop whose commit reply was lost", true, "main is red", 1)
		requireStopSettings(t, keyed(uuid.NewString(), false, "main is green"), "the resume", stopRepo)
		if again := keyed(key, true, "main is red"); again.Code == http.StatusOK && again.Header().Get("Idempotency-Replayed") == "" {
			t.Fatalf("the stop again under the key of the stop that committed was made again: %s", again.Body.String())
		}
		stands("after the stop again under its key", false, "main is green", 1)
	})
}

// TestStopSettingsReportsTheReasonsForItsOwnRepositories fails if a refusal omits a known
// reason, counts a send in an unnamed repository, or treats a subsequent read as proof.
func TestStopSettingsReportsTheReasonsForItsOwnRepositories(t *testing.T) {
	t.Parallel()
	handler, database := newStopServer(t)
	apitest.SeedExec(t, database, "earlier build", `insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'earlier', $1, 1)`, store.OwnerLockProtocol)
	apitest.SeedExec(t, database, "unconfirmed sends", `insert into merge_bot_operator_stop_sends (repo, instance, unanswered)
		values ($1, gen_random_uuid(), false), ($1, gen_random_uuid(), false), ($1, gen_random_uuid(), true), ($2, gen_random_uuid(), true)`, stopRepo, stopOtherRepo)
	response := apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, true, "main is red"), "alice")
	apitest.RequireRefused(t, response, http.StatusServiceUnavailable, "MERGE_BOT_STOP_UNCONFIRMED")
	_, text := testserver.RefusalOf(t, response)
	for _, detail := range []string{
		"Dispatch saved the stop of " + stopRepo, "2 gone", "1 unanswered", "1 earlier build",
		"GET /api/v2/settings?include=merge_bot", "GET /api/v2/merge-bot/journal?repo=<owner/name>&day=<YYYY-MM-DD UTC>", "GitHub",
	} {
		if !strings.Contains(text, detail) {
			t.Errorf("refusal says %q, want %q", text, detail)
		}
	}
	if strings.Contains(text, stopOtherRepo) || strings.Contains(text, "65 seconds") {
		t.Fatalf("refusal mentions an unnamed repository or promises confirmation by time: %q", text)
	}
	settings := requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath+"?include=merge_bot", nil, "alice"),
		"the read after the refusal", stopRepo, stopOtherRepo)
	removed := settings[stopRepo].Removed
	if removed == nil || removed.Unanswered != 1 || removed.Gone != 2 || removed.LastRemovedAt == "" || settings[stopOtherRepo].Removed != nil {
		t.Fatalf("the settings read answers the removals %+v for %s and %+v for %s, want 1 unanswered and 2 gone at a time for %s alone",
			removed, stopRepo, settings[stopOtherRepo].Removed, stopOtherRepo, stopRepo)
	}
	if records := readStopRecords(t, handler, "?repo="+stopRepo); len(records.Items) != 1 || records.Items[0].Removed == nil || *records.Items[0].Removed != *removed {
		t.Fatalf("the record of the stops answers %+v, want the stop with the removals %+v", records.Items, *removed)
	}
}

// TestTheSettingsWriteRefusesWhatItDoesNotServe sends each write that the route refuses, and the
// callers that it does not admit. Each is refused with its code and records no stop. A restricted
// member is refused the read of the settings as well.
func TestTheSettingsWriteRefusesWhatItDoesNotServe(t *testing.T) {
	t.Parallel()
	handler, database := newStopServer(t)
	agent := testserver.PersonalTokenOwnedBy(t, database, "alice")
	for _, row := range []struct {
		name   string
		body   any
		login  string
		token  string
		status int
		code   string
	}{
		{"a repository the merge window does not serve", stopBody("acme/other", true, "red"), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a key that is no repository", stopBody("acme", true, "red"), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"two keys of one repository", map[string]any{"merge_bot": map[string]any{
			stopRepo: map[string]any{"stopped": true, "reason": "a"}, "ACME/widgets": map[string]any{"stopped": true, "reason": "b"},
		}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a key and its .git alias", map[string]any{"merge_bot": map[string]any{
			stopRepo: map[string]any{"stopped": true, "reason": "a"}, stopRepo + ".git": map[string]any{"stopped": false, "reason": "b"},
		}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a repeated repository key", json.RawMessage(`{"merge_bot":{"acme/widgets":{"stopped":true,"reason":"red"},"acme/widgets":{"stopped":false,"reason":"green"}}}`), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a repeated merge_bot member", json.RawMessage(`{"merge_bot":{"acme/widgets":{"stopped":true,"reason":"red"}},"merge_bot":{"acme/widgets":{"stopped":false,"reason":"green"}}}`), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a repeated stopped member", json.RawMessage(`{"merge_bot":{"acme/widgets":{"stopped":true,"Stopped":false,"reason":"red"}}}`), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"no repository", map[string]any{"merge_bot": map[string]any{}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"no stopped", map[string]any{"merge_bot": map[string]any{stopRepo: map[string]any{"reason": "red"}}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"no reason", map[string]any{"merge_bot": map[string]any{stopRepo: map[string]any{"stopped": true}}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"an empty reason", stopBody(stopRepo, true, "  "), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a resume with no reason", stopBody(stopRepo, false, ""), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a reason past 500 characters", stopBody(stopRepo, true, strings.Repeat("é", 501)), "alice", "", http.StatusBadRequest, "CAP_EXCEEDED"},
		{"a restricted member", stopBody(stopRepo, true, "red"), apitest.SightRestricted, "", http.StatusForbidden, "RESTRICTED_MEMBER"},
		{"a token that acts for no person", stopBody(stopRepo, true, "red"), "", agent, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"},
		{"no credential", stopBody(stopRepo, true, "red"), "", "", http.StatusUnauthorized, "NO_IDENTITY"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var response *httptest.ResponseRecorder
			if row.token != "" {
				response = apitest.TokenRequest(t, handler, http.MethodPatch, settingsPath, row.body, row.token, uuid.NewString())
			} else {
				response = apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, row.body, row.login)
			}
			apitest.RequireRefused(t, response, row.status, row.code)
		})
	}
	if records := readStopRecords(t, handler, ""); records.Total != 0 {
		t.Fatalf("the refused writes recorded %d stops, want none", records.Total)
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath+"?include=merge_bot", nil, apitest.SightRestricted),
		http.StatusForbidden, "RESTRICTED_MEMBER")
}

// TestTheRecordOfTheStopsPagesNewestFirst records three stops and reads them one to a page by next,
// newest first: each comes once, the last page names no next, limit=0 answers the total alone, a
// token is refused with another repo or where it is no token of this list, and a restricted member
// reads nothing.
func TestTheRecordOfTheStopsPagesNewestFirst(t *testing.T) {
	t.Parallel()
	handler, database := newStopServer(t)
	bot := mergebotstore.New(database.Pool)
	operator := model.Actor{Kind: "user", ID: "alice"}
	for _, reason := range []string{"first", "second", "third"} {
		if _, _, err := bot.SetOperatorStop(t.Context(), stopRepo, operator, reason, true); err != nil {
			t.Fatal(err)
		}
		if _, _, err := bot.SetOperatorStop(t.Context(), stopRepo, operator, "resume "+reason, false); err != nil {
			t.Fatal(err)
		}
	}
	var reasons []string
	query := "?limit=1&repo=" + stopRepo
	for pages := 0; ; pages++ {
		if pages == 3 {
			t.Fatalf("the list did not end after three pages, at %q", query)
		}
		page := readStopRecords(t, handler, query)
		if page.Total != 3 || len(page.Items) != 1 {
			t.Fatalf("page %s = %+v, want one of three stops", query, page)
		}
		reasons = append(reasons, page.Items[0].Reason)
		if page.Next == nil {
			break
		}
		next, err := url.Parse(*page.Next)
		if err != nil || next.Path != stopsPath {
			t.Fatalf("next %q is no address of this list: %v", *page.Next, err)
		}
		query = "?" + next.RawQuery
	}
	if strings.Join(reasons, ",") != "third,second,first" {
		t.Fatalf("the pages read %v, want third, second, first", reasons)
	}
	if count := readStopRecords(t, handler, "?limit=0"); count.Total != 3 || len(count.Items) != 0 || count.Next != nil {
		t.Fatalf("limit=0 = %+v, want the total 3 alone", count)
	}
	first := readStopRecords(t, handler, "?limit=1&repo="+stopRepo)
	token, err := url.Parse(*first.Next)
	if err != nil {
		t.Fatal(err)
	}
	pageToken := token.Query().Get("page_token")
	raw, err := base64.RawURLEncoding.DecodeString(pageToken)
	parts := strings.Split(string(raw), " ")
	if err != nil || len(parts) != 4 {
		t.Fatalf("the page token %q reads %q (error %v), want a list's name, a filter, a time and an id", pageToken, raw, err)
	}
	spoiled := func(at int, value string) string {
		changed := slices.Clone(parts)
		changed[at] = value
		return url.QueryEscape(base64.RawURLEncoding.EncodeToString([]byte(strings.Join(changed, " "))))
	}
	for _, row := range []struct {
		query, code string
		status      int
	}{
		{"?page_token=" + url.QueryEscape(pageToken) + "&repo=" + stopOtherRepo, "PAGE_TOKEN_FILTERS", http.StatusBadRequest},
		{"?page_token=" + url.QueryEscape(pageToken), "PAGE_TOKEN_FILTERS", http.StatusBadRequest},
		{"?page_token=not-a-token", "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?page_token=" + spoiled(0, "other-list") + "&repo=" + stopRepo, "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?page_token=" + spoiled(3, "urn:uuid:"+parts[3]) + "&repo=" + stopRepo, "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?page_token=" + spoiled(1, strings.ToUpper(parts[1])) + "&repo=" + stopRepo, "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?limit=201", "INVALID_LIMIT", http.StatusBadRequest},
		{"?repo=acme", "INVALID_REPOSITORY", http.StatusBadRequest},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, stopsPath+row.query, nil, "alice"), row.status, row.code)
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, stopsPath, nil, apitest.SightRestricted), http.StatusForbidden, "RESTRICTED_MEMBER")
}

// TestTheOwnerProxysSessionTokenStopsAndResumesTheMergeBot sends the stop and the resume with the
// credential the owner proxy writes with: a token of the secrets broker for its own session, acting
// for a person under the project scope person. Both are written, as that person acting through the
// session. The control sends the same session's token named for one project, as the Legion daemon's
// is, which holds no person scope and is refused with nothing written.
func TestTheOwnerProxysSessionTokenStopsAndResumesTheMergeBot(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo, stopOtherRepo}},
	})
	apitest.SeedPeople(t, rig.Database, "alice")
	send := func(answer func(jkt string) ciphertoken.Introspection, body any) *httptest.ResponseRecorder {
		caller := testserver.NewBrokerCaller(t)
		token := "owner-proxy-" + caller.Jkt
		rig.Broker.Says(token, answer(caller.Jkt))
		request := caller.Presenting(t, http.MethodPatch, settingsPath, token, body)
		request.Header.Set("Idempotency-Key", uuid.NewString())
		return rig.Serve(request)
	}
	named := func(jkt string) ciphertoken.Introspection { return apitest.LiveNamedToken(jkt) }
	apitest.RequireRefused(t, send(named, stopBody(stopRepo, true, "main is red")), http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	bot := mergebotstore.New(rig.Database.Pool)
	if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || stop.Stopped {
		t.Fatalf("after the refused stop the merge bot reads %+v (error %v), want no stop", stop, err)
	}
	for _, change := range []struct {
		stopped bool
		reason  string
	}{{true, "main is red"}, {false, "main is green"}} {
		got := requireStopSettings(t, send(apitest.PersonScopedTokenAnswer, stopBody(stopRepo, change.stopped, change.reason)), "the owner proxy's change", stopRepo)[stopRepo]
		by := got.UpdatedBy
		if got.Stopped != change.stopped || got.Reason == nil || *got.Reason != change.reason || by == nil || by.Kind != "user" || by.ID != apitest.BrokerTestPerson ||
			by.Act == nil || by.Act.Session != apitest.BrokerTestSession {
			t.Fatalf("after the owner proxy's change to stopped %t %s reads %+v by %+v, want it by %s acting through session %s",
				change.stopped, stopRepo, got, by, apitest.BrokerTestPerson, apitest.BrokerTestSession)
		}
		if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || stop.Stopped != change.stopped {
			t.Fatalf("the merge bot reads the stop of %s as %+v (error %v), want stopped %t", stopRepo, stop, err, change.stopped)
		}
	}
}

func TestTheStopRoutesWithNoMergeBotRecordsAreFeatureOff(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo}, NoMergeBot: true},
	})
	apitest.SeedPeople(t, database, "alice")
	for _, send := range []struct {
		method, target string
		body           any
	}{
		{http.MethodGet, settingsPath + "?include=merge_bot", nil},
		{http.MethodPatch, settingsPath, stopBody(stopRepo, true, "red")},
		{http.MethodGet, stopsPath, nil},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, send.method, send.target, send.body, "alice"), http.StatusNotFound, "FEATURE_OFF")
	}
}

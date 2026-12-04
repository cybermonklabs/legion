package listenerfake

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The fake's own rows, the ones no real listener handler writes (testdata/answer-inventory.tsv's
// fake-only rows): each is a case below named by its row's id, which drives the fake over HTTP
// into that answer and checks it, and the status fakeAnswers declares for it. Every control route
// is a case, with the refusal of a body naming a member it does not know; and the send hold has
// a case for each row of its state table (plan.md, "State tables, one test row each").

func TestMain(m *testing.M) {
	os.Exit(testnats.Main(m))
}

// fakeSide is a fake listener of the test's own, served on a loopback listener of its own
// (testport.ListenLoopback) until the test ends, with a client of its own.
type fakeSide struct {
	fake   *Fake
	url    string
	client *http.Client
}

func newFakeSide(t *testing.T, config Config) *fakeSide {
	t.Helper()
	fake := New(config)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the fake listener: %v", err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: fake}}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(fake.Close)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &fakeSide{fake: fake, url: server.URL, client: &http.Client{Transport: transport}}
}

// answer is one answer of the fake: its status, its Retry-After, its Content-Type, its body as
// sent, and that body decoded (nil when it is no JSON).
type answer struct {
	status      int
	retryAfter  string
	contentType string
	raw         []byte
	body        any
	isJSON      bool
}

func (f *fakeSide) do(t *testing.T, method, path, body string) answer {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, f.url+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := f.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", method, path, err)
	}
	got := answer{status: response.StatusCode, retryAfter: response.Header.Get("Retry-After"), contentType: response.Header.Get("Content-Type"), raw: raw}
	got.isJSON = json.Unmarshal(raw, &got.body) == nil
	return got
}

func (f *fakeSide) get(t *testing.T, path string) answer {
	t.Helper()
	return f.do(t, http.MethodGet, path, "")
}

func (f *fakeSide) put(t *testing.T, path, body string) answer {
	t.Helper()
	return f.do(t, http.MethodPut, path, body)
}

func (f *fakeSide) patch(t *testing.T, sessionID, body string) answer {
	t.Helper()
	return f.do(t, http.MethodPatch, "/__fixture/sessions/"+sessionID, body)
}

// mustOK sends body to path and fails t unless the fake answers 200.
func (f *fakeSide) mustOK(t *testing.T, method, path, body string) answer {
	t.Helper()
	got := f.do(t, method, path, body)
	if got.status != http.StatusOK {
		t.Fatalf("%s %s %s = %d %s, want 200", method, path, body, got.status, got.raw)
	}
	return got
}

// requireAnswer fails t unless got is answer id's declared status and its body is want, compared
// as JSON.
func requireAnswer(t *testing.T, id string, got answer, want string) {
	t.Helper()
	if declared := declaredStatus(id); declared == 0 || got.status != declared {
		t.Fatalf("%s: status %d, want %d, the status fakeAnswers declares (body %s)", id, got.status, declared, got.raw)
	}
	var wanted any
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatalf("%s: the wanted body does not decode: %v", id, err)
	}
	if !got.isJSON || !jsonEqual(got.body, wanted) {
		t.Fatalf("%s: body %s, want %s", id, got.raw, want)
	}
}

// requireRefusal fails t unless got is answer id's declared status and a body {error} whose error
// holds every one of parts.
func requireRefusal(t *testing.T, id string, got answer, parts ...string) {
	t.Helper()
	if declared := declaredStatus(id); declared == 0 || got.status != declared {
		t.Fatalf("%s: status %d, want %d, the status fakeAnswers declares (body %s)", id, got.status, declared, got.raw)
	}
	refusal, _ := got.body.(map[string]any)
	message, _ := refusal["error"].(string)
	for _, part := range parts {
		if !strings.Contains(message, part) {
			t.Fatalf("%s: body %s, want an error naming %q", id, got.raw, part)
		}
	}
}

// declaredStatus is the status fakeAnswers declares for the answer id.
func declaredStatus(id string) int {
	for _, a := range fakeAnswers {
		if a.ID == id {
			return a.Status
		}
	}
	return 0
}

func jsonEqual(a, b any) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}

// The bodies of the cases below, as e2e/agents.ts writes them.
const (
	plannerSeed  = `{"session_id":"ses-planner","title":"Planner","dir":"/workspaces/planner","machine_id":"planner-host","roles":["planner"],"capabilities":["aside","btw"]}`
	reviewerSeed = `{"session_id":"ses-reviewer","title":"Reviewer","machine_id":"reviewer-host","roles":["planner"],"last_seen":1762000001000}`
	plannerSend  = `{"source":"dispatch","message":"Heads up","payload":"{}","idempotency_key":"key-1","target_session":"ses-planner"}`
)

// TestTheListsAnswerTheCodelessOutageWhileDown: with the lists down, both list reads answer 503
// with no code and no Retry-After, the outage in front of a listener that does not answer, which
// Dispatch reads as unreachable; every other route answers as before.
func TestTheListsAnswerTheCodelessOutageWhileDown(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
	f.mustOK(t, http.MethodPut, "/__fixture/lists", `{"state":"down"}`)
	for id, path := range map[string]string{"sessions-down": "/v1/sessions?include=unresponsive", "interests-down": "/v1/interests/"} {
		got := f.get(t, path)
		requireAnswer(t, id, got, `{"error":"envoy: the message bus did not answer: nats: no responders available"}`)
		if got.retryAfter != "" {
			t.Fatalf("%s: Retry-After %q, want none", id, got.retryAfter)
		}
	}
	if got := f.get(t, "/v1/registry/ses-planner?include=unresponsive"); got.status != http.StatusOK {
		t.Fatalf("the registry read beside lists that are down = %d %s, want 200", got.status, got.raw)
	}
}

// TestResetForgetsEverySeedEverySendAndEveryFrame: PUT /__fixture/reset, with no body as
// e2e/agents.ts sends it or with {}, answers {ok: true} and leaves the fake as New made it: no
// session, interest, Legion agent, send or unsubscribe call, its lists and its registry ok.
func TestResetForgetsEverySeedEverySendAndEveryFrame(t *testing.T) {
	t.Parallel()
	t.Run("control-put-reset", func(t *testing.T) {
		f := newFakeSide(t, Config{})
		for _, body := range []string{"", "{}"} {
			f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
			f.mustOK(t, http.MethodPut, "/__fixture/interests", `[{"session_id":"ses-planner","topics":["notifications.team.x"]}]`)
			f.mustOK(t, http.MethodPut, "/__fixture/lists", `{"state":"refilling"}`)
			f.mustOK(t, http.MethodPut, "/__fixture/legion-registry", `{"state":"unopened"}`)
			f.mustOK(t, http.MethodPost, "/v1/messages/send", plannerSend)
			f.mustOK(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses-planner","topics":["notifications.team.x"]}`)
			requireAnswer(t, "control-put-reset", f.put(t, "/__fixture/reset", body), `{"ok":true}`)
			for path, want := range map[string]string{
				"/v1/sessions?include=unresponsive":        `[]`,
				"/v1/interests/":                           `[]`,
				"/__fixture/sends":                         `[]`,
				"/__fixture/unsubscribe-calls":             `[]`,
				"/v1/legion/agents?issue=INFRA-448":        `{"entries":[]}`,
				"/v1/legion/agents/roles/legion-infra-x-y": `{"entries":[],"answering":false}`,
			} {
				if got := f.get(t, path); got.status != http.StatusOK || !jsonEqual(got.body, decoded(t, want)) {
					t.Fatalf("GET %s after a reset = %d %s, want 200 %s", path, got.status, got.raw, want)
				}
			}
		}
	})
}

func decoded(t *testing.T, body string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

// TestTheSessionSeedReplacesTheSessionsAndKeepsWhatATestSetApart: PUT /__fixture/sessions answers
// {ok: true} and replaces the sessions, each live and taking every send, with their sends and
// patches gone; the interest rows, the list state and the Legion agent registry stay.
func TestTheSessionSeedReplacesTheSessionsAndKeepsWhatATestSetApart(t *testing.T) {
	t.Parallel()
	t.Run("control-put-sessions", func(t *testing.T) {
		f := newFakeSide(t, Config{Now: func() time.Time { return time.UnixMilli(1762000005000) }})
		f.mustOK(t, http.MethodPut, "/__fixture/interests", `[{"session_id":"ses-planner","topics":["notifications.team.x"],"updated_at":5}]`)
		f.mustOK(t, http.MethodPut, "/__fixture/legion-agents", `[`+legionEntry("ses-tester", "2026-10-26T03:15:00Z")+`]`)
		f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
		f.mustOK(t, http.MethodPost, "/v1/messages/send", plannerSend)
		f.patch(t, "ses-planner", `{"state":"unresponsive"}`)
		requireAnswer(t, "control-put-sessions", f.put(t, "/__fixture/sessions", "["+plannerSeed+","+reviewerSeed+"]"), `{"ok":true}`)
		got := f.get(t, "/v1/sessions")
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(got.raw, &rows); err != nil || len(rows) != 2 {
			t.Fatalf("GET /v1/sessions after the reseed = %d %s, want both seeded sessions", got.status, got.raw)
		}
		if rows[0].State != session.Live || rows[0].LastSeen != 1762000005000 || rows[0].Host != "planner-host" ||
			rows[0].Dir != "/workspaces/planner" || len(rows[0].Topics) != 1 || rows[0].Topics[0] != contracts.LegacyAgentSubject("ses-planner") {
			t.Fatalf("the planner's row = %+v, want it live again, seen at the fake's now, its host its machine, its topics its own agent subject", rows[0])
		}
		if rows[1].LastSeen != 1762000001000 {
			t.Fatalf("the reviewer's row = %+v, want its seeded last_seen", rows[1])
		}
		if sends := f.get(t, "/__fixture/sends"); string(sends.raw) != "[]\n" {
			t.Fatalf("the sends after the reseed = %s, want none", sends.raw)
		}
		if interests := f.get(t, "/v1/interests/"); !strings.Contains(string(interests.raw), `"ses-planner"`) {
			t.Fatalf("the interests after the reseed = %s, want the row seeded before it", interests.raw)
		}
		if agents := f.get(t, "/v1/legion/agents?issue=INFRA-448"); !strings.Contains(string(agents.raw), `"ses-tester"`) {
			t.Fatalf("the Legion agents after the reseed = %s, want the entry seeded before it", agents.raw)
		}
	})
}

// legionEntry is one Legion agent registry entry as e2e/agents.ts's legionAgentEntry writes it.
func legionEntry(sessionID, startedAt string) string {
	return `{"harness":"omp","issue":"INFRA-448","legion_project":"infra","role":"tester","role_token":"legion-infra-infra-448-tester",` +
		`"session_id":"` + sessionID + `","started_at":"` + startedAt + `","title":"Legion tester · INFRA-448"}`
}

// TestTheLegionAgentSeedAnswersEachReadWithItsReplacement: PUT /__fixture/legion-agents answers
// {ok: true} and replaces the registry's entries, which each of the three reads answers with
// recorded_at its started_at, live false for a session the fake holds no registration of, and the
// session that replaced it within its role token, newest first.
func TestTheLegionAgentSeedAnswersEachReadWithItsReplacement(t *testing.T) {
	t.Parallel()
	t.Run("control-put-legion-agents", func(t *testing.T) {
		f := newFakeSide(t, Config{})
		requireAnswer(t, "control-put-legion-agents", f.put(t, "/__fixture/legion-agents",
			`[`+legionEntry("ses-first", "2026-10-26T03:15:00Z")+`,`+legionEntry("ses-second", "2026-10-26T04:15:00Z")+`]`), `{"ok":true}`)
		var list listenerwire.LegionRoleAgentList
		if err := json.Unmarshal(f.get(t, "/v1/legion/agents/roles/legion-infra-infra-448-tester").raw, &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Entries) != 2 || list.Entries[0].SessionID != "ses-second" || list.Entries[0].ReplacedBy != nil ||
			list.Entries[1].ReplacedBy == nil || *list.Entries[1].ReplacedBy != "ses-second" || *list.Entries[1].ReplacedAt != "2026-10-26T04:15:00Z" ||
			list.Entries[1].RecordedAt != "2026-10-26T03:15:00Z" || list.Entries[0].Live {
			t.Fatalf("the role's entries = %+v, want the second newest and unreplaced, the first replaced by it", list.Entries)
		}
	})
}

// TestTheLegionRegistryStateRefusesItsThreeReads: PUT /__fixture/legion-registry answers {state}
// and puts the three registry reads in that state; a state it does not know is 400 naming the
// three.
func TestTheLegionRegistryStateRefusesItsThreeReads(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	t.Run("control-put-legion-registry-ok", func(t *testing.T) {
		requireAnswer(t, "control-put-legion-registry-ok", f.put(t, "/__fixture/legion-registry", `{"state":"unreadable"}`), `{"state":"unreadable"}`)
		if got := f.get(t, "/v1/legion/agents/sessions/ses-tester"); got.status != http.StatusServiceUnavailable || got.retryAfter != "1" {
			t.Fatalf("a registry read with the registry unreadable = %d (Retry-After %q) %s, want 503 with Retry-After: 1", got.status, got.retryAfter, got.raw)
		}
		requireAnswer(t, "control-put-legion-registry-ok", f.put(t, "/__fixture/legion-registry", `{"state":"ok"}`), `{"state":"ok"}`)
	})
	t.Run("control-put-legion-registry-bad-state", func(t *testing.T) {
		for _, body := range []string{`{"state":"down"}`, `{}`} {
			requireAnswer(t, "control-put-legion-registry-bad-state", f.put(t, "/__fixture/legion-registry", body), `{"error":"state must be ok, unopened or unreadable"}`)
		}
	})
}

// TestTheListsStateSetsTheRefillingAnswerAndItsRetryAfter: PUT /__fixture/lists answers
// {retry_after_seconds, state}, 5 unless the body names its own, which the refilling answer then
// carries as Retry-After; a state it does not know, and a Retry-After that is no whole number of
// seconds from 1, are 400.
func TestTheListsStateSetsTheRefillingAnswerAndItsRetryAfter(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	t.Run("control-put-lists-ok", func(t *testing.T) {
		requireAnswer(t, "control-put-lists-ok", f.put(t, "/__fixture/lists", `{"state":"refilling"}`), `{"retry_after_seconds":5,"state":"refilling"}`)
		requireAnswer(t, "control-put-lists-ok", f.put(t, "/__fixture/lists", `{"state":"refilling","retry_after_seconds":1}`), `{"retry_after_seconds":1,"state":"refilling"}`)
		if got := f.get(t, "/v1/sessions"); got.status != http.StatusServiceUnavailable || got.retryAfter != "1" {
			t.Fatalf("the session list while refilling = %d (Retry-After %q) %s, want 503 with Retry-After: 1", got.status, got.retryAfter, got.raw)
		}
		requireAnswer(t, "control-put-lists-ok", f.put(t, "/__fixture/lists", `{"state":"ok"}`), `{"retry_after_seconds":5,"state":"ok"}`)
	})
	t.Run("control-put-lists-bad-state", func(t *testing.T) {
		for _, body := range []string{`{"state":"unopened"}`, `{}`} {
			requireAnswer(t, "control-put-lists-bad-state", f.put(t, "/__fixture/lists", body), `{"error":"state must be ok, refilling or down"}`)
		}
	})
	t.Run("control-put-lists-bad-retry-after", func(t *testing.T) {
		for _, seconds := range []string{"0", "-1", "1.5"} {
			requireAnswer(t, "control-put-lists-bad-retry-after", f.put(t, "/__fixture/lists", `{"state":"refilling","retry_after_seconds":`+seconds+`}`),
				`{"error":"retry_after_seconds must be a whole number of seconds, 1 or more"}`)
		}
	})
}

// TestASessionPatchChecksEveryMemberBeforeItAppliesAny: PATCH /__fixture/sessions/<id> answers the
// session's fixture state once applied, with last_seen while one is set, 404 for a session the
// fake does not hold, and 400 naming the first member it refuses, applying none.
func TestASessionPatchChecksEveryMemberBeforeItAppliesAny(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
	t.Run("control-patch-session-ok-no-last-seen", func(t *testing.T) {
		requireAnswer(t, "control-patch-session-ok-no-last-seen", f.patch(t, "ses-planner", `{"send_hold":true,"send_status":404,"state":"unresponsive"}`),
			`{"live":true,"record":"present","send_hold":true,"send_state":"connected","send_status":404,"session_id":"ses-planner","state":"unresponsive","stopped":false}`)
	})
	t.Run("control-patch-session-ok-with-last-seen", func(t *testing.T) {
		requireAnswer(t, "control-patch-session-ok-with-last-seen", f.patch(t, "ses-planner", `{"send_hold":false,"stopped":true,"last_seen":1762000002000,"record":"unreadable","send_state":"stopped"}`),
			`{"last_seen":1762000002000,"live":false,"record":"unreadable","send_hold":false,"send_state":"stopped","send_status":404,"session_id":"ses-planner","state":"unresponsive","stopped":true}`)
	})
	t.Run("control-patch-session-unknown", func(t *testing.T) {
		requireAnswer(t, "control-patch-session-unknown", f.patch(t, "ses-nobody", `{"live":false}`), `{"error":"unknown fixture session ses-nobody"}`)
	})
	for _, c := range []struct{ id, body, want string }{
		{"control-patch-session-bad-send-status", `{"live":true,"send_status":500}`, "send_status must be 200, 404 or 503"},
		{"control-patch-session-bad-send-hold", `{"live":true,"send_hold":"yes"}`, "send_hold must be true or false"},
		{"control-patch-session-bad-send-hold", `{"send_hold":null}`, "send_hold must be true or false"},
		{"control-patch-session-bad-send-hold", `{"send_hold":1}`, "send_hold must be true or false"},
		{"control-patch-session-bad-record", `{"live":true,"record":"gone"}`, "record must be present, absent or unreadable"},
		{"control-patch-session-bad-send-state", `{"live":true,"send_state":"no_receiver"}`, "send_state must be connected or stopped"},
		{"control-patch-session-bad-state", `{"live":true,"state":"gone"}`, "state must be live or unresponsive"},
		{"control-patch-session-bad-last-seen", `{"live":true,"last_seen":0}`, "last_seen must be a positive whole number of epoch milliseconds"},
	} {
		t.Run(c.id, func(t *testing.T) {
			requireAnswer(t, c.id, f.patch(t, "ses-planner", c.body), `{"error":"`+c.want+`"}`)
		})
	}
	if got := f.patch(t, "ses-planner", `{}`); !strings.Contains(string(got.raw), `"live":false`) {
		t.Fatalf("the session after the refused patches = %s, want each refused patch to have changed nothing (live still false)", got.raw)
	}
}

// TestTheSendsListEachSendAsSent: GET /__fixture/sends lists every send since the last reset or
// reseed, oldest first, each as Dispatch sent it, connected_only only where it carried it, and
// held false once it answered.
func TestTheSendsListEachSendAsSent(t *testing.T) {
	t.Parallel()
	t.Run("control-get-sends", func(t *testing.T) {
		f := newFakeSide(t, Config{})
		f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
		requireAnswer(t, "control-get-sends", f.get(t, "/__fixture/sends"), `[]`)
		f.mustOK(t, http.MethodPost, "/v1/messages/send", plannerSend)
		f.mustOK(t, http.MethodPost, "/v1/messages/send", `{"source":"dispatch","message":"switch","payload":"{}","idempotency_key":"key-2","urgency":"high","expects_reply":"optional","target_session":"ses-planner","connected_only":true}`)
		requireAnswer(t, "control-get-sends", f.get(t, "/__fixture/sends"),
			`[{"source":"dispatch","message":"Heads up","payload":"{}","idempotency_key":"key-1","target_session":"ses-planner","held":false},`+
				`{"source":"dispatch","message":"switch","payload":"{}","idempotency_key":"key-2","urgency":"high","expects_reply":"optional","target_session":"ses-planner","connected_only":true,"held":false}]`)
	})
}

// TestTheInterestSeedAndTheUnsubscribeCalls: PUT /__fixture/interests answers {ok: true} and
// replaces the interest rows, answered as seeded; GET /__fixture/unsubscribe-calls lists each
// unsubscribe as sent, and the unsubscribe takes its topics off the row.
func TestTheInterestSeedAndTheUnsubscribeCalls(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	t.Run("control-put-interests", func(t *testing.T) {
		requireAnswer(t, "control-put-interests", f.put(t, "/__fixture/interests",
			`[{"session_id":"ses-b","topics":["notifications.team.x","notifications.team.y"],"updated_at":2,"last_seen":3},{"session_id":"ses-a","topics":[]}]`), `{"ok":true}`)
		requireAnswer(t, "interests-row", f.get(t, "/v1/interests/"),
			`[{"session_id":"ses-a","machine_id":"","dir":"","topics":[],"updated_at":0},`+
				`{"session_id":"ses-b","machine_id":"","dir":"","topics":["notifications.team.x","notifications.team.y"],"updated_at":2,"last_seen":3}]`)
		requireAnswer(t, "interests-row", f.get(t, "/v1/interests/?subject=notifications.team.y"),
			`[{"session_id":"ses-b","machine_id":"","dir":"","topics":["notifications.team.x","notifications.team.y"],"updated_at":2,"last_seen":3}]`)
		requireAnswer(t, "interests-empty", f.get(t, "/v1/interests/?subject=notifications.team.z"), `[]`)
	})
	t.Run("control-get-unsubscribe-calls", func(t *testing.T) {
		requireAnswer(t, "control-get-unsubscribe-calls", f.get(t, "/__fixture/unsubscribe-calls"), `[]`)
		requireAnswer(t, "unsubscribe", f.do(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses-b","topics":["notifications.team.x"]}`), `{"removed":["notifications.team.x"]}`)
		requireAnswer(t, "unsubscribe", f.do(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses-nobody","topics":["notifications.team.x"]}`), `{"removed":[]}`)
		requireAnswer(t, "control-get-unsubscribe-calls", f.get(t, "/__fixture/unsubscribe-calls"),
			`[{"session_id":"ses-b","topics":["notifications.team.x"]},{"session_id":"ses-nobody","topics":["notifications.team.x"]}]`)
		requireAnswer(t, "interest-row", f.get(t, "/v1/interests/ses-b"),
			`{"session_id":"ses-b","machine_id":"","dir":"","topics":["notifications.team.y"],"updated_at":2,"last_seen":3}`)
	})
}

// TestHealthzAnswersEveryMethod: /healthz, the harness's readiness probe, answers {ok: true} to
// any method, on a fake with no bus and on one whose bus answered.
func TestHealthzAnswersEveryMethod(t *testing.T) {
	t.Parallel()
	t.Run("healthz", func(t *testing.T) {
		for _, config := range []Config{{}, {NATSURLs: []string{testnats.URL(t)}}} {
			f := newFakeSide(t, config)
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
				requireAnswer(t, "healthz", f.do(t, method, "/healthz", ""), `{"ok":true}`)
			}
		}
	})
}

// TestEveryOtherRouteIsTheFakesPlainNotFound: a path the fake does not serve, and a served path
// under another method, answers 404 plain text "not found", as fake-envoy.ts did.
func TestEveryOtherRouteIsTheFakesPlainNotFound(t *testing.T) {
	t.Parallel()
	t.Run("catch-all-404", func(t *testing.T) {
		f := newFakeSide(t, Config{})
		for _, c := range []struct{ method, path string }{
			{http.MethodGet, "/v1/no-such-route"},
			{http.MethodPost, "/v1/sessions"},
			{http.MethodGet, "/v1/messages/send"},
			{http.MethodGet, "/v1/sessions/ses-planner"},
			{http.MethodPost, "/v1/sessions/ses-planner/successors"},
			{http.MethodGet, "/__fixture/reset"},
			{http.MethodPost, "/__fixture/sessions"},
			{http.MethodPut, "/__fixture/no-such-fixture"},
		} {
			got := f.do(t, c.method, c.path, "")
			if got.status != declaredStatus("catch-all-404") || got.isJSON || string(got.raw) != "not found" || !strings.HasPrefix(got.contentType, "text/plain") {
				t.Fatalf("%s %s = %d %q (%s), want 404 plain text not found", c.method, c.path, got.status, got.raw, got.contentType)
			}
		}
	})
}

// TestEveryControlBodyRefusesWhatItDoesNotKnow: each control route that takes a body refuses, 400
// {code: invalid_fixture, error}, a member it does not know, at any depth, naming the route and
// the member - send_delay_ms, the delay a hold replaced, among them - and a body that is not JSON
// or holds a second value; the state the fake held before stays as it was.
func TestEveryControlBodyRefusesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	t.Run("control-invalid-body", func(t *testing.T) {
		f := newFakeSide(t, Config{})
		f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
		for _, c := range []struct{ method, path, body, member string }{
			{http.MethodPatch, "/__fixture/sessions/ses-planner", `{"send_delay_ms":4000}`, "send_delay_ms"},
			{http.MethodPatch, "/__fixture/sessions/ses-planner", `{"live":true,"lve":false}`, "lve"},
			{http.MethodPut, "/__fixture/sessions", `[{"session_id":"ses-x","title":"X","machine":"m"}]`, "machine"},
			{http.MethodPut, "/__fixture/sessions", `[{"session_id":"ses-x","title":"X","tmux_place":{"socket":"s","pane":"%1"}}]`, "pane"},
			{http.MethodPut, "/__fixture/interests", `[{"session_id":"ses-x","topics":[],"stopped":true}]`, "stopped"},
			{http.MethodPut, "/__fixture/legion-agents", `[{"session_id":"ses-x","live":true}]`, "live"},
			{http.MethodPut, "/__fixture/legion-registry", `{"state":"ok","retry_after_seconds":1}`, "retry_after_seconds"},
			{http.MethodPut, "/__fixture/lists", `{"state":"ok","retry_after":1}`, "retry_after"},
			{http.MethodPut, "/__fixture/reset", `{"everything":true}`, "everything"},
		} {
			got := f.do(t, c.method, c.path, c.body)
			refusal, _ := got.body.(map[string]any)
			message, _ := refusal["error"].(string)
			if got.status != declaredStatus("control-invalid-body") || refusal["code"] != "invalid_fixture" ||
				!strings.Contains(message, `"`+c.member+`"`) || !strings.Contains(message, c.path) || len(refusal) != 2 {
				t.Errorf("%s %s %s = %d %s, want 400 {code: invalid_fixture, error} naming the route and the member %q", c.method, c.path, c.body, got.status, got.raw, c.member)
			}
		}
		for _, c := range []struct{ method, path, body string }{
			{http.MethodPut, "/__fixture/sessions", `not json`},
			{http.MethodPut, "/__fixture/sessions", `{"session_id":"ses-x"}`},
			{http.MethodPut, "/__fixture/interests", `[] []`},
			{http.MethodPatch, "/__fixture/sessions/ses-planner", `{"live":"yes"}`},
			{http.MethodPatch, "/__fixture/sessions/ses-planner", `{"send_status":200.5}`},
			{http.MethodPut, "/__fixture/legion-agents", ``},
		} {
			got := f.do(t, c.method, c.path, c.body)
			if refusal, _ := got.body.(map[string]any); got.status != http.StatusBadRequest || refusal["code"] != "invalid_fixture" {
				t.Errorf("%s %s %q = %d %s, want 400 invalid_fixture", c.method, c.path, c.body, got.status, got.raw)
			}
		}
		if got := f.get(t, "/v1/sessions"); !strings.Contains(string(got.raw), `"ses-planner"`) || strings.Contains(string(got.raw), `"ses-x"`) {
			t.Fatalf("the sessions after the refused bodies = %s, want the session seeded before them alone", got.raw)
		}
	})
}

// TestTheBusRoutesOfAFakeWithNoBusAnswerConflict: on a fake with no bus, GET
// /__fixture/bus-frames and PUT and DELETE /__fixture/role-claims/<role> answer 409 naming the
// unset DISPATCH_E2E_NATS_URLS, after a claim's 404 for a role with no live holder.
func TestTheBusRoutesOfAFakeWithNoBusAnswerConflict(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
	const noBus = `{"error":"this listener has no bus: DISPATCH_E2E_NATS_URLS is unset"}`
	t.Run("control-get-bus-frames-no-bus", func(t *testing.T) {
		requireAnswer(t, "control-get-bus-frames-no-bus", f.get(t, "/__fixture/bus-frames"), noBus)
	})
	t.Run("control-put-role-claims-no-holder", func(t *testing.T) {
		requireAnswer(t, "control-put-role-claims-no-holder", f.put(t, "/__fixture/role-claims/reviewer", ""), `{"error":"no live holder for role reviewer"}`)
	})
	t.Run("control-put-role-claims-no-bus", func(t *testing.T) {
		requireAnswer(t, "control-put-role-claims-no-bus", f.put(t, "/__fixture/role-claims/planner", ""), noBus)
	})
	t.Run("control-delete-role-claims-no-bus", func(t *testing.T) {
		requireAnswer(t, "control-delete-role-claims-no-bus", f.do(t, http.MethodDelete, "/__fixture/role-claims/planner", ""), noBus)
	})
}

// TestAFakeWhoseBusDidNotAnswerSaysSo: a fake given a bus its connect could not reach answers
// /healthz 503, so the launcher's readiness wait fails naming it, and each bus route answers the
// same 503.
func TestAFakeWhoseBusDidNotAnswerSaysSo(t *testing.T) {
	t.Parallel()
	refused := "nats://" + testport.Refused(t)
	f := newFakeSide(t, Config{NATSURLs: []string{refused}})
	f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
	t.Run("healthz-bus-unreachable", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			requireRefusal(t, "healthz-bus-unreachable", f.do(t, method, "/healthz", ""), "could not reach its bus at "+refused)
		}
	})
	t.Run("control-bus-failed", func(t *testing.T) {
		requireRefusal(t, "control-bus-failed", f.get(t, "/__fixture/bus-frames"), refused)
		requireRefusal(t, "control-bus-failed", f.put(t, "/__fixture/role-claims/planner", ""), refused)
		requireRefusal(t, "control-bus-failed", f.do(t, http.MethodDelete, "/__fixture/role-claims/planner", ""), refused)
	})
}

// TestTheBusFramesAreWhatDispatchPublishedOnTheAgentSubjects: a fake with a bus lists, oldest
// first, each message published on an agent subject since its last reset, with the session the
// subject names and the envelope as JSON, or as its text where it is not JSON; ?session= lists one
// session's alone, a reseed keeps them and a reset clears them.
func TestTheBusFramesAreWhatDispatchPublishedOnTheAgentSubjects(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	f := newFakeSide(t, Config{NATSURLs: []string{url}})
	t.Run("control-get-bus-frames-empty", func(t *testing.T) {
		requireAnswer(t, "control-get-bus-frames-empty", f.get(t, "/__fixture/bus-frames"), `[]`)
	})
	t.Run("control-get-bus-frames-rows", func(t *testing.T) {
		publisher := testnats.Connect(t, url)
		for subject, data := range map[string]string{
			contracts.LegacyAgentSubject("ses-planner"):  `{"event_id":"dispatch-1"}`,
			contracts.LegacyAgentSubject("ses-reviewer"): `not an envelope`,
		} {
			if err := publisher.Publish(subject, []byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		if err := publisher.Publish("notifications.team.x", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		if err := publisher.Flush(); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "both frames read off the bus", func() (string, bool) {
			got := f.get(t, "/__fixture/bus-frames")
			frames, _ := got.body.([]any)
			return string(got.raw), len(frames) == 2
		})
		requireAnswer(t, "control-get-bus-frames-rows", f.get(t, "/__fixture/bus-frames?session=ses-planner"),
			`[{"subject":"notifications.agent.ses-planner","session":"ses-planner","envelope":{"event_id":"dispatch-1"}}]`)
		requireAnswer(t, "control-get-bus-frames-rows", f.get(t, "/__fixture/bus-frames?session=ses-reviewer"),
			`[{"subject":"notifications.agent.ses-reviewer","session":"ses-reviewer","envelope":"not an envelope"}]`)
		f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
		if frames, _ := f.get(t, "/__fixture/bus-frames").body.([]any); len(frames) != 2 {
			t.Fatalf("the frames after a reseed = %v, want both kept", frames)
		}
		f.mustOK(t, http.MethodPut, "/__fixture/reset", "")
		requireAnswer(t, "control-get-bus-frames-empty", f.get(t, "/__fixture/bus-frames"), `[]`)
	})
}

// TestARoleClaimIsWrittenWhereDispatchsOutboxReadsIt: PUT /__fixture/role-claims/<role> writes the
// role's claim, naming the fake's live holder, and the holder's registration into the listener's
// own buckets on the bus, which Dispatch's outbox reads through internal/roles.Buckets as it reads
// the real listener's: a holder that is live, with the claim's previous holder named once another
// claims the role. DELETE releases both, and answers the holder it released.
func TestARoleClaimIsWrittenWhereDispatchsOutboxReadsIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	now := time.Now()
	f := newFakeSide(t, Config{NATSURLs: []string{url}, Now: func() time.Time { return now }})
	client, err := bus.Connect([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect Dispatch's reader: %v", err)
	}
	t.Cleanup(client.Close)
	outbox := roles.NewBuckets(client, roles.Windows{Now: func() time.Time { return now }})
	ctx := testwait.Context(t)
	t.Run("control-put-role-claims-ok", func(t *testing.T) {
		f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
		requireAnswer(t, "control-put-role-claims-ok", f.put(t, "/__fixture/role-claims/planner", ""), `{"holder":"ses-planner","previous":"","role":"planner"}`)
		claim, err := outbox.RoleClaim(ctx, "planner")
		if err != nil || claim.HolderSessionID != "ses-planner" {
			t.Fatalf("the outbox reads the claim %+v (%v), want ses-planner's", claim, err)
		}
		entry, err := outbox.Holder(ctx, "ses-planner")
		if err != nil || entry.Title != "Planner" || entry.Dir != "/workspaces/planner" || entry.Host != "planner-host" || outbox.EntryState(entry) != session.Live {
			t.Fatalf("the outbox reads the holder's registration %+v (%v), want the planner's, live", entry, err)
		}
		f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+reviewerSeed+"]")
		requireAnswer(t, "control-put-role-claims-ok", f.put(t, "/__fixture/role-claims/planner", ""), `{"holder":"ses-reviewer","previous":"ses-planner","role":"planner"}`)
	})
	t.Run("control-delete-role-claims-ok", func(t *testing.T) {
		requireAnswer(t, "control-delete-role-claims-ok", f.do(t, http.MethodDelete, "/__fixture/role-claims/planner", ""), `{"released":"ses-reviewer","role":"planner"}`)
		if claim, err := outbox.RoleClaim(ctx, "planner"); err != nil || claim.HolderSessionID != "" {
			t.Fatalf("the outbox reads the claim %+v (%v) after its release, want none", claim, err)
		}
		if _, err := outbox.Holder(ctx, "ses-reviewer"); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("the outbox reads the released holder's registration (%v), want none", err)
		}
		requireAnswer(t, "control-delete-role-claims-ok", f.do(t, http.MethodDelete, "/__fixture/role-claims/planner", ""), `{"released":"","role":"planner"}`)
	})
}

// The send hold's state table (plan.md, "State tables, one test row each": the Envoy send hold has
// the rows of the GitHub check-runs hold), one case per row.

// heldSend starts a send to ses-planner on f's handler in this process, under ctx, and answers the
// channel its recorder arrives on once the handler returns, after waiting until the fake lists the
// send held.
func heldSend(t *testing.T, f *fakeSide, ctx context.Context) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages/send", strings.NewReader(plannerSend))
	returned := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		f.fake.ServeHTTP(recorder, request)
		returned <- recorder
	}()
	testwait.Until(t, "the send to be recorded and held", func() (string, bool) {
		got := f.get(t, "/__fixture/sends")
		return string(got.raw), strings.Contains(string(got.raw), `"held":true`)
	})
	return returned
}

// requireHeldSends fails t unless GET /__fixture/sends lists held holds, in order.
func requireHeldSends(t *testing.T, f *fakeSide, held ...bool) {
	t.Helper()
	var sends []SentMessage
	got := f.get(t, "/__fixture/sends")
	if err := json.Unmarshal(got.raw, &sends); err != nil || len(sends) != len(held) {
		t.Fatalf("the sends = %s, want %d", got.raw, len(held))
	}
	for i, send := range sends {
		if send.Held != held[i] || send.TargetSession != "ses-planner" {
			t.Fatalf("the sends = %s, want send %d to ses-planner held %t", got.raw, i, held[i])
		}
	}
}

// requireConnected fails t unless the recorder holds the send's 200 connected answer.
func requireConnected(t *testing.T, what string, recorder *httptest.ResponseRecorder) {
	t.Helper()
	var answer listenerwire.SendResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); recorder.Code != http.StatusOK || err != nil ||
		answer.State != "connected" || answer.Recipient != "ses-planner" || answer.RecipientState != session.Live {
		t.Fatalf("%s: the send answered %d %s, want 200 connected to ses-planner", what, recorder.Code, recorder.Body.String())
	}
}

// Hold armed for a session, a send to it comes: the fake records it, lists it held, and answers
// nothing until a release; a send to another session is not held.
func TestASendToAHeldSessionIsRecordedAndHeldUntilItsRelease(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+","+reviewerSeed+"]")
	f.patch(t, "ses-planner", `{"send_hold":true}`)
	returned := heldSend(t, f, testwait.Context(t))
	requireHeldSends(t, f, true)
	if got := f.do(t, http.MethodPost, "/v1/messages/send", strings.Replace(plannerSend, "ses-planner", "ses-reviewer", 1)); got.status != http.StatusOK {
		t.Fatalf("a send to a session with no hold = %d %s, want it answered at once", got.status, got.raw)
	}
	select {
	case recorder := <-returned:
		t.Fatalf("the held send answered %d %s before its release", recorder.Code, recorder.Body.String())
	default:
	}
	f.patch(t, "ses-planner", `{"send_hold":false}`)
	requireConnected(t, "the send once released", testwait.Receive(t, "the held send to answer once released", returned))
}

// Send held, its caller cancels the request (Dispatch's own deadline): the handler ends and
// writes nothing, the fake lists the send no longer held, and the hold stays armed for the next.
func TestAHeldSendWhoseCallerGoesAwayEndsAndWritesNothing(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
	f.patch(t, "ses-planner", `{"send_hold":true}`)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	returned := heldSend(t, f, ctx)
	cancel()
	recorder := testwait.Receive(t, "the held send's handler to end once its caller went away", returned)
	if recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") != "" {
		t.Fatalf("the handler of a send whose caller went away wrote %d %v %q, want nothing", recorder.Code, recorder.Header(), recorder.Body.String())
	}
	requireHeldSends(t, f, false)
	// The hold stays armed: the next send is held too.
	next := heldSend(t, f, testwait.Context(t))
	requireHeldSends(t, f, false, true)
	f.patch(t, "ses-planner", `{"send_hold":false}`)
	requireConnected(t, "the next send once released", testwait.Receive(t, "the next send to answer once released", next))
}

// Send held, a release of its hold (send_hold false), a reset, a reseed or Close comes: each
// releases it, and it answers on the state the release left.
func TestAHeldSendIsReleasedByItsReleaseAResetAReseedOrClose(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		release func(t *testing.T, f *fakeSide)
		// answered checks the answer the send gets on the state the release left.
		answered func(t *testing.T, recorder *httptest.ResponseRecorder)
	}{
		{"release", func(t *testing.T, f *fakeSide) {
			requireAnswer(t, "control-patch-session-ok-no-last-seen", f.patch(t, "ses-planner", `{"send_hold":false}`),
				`{"live":true,"record":"present","send_hold":false,"send_state":"connected","send_status":200,"session_id":"ses-planner","state":"live","stopped":false}`)
		}, func(t *testing.T, recorder *httptest.ResponseRecorder) {
			requireConnected(t, "the send once its hold was released", recorder)
		}},
		{"reset", func(t *testing.T, f *fakeSide) { f.mustOK(t, http.MethodPut, "/__fixture/reset", "") },
			func(t *testing.T, recorder *httptest.ResponseRecorder) {
				if recorder.Code != http.StatusNotFound || !strings.HasPrefix(recorder.Body.String(), `{"error":"no live session ses-planner`) {
					t.Fatalf("the send once a reset released it = %d %s, want the 404 of a session the fake no longer holds", recorder.Code, recorder.Body.String())
				}
			}},
		{"reseed", func(t *testing.T, f *fakeSide) {
			f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
		},
			func(t *testing.T, recorder *httptest.ResponseRecorder) {
				requireConnected(t, "the send once a reseed released it", recorder)
			}},
		{"close", func(t *testing.T, f *fakeSide) {
			f.fake.Close()
			f.fake.Close()
		}, func(t *testing.T, recorder *httptest.ResponseRecorder) {
			requireConnected(t, "the send once Close released it", recorder)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSide(t, Config{})
			f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
			f.patch(t, "ses-planner", `{"send_hold":true}`)
			returned := heldSend(t, f, testwait.Context(t))
			c.release(t, f)
			c.answered(t, testwait.Receive(t, "the held send to answer once "+c.name+" released it", returned))
		})
	}
}

// Released: the send answers as one never held would, 200 connected, and so does every later send
// to the session, a repeat of its key the duplicate; and a send after Close is never held.
func TestASendOnceReleasedAnswersAsAnyOther(t *testing.T) {
	t.Parallel()
	f := newFakeSide(t, Config{})
	f.mustOK(t, http.MethodPut, "/__fixture/sessions", "["+plannerSeed+"]")
	f.patch(t, "ses-planner", `{"send_hold":true}`)
	returned := heldSend(t, f, testwait.Context(t))
	f.patch(t, "ses-planner", `{"send_hold":false}`)
	held := testwait.Receive(t, "the held send to answer once released", returned)
	requireConnected(t, "the released send", held)
	requireHeldSends(t, f, false)
	// A send after the release is answered at once, the repeat of the same key as a duplicate.
	again := f.do(t, http.MethodPost, "/v1/messages/send", plannerSend)
	var answer listenerwire.SendResponse
	if err := json.Unmarshal(again.raw, &answer); again.status != http.StatusOK || err != nil || !answer.Duplicate {
		t.Fatalf("the repeat of the released send = %d %s, want 200 duplicate", again.status, again.raw)
	}
	// A send after Close is never held.
	f.patch(t, "ses-planner", `{"send_hold":true}`)
	f.fake.Close()
	if got := f.do(t, http.MethodPost, "/v1/messages/send", plannerSend); got.status != http.StatusOK {
		t.Fatalf("a send after Close = %d %s, want it answered at once", got.status, got.raw)
	}
}

//go:build testhooks

package access_test

import (
	"cmp"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ownerRecordPath = "/api/v2/sessions/owner-record"

type ownerRecordRig struct {
	handler  http.Handler
	database *store.Store
	issuer   *apitest.ServiceTokenIssuer
}

func newOwnerRecordRig(t *testing.T) ownerRecordRig {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	return ownerRecordRig{handler: handler, database: database, issuer: issuer}
}

func (rig ownerRecordRig) send(t *testing.T, subject string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.AgentRequest(t, rig.handler, http.MethodPost, ownerRecordPath, body, rig.issuer.MintAs(t, subject))
}

const ownerRecordAbsent = "an absent member"

// ownerRecordBody is a whole record of session, with each member of change over it: nil sends JSON null, and
// ownerRecordAbsent leaves the member out.
func ownerRecordBody(session, state, generation string, change map[string]any) map[string]any {
	body := map[string]any{
		"session_id": session, "person": "alice@example.com", "atespace": "person-alice", "actor_uid": "actor-" + session,
		"state": state, "suspended_since": nil, "title": "The suspended planner", "host_label": "alice-devpods",
		"projects": []string{}, "generation": generation,
	}
	if state == "suspended" {
		body["suspended_since"] = "2027-01-02T09:00:00.5Z"
	}
	maps.Copy(body, change)
	maps.DeleteFunc(body, func(_ string, value any) bool { return value == ownerRecordAbsent })
	return body
}

type ownerRecordAnswer struct {
	SessionID  string `json:"session_id"`
	State      string `json:"state"`
	Generation string `json:"generation"`
	Stored     bool   `json:"stored"`
}

type heldOwnerRecord struct {
	state      string
	since      *time.Time
	title      string
	projects   []string
	generation int64
}

func (rig ownerRecordRig) held(t *testing.T, session string) (heldOwnerRecord, bool) {
	t.Helper()
	var row heldOwnerRecord
	rows, err := rig.database.Pool.Query(t.Context(), `select state, suspended_since, title, projects, generation
		from owner_session_records where session_id = $1`, session)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		return row, false
	}
	if err := rows.Scan(&row.state, &row.since, &row.title, &row.projects, &row.generation); err != nil {
		t.Fatal(err)
	}
	return row, true
}

func (rig ownerRecordRig) refuses(t *testing.T, session string, cases map[string]map[string]any) {
	t.Helper()
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			state, _ := change["state"].(string)
			apitest.RequireRefused(t, rig.send(t, apitest.SessionMoveWatch, ownerRecordBody(session, cmp.Or(state, "suspended"),
				"2027-01-02T09:00:01.123456789Z", change)), http.StatusBadRequest, "INVALID_BODY")
		})
	}
	if _, held := rig.held(t, session); held {
		t.Fatalf("after the refusals the table holds a record of %s, want none", session)
	}
}

func (rig ownerRecordRig) keeps(t *testing.T, what string, body map[string]any, want ownerRecordAnswer) {
	t.Helper()
	taken := rig.send(t, apitest.SessionMoveWatch, body)
	apitest.RequireTaken(t, what, taken, http.StatusOK)
	want.SessionID = body["session_id"].(string)
	if got := apitest.DecodeBody[ownerRecordAnswer](t, taken); got != want {
		t.Errorf("%s: the answer is %+v, want %+v", what, got, want)
	}
}

// Only the listed watch keeps an owner's record: a service account the consumers do not list is 401, and a person
// signed in to Dispatch is 403 SESSION_MOVE_CONSUMER_REQUIRED. Neither leaves a row, and the watch then keeps it.
func TestOnlyTheListedWatchKeepsAnOwnersRecord(t *testing.T) {
	t.Parallel()
	rig := newOwnerRecordRig(t)
	const session = "ses-owner-record-caller"
	body := ownerRecordBody(session, "suspended", "2027-01-02T09:00:01Z", nil)
	if got := rig.send(t, "system:serviceaccount:engineering:task-runner", body); got.Code != http.StatusUnauthorized {
		t.Errorf("an unlisted service account: status=%d %s, want 401", got.Code, got.Body)
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, rig.handler, http.MethodPost, ownerRecordPath, body, "alice@example.com"),
		http.StatusForbidden, "SESSION_MOVE_CONSUMER_REQUIRED")
	if _, held := rig.held(t, session); held {
		t.Fatal("after the refusals the table holds a record of the session, want none")
	}
	rig.keeps(t, "the listed watch keeps the record", body, ownerRecordAnswer{State: "suspended", Generation: "2027-01-02T09:00:01Z", Stored: true})
}

// suspended_since is a UTC time where state is suspended, and null where it is running or ended: each other body is
// 400 INVALID_BODY.
func TestAnOwnersRecordNamesSuspendedSinceOnlyWhileSuspended(t *testing.T) {
	t.Parallel()
	rig := newOwnerRecordRig(t)
	rig.refuses(t, "ses-owner-record-since-refused", map[string]map[string]any{
		"suspended with null":            {"suspended_since": nil},
		"suspended without the member":   {"suspended_since": ownerRecordAbsent},
		"suspended with no time":         {"suspended_since": "yesterday"},
		"suspended with a time off UTC":  {"suspended_since": "2027-01-02T10:00:00+01:00"},
		"running with a time":            {"state": "running", "suspended_since": "2027-01-02T09:00:00Z"},
		"ended with a time":              {"state": "ended", "suspended_since": "2027-01-02T09:00:00Z"},
		"running with an empty string":   {"state": "running", "suspended_since": ""},
		"suspended with ten digits more": {"suspended_since": "2027-01-02T09:00:00.1234567891Z"},
	})
	const session = "ses-owner-record-since"
	rig.keeps(t, "a suspended record", ownerRecordBody(session, "suspended", "2027-01-02T09:00:01Z", nil),
		ownerRecordAnswer{State: "suspended", Generation: "2027-01-02T09:00:01Z", Stored: true})
	if row, _ := rig.held(t, session); row.since == nil || !row.since.Equal(time.Date(2027, 1, 2, 9, 0, 0, 500000000, time.UTC)) {
		t.Errorf("the suspended record holds suspended_since %v, want 09:00:00.5", row.since)
	}
	rig.keeps(t, "a running record with null", ownerRecordBody(session, "running", "2027-01-02T09:00:02Z", nil),
		ownerRecordAnswer{State: "running", Generation: "2027-01-02T09:00:02Z", Stored: true})
	if row, _ := rig.held(t, session); row.since != nil {
		t.Errorf("the running record holds suspended_since %v, want none", row.since)
	}
}

// projects is always an array: a missing or null member is 400 INVALID_BODY, and so is a member that is no project
// key. [] is kept as an empty array, not NULL, and the keys as a set.
func TestAnOwnersRecordAlwaysNamesItsProjects(t *testing.T) {
	t.Parallel()
	rig := newOwnerRecordRig(t)
	rig.refuses(t, "ses-owner-record-projects-refused", map[string]map[string]any{
		"no projects member":   {"projects": ownerRecordAbsent},
		"null projects":        {"projects": nil},
		"a key that is no key": {"projects": []string{"CORE", "not a key"}},
	})
	if got := rig.send(t, apitest.SessionMoveWatch, ownerRecordBody("ses-owner-record-projects-refused", "running", "2027-01-02T09:00:01Z",
		map[string]any{"projects": "CORE"})); got.Code != http.StatusBadRequest {
		t.Errorf("a string for projects: status=%d %s, want 400", got.Code, got.Body)
	}
	const none, some = "ses-owner-record-projects-none", "ses-owner-record-projects-some"
	rig.keeps(t, "a record with []", ownerRecordBody(none, "suspended", "2027-01-02T09:00:01Z", nil),
		ownerRecordAnswer{State: "suspended", Generation: "2027-01-02T09:00:01Z", Stored: true})
	if row, _ := rig.held(t, none); row.projects == nil || len(row.projects) != 0 {
		t.Errorf("the record with [] holds projects %#v, want an empty array", row.projects)
	}
	var null bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select projects is null from owner_session_records where session_id = $1`, none).Scan(&null); err != nil || null {
		t.Errorf("the record with [] holds NULL projects: %t (%v), want an empty array", null, err)
	}
	rig.keeps(t, "a record with keys", ownerRecordBody(some, "suspended", "2027-01-02T09:00:01Z", map[string]any{"projects": []string{"CORE", "ALPHA", "CORE"}}),
		ownerRecordAnswer{State: "suspended", Generation: "2027-01-02T09:00:01Z", Stored: true})
	if row, _ := rig.held(t, some); !slices.Equal(row.projects, []string{"ALPHA", "CORE"}) {
		t.Errorf("the record holds projects %v, want ALPHA and CORE", row.projects)
	}
}

// person is a canonical full login of any domain; atespace, actor_uid and host_label are not empty; title holds at
// most 512 characters and may be empty; generation is an RFC 3339 UTC time with up to nine fractional digits. Each
// other body is 400 INVALID_BODY, and so is a body that is no JSON object.
func TestAnOwnersRecordHoldsEachFieldToItsRule(t *testing.T) {
	t.Parallel()
	rig := newOwnerRecordRig(t)
	rig.refuses(t, "ses-owner-record-fields-refused", map[string]map[string]any{
		"an empty session_id":                   {"session_id": ""},
		"a person without a domain":             {"person": "alice"},
		"a person that is not canonical":        {"person": "Alice@Example.com"},
		"an empty atespace":                     {"atespace": ""},
		"a blank actor_uid":                     {"actor_uid": " "},
		"an empty host_label":                   {"host_label": ""},
		"a title of 513 characters":             {"title": strings.Repeat("é", 513)},
		"an unknown state":                      {"state": "stopped"},
		"a generation off UTC":                  {"generation": "2027-01-02T10:00:01+01:00"},
		"a generation with ten fraction digits": {"generation": "2027-01-02T09:00:01.1234567891Z"},
		"a generation that is no time":          {"generation": "now"},
	})
	for name, body := range map[string]any{
		"a body that is a string":  "a record",
		"a generation as a number": ownerRecordBody("ses-owner-record-fields-refused", "running", "", map[string]any{"generation": 1798880401000000000}),
	} {
		if got := rig.send(t, apitest.SessionMoveWatch, body); got.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d %s, want 400", name, got.Code, got.Body)
		}
	}
	for name, change := range map[string]map[string]any{
		"a person of another domain": {"session_id": "ses-owner-record-domain", "person": "bob@other.example"},
		"a title of 512 characters":  {"session_id": "ses-owner-record-title", "title": strings.Repeat("é", 512)},
		"an empty title":             {"session_id": "ses-owner-record-untitled", "title": ""},
	} {
		rig.keeps(t, name, ownerRecordBody("", "running", "2027-01-02T09:00:01Z", change),
			ownerRecordAnswer{State: "running", Generation: "2027-01-02T09:00:01Z", Stored: true})
	}
}

// Dispatch keeps a write only where its generation is strictly greater than the record's, as Unix nanoseconds and
// never as text, and answers 200 either way with the record it holds, never 409, so the owner's resend ends.
func TestAnOwnersRecordStandsOnlyForAGreaterGenerationInNanoseconds(t *testing.T) {
	t.Parallel()
	rig := newOwnerRecordRig(t)
	const session = "ses-owner-record-order"
	body := func(state, generation string) map[string]any { return ownerRecordBody(session, state, generation, nil) }
	generation := func() int64 {
		t.Helper()
		row, _ := rig.held(t, session)
		return row.generation
	}
	rig.keeps(t, "the first record", body("suspended", "2027-01-02T09:00:01Z"),
		ownerRecordAnswer{State: "suspended", Generation: "2027-01-02T09:00:01Z", Stored: true})
	if got, want := generation(), time.Date(2027, 1, 2, 9, 0, 1, 0, time.UTC).UnixNano(); got != want {
		t.Errorf("the record holds generation %d, want %d, its Unix nanoseconds", got, want)
	}
	rig.keeps(t, "a tenth of a second later, which sorts before it as text", body("running", "2027-01-02T09:00:01.1Z"),
		ownerRecordAnswer{State: "running", Generation: "2027-01-02T09:00:01.1Z", Stored: true})
	rig.keeps(t, "the same time with trailing zeros", body("suspended", "2027-01-02T09:00:01.100Z"),
		ownerRecordAnswer{State: "running", Generation: "2027-01-02T09:00:01.1Z"})
	const at = "2027-01-02T09:00:01.123456789Z"
	rig.keeps(t, "a generation to the nanosecond", body("suspended", at), ownerRecordAnswer{State: "suspended", Generation: at, Stored: true})
	rig.keeps(t, "the same generation again", body("running", at), ownerRecordAnswer{State: "suspended", Generation: at})
	rig.keeps(t, "one nanosecond earlier", body("running", "2027-01-02T09:00:01.123456788Z"), ownerRecordAnswer{State: "suspended", Generation: at})
	if row, _ := rig.held(t, session); row.state != "suspended" || row.generation != time.Date(2027, 1, 2, 9, 0, 1, 123456789, time.UTC).UnixNano() {
		t.Errorf("after writes that are not later the record is %+v, want the suspended one", row)
	}
	rig.keeps(t, "one nanosecond later", body("running", "2027-01-02T09:00:01.12345679Z"),
		ownerRecordAnswer{State: "running", Generation: "2027-01-02T09:00:01.12345679Z", Stored: true})
}

// An ended record is answered 200 and stays with its generation, so an older write that comes late keeps it ended.
func TestAnEndedOwnersRecordStaysAndKeepsAnOlderWriteOut(t *testing.T) {
	t.Parallel()
	rig := newOwnerRecordRig(t)
	const session = "ses-owner-record-ended"
	rig.keeps(t, "the suspended record", ownerRecordBody(session, "suspended", "2027-01-02T09:00:01Z", nil),
		ownerRecordAnswer{State: "suspended", Generation: "2027-01-02T09:00:01Z", Stored: true})
	rig.keeps(t, "the ended record", ownerRecordBody(session, "ended", "2027-01-02T09:00:03Z", nil),
		ownerRecordAnswer{State: "ended", Generation: "2027-01-02T09:00:03Z", Stored: true})
	rig.keeps(t, "the suspended record sent again late", ownerRecordBody(session, "suspended", "2027-01-02T09:00:02Z", nil),
		ownerRecordAnswer{State: "ended", Generation: "2027-01-02T09:00:03Z"})
	if row, held := rig.held(t, session); !held || row.state != "ended" || row.since != nil {
		t.Errorf("the ended record is %+v (held %t), want it kept as ended", row, held)
	}
}

//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/logtest"
)

const issueLegionKind = "legion_issue"

func legionIssueOf(t *testing.T, handler http.Handler, key string) apitest.WireLegionIssue {
	t.Helper()
	answer := apitest.DecodeLegionIssue(t, apitest.LegionIssueBody(t, handler, key))
	requireLegionNames(t, key, answer)
	return answer
}

func requireLegionNames(t *testing.T, key string, answer apitest.WireLegionIssue) {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	if answer.Issue != key || answer.Project != project {
		t.Fatalf("the answer for %s names the issue %q of project %q, want %s of %s", key, answer.Issue, answer.Project, key, project)
	}
}

type legionIssueWant struct {
	phase     string
	since     time.Time
	seen      bool
	roles     []apitest.WireLegionRole
	slot      *int
	line      *apitest.WireLegionWaitingLine
	blockedBy []string
	waitingOn map[string]any
}

var answerWaitMembers = map[string]string{
	"kind": "kind", "ask": "ask", "artifactId": "artifact_id", "gateVersion": "gate_version",
	"since": "since", "answeredAt": "answered_at", "answeredBy": "answered_by",
}

func answerWaitOf(daemon map[string]any) map[string]any {
	answer := map[string]any{}
	for name, value := range daemon {
		if renamed, named := answerWaitMembers[name]; named {
			answer[renamed] = value
		}
	}
	return answer
}

func daemonStateGoldenPath() string {
	return filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "daemon-api", "state.json")
}

func goldenDaemonWait(t *testing.T) (string, map[string]any) {
	t.Helper()
	body, err := os.ReadFile(daemonStateGoldenPath())
	if err != nil {
		t.Fatalf("read the daemon's state golden: %v", err)
	}
	var golden struct {
		Issues map[string]struct {
			WaitingOn json.RawMessage `json:"waitingOn"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &golden); err != nil {
		t.Fatalf("decode the daemon's state golden: %v", err)
	}
	var waits []json.RawMessage
	for _, key := range slices.Sorted(maps.Keys(golden.Issues)) {
		if wait := golden.Issues[key].WaitingOn; len(wait) != 0 && string(wait) != "null" {
			waits = append(waits, wait)
		}
	}
	if len(waits) != 1 {
		t.Fatalf("the daemon's state golden holds %d waits on a person, want the one ask the rows read", len(waits))
	}
	var wait map[string]any
	if err := json.Unmarshal(waits[0], &wait); err != nil || wait["kind"] != "ask" {
		t.Fatalf("the daemon's state golden waits on %s (%v), want an ask", waits[0], err)
	}
	return string(waits[0]), wait
}

const (
	waitWithAStringGateVersion = `{"kind":"gate","gateVersion":"7","artifactId":"2b5e9d10-4c3a-4f86-9d2e-b1a0c3e5f6d8","since":"2026-11-20T06:15:00Z"}`
	waitThatNamesNoKind        = `{"ask":"d3c2b1a0-9e8f-4d6c-8b5a-0f1e2d3c4b5a","since":"2026-11-20T05:45:00Z"}`
)

func requireLegionConfigured(t *testing.T, key string, answer apitest.WireLegionIssue, want bool) {
	t.Helper()
	if answer.Configured != want {
		t.Errorf("%s's answer is configured %t, want %t", key, answer.Configured, want)
	}
}

type legionIssueBody struct {
	configured bool
	state      *legionIssueWant
	read       *apitest.WireLegionRead
}

func requireLegionBody(t *testing.T, what string, answer apitest.WireLegionIssue, body legionIssueBody) {
	t.Helper()
	requireLegionConfigured(t, what, answer, body.configured)
	switch {
	case body.state != nil:
		requireLegionState(t, what, answer, *body.state)
	case answer.State != nil:
		t.Errorf("%s's state = %+v, want null", what, *answer.State)
	}
	requireLegionRead(t, what, answer, body.read)
}

func requireLegionState(t *testing.T, key string, answer apitest.WireLegionIssue, want legionIssueWant) {
	t.Helper()
	requireLegionConfigured(t, key, answer, true)
	got := answer.State
	if got == nil {
		t.Fatalf("%s's state is null, want the state in %q the daemon records", key, want.phase)
	}
	if got.Phase != want.phase {
		t.Errorf("%s's phase = %q, want %q", key, got.Phase, want.phase)
	}
	if !got.PhaseSince.Equal(want.since) {
		t.Errorf("%s's phase_since = %s, want %s, when Dispatch stored the phase", key, got.PhaseSince, want.since)
	}
	if got.PhaseStartSeen != want.seen {
		t.Errorf("%s's phase_start_seen = %t, want %t", key, got.PhaseStartSeen, want.seen)
	}
	if !slices.Equal(got.Roles, want.roles) {
		t.Errorf("%s's roles = %+v, want %+v", key, got.Roles, want.roles)
	}
	if !apitest.SameLegionValue(got.Slot, want.slot) {
		t.Errorf("%s's slot = %s, want %s", key, apitest.ShowLegionValue(got.Slot), apitest.ShowLegionValue(want.slot))
	}
	if !apitest.SameLegionValue(got.WaitingLine, want.line) {
		t.Errorf("%s's waiting_line = %s, want %s", key, apitest.ShowLegionValue(got.WaitingLine), apitest.ShowLegionValue(want.line))
	}
	if !slices.Equal(got.BlockedBy, want.blockedBy) {
		t.Errorf("%s's blocked_by = %v, want %v", key, got.BlockedBy, want.blockedBy)
	}
	var waitingOn any
	if err := json.Unmarshal(got.WaitingOn, &waitingOn); err != nil {
		t.Fatalf("decode %s's waiting_on %s: %v", key, got.WaitingOn, err)
	}
	var wantWaitingOn any
	if want.waitingOn != nil {
		wantWaitingOn = want.waitingOn
	}
	if !reflect.DeepEqual(waitingOn, wantWaitingOn) {
		t.Errorf("%s's waiting_on decodes to %v, want %v", key, waitingOn, wantWaitingOn)
	}
}

func requireLegionRead(t *testing.T, key string, answer apitest.WireLegionIssue, want *apitest.WireLegionRead) {
	t.Helper()
	got := answer.Read
	switch {
	case got == nil && want == nil:
	case want == nil:
		t.Errorf("%s's read = %s, want null", key, apitest.ShowLegionValue(got))
	case got == nil:
		t.Errorf("%s's read is null, want %s", key, apitest.ShowLegionValue(want))
	case !got.At.Equal(want.At) || got.OK != want.OK || !apitest.SameLegionValue(got.Error, want.Error):
		t.Errorf("%s's read = %s, want %s", key, apitest.ShowLegionValue(got), apitest.ShowLegionValue(want))
	}
}

func requireLegionIssueNotFound(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	target := "/api/v2/issues/" + key + "?include=legion"
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if code := apitest.ResponseCode(t, response); response.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Fatalf("GET %s: status=%d body=%s, want 404 ISSUE_NOT_FOUND", target, response.Code, response.Body.String())
	}
}

func legionCardDisagreements(card core.LegionBoardCardForTest, answer apitest.WireLegionIssue) []string {
	state := answer.State
	if state == nil {
		return []string{fmt.Sprintf("%s carries a card in %q, and its answer's state is null", card.Key, card.Phase)}
	}
	var disagreements []string
	if card.Phase != state.Phase {
		disagreements = append(disagreements, fmt.Sprintf("%s's card is in %q, its answer in %q", card.Key, card.Phase, state.Phase))
	}
	working := []string{}
	for _, role := range state.Roles {
		if role.State == "working" {
			working = append(working, role.Role)
		}
	}
	slices.Sort(working)
	if !slices.Equal(card.Roles, working) {
		disagreements = append(disagreements, fmt.Sprintf("%s's card has %v in a turn, its answer %v", card.Key, card.Roles, working))
	}
	if !apitest.SameLegionValue(card.Slot, state.Slot) {
		disagreements = append(disagreements, fmt.Sprintf("%s's card holds slot %s, its answer slot %s",
			card.Key, apitest.ShowLegionValue(card.Slot), apitest.ShowLegionValue(state.Slot)))
	}
	if !slices.Equal(card.BlockedBy, state.BlockedBy) {
		disagreements = append(disagreements, fmt.Sprintf("%s's card is blocked by %v, its answer by %v", card.Key, card.BlockedBy, state.BlockedBy))
	}
	return disagreements
}

func TestAnIssuesLegionRead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "FULL", "FAILED", "NOLINE", "UNREAD", "NEVERREAD", "NODAEMON")
	for _, project := range []string{"FULL", "FAILED", "NOLINE", "UNREAD", "NEVERREAD", "NODAEMON"} {
		apitest.NameLegionDaemon(t, handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
	}
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	hour := func(n int) time.Time { return at.Add(time.Duration(n) * time.Hour) }
	observe := func(project, key, field, value string, when time.Time) {
		t.Helper()
		apitest.SeedLegionObservation(t, database, project, key, field, value, when)
	}

	for _, issue := range []struct {
		number      int
		title, rank string
		parent      string
	}{
		{1, "The slot holder", "a", ""},
		{2, "The third in the line", "b", ""},
		{3, "The root that holds a slot and stands first in the line", "c", ""},
		{4, "The issue two others block", "d", ""},
		{5, "The root waiting on an ask", "e", ""},
		{6, "The root waiting on a gate a person answered", "f", ""},
		{7, "The issue in acceptance", "g", ""},
		{8, "The slot holder's unstarted child", "h", "FULL-1"},
		{9, "The issue whose phase is its first", "i", ""},
		{10, "The issue whose phase moved", "j", ""},
		{11, "The issue that left the state and came back", "k", ""},
		{12, "The issue that left the state", "l", ""},
		{13, "The issue the daemon does not record", "m", ""},
		{15, "The issue with a retired architect and an auditor", "o", ""},
		{16, "The second in the line", "p", ""},
		{17, "The fourth in the line", "q", ""},
		{18, "The fifth in the line", "r", ""},
		{19, "The parent waiting on its open child", "s", ""},
		{20, "The waiting parent's open child", "t", "FULL-19"},
		{21, "The root waiting on the ask of the daemon's own state golden", "u", ""},
		{22, "The root waiting on a gate with no since", "v", ""},
		{23, "The root whose stored wait holds a member of another name", "w", ""},
		{24, "The root whose stored wait holds a gateVersion that is a string", "x", ""},
		{25, "The root whose stored wait names no kind", "y", ""},
		{26, "The root waiting on a gate of version -1", "z", ""},
		{27, "The root whose wait ended", "za", ""},
	} {
		apitest.SeedLegionIssue(t, database, "FULL", issue.number, issue.title, issue.rank, nil, issue.parent)
	}
	claim := legion.ClaimFieldPrefix
	observe("FULL", "FULL-1", legion.FieldPhase, `"implementing"`, hour(1))
	observe("FULL", "FULL-1", legion.FieldSlot, `0`, hour(1))
	observe("FULL", "FULL-1", claim+"architect", `"working"`, hour(1))
	observe("FULL", "FULL-1", claim+"implementer", `"working"`, hour(1))
	observe("FULL", "FULL-1", claim+"tester", `"idle"`, hour(1))
	observe("FULL", "FULL-2", legion.FieldPhase, `"admitted"`, hour(1))
	observe("FULL", "FULL-3", legion.FieldPhase, `"planning"`, hour(1))
	observe("FULL", "FULL-3", legion.FieldSlot, `1`, hour(1))
	observe("FULL", "FULL-3", claim+"planner", `"working"`, hour(1))
	observe("FULL", "FULL-4", legion.FieldPhase, `"admitted"`, hour(1))
	observe("FULL", "FULL-5", legion.FieldPhase, `"awaiting_person"`, hour(1))
	observe("FULL", "FULL-5", legion.FieldWaitingOn,
		`{"kind":"ask","ask":"6f1c0f8e-3d4b-4a8e-9f51-2b7c1d9e0a11","since":"2026-11-20T08:30:00Z"}`, hour(1))
	observe("FULL", "FULL-6", legion.FieldPhase, `"awaiting_person"`, hour(1))
	observe("FULL", "FULL-6", legion.FieldWaitingOn,
		`{"kind":"gate","gateVersion":7,"artifactId":"0c9d2e4f-5a6b-4c7d-8e9f-a0b1c2d3e4f5","since":"2026-11-20T07:00:00Z","answeredAt":"2026-11-20T09:45:00Z","answeredBy":"approved"}`, hour(1))
	observe("FULL", "FULL-7", legion.FieldPhase, `"accepting"`, hour(1))
	observe("FULL", "FULL-8", legion.FieldPhase, `"admitted"`, hour(1))
	observe("FULL", "FULL-9", legion.FieldPhase, `"testing"`, hour(2))
	observe("FULL", "FULL-10", legion.FieldPhase, `"planning"`, hour(1))
	observe("FULL", "FULL-10", legion.FieldPhase, `"implementing"`, hour(3))
	observe("FULL", "FULL-11", legion.FieldPhase, `"planning"`, hour(1))
	observe("FULL", "FULL-11", legion.FieldPhase, `null`, hour(2))
	observe("FULL", "FULL-11", legion.FieldPhase, `"planning"`, hour(3))
	observe("FULL", "FULL-12", legion.FieldPhase, `"reviewing"`, hour(1))
	observe("FULL", "FULL-12", claim+"reviewer", `"working"`, hour(1))
	observe("FULL", "FULL-12", legion.FieldPhase, `null`, hour(2))
	observe("FULL", "FULL-12", claim+"reviewer", `null`, hour(2))
	observe("FULL", "FULL-15", legion.FieldPhase, `"implementing"`, hour(1))
	observe("FULL", "FULL-15", claim+"architect", `"retired"`, hour(1))
	observe("FULL", "FULL-15", claim+"implementer", `"working"`, hour(1))
	observe("FULL", "FULL-15", claim+"auditor", `"idle"`, hour(1))
	for _, key := range []string{"FULL-16", "FULL-17", "FULL-18"} {
		observe("FULL", key, legion.FieldPhase, `"admitted"`, hour(1))
	}
	observe("FULL", "FULL-19", legion.FieldPhase, `"awaiting_children"`, hour(1))
	observe("FULL", "FULL-20", legion.FieldPhase, `"admitted"`, hour(1))
	goldenWait, goldenWaitMembers := goldenDaemonWait(t)
	for key, wait := range map[string]string{
		"FULL-21": goldenWait,
		"FULL-22": `{"kind":"gate","artifactId":"5e8d0c6b-4a39-4b2c-9d1e-0f2a3b4c5d6e","gateVersion":12}`,
		"FULL-23": `{"kind":"ask","ask":"c4d5e6f0-a8b9-4c0d-9e1f-2a3b4c5d6e8f","since":"2026-11-20T08:10:00Z",` +
			`"url":"https://dispatch.example/issues/ACME-1/asks/c4d5e6f0-a8b9-4c0d-9e1f-2a3b4c5d6e8f"}`,
		"FULL-24": waitWithAStringGateVersion,
		"FULL-25": waitThatNamesNoKind,
		"FULL-26": `{"kind":"gate","artifactId":"a1b2c3d4-e5f6-4a0b-8c9d-0e1f2a3b4c5d","gateVersion":-1,"since":"2026-11-20T06:00:00Z"}`,
		"FULL-27": `{"kind":"ask","ask":"0a1b2c3d-4e5f-4a6b-8c9d-e0f1a2b3c4d5","since":"2026-11-20T08:00:00Z"}`,
	} {
		observe("FULL", key, legion.FieldPhase, `"awaiting_person"`, hour(1))
		observe("FULL", key, legion.FieldWaitingOn, wait, hour(1))
	}
	observe("FULL", "FULL-27", legion.FieldPhase, `"implementing"`, hour(2))
	observe("FULL", "FULL-27", legion.FieldWaitingOn, `null`, hour(2))
	observe("FULL", legion.AdmissionKey, legion.FieldAdmission, `{
		"cap": 4,
		"active": ["FULL-1", "FULL-3", "FULL-15"],
		"waiting": ["FULL-3", "FULL-16", "FULL-2", "FULL-17", "FULL-18"],
		"blocked": [{"issue": "FULL-4", "blockedBy": ["FULL-9", "FULL-7"]}, {"issue": "FULL-19", "blockedBy": ["FULL-20"]}]
	}`, hour(1))
	apitest.SeedLegionRead(t, database, "FULL", hour(0), "the Legion daemon could not be read: connect: connection refused")
	apitest.SeedLegionRead(t, database, "FULL", hour(10), "")
	fullRead := &apitest.WireLegionRead{At: hour(10), OK: true}

	apitest.SeedLegionIssue(t, database, "FAILED", 1, "The issue under review", "a", nil, "")
	observe("FAILED", "FAILED-1", legion.FieldPhase, `"reviewing"`, hour(1))
	observe("FAILED", "FAILED-1", legion.FieldSlot, `0`, hour(1))
	observe("FAILED", "FAILED-1", claim+"reviewer", `"working"`, hour(1))
	observe("FAILED", legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": ["FAILED-1"], "waiting": [], "blocked": []}`, hour(1))
	apitest.SeedLegionRead(t, database, "FAILED", hour(1), "")
	failedText := "the Legion daemon could not be read: context deadline exceeded"
	apitest.SeedLegionRead(t, database, "FAILED", hour(5), failedText)

	apitest.SeedLegionIssue(t, database, "NOLINE", 1, "The issue in testing", "a", nil, "")
	apitest.SeedLegionIssue(t, database, "NOLINE", 2, "The root waiting for a slot", "b", nil, "")
	observe("NOLINE", "NOLINE-1", legion.FieldPhase, `"testing"`, hour(1))
	observe("NOLINE", "NOLINE-1", legion.FieldSlot, `0`, hour(1))
	observe("NOLINE", "NOLINE-1", claim+"tester", `"working"`, hour(1))
	observe("NOLINE", "NOLINE-2", legion.FieldPhase, `"admitted"`, hour(1))
	apitest.SeedLegionRead(t, database, "NOLINE", hour(2), "")

	apitest.SeedLegionIssue(t, database, "UNREAD", 1, "An issue of a daemon that never answered", "a", nil, "")
	apitest.SeedLegionRead(t, database, "UNREAD", hour(1), "the Legion daemon could not be read: connect: connection refused")
	unreadText := "the Legion daemon could not be read: connect: no route to host"
	apitest.SeedLegionRead(t, database, "UNREAD", hour(2), unreadText)
	apitest.SeedLegionIssue(t, database, "NEVERREAD", 1, "An issue of a daemon never read", "a", nil, "")

	apitest.SeedLegionIssue(t, database, "NODAEMON", 1, "An issue with a run of a project with no daemon", "a", nil, "")
	apitest.SeedLegionIssue(t, database, "NODAEMON", 2, "An issue with no run of a project with no daemon", "b", nil, "")
	for _, key := range []string{"NODAEMON-1", "NODAEMON-2"} {
		observe("NODAEMON", key, legion.FieldPhase, `"implementing"`, hour(1))
		observe("NODAEMON", key, claim+"implementer", `"working"`, hour(1))
	}
	observe("NODAEMON", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 2, "active": ["NODAEMON-1"], "waiting": ["NODAEMON-2"], "blocked": []}`, hour(1))
	apitest.SeedLegionRead(t, database, "NODAEMON", hour(1), "")
	if removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/NODAEMON/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("remove NODAEMON's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	}
	apitest.PutStepOK(t, handler, "NODAEMON-1", uuid.NewString(), apitest.ImplementerStart(apitest.DaemonSessionOf("NODAEMON")))

	t.Run("R-1 a slot holder with its architect and implementer in a turn and its tester idle", func(t *testing.T) {
		answer := legionIssueOf(t, handler, "FULL-1")
		if answer.RunsRevision != 0 {
			t.Errorf("FULL-1's runs revision is %d, want 0: it has no run", answer.RunsRevision)
		}
		requireLegionState(t, "FULL-1", answer, legionIssueWant{
			phase: "implementing", since: hour(1),
			roles: []apitest.WireLegionRole{{Role: "architect", State: "working"}, {Role: "implementer", State: "working"}, {Role: "tester", State: "idle"}},
			slot:  new(0), blockedBy: []string{},
		})
		requireLegionRead(t, "FULL-1", answer, fullRead)
	})
	t.Run("R-2 the third of five in admission.waiting", func(t *testing.T) {
		requireLegionState(t, "FULL-2", legionIssueOf(t, handler, "FULL-2"), legionIssueWant{
			phase: "admitted", since: hour(1), roles: []apitest.WireLegionRole{},
			line: &apitest.WireLegionWaitingLine{Place: 3, Length: 5}, blockedBy: []string{},
		})
	})
	t.Run("R-3 a root that holds a slot and stands first in the line", func(t *testing.T) {
		requireLegionState(t, "FULL-3", legionIssueOf(t, handler, "FULL-3"), legionIssueWant{
			phase: "planning", since: hour(1), roles: []apitest.WireLegionRole{{Role: "planner", State: "working"}},
			slot: new(1), line: &apitest.WireLegionWaitingLine{Place: 1, Length: 5}, blockedBy: []string{},
		})
	})
	t.Run("R-4 an issue admission.blocked names with two blockers, in the stored order", func(t *testing.T) {
		requireLegionState(t, "FULL-4", legionIssueOf(t, handler, "FULL-4"), legionIssueWant{
			phase: "admitted", since: hour(1), roles: []apitest.WireLegionRole{}, blockedBy: []string{"FULL-9", "FULL-7"},
		})
	})
	waiting := legionIssueWant{phase: "awaiting_person", since: hour(1), roles: []apitest.WireLegionRole{}, blockedBy: []string{}}
	waitingOn := func(wait map[string]any) legionIssueWant {
		want := waiting
		want.waitingOn = wait
		return want
	}
	t.Run("R-5 waits on an ask", func(t *testing.T) {
		requireLegionState(t, "FULL-5", legionIssueOf(t, handler, "FULL-5"), waitingOn(map[string]any{
			"kind": "ask", "ask": "6f1c0f8e-3d4b-4a8e-9f51-2b7c1d9e0a11", "since": "2026-11-20T08:30:00Z",
		}))
		requireLegionState(t, "FULL-21", legionIssueOf(t, handler, "FULL-21"), waitingOn(answerWaitOf(goldenWaitMembers)))
	})
	t.Run("R-6 waits on an answered gate", func(t *testing.T) {
		requireLegionState(t, "FULL-6", legionIssueOf(t, handler, "FULL-6"), waitingOn(map[string]any{
			"kind": "gate", "gate_version": float64(7), "artifact_id": "0c9d2e4f-5a6b-4c7d-8e9f-a0b1c2d3e4f5",
			"since": "2026-11-20T07:00:00Z", "answered_at": "2026-11-20T09:45:00Z", "answered_by": "approved",
		}))
	})
	t.Run("W-1 waits on a gate with no since", func(t *testing.T) {
		requireLegionState(t, "FULL-22", legionIssueOf(t, handler, "FULL-22"), waitingOn(map[string]any{
			"kind": "gate", "artifact_id": "5e8d0c6b-4a39-4b2c-9d1e-0f2a3b4c5d6e", "gate_version": float64(12),
		}))
	})
	t.Run("W-2 a member of another name is not passed on", func(t *testing.T) {
		requireLegionState(t, "FULL-23", legionIssueOf(t, handler, "FULL-23"), waitingOn(map[string]any{
			"kind": "ask", "ask": "c4d5e6f0-a8b9-4c0d-9e1f-2a3b4c5d6e8f", "since": "2026-11-20T08:10:00Z",
		}))
	})
	t.Run("W-3 a gateVersion that is a string answers null", func(t *testing.T) {
		requireLegionState(t, "FULL-24", legionIssueOf(t, handler, "FULL-24"), waiting)
	})
	t.Run("W-4 an object with no kind answers null", func(t *testing.T) {
		requireLegionState(t, "FULL-25", legionIssueOf(t, handler, "FULL-25"), waiting)
	})
	t.Run("W-5 a gateVersion of -1 is passed on", func(t *testing.T) {
		requireLegionState(t, "FULL-26", legionIssueOf(t, handler, "FULL-26"), waitingOn(map[string]any{
			"kind": "gate", "artifact_id": "a1b2c3d4-e5f6-4a0b-8c9d-0e1f2a3b4c5d", "gate_version": float64(-1),
			"since": "2026-11-20T06:00:00Z",
		}))
	})
	t.Run("W-6 waits on nothing answers null", func(t *testing.T) {
		requireLegionState(t, "FULL-27", legionIssueOf(t, handler, "FULL-27"), legionIssueWant{
			phase: "implementing", since: hour(2), seen: true, roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
		requireLegionState(t, "FULL-7", legionIssueOf(t, handler, "FULL-7"), legionIssueWant{
			phase: "accepting", since: hour(1), roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
	})
	t.Run("R-7 an issue in accepting", func(t *testing.T) {
		requireLegionState(t, "FULL-7", legionIssueOf(t, handler, "FULL-7"), legionIssueWant{
			phase: "accepting", since: hour(1), roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
	})
	t.Run("R-8 an unstarted child in admitted under a carded root, holding no slot", func(t *testing.T) {
		requireLegionState(t, "FULL-8", legionIssueOf(t, handler, "FULL-8"), legionIssueWant{
			phase: "admitted", since: hour(1), roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
	})
	t.Run("R-9 a phase that is the first phase row of its issue was not seen to start", func(t *testing.T) {
		requireLegionState(t, "FULL-9", legionIssueOf(t, handler, "FULL-9"), legionIssueWant{
			phase: "testing", since: hour(2), roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
	})
	t.Run("R-10 a phase whose move was stored was seen to start, at the second row", func(t *testing.T) {
		requireLegionState(t, "FULL-10", legionIssueOf(t, handler, "FULL-10"), legionIssueWant{
			phase: "implementing", since: hour(3), seen: true, roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
	})
	t.Run("R-11 a phase that came back after a null was seen to start, when it came back", func(t *testing.T) {
		requireLegionState(t, "FULL-11", legionIssueOf(t, handler, "FULL-11"), legionIssueWant{
			phase: "planning", since: hour(3), seen: true, roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
	})
	t.Run("R-12 an issue whose newest phase row is null is not recorded", func(t *testing.T) {
		answer := legionIssueOf(t, handler, "FULL-12")
		requireLegionConfigured(t, "FULL-12", answer, true)
		if answer.State != nil {
			t.Errorf("FULL-12's state = %+v, want null: its newest phase row is null", *answer.State)
		}
		requireLegionRead(t, "FULL-12", answer, fullRead)
	})
	t.Run("R-13 a Dispatch issue with no observation is not recorded, with its project's read", func(t *testing.T) {
		answer := legionIssueOf(t, handler, "FULL-13")
		requireLegionConfigured(t, "FULL-13", answer, true)
		if answer.State != nil {
			t.Errorf("FULL-13's state = %+v, want null", *answer.State)
		}
		requireLegionRead(t, "FULL-13", answer, fullRead)
	})
	t.Run("R-14 a key Dispatch does not hold is refused as an issue that does not exist", func(t *testing.T) {
		requireLegionIssueNotFound(t, handler, "FULL-999")
	})
	t.Run("R-15 a retired architect and a role Dispatch does not know are listed, the known roles first", func(t *testing.T) {
		requireLegionState(t, "FULL-15", legionIssueOf(t, handler, "FULL-15"), legionIssueWant{
			phase: "implementing", since: hour(1),
			roles:     []apitest.WireLegionRole{{Role: "architect", State: "retired"}, {Role: "implementer", State: "working"}, {Role: "auditor", State: "idle"}},
			blockedBy: []string{},
		})
	})
	t.Run("R-19 a parent in awaiting_children names its open child as what holds it, with no slot and no place in the line", func(t *testing.T) {
		requireLegionState(t, "FULL-19", legionIssueOf(t, handler, "FULL-19"), legionIssueWant{
			phase: "awaiting_children", since: hour(1), roles: []apitest.WireLegionRole{}, blockedBy: []string{"FULL-20"},
		})
	})
	t.Run("P-2 a failed newest read is the read, over the state the good read before it stored", func(t *testing.T) {
		answer := legionIssueOf(t, handler, "FAILED-1")
		requireLegionState(t, "FAILED-1", answer, legionIssueWant{
			phase: "reviewing", since: hour(1), roles: []apitest.WireLegionRole{{Role: "reviewer", State: "working"}},
			slot: new(0), blockedBy: []string{},
		})
		requireLegionRead(t, "FAILED-1", answer, &apitest.WireLegionRead{At: hour(5), OK: false, Error: &failedText})
	})
	t.Run("P-3 a project with no admission row has no place in a line and no blocker", func(t *testing.T) {
		requireLegionState(t, "NOLINE-1", legionIssueOf(t, handler, "NOLINE-1"), legionIssueWant{
			phase: "testing", since: hour(1), roles: []apitest.WireLegionRole{{Role: "tester", State: "working"}},
			slot: new(0), blockedBy: []string{},
		})
		requireLegionState(t, "NOLINE-2", legionIssueOf(t, handler, "NOLINE-2"), legionIssueWant{
			phase: "admitted", since: hour(1), roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
	})
	t.Run("P-4 a project whose daemon never answered is not recorded, with the failed read", func(t *testing.T) {
		answer := legionIssueOf(t, handler, "UNREAD-1")
		requireLegionConfigured(t, "UNREAD-1", answer, true)
		if answer.State != nil {
			t.Errorf("UNREAD-1's state = %+v, want null", *answer.State)
		}
		requireLegionRead(t, "UNREAD-1", answer, &apitest.WireLegionRead{At: hour(2), OK: false, Error: &unreadText})
	})
	t.Run("P-4b a project whose daemon was never read has a null read", func(t *testing.T) {
		answer := legionIssueOf(t, handler, "NEVERREAD-1")
		requireLegionConfigured(t, "NEVERREAD-1", answer, true)
		if answer.State != nil {
			t.Errorf("NEVERREAD-1's state = %+v, want null", *answer.State)
		}
		requireLegionRead(t, "NEVERREAD-1", answer, nil)
	})
	t.Run("P-5 an issue of a project that names no daemon is not configured, with its run and none of the old rows", func(t *testing.T) {
		answer := legionIssueOf(t, handler, "NODAEMON-1")
		requireLegionConfigured(t, "NODAEMON-1", answer, false)
		if answer.State != nil {
			t.Errorf("NODAEMON-1's state = %+v, want null: the phase and claim an earlier daemon left are no daemon's now", *answer.State)
		}
		requireLegionRead(t, "NODAEMON-1", answer, nil)
		if answer.RunsRevision <= 0 {
			t.Errorf("NODAEMON-1's runs revision is %d, want the tuples its run's write appended, more than 0", answer.RunsRevision)
		}
	})
	t.Run("P-5 an issue with no run of a project that names no daemon is not configured, with runs revision 0", func(t *testing.T) {
		answer := legionIssueOf(t, handler, "NODAEMON-2")
		requireLegionConfigured(t, "NODAEMON-2", answer, false)
		if answer.State != nil || answer.RunsRevision != 0 {
			t.Errorf("NODAEMON-2's answer = %+v, want a null state and runs revision 0", answer)
		}
		requireLegionRead(t, "NODAEMON-2", answer, nil)
	})
	t.Run("P-5 a key Dispatch does not hold of a project that names no daemon is refused as an issue that does not exist", func(t *testing.T) {
		requireLegionIssueNotFound(t, handler, "NODAEMON-999")
	})
	t.Run("B-1 each card of FULL, FAILED and NOLINE agrees with its issue's answer", func(t *testing.T) {
		for _, project := range []string{"FULL", "FAILED", "NOLINE"} {
			board := testserver.LegionBoardOf(t, handler, project)
			compared := 0
			for _, column := range board.Columns {
				for _, card := range column.Cards {
					compared++
					for _, disagreement := range legionCardDisagreements(card, legionIssueOf(t, handler, card.Key)) {
						t.Errorf("%s's board: %s", project, disagreement)
					}
				}
			}
			if compared == 0 {
				t.Errorf("%s's board carries no card, so nothing was compared", project)
			}
		}
	})
}

//nolint:paralleltest // it makes a recorder the default logger's handler (logtest.SetDefault), which every test of the process logs through.
func TestAnIssuesLegionReadLogsAWaitItCannotRead(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "WAIT")
	apitest.NameLegionDaemon(t, handler, "WAIT", "http://legion-wait.invalid:13370")
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	apitest.SeedLegionRead(t, database, "WAIT", at, "")
	waits := []string{waitWithAStringGateVersion, waitThatNamesNoKind}
	for index, wait := range waits {
		key := apitest.SeedLegionIssue(t, database, "WAIT", index+1, "A root whose stored wait the read cannot read", string(rune('a'+index)), nil, "")
		apitest.SeedLegionObservation(t, database, "WAIT", key, legion.FieldPhase, `"awaiting_person"`, at)
		apitest.SeedLegionObservation(t, database, "WAIT", key, legion.FieldWaitingOn, wait, at)
	}

	for index, wait := range waits {
		key := fmt.Sprintf("WAIT-%d", index+1)
		requireLegionState(t, key, legionIssueOf(t, handler, key), legionIssueWant{
			phase: "awaiting_person", since: at, roles: []apitest.WireLegionRole{}, blockedBy: []string{},
		})
		var named []slog.Record
		for _, record := range records.Records() {
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "issue" && attr.Value.String() == key {
					named = append(named, record)
				}
				return true
			})
		}
		if len(named) != 1 || named[0].Level != slog.LevelWarn {
			t.Fatalf("the read of %s logged %d lines naming it (%+v), want one warning", key, len(named), named)
		}
		texts := []string{named[0].Message}
		named[0].Attrs(func(attr slog.Attr) bool {
			texts = append(texts, attr.Key+"="+attr.Value.String())
			return true
		})
		var stored map[string]any
		if err := json.Unmarshal([]byte(wait), &stored); err != nil {
			t.Fatal(err)
		}
		for _, value := range stored {
			for _, text := range texts {
				if strings.Contains(text, fmt.Sprint(value)) {
					t.Errorf("the line %s's read logged holds %q, a value of its stored wait: %q", key, value, texts)
				}
			}
		}
	}
}

func TestAnIssuesLegionReadCountsTheRunsRevision(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "RUNS")
	apitest.NameLegionDaemon(t, handler, "RUNS", "http://legion-runs.invalid:13370")
	key := apitest.SeedLegionIssue(t, database, "RUNS", 1, "An issue the daemon runs", "a", nil, "")
	apitest.SeedLegionRead(t, database, "RUNS", time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), "")

	none := legionIssueOf(t, handler, key).RunsRevision
	if none != 0 {
		t.Fatalf("%s's runs revision is %d before any run, want 0", key, none)
	}
	run := uuid.NewString()
	apitest.PutStepOK(t, handler, key, run, apitest.ImplementerStart(apitest.DaemonSessionOf("RUNS")))
	started := legionIssueOf(t, handler, key).RunsRevision
	if started <= none {
		t.Fatalf("%s's runs revision is %d after a step write made a run, want above %d", key, started, none)
	}
	apitest.PutStepOK(t, handler, key, run, apitest.ImplementerStart(apitest.DaemonSessionOf("RUNS")))
	if again := legionIssueOf(t, handler, key).RunsRevision; again != started {
		t.Fatalf("%s's runs revision is %d after the same write again, which sets nothing, want %d", key, again, started)
	}
	apitest.PutRatingOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.RetroIdentity(apitest.DaemonSessionOf("RUNS"), 1),
		map[string]any{"rating": 4, "rating_reason": "The plan fit the work."}))
	if rated := legionIssueOf(t, handler, key).RunsRevision; rated <= started {
		t.Fatalf("%s's runs revision is %d after a rating write made a retro's record, want above %d", key, rated, started)
	}
}

// TestAnIssuesRunsRevisionLeavesOutTheRunsItsReaderDoesNotSee: the daemons of two projects record runs on one issue, and one
// of the projects becomes private. Until then both readers are answered one number. From then on a write of the private
// project's daemon moves the number of the reader who sees that project, and leaves the other reader's as it was. A write
// of the issue's own daemon moves both by the same count.
func TestAnIssuesRunsRevisionLeavesOutTheRunsItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with the runs of two projects", nil)
	write := func(project, run string, body func(map[string]any) map[string]any) {
		t.Helper()
		token, path := "run-daemon-"+project, "/api/v2/issues/"+issue+"/steps/"+run
		rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project))
		apitest.RequireTaken(t, project+" writes the run "+run, rig.Send(t, token, http.MethodPut, path, body(apitest.DaemonSessionOf(project))), http.StatusOK)
	}
	type revisions struct{ insider, outsider int64 }
	read := func() revisions {
		t.Helper()
		of := func(token string) int64 {
			t.Helper()
			response := rig.Send(t, token, http.MethodGet, "/api/v2/issues/"+issue+"?include=legion", nil)
			apitest.RequireTaken(t, token+" reads the issue", response, http.StatusOK)
			return apitest.DecodeLegionIssue(t, apitest.LegionOfIssue(t, token+"'s read", response.Body.Bytes())).RunsRevision
		}
		return revisions{insider: of(apitest.NamingToken), outsider: of(apitest.ScopedToken)}
	}
	hidden, seen := uuid.NewString(), uuid.NewString()
	write(apitest.PrivateTestProject, hidden, apitest.ImplementerStart)
	write(apitest.BrokerTestProject, seen, apitest.ImplementerStart)
	public := read()
	if public.insider == 0 || public.insider != public.outsider {
		t.Errorf("while both projects are public the readers are answered %+v, want one number above 0", public)
	}
	rig.MakePrivate(t)
	private := read()
	if private.insider != public.insider {
		t.Errorf("once a project is private the reader who sees it is answered %d, want %d as before", private.insider, public.insider)
	}
	if private.outsider <= 0 || private.outsider >= public.outsider {
		t.Errorf("once a project is private the reader who does not see it is answered %d, want the visible run's share of %d", private.outsider, public.outsider)
	}
	end := func(actor map[string]any) map[string]any {
		return apitest.ImplementerEnd(actor, "passed", apitest.StepEnd)
	}
	for _, hiddenWrite := range []struct {
		what string
		run  string
		body func(map[string]any) map[string]any
	}{{"ends its run", hidden, end}, {"starts another run", uuid.NewString(), apitest.ImplementerStart}} {
		before := read()
		write(apitest.PrivateTestProject, hiddenWrite.run, hiddenWrite.body)
		if after := read(); after.insider <= before.insider || after.outsider != before.outsider {
			t.Errorf("the private project's daemon %s: the readers' numbers went from %+v to %+v, want the insider's alone to rise", hiddenWrite.what, before, after)
		}
	}
	before := read()
	write(apitest.BrokerTestProject, seen, end)
	if after := read(); after.outsider <= before.outsider || after.outsider-before.outsider != after.insider-before.insider {
		t.Errorf("the issue's own daemon ends its run: the readers' numbers went from %+v to %+v, want both to rise by the same count", before, after)
	}
}

type issueMemberRow struct {
	what   string
	member json.RawMessage
}

var notStringIssues = []issueMemberRow{
	{"a number", json.RawMessage(`7`)},
	{"an object", json.RawMessage(`{"key":"INFRA-7"}`)},
	{"an array", json.RawMessage(`["INFRA-7"]`)},
	{"a bool", json.RawMessage(`true`)},
	{"null", json.RawMessage(`null`)},
}

func TestALegionIssueViewNamesItsIssueAndNothingElse(t *testing.T) {
	t.Parallel()
	project, named := "INFRA", apitest.IssueMember("INFRA-7")
	type refusedView struct {
		what string
		view core.DeliveryLiveView
	}
	refusedViews := []refusedView{
		{"a legion_issue view with no issue", core.DeliveryLiveView{Kind: issueLegionKind}},
		{"a legion_issue view with an empty issue", core.DeliveryLiveView{Kind: issueLegionKind, Issue: apitest.IssueMember("")}},
		{"a legion_issue view with a project", core.DeliveryLiveView{Kind: issueLegionKind, Issue: named, Project: &project}},
	}
	for _, member := range notStringIssues {
		refusedViews = append(refusedViews, refusedView{
			"a legion_issue view whose issue is " + member.what, core.DeliveryLiveView{Kind: issueLegionKind, Issue: member.member},
		})
	}
	for _, refused := range refusedViews {
		t.Run(refused.what, func(t *testing.T) {
			if _, refusal := core.ParseDeliveryLiveViewForTest(refused.view); refusal == nil || refusal.Code != "INVALID_FRAME" {
				t.Errorf("%s: refusal = %+v, want INVALID_FRAME", refused.what, refusal)
			}
		})
	}
	t.Run("a view of no kind Dispatch serves is told the two kinds", func(t *testing.T) {
		_, refusal := core.ParseDeliveryLiveViewForTest(core.DeliveryLiveView{Kind: "forecast"})
		if refusal == nil || refusal.Code != "INVALID_FRAME" {
			t.Fatalf("a forecast view: refusal = %+v, want INVALID_FRAME", refusal)
		}
		for _, kind := range []string{core.LegionBoardViewForTest, issueLegionKind} {
			if !strings.Contains(refusal.Message, kind) {
				t.Errorf("the refusal of a forecast view says %q, which does not name the kind %s", refusal.Message, kind)
			}
		}
	})
	t.Run("a legion_issue view of INFRA-7 is its issue and its key's project", func(t *testing.T) {
		spec, refusal := core.ParseDeliveryLiveViewForTest(core.DeliveryLiveView{Kind: issueLegionKind, Issue: named})
		if refusal != nil {
			t.Fatalf("a legion_issue view of INFRA-7: %+v", refusal)
		}
		if core.DeliveryLiveSpecKindForTest(&spec) != issueLegionKind || core.DeliveryLiveSpecIssueForTest(&spec) != "INFRA-7" || core.DeliveryLiveSpecProjectForTest(&spec) != "INFRA" {
			t.Fatalf("the spec = %+v, want kind legion_issue, issue INFRA-7 and project INFRA", spec)
		}
	})
	t.Run("a legion view with an issue of any type is that view without one", func(t *testing.T) {
		view := core.DeliveryLiveView{Kind: core.LegionBoardViewForTest, Project: &project}
		want, refusal := core.ParseDeliveryLiveViewForTest(view)
		if refusal != nil {
			t.Fatalf("a legion view with no issue: refusal = %+v, want none", refusal)
		}
		for _, member := range append([]issueMemberRow{{"a string", named}}, notStringIssues...) {
			view.Issue = member.member
			got, refusal := core.ParseDeliveryLiveViewForTest(view)
			if refusal != nil {
				t.Errorf("a legion view whose issue is %s: refusal = %+v, want it read as the same view without one", member.what, refusal)
				continue
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("a legion view whose issue is %s is %+v, want %+v, the same view without one", member.what, got, want)
			}
		}
	})
}

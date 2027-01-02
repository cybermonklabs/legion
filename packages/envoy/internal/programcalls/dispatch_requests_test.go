package programcalls

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func (h *hub) dispatchRequest(request fields) []byte {
	h.t.Helper()
	asked := fields{"request_id": "request-1"}
	maps.Copy(asked, request)
	body, err := json.Marshal(asked)
	require.NoError(h.t, err)
	return body
}

func dispatchAsks[A any](h *hub, decode func([]byte) (A, error), endpoint string, request fields) A {
	h.t.Helper()
	outcome, answered, refusal := h.front.AnswerDispatch(h.t.Context(), endpoint, h.dispatchRequest(request))
	require.Nil(h.t, refusal)
	body, err := json.Marshal(answered)
	require.NoError(h.t, err)
	answer, err := decode(body)
	require.NoError(h.t, err, string(body))
	var named struct {
		RequestID string `json:"request_id"`
		Outcome   string `json:"outcome"`
	}
	require.NoError(h.t, json.Unmarshal(body, &named))
	require.Equal(h.t, "request-1", named.RequestID)
	require.Equal(h.t, outcome, named.Outcome)
	return answer
}

func (h *hub) dispatchIsRefused(endpoint string, request fields, reason, words string) {
	h.t.Helper()
	_, answered, refusal := h.front.AnswerDispatch(h.t.Context(), endpoint, h.dispatchRequest(request))
	require.Nil(h.t, answered)
	require.NotNil(h.t, refusal)
	require.Equal(h.t, reason, refusal.Reason, refusal.Error())
	require.ErrorContains(h.t, refusal, words)
}

func (h *hub) followersOf(subject string) []listenerwire.InterestRow {
	h.t.Helper()
	return dispatchAsks(h, listenerwire.DecodeInterestsListAnswer, native.DispatchEndpointInterestsList, fields{"subject": subject}).Interests
}

func (h *hub) successorsOf(session string) listenerwire.SessionSuccessors {
	h.t.Helper()
	return *dispatchAsks(h, listenerwire.DecodeSessionsSuccessorsAnswer, native.DispatchEndpointSessionsSuccessors, fields{"session_id": session}).Successors
}

func (h *hub) replaces(old, next string, projects ...string) {
	h.t.Helper()
	h.writeList(old, projects, listentry.List{Handover: &listentry.HandoverTo{To: next, Since: 1, OfList: 1}})
}

func TestDispatchListsEachSessionWhoseListFollowsASubject(t *testing.T) {
	h := newHub(t)
	h.heard()
	const deploy, every = "notifications.team.deploy", "notifications.team.>"
	h.follows("ses_quiet", nil, deploy, "notifications.team.release")
	h.follows("ses_run", nil, every, "notifications.other.deploy")
	h.follows("ses_other", nil, "notifications.other.deploy")
	time.Sleep(2 * time.Millisecond)
	h.runs("ses_run", "the reader")
	h.open()
	listedAt := func(session string) int64 {
		stored, err := h.js.GetLastMsg(bus.Stream, native.SessionListPrefix+session)
		require.NoError(t, err)
		return stored.Time.UnixMilli()
	}

	rows := h.followersOf(deploy)

	require.Len(t, rows, 2)
	quiet, runs := rows[0], rows[1]
	require.Equal(t, listenerwire.InterestRow{
		Interest: listenerwire.Interest{SessionID: "ses_quiet", Topics: []string{deploy}, UpdatedAt: listedAt("ses_quiet")},
		LastSeen: listedAt("ses_quiet"),
	}, quiet)
	require.Equal(t, listenerwire.Interest{
		SessionID: "ses_run", MachineID: "box", Dir: "/work/ses_run", Topics: []string{every}, UpdatedAt: listedAt("ses_run"),
	}, runs.Interest)
	require.Greater(t, runs.LastSeen, runs.UpdatedAt, "the presence is newer than the list")
	require.Empty(t, h.followersOf("notifications.nobody.here"))
	h.dispatchIsRefused(native.DispatchEndpointInterestsList, fields{}, "", "subject")
}

func TestDispatchIsToldToWaitWhileTheListsOrTheRolesAreNotRead(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.runs("ses_run", "the reader")
	h.open(func(config *Config) { config.Followers = behindFollowers{} })
	h.dispatchIsRefused(native.DispatchEndpointInterestsList, fields{"subject": "notifications.team.deploy"}, listenerwire.DispatchUnavailableRefilling, "")

	require.NoError(t, h.roles.service.Unsubscribe())
	require.NoError(t, h.admin.Flush())
	h.dispatchIsRefused(native.DispatchEndpointSessionsRoles, fields{}, listenerwire.DispatchUnavailableRefilling, "role service")
}

func TestDispatchTakesNoTopicOffAList(t *testing.T) {
	h := newHub(t)
	h.heard()
	const deploy = "notifications.team.deploy"
	h.follows("ses_run", nil, deploy)
	h.open()
	unfollow := func(asker fields, topics ...string) fields {
		return fields{"session_id": "ses_run", "topics": topics, "asker": asker}
	}
	person, itself := fields{"kind": "person"}, fields{"kind": "session", "session_id": "ses_run"}

	for _, asker := range []fields{person, itself} {
		answer := dispatchAsks(h, listenerwire.DecodeInterestsUnfollowAnswer, native.DispatchEndpointInterestsUnfollow, unfollow(asker, deploy))
		require.Equal(t, []string{}, answer.Removed)
	}
	require.Len(t, h.followersOf(deploy), 1, "the session itself takes a topic off its list")
	h.dispatchIsRefused(native.DispatchEndpointInterestsUnfollow, unfollow(fields{"kind": "session", "session_id": "ses_other"}, deploy), "",
		"a session asks for the removal of its own follows alone")
	h.dispatchIsRefused(native.DispatchEndpointInterestsUnfollow, unfollow(person, deploy, contracts.RoleTopicPrefix+"triage"), "",
		"a role's topic is no follow")
}

func TestDispatchLearnsTheSessionsThatReplacedOneOfTheSamePrincipal(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.replaces("ses_a", "ses_z", "CORE")
	h.replaces("ses_z", "ses_c", "CORE")
	h.follows("ses_c", []string{"CORE"})
	h.replaces("ses_to_other", "ses_other", "CORE")
	h.follows("ses_other", []string{"VAULT"})
	h.replaces("ses_to_nobody", "ses_unlisted", "CORE")
	h.open()

	require.Equal(t, listenerwire.SessionSuccessors{
		SessionID: "ses_a", Principal: "named:CORE:fleet@example.com", Successors: []string{"ses_c", "ses_z"},
	}, h.successorsOf("ses_a"))
	for _, session := range []string{"ses_c", "ses_to_other", "ses_to_nobody", "ses_unlisted", "no session id"} {
		require.Equal(t, listenerwire.SessionSuccessors{SessionID: session, Successors: []string{}}, h.successorsOf(session))
	}
}

func TestDispatchListsTheRolesOfTheSessionsThatRun(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_run", []string{"CORE"})
	h.runs("ses_run", "the reader", "steer")
	h.runs("ses_idle", "")
	h.runs("ses_stop", "done")
	h.stops("ses_stop")
	h.roles.holds("ses_run", "CORE", "triage", native.HolderLive)
	h.roles.holds("ses_stop", "CORE", "deploy", native.HolderGone)
	h.open()

	answer := dispatchAsks(h, listenerwire.DecodeSessionsRolesAnswer, native.DispatchEndpointSessionsRoles, fields{})

	require.Empty(t, answer.Registered)
	rows := map[string]listenerwire.UnregisteredSession{}
	for _, row := range answer.Unregistered {
		require.Positive(t, row.LastSeen)
		row.LastSeen = 0
		rows[row.SessionID] = row
	}
	require.Len(t, rows, 2)
	require.Equal(t, listenerwire.UnregisteredSession{SessionID: "ses_idle", Capabilities: []string{}, Roles: []string{}}, rows["ses_idle"])
	runs := rows["ses_run"]
	require.Equal(t, "the reader", runs.Title)
	require.Equal(t, []string{"steer"}, runs.Capabilities)
	require.Len(t, runs.Roles, 1)
	require.Contains(t, runs.Roles[0], "triage")
}

func TestDispatchKeepsTheRolesOfTheLastReadWhileTheRoleServiceIsAway(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_run", []string{"CORE"})
	h.runs("ses_run", "the reader")
	h.roles.holds("ses_run", "CORE", "triage", native.HolderLive)
	now := clocktest.New(time.Now())
	h.open(func(config *Config) { config.Clock = now })
	rolesOfRun := func() []string {
		t.Helper()
		answer := dispatchAsks(h, listenerwire.DecodeSessionsRolesAnswer, native.DispatchEndpointSessionsRoles, fields{})
		require.Len(t, answer.Unregistered, 1)
		return answer.Unregistered[0].Roles
	}
	require.Len(t, rolesOfRun(), 1)

	require.NoError(t, h.roles.service.Unsubscribe())
	require.NoError(t, h.admin.Flush())
	now.Advance(sharedServes)
	_, err := h.front.holders.get(t.Context())
	require.Error(t, err, "control: the roles cannot be read anew")
	require.Equal(t, []string{contracts.RoleClaimKey("CORE", "triage")}, rolesOfRun())
}

func TestDispatchListsFollowersWithoutTheirPresence(t *testing.T) {
	h := newHub(t)
	h.heard()
	const deploy = "notifications.team.deploy"
	h.follows("ses_run", nil, deploy)
	h.runs("ses_run", "the reader")
	h.open()
	require.NoError(t, h.js.DeleteKeyValue(native.PresenceBucket))

	rows := h.followersOf(deploy)
	require.Len(t, rows, 1)
	require.Equal(t, listenerwire.InterestRow{
		Interest: listenerwire.Interest{SessionID: "ses_run", Topics: []string{deploy}, UpdatedAt: rows[0].UpdatedAt}, LastSeen: rows[0].UpdatedAt,
	}, rows[0])
	require.Positive(t, rows[0].LastSeen)
}

func TestTheRolesOfAnUnresponsiveSessionStayListed(t *testing.T) {
	now := time.Now()
	stored := func(session string, ago time.Duration) presence.SessionPresence {
		return presence.SessionPresence{SessionID: session, Entries: []presence.PresenceEntry{{StoredAt: now.Add(-ago)}}}
	}
	rows := sessionsWithRoles([]presence.SessionPresence{
		stored("ses_quiet", contracts.SessionLiveWindow+time.Minute), stored("ses_gone", 2*time.Hour),
	}, map[string][]string{"ses_quiet": {"CORE.triage"}, "ses_gone": {"CORE.deploy"}}, now)
	require.Len(t, rows, 1)
	require.Equal(t, "ses_quiet", rows[0].SessionID)
	require.Equal(t, []string{"CORE.triage"}, rows[0].Roles)
}

func TestDispatchGetsNoShortListWhereNobodyKnowsWhoRuns(t *testing.T) {
	h := newHub(t)
	h.runs("ses_run", "the reader")
	h.open()
	h.dispatchIsRefused(native.DispatchEndpointSessionsRoles, fields{}, listenerwire.DispatchUnavailableFailed, errAbsenceUnknown.Error())
	h.dispatchIsRefused("no_such_endpoint", fields{}, listenerwire.DispatchUnavailableFailed, "no duty")
	h.dispatchIsRefused(native.DispatchEndpointSessionsSuccessors, fields{"session_id": ""}, "", "session_id")
}

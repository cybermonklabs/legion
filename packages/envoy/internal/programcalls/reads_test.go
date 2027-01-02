package programcalls

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type behindFollowers struct{}

func (behindFollowers) Following(context.Context, ...string) ([]store.Interest, error) {
	return nil, store.ErrListsBehind
}

func (behindFollowers) List(context.Context) ([]store.Interest, error) {
	return nil, store.ErrListsBehind
}

func listed(t *testing.T, got answer) []string {
	t.Helper()
	require.Equal(t, http.StatusOK, got.status, got.body)
	var rows []said
	require.NoError(t, json.Unmarshal([]byte(got.body), &rows), got.body)
	ids := []string{}
	for _, row := range rows {
		ids = append(ids, row.SessionID)
	}
	return ids
}

func TestARoleNamesItsHolderToThoseWhoMaySeeIt(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.follows("ses_h", []string{"CORE"})
	h.runs("ses_h", "the holder", "steer")
	h.follows("ses_hidden", []string{"VAULT"})
	h.runs("ses_hidden", "secret work")
	h.roles.holds("ses_h", "CORE", "triage", native.HolderLive)
	h.roles.holds("ses_hidden", "CORE", "review", native.HolderLive)
	h.follows("ses_gone", []string{"CORE"})
	h.roles.holds("ses_gone", "CORE", "deploy", native.HolderGone)
	h.open()

	live := h.get(script, rolesRoute+"CORE.triage").says(t, http.StatusOK)
	require.Equal(t, []string{"ses_h", "ses_h-1", "the holder", "/work/ses_h"}, []string{live.Holder, live.ClientInstanceID, live.Title, live.Dir})
	require.Equal(t, uint64(3), live.HolderEpoch)
	lapsed := h.get(script, rolesRoute+"CORE.deploy").says(t, http.StatusNotFound)
	require.Equal(t, []string{string(roles.Lapsed), "ses_gone"}, []string{lapsed.Reason, lapsed.Holder})
	hidden := h.get(script, rolesRoute+"CORE.review")
	require.Equal(t, string(roles.Unclaimed), hidden.says(t, http.StatusNotFound).Reason)
	require.NotContains(t, hidden.body, "ses_hidden")
	require.Equal(t, "ses_hidden", h.get(agent("ses_a", "CORE", "VAULT"), rolesRoute+"CORE.review").says(t, http.StatusOK).Holder)
	require.Equal(t, roleNotInProject, h.get(script, rolesRoute+"VAULT.triage").says(t, http.StatusForbidden).Reason)
	h.get(script, rolesRoute).says(t, http.StatusBadRequest)
}

func TestTheRegistryTellsOfARunningAndOfAStoppedSession(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.follows("ses_b", []string{"CORE"}, widgets, contracts.RoleTopicPrefix+"VAULT.triage")
	h.runs("ses_b", "the reader")
	h.roles.holds("ses_b", "CORE", "triage", native.HolderLive)
	h.roles.holds("ses_b", "VAULT", "triage", native.HolderLive)
	h.follows("ses_stopped", []string{"CORE"}, widgets)
	h.follows("ses_hidden", []string{"VAULT"})
	h.runs("ses_hidden", "secret work")
	h.open()

	live := h.get(script, registryRoute+"ses_b").says(t, http.StatusOK)
	require.Equal(t, []string{listenerwire.SessionLive, "the reader", "ses_b-1"}, []string{live.State, live.Title, live.ClientInstanceID})
	require.Equal(t, []string{widgets}, live.Topics)
	require.Equal(t, []string{contracts.RoleClaimKey("CORE", "triage")}, live.Roles)
	registered := h.get(script, registryRoute+"ses_b?view=registration").says(t, http.StatusOK)
	require.Equal(t, []string{"ses_b", "ses_b-1"}, []string{registered.SessionID, registered.ClientInstanceID})
	require.NotZero(t, registered.LastSeen)

	require.Equal(t, listenerwire.SessionGone, h.get(script, registryRoute+"ses_stopped").says(t, http.StatusNotFound).State)
	stopped := h.get(script, registryRoute+"ses_stopped?include=stopped").says(t, http.StatusOK)
	require.True(t, stopped.FromRecord)
	require.Equal(t, listenerwire.SendStopped, stopped.State)
	require.Equal(t, []string{widgets}, stopped.Topics)

	for _, view := range []string{"", "?view=registration", "?include=stopped"} {
		require.Equal(t, listenerwire.SessionGone, h.get(script, registryRoute+"ses_hidden"+view).says(t, http.StatusNotFound).State)
	}
	require.Equal(t, "ses_hidden", h.get(agent("ses_hidden", "VAULT"), registryRoute+"ses_hidden").says(t, http.StatusOK).SessionID)
	for _, view := range []string{listenerwire.LiveMoveRegistrationView, listenerwire.StoppedMoveOwnerView, listenerwire.StoppedMoveRegistrationView, "other"} {
		require.Equal(t, []string{"view"}, h.get(script, registryRoute+"ses_b?view="+view).says(t, http.StatusBadRequest).Expected)
	}
	h.get(script, registryRoute+subagentOf("ses_b", "one")).says(t, http.StatusForbidden)
	h.get(script, registryRoute).says(t, http.StatusBadRequest)
}

func TestTheSessionsListHoldsWhatTheCallerMaySee(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	for session, title := range map[string]string{"ses_a": "first work", "ses_b": "second work", "ses_c": "", "ses_d": "task (@general subagent)"} {
		h.follows(session, []string{"CORE"}, widgets)
		h.runs(session, title)
	}
	h.follows("ses_hidden", []string{"VAULT"})
	h.runs("ses_hidden", "secret work")
	h.runs("ses_unlisted", "a session with no list")
	h.follows("ses_stopped", []string{"CORE"})
	h.open()

	require.Equal(t, []string{"ses_a", "ses_b", "ses_c", "ses_d"}, listed(t, h.get(script, sessionsRoute)))
	require.Contains(t, listed(t, h.get(agent("ses_hidden", "VAULT"), sessionsRoute)), "ses_hidden")
	require.Equal(t, []string{"ses_b"}, listed(t, h.get(script, sessionsRoute+"?title=second")))
	require.Equal(t, []string{"ses_a", "ses_b"}, listed(t, h.get(script, sessionsRoute+"?ids=ses_b,ses_hidden,ses_a")))
	require.Equal(t, []string{}, listed(t, h.get(script, sessionsRoute+"?machine=elsewhere")))
	first := h.get(script, sessionsRoute+"?limit=1")
	require.Equal(t, []string{"ses_a"}, listed(t, first))
	require.Equal(t, "4", first.header.Get(listenerwire.SessionsTotalHeader))
	h.get(script, sessionsRoute+"?limit=-1").says(t, http.StatusBadRequest)
}

func TestTheSessionsListSaysThatItIsStillBeingRead(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.open(func(config *Config) { config.Followers = behindFollowers{} })

	got := h.get(script, sessionsRoute)
	require.Equal(t, listenerwire.CodeRefilling, got.says(t, http.StatusServiceUnavailable).Code)
	require.Equal(t, "5", got.header.Get("Retry-After"))
}

func TestAnUnreadPrivateListEndsTheReadsThatItWouldDecide(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_b", []string{"CORE"})
	h.runs("ses_b", "the reader")
	h.open()

	for _, path := range []string{registryRoute + "ses_b", registryRoute + "ses_nobody", sessionsRoute} {
		require.Equal(t, "private_projects_unknown", h.get(script, path).says(t, http.StatusServiceUnavailable).Code, path)
	}
	h.get(agent("ses_a", "CORE"), registryRoute+"ses_b").says(t, http.StatusOK)
}

func TestASessionThatWentQuietIsShownOnlyToThoseWhoAsk(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	h.open(func(config *Config) {
		config.Clock = clocktest.New(time.Now().Add(contracts.SessionLiveWindow + time.Minute))
	})

	require.Empty(t, listed(t, h.get(script, sessionsRoute)))
	require.Equal(t, []string{"ses_b"}, listed(t, h.get(script, sessionsRoute+"?include=unresponsive")))
	require.Equal(t, listenerwire.SessionUnresponsive, h.get(script, registryRoute+"ses_b?include=unresponsive").says(t, http.StatusOK).State)
	require.Equal(t, listenerwire.CodeBusUnanswered, h.get(script, registryRoute+"ses_b").says(t, http.StatusServiceUnavailable).Code)
}

func TestASettingThatCannotBeUsedEndsTheStart(t *testing.T) {
	for name, row := range map[string]struct {
		set    map[string]string
		policy string
	}{
		"a principal of no known form": {set: map[string]string{dispatchPrincipalEnvVar: "dispatch"}},
		"a principal with no name":     {set: map[string]string{dispatchPrincipalEnvVar: serviceAccountPrefix + "envoy:"}},
		"a rate that is no number":     {set: map[string]string{bus.SenderMessagesPerMinuteEnvVar: "many"}},
		"a rate below zero":            {set: map[string]string{bus.SenderMessagesPerMinuteEnvVar: "-1"}},
		"a burst with no rate":         {set: map[string]string{bus.SenderMessageBurstEnvVar: "5"}},
		"a burst of none":              {set: map[string]string{bus.SenderMessagesPerMinuteEnvVar: "5", bus.SenderMessageBurstEnvVar: "0"}},
		"an unknown key policy":        {policy: "ignore"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readSettings(func(name string) string { return row.set[name] }, row.policy)
			require.Error(t, err)
		})
	}
	h := newHub(t)
	t.Setenv(bus.SenderMessagesPerMinuteEnvVar, "many")
	_, err := New(t.Context(), h.config())
	require.ErrorContains(t, err, bus.SenderMessagesPerMinuteEnvVar)
}

func TestTheHeldRolesAreReadOnceInTenSeconds(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	now := clocktest.New(time.Now())
	h.open(func(config *Config) { config.Clock = now })
	held := func() []string {
		t.Helper()
		return h.get(script, registryRoute+"ses_b").says(t, http.StatusOK).Roles
	}

	require.Empty(t, held())
	h.roles.holds("ses_b", "CORE", "triage", native.HolderLive)
	now.Advance(9 * time.Second)
	require.Empty(t, held())
	require.Equal(t, []string{"ses_b"}, listed(t, h.get(script, sessionsRoute)))
	require.Equal(t, 1, h.roles.asked(native.RoleHoldersVerb))

	now.Advance(time.Second)
	require.Equal(t, []string{contracts.RoleClaimKey("CORE", "triage")}, held())
	require.Equal(t, 2, h.roles.asked(native.RoleHoldersVerb))
	h.send(agent("ses_b"), fields{"source": "agent", "source_session": "ses_b", "target_session": "ses_b", "message": "a note to myself"}).says(t, http.StatusOK)
	require.Equal(t, []string{contracts.RoleClaimKey("CORE", "triage")}, h.mailOf("ses_b")[0].Sender.Roles)
	require.Equal(t, 2, h.roles.asked(native.RoleHoldersVerb))
}

func TestAFailedReadOfTheHeldRolesIsAskedAgainAtOnce(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	h.roles.holds("ses_b", "CORE", "triage", native.HolderLive)
	h.open()

	h.roles.garbles(true)
	require.Equal(t, listenerwire.CodeBusUnanswered, h.get(script, sessionsRoute).says(t, http.StatusServiceUnavailable).Code)
	h.roles.garbles(false)
	require.Equal(t, []string{"ses_b"}, listed(t, h.get(script, sessionsRoute)))
}

package programcalls

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type behindFollowers struct{}

func (behindFollowers) Following(context.Context, ...string) ([]store.Interest, error) {
	return nil, store.ErrListsBehind
}

func (behindFollowers) Lists(context.Context) (map[string]store.SessionList, error) {
	return nil, store.ErrListsBehind
}

func (behindFollowers) AnyUndecoded() bool { return false }

type deniedFollowers struct{ behindFollowers }

func (deniedFollowers) Lists(context.Context) (map[string]store.SessionList, error) {
	return nil, fmt.Errorf("%w: %w", store.ErrListsBehind, bus.ErrPublishDenied)
}

type slowFollowers struct {
	Followers
	reads atomic.Int32
}

func (f *slowFollowers) Lists(ctx context.Context) (map[string]store.SessionList, error) {
	if f.reads.Add(1) <= 2 {
		return nil, store.ErrListsBehind
	}
	return f.Followers.Lists(ctx)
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
	h.unfinishedPrivateProjects()
	h.follows("ses_b", []string{"CORE"})
	h.runs("ses_b", "the reader")
	h.open()

	for _, path := range []string{registryRoute + "ses_b", registryRoute + "ses_nobody", sessionsRoute} {
		require.Equal(t, "private_projects_unknown", h.get(script, path).says(t, http.StatusServiceUnavailable).Code, path)
	}
	h.get(agent("ses_a", "CORE"), registryRoute+"ses_b").says(t, http.StatusOK)
}

func TestNobodyListsTheSessionsThatTheServiceMayNotHaveHeard(t *testing.T) {
	for name, back := range map[string]func(h *hub){
		"it is away":                func(*hub) {},
		"it is back for one minute": func(h *hub) { h.heardFor(time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			back(h)
			h.privateProjects("VAULT")
			h.follows("ses_b", nil, widgets)
			h.runs("ses_b", "the reader")
			h.follows("ses_quiet", nil, "notifications.team.gadgets")
			h.follows("ses_c", nil, "notifications.team.gadgets")
			h.runs("ses_c", "another reader")
			h.follows("ses_hidden", []string{"VAULT"})
			h.open()

			for _, query := range []string{"", "?include=unresponsive", "?ids=ses_b,ses_quiet"} {
				require.Equal(t, listenerwire.CodeBusUnanswered, h.get(script, sessionsRoute+query).says(t, http.StatusServiceUnavailable).Code, query)
			}
			require.Equal(t, []string{"ses_b"}, listed(t, h.get(script, sessionsRoute+"?ids=ses_b")))
			for _, hidden := range []string{"ses_hidden", "ses_nobody"} {
				require.Empty(t, listed(t, h.get(script, sessionsRoute+"?ids="+hidden)), hidden)
			}
			all := h.publish(script, fields{"topic": widgets, "message": "hello"}).says(t, http.StatusOK)
			require.Equal(t, []int{1, 1}, []int{*all.Recipients, *all.Connected})
			some := h.publish(script, fields{"topic": "notifications.team.gadgets", "message": "hello"}).says(t, http.StatusOK)
			require.Equal(t, 2, *some.Recipients)
			require.Nil(t, some.Connected)
		})
	}
}

func TestTheSessionsListAsksOnceForAllSessionsAndOnlyForThoseThatItNames(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
		h.follows(session, []string{"CORE"})
		h.runs(session, "work")
	}
	h.follows("ses_hidden", []string{"VAULT"})
	h.runs("ses_hidden", "secret work")
	_, err := h.js.Publish(native.SessionListPrefix+"ses_garbled", []byte("no list"))
	require.NoError(t, err)
	h.runs("ses_garbled", "work")
	h.open()
	require.NoError(t, h.front.AwaitFirstReads(testwait.Context(t)))
	logReads := h.requests("$JS.API.STREAM.MSG.GET." + bus.Stream)
	presences := h.requests("$JS.API.*.GET.KV_" + native.PresenceBucket)
	named := h.requests("$JS.API.STREAM.MSG.GET.KV_" + native.PresenceBucket)

	require.Equal(t, []string{"ses_a", "ses_b", "ses_c"}, listed(t, h.get(script, sessionsRoute)))
	require.NotContains(t, strings.Join(logReads(), "\n"), `"last_by_subj":"`+native.SessionListPrefix+"ses_")
	require.Len(t, presences(), 1)
	named()

	require.Equal(t, []string{"ses_b"}, listed(t, h.get(script, sessionsRoute+"?ids=ses_b,ses_hidden,ses%20none")))
	require.Empty(t, presences())
	asked := strings.Join(named(), "\n")
	require.Contains(t, asked, "ses_b")
	require.NotContains(t, asked, "ses_a")
	require.NotContains(t, strings.Join(logReads(), "\n"), `"last_by_subj":"`+native.SessionListPrefix+"ses_")
}

func TestTheFirstReadsAreAwaited(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	slow := &slowFollowers{}
	h.knowsHidden = false
	h.open(func(config *Config) { slow.Followers, config.Followers = config.Followers, slow })

	awaitPrivate, asked := h.front.awaitPrivate, false
	h.front.awaitPrivate = func(ctx context.Context) visible.PrivateList {
		asked = true
		return awaitPrivate(ctx)
	}

	require.NoError(t, h.front.AwaitFirstReads(testwait.Context(t)))
	require.True(t, asked, "the list of private projects was not waited for")
	require.Equal(t, visible.ListWhole, h.front.private().State)
	require.Greater(t, slow.reads.Load(), int32(2))
	require.Equal(t, []string{"ses_b"}, listed(t, h.get(script, sessionsRoute)))

	h.open(func(config *Config) { config.Followers = behindFollowers{} })
	ended, end := context.WithCancel(t.Context())
	end()
	require.ErrorIs(t, h.front.AwaitFirstReads(ended), store.ErrListsBehind)

	bounded, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	h.open(func(config *Config) { config.Followers = deniedFollowers{} })
	require.ErrorIs(t, h.front.AwaitFirstReads(bounded), bus.ErrPublishDenied)
	require.NoError(t, h.js.DeleteKeyValue(native.PresenceBucket))
	h.open()
	require.ErrorIs(t, h.front.AwaitFirstReads(bounded), jetstream.ErrStreamNotFound)
	require.NoError(t, bounded.Err(), "a read that the hub denies or has no stream for was waited for")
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

	for _, query := range []string{"", "?include=unresponsive", "?ids=ses_b", "?ids=ses_b,ses_nobody&include=unresponsive"} {
		require.Equal(t, listenerwire.CodeBusUnanswered, h.get(script, sessionsRoute+query).says(t, http.StatusServiceUnavailable).Code, query)
	}
	require.Equal(t, []string{"ses_b"}, listed(t, h.get(script, sessionsRoute+"?ids=ses_b&include=unresponsive")))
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

func TestARoleWhoseLeaseCannotBeReadStaysWithItsLastKnownHolder(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	for _, session := range []string{"ses_a", "ses_b"} {
		h.follows(session, nil)
		h.runs(session, session)
	}
	now := clocktest.New(time.Now())
	h.open(func(config *Config) { config.Clock = now })
	holders := func() map[string][]string {
		t.Helper()
		got := h.get(script, sessionsRoute)
		require.Equal(t, http.StatusOK, got.status, got.body)
		var rows []said
		require.NoError(t, json.Unmarshal([]byte(got.body), &rows), got.body)
		held := map[string][]string{}
		for _, row := range rows {
			held[row.SessionID] = row.Roles
		}
		now.Advance(sharedServes)
		return held
	}
	triage := []string{contracts.RoleClaimKey("CORE", "triage")}

	onTwoPages := []string{contracts.RoleClaimKey("CORE", "build"), contracts.RoleClaimKey("CORE", "deploy")}

	h.roles.holds("ses_a", "CORE", "triage", native.HolderLive)
	h.roles.holds("ses_b", "CORE", "build", native.HolderLive)
	h.roles.holds("ses_b", "CORE", "deploy", native.HolderLive)
	require.Equal(t, map[string][]string{"ses_a": triage, "ses_b": onTwoPages}, holders())
	h.roles.cannotRead(native.RoleName{Project: "CORE", Role: "review"}, native.RoleName{Project: "CORE", Role: "triage"})
	for range 2 {
		require.Equal(t, map[string][]string{"ses_a": triage, "ses_b": onTwoPages}, holders())
	}
	h.roles.cannotRead()
	h.roles.holds("ses_b", "CORE", "triage", native.HolderLive)
	require.Equal(t, map[string][]string{"ses_a": {}, "ses_b": append(onTwoPages, triage...)}, holders())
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

func TestTheGaugesSayWhatTheListenerKnowsOfPrivateProjects(t *testing.T) {
	reads := func(met *metrics.Registry) []string {
		var values []string
		for _, name := range []string{"envoy_private_projects_unknown", "envoy_private_projects_absent"} {
			for line := range strings.Lines(string(met.Text(name))) {
				if value, ok := strings.CutPrefix(line, name+" "); ok {
					values = append(values, strings.TrimSpace(value))
				}
			}
		}
		return values
	}
	for state, want := range map[visible.ListState][]string{
		visible.ListUnread: {"1", "0"}, visible.ListPartial: {"1", "0"}, visible.ListAbsent: {"0", "1"}, visible.ListWhole: {"0", "0"},
	} {
		met := metrics.New()
		gaugePrivateList(met, func() visible.PrivateList { return visible.PrivateList{State: state} })
		require.Equal(t, want, reads(met), "state %d", state)
	}

	h := newHub(t)
	h.open()
	testwait.Until(t, "the gauges to show that no list was ever written", func() ([]string, bool) {
		values := reads(h.metrics)
		return values, slices.Equal(values, []string{"0", "1"})
	})
	h.privateProjects("VAULT")
	testwait.Until(t, "the gauge to show that the list was read", func() ([]string, bool) {
		values := reads(h.metrics)
		return values, slices.Equal(values, []string{"0", "0"})
	})
}

func TestNoProjectIsPrivateUntilAListOfThemIsWritten(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_b", []string{"CORE"})
	h.runs("ses_b", "the reader")
	h.roles.holds("ses_b", "CORE", "triage", native.HolderLive)
	h.open()
	testwait.Until(t, "the listener to hear that no list was ever written", func() (visible.PrivateList, bool) {
		list := h.front.private()
		return list, list.State == visible.ListAbsent
	})

	require.Equal(t, "ses_b", h.get(script, registryRoute+"ses_b").says(t, http.StatusOK).SessionID)
	require.Equal(t, "ses_b", h.get(script, rolesRoute+"CORE.triage").says(t, http.StatusOK).Holder)
}

func TestARoleIsAnsweredWithoutThePresenceOfItsHolder(t *testing.T) {
	h := newHub(t)
	h.privateProjects()
	h.follows("ses_b", []string{"CORE"})
	h.roles.holds("ses_b", "CORE", "triage", native.HolderLive)
	h.open()
	require.NoError(t, h.js.DeleteKeyValue(native.PresenceBucket))

	got := h.get(script, rolesRoute+"CORE.triage")
	require.Equal(t, []string{"ses_b", "ses_b-1", "live", ""}, []string{
		got.says(t, http.StatusOK).Holder, got.says(t, http.StatusOK).ClientInstanceID, got.says(t, http.StatusOK).HolderState, got.says(t, http.StatusOK).Title,
	})
	require.Contains(t, got.body, `"last_seen":null`)
}

func TestARoleThatMayBeClaimedAgainIsNotCalledUnclaimed(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.roles.saysOfARoleThatNobodyHolds(native.LeaseResultUnavailable)
	h.open()

	got := h.get(script, rolesRoute+"CORE.triage")
	require.Equal(t, listenerwire.CodeBusUnanswered, got.says(t, http.StatusServiceUnavailable).Code)
	require.Equal(t, "5", got.header.Get("Retry-After"))
}

func TestTheListenerBesideDispatchServesDispatchAlone(t *testing.T) {
	t.Setenv(dispatchPrincipalEnvVar, dispatchName)
	h := newHub(t)
	h.heard()
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	h.open(func(config *Config) { config.DispatchAlone = true })

	const alone = "this listener serves its lists, roles and messages to Dispatch alone"
	for _, caller := range []Caller{script, agent("ses_a", "CORE"), {}} {
		for _, path := range []string{sessionsRoute, registryRoute + "ses_b", rolesRoute + "CORE.triage"} {
			require.Equal(t, alone, h.get(caller, path).says(t, http.StatusForbidden).Error, path)
		}
		require.Equal(t, alone, h.send(caller, fields{"target_session": "ses_b", "message": "hello"}).says(t, http.StatusForbidden).Error)
		require.Equal(t, alone, h.publish(caller, fields{"topic": widgets, "message": "hello"}).says(t, http.StatusForbidden).Error)
	}
	require.Empty(t, h.messages())
	require.Equal(t, []string{"ses_b"}, listed(t, h.get(Caller{Principal: dispatchName}, sessionsRoute)))
}

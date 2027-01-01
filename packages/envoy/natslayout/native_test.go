package natslayout

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

func TestNativeLayoutIsTheReviewedOne(t *testing.T) {
	t.Parallel()
	l := declared(t, StepNative, Inputs{})
	want := reviewed.Native()
	t.Run("accounts", func(t *testing.T) {
		stores := map[string][]string{}
		for _, a := range want.Accounts {
			stores[a.Name] = nil
			for _, store := range a.Stores {
				stores[a.Name] = append(stores[a.Name], store.Stream)
			}
		}
		require.Len(t, l.Accounts, len(stores))
		for _, a := range l.Accounts {
			require.Contains(t, stores, a.Name)
			require.Equal(t, len(stores[a.Name]) > 0, a.JetStream != nil, "%s has JetStream", a.Name)
			if a.JetStream != nil {
				require.ElementsMatch(t, stores[a.Name], a.JetStream.Streams, "the stores of %s", a.Name)
			}
		}
		for _, a := range want.Accounts {
			for _, store := range a.Stores {
				require.Equal(t, a.Name, HolderAt(StepNative, store.Stream))
			}
		}
		require.Empty(t, HolderAt(StepNative, bus.Stream))
	})
	t.Run("subjects", func(t *testing.T) {
		stores, err := nativeStores(streamsOfNewServers())
		require.NoError(t, err)
		keeps := map[string][]string{}
		for _, st := range stores {
			keeps[st.stream] = st.keeps
		}
		for _, a := range want.Accounts {
			for _, store := range a.Stores {
				written := slices.DeleteFunc(store.Subjects, func(subject string) bool { return strings.HasSuffix(subject, ".hold.barrier") })
				require.Equal(t, written, keeps[store.Stream], "what %s keeps beside a repair's barrier", store.Stream)
			}
		}
	})
	t.Run("logins", func(t *testing.T) {
		var got []reviewed.Placement
		for _, p := range l.Placements {
			got = append(got, reviewed.Placement{Occupant: reviewed.Occupant{Kind: p.Kind, User: p.User}, Account: p.Account})
			require.Equal(t, p.Account, l.Place(p.Occupant))
		}
		written := reviewed.Placements(reviewed.NativeStep)
		for _, p := range got {
			i := slices.IndexFunc(written, func(w reviewed.Placement) bool { return w.Occupant == p.Occupant })
			require.GreaterOrEqual(t, i, 0, "%s/%s is new at native: give it a row in reviewed/placements.json", p.Kind, p.User)
			require.Equal(t, written[i].Account, p.Account, "%s/%s: a kind that moves to another account needs a new name of the layout and a new login level", p.Kind, p.User)
		}
		require.ElementsMatch(t, written, got)
		require.Equal(t, GlobalAccount, l.CalloutAccount)
	})
	t.Run("no-place", func(t *testing.T) {
		require.ElementsMatch(t, want.Absent, l.Absent)
		for _, p := range reviewed.Placements(string(StepContainment)) {
			placed := slices.ContainsFunc(l.Placements, func(native Placement) bool { return native.Kind == p.Kind })
			require.NotEqual(t, placed, slices.Contains(l.Absent, p.Kind), "%s has a place, or none", p.Kind)
		}
	})
	t.Run("crossings", func(t *testing.T) {
		require.ElementsMatch(t, want.Crossings, nativeCrossings(t, l))
	})
	t.Run("who-asks", func(t *testing.T) {
		for _, a := range l.Accounts {
			for _, i := range a.ServiceImports {
				require.Equal(t, strings.HasPrefix(i.Subject, "$JS.API."), i.Share, "%s tells %s who sends %s", a.Name, i.From, i.Subject)
				require.Empty(t, i.Alias, "%s calls %s under another name", a.Name, i.Subject)
			}
		}
	})
}

func nativeCrossings(t *testing.T, l Layout) []reviewed.NativeCrossing {
	t.Helper()
	answers := map[Response]string{{}: reviewed.AnswersOnce, readResponse: reviewed.AnswersRead, streamedResponse: reviewed.AnswersMany}
	var crossings []reviewed.NativeCrossing
	exported := 0
	for _, a := range l.Accounts {
		for _, e := range a.ServiceExports {
			exported += len(e.To)
		}
		for _, e := range a.StreamExports {
			exported += len(e.To)
		}
		for _, i := range a.ServiceImports {
			exports := mustAccount(t, l, i.From).ServiceExports
			export := slices.IndexFunc(exports, func(e ServiceExport) bool { return e.Subject == i.Subject })
			require.Contains(t, answers, exports[export].Response, "%s from %s", i.Subject, i.From)
			crossings = append(crossings, reviewed.NativeCrossing{From: i.From, To: a.Name, Subject: i.Subject, Local: i.LocalSubject(), Answers: answers[exports[export].Response]})
		}
		for _, i := range a.StreamImports {
			crossings = append(crossings, reviewed.NativeCrossing{From: i.From, To: a.Name, Subject: i.Subject, Local: i.LocalSubject()})
		}
	}
	require.Len(t, crossings, exported, "an export that nobody imports")
	return crossings
}

func TestAnUnknownStoreStopsTheNativeLayout(t *testing.T) {
	t.Parallel()
	cross := func(t *testing.T, entry string) (Account, error) {
		stores, err := nativeStores(streamsOfNewServers())
		require.NoError(t, err)
		n := nativeBuilder{stores: stores, todays: todaysSubjects(stores)}
		for _, account := range append(slices.Clone(nativeStoreAccounts), RoleAccount) {
			n.add(Account{Name: account})
		}
		n.right(RoleAccount, []string{entry})
		return *n.at(RoleAccount), n.err
	}
	for _, row := range []struct{ name, entry, named string }{
		{"a-call", "$JS.API.STREAM.INFO.KV_envoy_zz", "KV_envoy_zz"},
		{"a-call-on-every-store", "$JS.API.STREAM.INFO.*", "$JS.API.STREAM.INFO.*"},
		{"a-call-whose-answers-nobody-knows", "$JS.API.STREAM.RESTORE.KV_envoy_role_leases", "$JS.API.STREAM.RESTORE.KV_envoy_role_leases"},
		{"flow-control", "$JS.FC.KV_envoy_zz.>", "KV_envoy_zz"},
		{"a-key", "$KV.envoy_zz.>", "$KV.envoy_zz.>"},
		{"a-publish", "notifications.envoy.zz.x", "notifications.envoy.zz.x"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := cross(t, row.entry)
			require.ErrorContains(t, err, row.named)
		})
	}
	t.Run("a-store-without-an-account", func(t *testing.T) {
		t.Parallel()
		_, err := nativeStores(append(streamsOfNewServers(), "KV_envoy_zz"))
		require.ErrorContains(t, err, "KV_envoy_zz")
	})
	for _, entry := range []string{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$KV.envoy_presence.>", "notifications.envoy.notice.*.*"} {
		t.Run("todays-store-is-left-out/"+entry, func(t *testing.T) {
			t.Parallel()
			role, err := cross(t, entry)
			require.NoError(t, err)
			require.Empty(t, role.ServiceImports)
		})
	}
}

func TestTheJobReachesEachNewStoreThatHasARow(t *testing.T) {
	t.Parallel()
	rowComesWith := map[string]string{
		"ENVOY_MAILBOXES":          "dispatch://INFRA-8633",
		"KV_envoy_fanout":          "dispatch://INFRA-8633",
		"KV_envoy_fanout_liveness": "dispatch://INFRA-8633",
		"ENVOY_ROLE_MAILBOXES_0":   "dispatch://INFRA-8535",
		"ENVOY_ROLE_MAILBOXES_1":   "dispatch://INFRA-8535",
		"ENVOY_ROLE_MAILBOXES_2":   "dispatch://INFRA-8535",
		"ENVOY_ROLE_MAILBOXES_3":   "dispatch://INFRA-8535",
		"KV_envoy_role_leases":     "dispatch://INFRA-8535",
		"KV_envoy_role_succession": "dispatch://INFRA-8535",
		"KV_envoy_role_outcomes":   "dispatch://INFRA-8535",
	}
	job := mustAccount(t, declared(t, StepNative, Inputs{}), TopologyAccount)
	for _, a := range reviewed.Native().Accounts {
		for _, store := range a.Stores {
			declared := slices.ContainsFunc(topology.Declared(), func(s topology.Store) bool { return s.Name() == store.Stream })
			issue, missing := rowComesWith[store.Stream]
			require.NotEqual(t, declared, missing, "%s has a row, or %q brings it", store.Stream, issue)
			creates := slices.ContainsFunc(job.ServiceImports, func(i ServiceImport) bool {
				return i.Subject == "$JS.API.STREAM.CREATE."+store.Stream && i.From == a.Name
			})
			require.Equal(t, declared, creates, "the job can create %s", store.Stream)
		}
	}
}

func TestTheLeaderOfEachNewStoreCanMove(t *testing.T) {
	t.Parallel()
	rightComesWith := map[string]string{"KV_envoy_fanout": "dispatch://INFRA-8633", "KV_envoy_fanout_liveness": "dispatch://INFRA-8633"}
	login := mustAccount(t, declared(t, StepNative, Inputs{}), StepDownAccount)
	for _, a := range reviewed.Native().Accounts {
		for _, store := range a.Stores {
			issue, missing := rightComesWith[store.Stream]
			moves := slices.ContainsFunc(login.ServiceImports, func(i ServiceImport) bool {
				return i.Subject == "$JS.API.STREAM.LEADER.STEPDOWN."+store.Stream && i.From == a.Name
			})
			require.NotEqual(t, moves, missing, "the login moves the leader of %s, or %q brings its right", store.Stream, issue)
		}
	}
}

// The role service stores its mail at native. The calls that read and clear the four stores come with the right
// that names them, and the list by hand says which issue brings it.
func TestTheRoleServiceReadsItsMailAtNative(t *testing.T) {
	t.Parallel()
	readingComesWith := map[string]string{
		"ENVOY_ROLE_MAILBOXES_0": "dispatch://INFRA-8535",
		"ENVOY_ROLE_MAILBOXES_1": "dispatch://INFRA-8535",
		"ENVOY_ROLE_MAILBOXES_2": "dispatch://INFRA-8535",
		"ENVOY_ROLE_MAILBOXES_3": "dispatch://INFRA-8535",
	}
	role := mustAccount(t, declared(t, StepNative, Inputs{}), RoleAccount)
	crosses := func(subject string) bool {
		return slices.ContainsFunc(role.ServiceImports, func(i ServiceImport) bool { return i.Subject == subject && i.From == MailboxesAccount })
	}
	for n := range topology.RoleMailStreams {
		require.True(t, crosses(n.Prefix()+"*.*.*"), "the role service stores mail in %s", n.Name())
		issue, missing := readingComesWith[n.Name()]
		for _, call := range []string{"STREAM.INFO.", "STREAM.MSG.GET.", "STREAM.PURGE."} {
			require.NotEqual(t, crosses("$JS.API."+call+n.Name()), missing, "the role service may call %s%s, or %q brings its right", call, n.Name(), issue)
		}
	}
}

func TestEachRightOfASessionHasAWayAtNative(t *testing.T) {
	t.Parallel()
	l := declared(t, StepNative, Inputs{})
	sessions := mustAccount(t, l, SessionAccount)
	grant, err := natsgrant.NativeSession("ses_a", strings.Repeat("a", 64))
	require.NoError(t, err)
	carried := func(subject string, streams []StreamExport) bool {
		return slices.ContainsFunc(streams, func(e StreamExport) bool { return bus.SubjectContains(e.Subject, subject) })
	}
	for _, subject := range grant.Publish {
		require.True(t, carried(subject, sessions.StreamExports), "nothing carries %s out of %s", subject, SessionAccount)
	}
	for _, entry := range grant.Subscribe {
		subject := strings.Fields(entry)[0]
		heard := slices.ContainsFunc(sessions.ServiceExports, func(e ServiceExport) bool { return bus.SubjectContains(e.Subject, subject) }) ||
			slices.ContainsFunc(sessions.StreamImports, func(i StreamImport) bool { return bus.SubjectContains(i.LocalSubject(), subject) })
		require.True(t, heard, "nothing carries %s into %s", subject, SessionAccount)
	}
	reached := func(crossing string, entries []string) bool {
		return slices.ContainsFunc(entries, func(entry string) bool { return natsgrant.SubjectsOverlap(crossing, strings.Fields(entry)[0]) })
	}
	for _, e := range sessions.StreamExports {
		require.True(t, reached(e.Subject, grant.Publish), "no session sends %s", e.Subject)
	}
	for _, e := range sessions.ServiceExports {
		require.True(t, reached(e.Subject, grant.Subscribe), "no session hears %s", e.Subject)
	}
	for _, i := range sessions.StreamImports {
		require.True(t, reached(i.LocalSubject(), grant.Subscribe), "no session hears %s", i.LocalSubject())
	}
	require.Empty(t, sessions.ServiceImports)
}

func TestTheReadersSeeEveryStoreAtNative(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"jsread-mailboxes", "jsread-roleleases", "jsread-rolesuccession", "jsread-store"}, JSReadUsers())
	l := declared(t, StepNative, Inputs{})
	var seen, stores []string
	for _, user := range JSReadUsers() {
		reader := mustAccount(t, l, l.Place(Occupant{Kind: natsgrant.KindJSRead, User: user}))
		list := slices.IndexFunc(reader.ServiceImports, func(i ServiceImport) bool { return i.Subject == "$JS.API.STREAM.LIST" })
		require.GreaterOrEqual(t, list, 0, "%s lists no stream", user)
		seen = append(seen, mustAccount(t, l, reader.ServiceImports[list].From).JetStream.Streams...)
	}
	for _, a := range reviewed.Native().Accounts {
		for _, store := range a.Stores {
			stores = append(stores, store.Stream)
		}
	}
	require.ElementsMatch(t, stores, seen)
}

package natslayout

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

var declaredSteps = []Step{StepFirstHold, StepContainment}

const handledWebhookStream = "KV_envoy_webhook_handled"

var containmentHolders = map[string]string{
	"ENVOY_NOTIFICATIONS":         "JETSTREAM",
	"ENVOY_HOLD_BARRIER":          "JETSTREAM",
	"ENVOY_MAILBOXES":             "MAILBOXES",
	"ENVOY_ROLE_MAILBOXES":        "MAILBOXES",
	"KV_envoy_interests":          "LEGACY",
	"KV_envoy_sessions":           "LEGACY",
	"KV_envoy_known_sessions":     "LEGACY",
	"KV_legion_agents":            "LEGACY",
	"KV_envoy_dpop_proofs":        "LEGACY",
	"KV_envoy_roles":              "ROLECLAIMS",
	"KV_envoy_ci_state":           "CISTATE",
	"KV_envoy_merge_state":        "CISTATE",
	"KV_envoy_private_projects":   "CISTATE",
	"ENVOY_INTAKE_DELIVERIES":     "STORE",
	"OBJ_envoy_intake_bodies":     "STORE",
	"KV_envoy_role_leases":        "ROLELEASES",
	"KV_envoy_role_succession":    "ROLESUCCESSION",
	"KV_envoy_role_groups":        "STORE",
	"KV_envoy_role_groups_copy":   "STORE",
	"KV_envoy_role_outcomes":      "STORE",
	"KV_envoy_presence":           "PRESENCE",
	"KV_envoy_webhook_redelivery": "REDELIVERY",
	"KV_envoy_listener":           "STORE",
	"KV_envoy_last_seen":          "STORE",
	"KV_envoy_refusals":           "STORE",
	"ENVOY_MEASURE":               "STORE",
	"KV_legion_tasks":             "STORE",
	"KV_envoy_privacy_answer":     "STORE",
	"ENVOY_CI_EVENTS":             "STORE",
	"ENVOY_CI_COPIES":             "STORE",
	"ENVOY_CI_RECEIPTS":           "STORE",
	"KV_envoy_fanout":             "STORE",
	"KV_envoy_fanout_liveness":    "STORE",
	"KV_envoy_session_consumers":  "STORE",
	"KV_envoy_consumer_repairs":   "STORE",
	"KV_envoy_session_records":    "STORE",
	"KV_envoy_context_records":    "STORE",
	"KV_envoy_transfers":          "STORE",
	"ENVOY_CONTROL":               "STORE",
}

var containmentWords = map[string]string{
	"JETSTREAM":      "notifications",
	"MAILBOXES":      "mailboxes",
	"LEGACY":         "legacy",
	"ROLECLAIMS":     "roleclaims",
	"CISTATE":        "cistate",
	"ROLELEASES":     "roleleases",
	"ROLESUCCESSION": "rolesuccession",
	"PRESENCE":       "presence",
	"REDELIVERY":     "redelivery",
	"STORE":          "store",
}

var fixtureContextRows = topology.ContextSourceRows{
	Services: []topology.ServiceCrossingRow{
		{
			Subject:  "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1",
			Local:    "$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1",
			Response: topology.ResponseSingleton,
		},
		{
			Subject:  "$JS.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1",
			Local:    "$JS.envoyctx.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1",
			Response: topology.ResponseSingleton,
		},
		{Subject: "$JS.FC.KV_envoy_context_records.>", Local: "$JS.FC.KV_envoy_context_records.>", Response: topology.ResponseSingleton},
		{Subject: "$JS.FC.*.*.KV_envoy_context_records.>", Local: "$JS.FC.*.*.KV_envoy_context_records.>", Response: topology.ResponseSingleton},
	},
	Streams: []topology.StreamCrossingRow{{Subject: "envoyctx.deliver.>"}},
}

var fixtureReaders = []Reader{
	{Stream: "KV_envoy_fanout", Durable: "fanout-rows-0"},
	{Stream: "ENVOY_NOTIFICATIONS", Durable: "fanout-log-0"},
	{Stream: "ENVOY_NOTIFICATIONS", Durable: "fanout-oldlog-0"},
}

func declared(t *testing.T, step Step, in Inputs) Layout {
	t.Helper()
	l, err := Declared(step, in)
	require.NoError(t, err, "Declared(%q)", step)
	return l
}

func mustAccount(t *testing.T, l Layout, name string) Account {
	t.Helper()
	a, ok := l.Account(name)
	require.True(t, ok, "%s declares no account %s", l.Step, name)
	return a
}

func holderOf(l Layout, stream string) string {
	for _, a := range l.Accounts {
		if a.JetStream != nil && slices.Contains(a.JetStream.Streams, stream) {
			return a.Name
		}
	}
	return ""
}

// Each step places every occupant where the reviewed list says: at the first hold the global
// account holds none, and no user but the notification stream's operator user sits in JETSTREAM.
func TestEachStepPlacesEveryOccupantAsTheReviewedListSays(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := declared(t, step, Inputs{})
			want := reviewed.Placements(string(step))
			require.NotEmpty(t, want, "the reviewed list places nothing at %s", step)
			got := make([]reviewed.Placement, 0, len(l.Placements))
			for _, p := range l.Placements {
				got = append(got, reviewed.Placement{Occupant: reviewed.Occupant{Kind: p.Kind, User: p.User}, Account: p.Account})
			}
			require.ElementsMatch(t, want, got)
			for _, p := range want {
				require.Equal(t, p.Account, l.Place(Occupant{Kind: p.Kind, User: p.User}), "Place(%s/%s)", p.Kind, p.User)
			}
			require.Equal(t, ClientsAccount, l.CalloutAccount)
			require.Equal(t, ClientsAccount, l.Place(Occupant{Kind: KindStatic, User: "an-unlisted-static-user"}))
			for _, p := range l.Placements {
				require.NotEqual(t, SourceGlobal, p.Account, "%s/%s is placed in the global account", p.Kind, p.User)
				if p.Account == JetStreamAccount {
					require.Equal(t, Occupant{Kind: natsgrant.KindOperator, User: "operator-notifications"}, p.Occupant)
				}
			}
			require.Equal(t, SystemAccount, l.Place(Occupant{Kind: natsgrant.KindOperator, User: natscred.HoldCensusUser}))
		})
	}
}

// The capture reader, though it reads stored notifications, sits in CLIENTS at the first hold and at
// the containment cut, under its own CONNECT user: a placement row of its own puts it there, not the
// callout account's default for an occupant no row names.
func TestCaptureReadSitsInCLIENTSAtBothSteps(t *testing.T) {
	t.Parallel()
	capture := Occupant{Kind: "capture-read", User: "capture-read"}
	for _, step := range []Step{StepFirstHold, StepContainment} {
		l := declared(t, step, Inputs{})
		require.Contains(t, l.Placements, Placement{Occupant: capture, Account: "CLIENTS"}, "%s's placements", step)
		require.Equal(t, "CLIENTS", l.Place(capture), "Place(capture-read) at %s", step)
	}
}

// With no layout the declaration is empty: no account, no placement and no callout account, so a
// caller places every user as it does without a layout, whatever inputs it passes.
func TestNoLayoutPlacesNothing(t *testing.T) {
	t.Parallel()
	in, err := topologyInputs(nil, fixtureContextRows, []string{"m1"})
	require.NoError(t, err)
	in.FanoutReaders = fixtureReaders
	l := declared(t, StepNone, in)
	require.Equal(t, Layout{}, l)
	for _, step := range declaredSteps {
		for _, p := range reviewed.Placements(string(step)) {
			require.Empty(t, l.Place(Occupant{Kind: p.Kind, User: p.User}), "Place(%s/%s) with no layout", p.Kind, p.User)
		}
	}
	require.Empty(t, l.StoreAccounts())
	_, ok := l.Account(ClientsAccount)
	require.False(t, ok)
}

// The account that holds the notification stream is JETSTREAM at every step, whose word is
// notifications, so its operator user is operator-notifications.
func TestNotificationsIsJETSTREAMInEveryStep(t *testing.T) {
	t.Parallel()
	require.Equal(t, "JETSTREAM", JetStreamAccount)
	require.Equal(t, "notifications", AccountWord(JetStreamAccount))
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := declared(t, step, Inputs{})
			require.Equal(t, JetStreamAccount, holderOf(l, bus.Stream))
			require.NotNil(t, mustAccount(t, l, JetStreamAccount).JetStream)
		})
	}
}

// Only the store accounts hold JetStream: JETSTREAM alone at the first hold, holding every store,
// and at the containment cut the ten accounts of the containment table, each holding its stores.
// Every other account holds none.
func TestOnlyStoreAccountsHoldJetStream(t *testing.T) {
	t.Parallel()
	every := make([]string, 0, len(containmentHolders))
	for stream := range containmentHolders {
		every = append(every, stream)
	}
	for _, row := range []struct {
		step   Step
		stores []string
		holder func(stream string) string
	}{
		{StepFirstHold, []string{"JETSTREAM"}, func(string) string { return "JETSTREAM" }},
		{StepContainment, []string{"JETSTREAM", "MAILBOXES", "LEGACY", "ROLECLAIMS", "CISTATE", "ROLELEASES", "ROLESUCCESSION", "PRESENCE", "REDELIVERY", "STORE"}, func(stream string) string { return containmentHolders[stream] }},
	} {
		t.Run(string(row.step), func(t *testing.T) {
			t.Parallel()
			l := declared(t, row.step, Inputs{})
			var withJetStream, stores []string
			var held []string
			for _, a := range l.Accounts {
				if a.JetStream != nil {
					withJetStream = append(withJetStream, a.Name)
					require.NotEmpty(t, a.JetStream.Streams, "%s holds JetStream and no store", a.Name)
					held = append(held, a.JetStream.Streams...)
				}
			}
			for _, a := range l.StoreAccounts() {
				stores = append(stores, a.Name)
			}
			require.ElementsMatch(t, row.stores, withJetStream)
			require.ElementsMatch(t, row.stores, stores)
			require.ElementsMatch(t, append(slices.Clone(every), handledWebhookStream), held, "each store is held once")
			for _, stream := range every {
				require.Equal(t, row.holder(stream), holderOf(l, stream), "the holder of %s", stream)
			}
		})
	}
}

func TestClientsCannotPullHandledWebhookRecords(t *testing.T) {
	t.Parallel()
	l := declared(t, StepContainment, Inputs{})
	clients := mustAccount(t, l, "CLIENTS")
	imports := func(subject string) bool {
		return slices.ContainsFunc(clients.ServiceImports, func(service ServiceImport) bool {
			return natsgrant.SubjectsOverlap(service.LocalSubject(), subject)
		})
	}
	holder := holderOf(l, handledWebhookStream)
	require.NotEmpty(t, holder, "the handled records must have a store account")
	require.True(t, slices.ContainsFunc(clients.ServiceImports, func(service ServiceImport) bool {
		return service.From == holder && natsgrant.SubjectsOverlap(service.LocalSubject(), "$KV.envoy_webhook_handled.github.fixture")
	}), "handled-ID writes must reach the account holding the bucket")
	require.True(t, imports("$JS.API.CONSUMER.MSG.NEXT.KV_envoy_interests.fixture"), "the layout must still route a pull on an existing client store")
	require.False(t, imports("$JS.API.CONSUMER.MSG.NEXT.KV_envoy_webhook_handled.fixture"), "CLIENTS must have no pull route to handled records")
}

// Each store account of each step places its own operator user in it, operator-<account word>,
// and OperatorUsers names exactly those of every step.
func TestEveryStoreAccountOfEveryStepHasItsOperatorUser(t *testing.T) {
	t.Parallel()
	require.Equal(t, "operator-legacy", OperatorUser("LEGACY"))
	var users []string
	for _, step := range declaredSteps {
		l := declared(t, step, Inputs{})
		for _, a := range l.StoreAccounts() {
			user := OperatorUser(a.Name)
			require.Equal(t, a.Name, l.Place(Occupant{Kind: natsgrant.KindOperator, User: user}), "%s places %s", step, user)
			require.Contains(t, l.Placements, Placement{Occupant: Occupant{Kind: natsgrant.KindOperator, User: user}, Account: a.Name})
			if !slices.Contains(users, user) {
				users = append(users, user)
			}
		}
		for _, p := range l.Placements {
			if strings.HasPrefix(p.User, natscred.OperatorUserPrefix) {
				store, ok := l.Account(p.Account)
				require.True(t, ok && store.JetStream != nil, "%s places %s outside a store account", step, p.User)
			}
		}
	}
	require.ElementsMatch(t, []string{
		"operator-notifications", "operator-mailboxes", "operator-legacy", "operator-roleclaims", "operator-cistate",
		"operator-roleleases", "operator-rolesuccession", "operator-presence", "operator-redelivery", "operator-store",
	}, users)
	require.ElementsMatch(t, users, OperatorUsers())
}

// StoreAccountWords names the word of every store account of every step. None is the token under
// which the role service answers a listener beside its per-account prefixes, or a listener's right
// to that account's deliveries would reach the role service's answers.
func TestNoStoreAccountsWordIsTheRoleServicesReplyToken(t *testing.T) {
	t.Parallel()
	var words []string
	for _, step := range declaredSteps {
		for _, a := range declared(t, step, Inputs{}).StoreAccounts() {
			if word := AccountWord(a.Name); !slices.Contains(words, word) {
				words = append(words, word)
			}
		}
	}
	require.ElementsMatch(t, words, StoreAccountWords())
	require.NotContains(t, words, native.RoleReplyToken)
}

func accountsMissingINFO(l Layout) []string {
	var missing []string
	for _, a := range l.Accounts {
		if a.JetStream != nil || !slices.ContainsFunc(a.ServiceImports, func(i ServiceImport) bool { return strings.HasPrefix(i.LocalSubject(), "$JS.API.") }) {
			continue
		}
		from := "JETSTREAM"
		if store, reader := strings.CutPrefix(a.Name, "READER_"); reader {
			from = store
		}
		if !slices.ContainsFunc(a.ServiceImports, func(i ServiceImport) bool {
			return i.From == from && bus.SubjectContains(i.LocalSubject(), "$JS.API.INFO")
		}) {
			missing = append(missing, a.Name)
		}
	}
	return missing
}

// Every JetStream-disabled account that imports a JetStream API subject imports $JS.API.INFO, so
// the server gives it no API import of its own: a reader account from its store account, every
// other account from JETSTREAM. Fan-out's account with its info import dropped is missing it.
func TestEveryJetStreamDisabledAccountImportsINFO(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := declared(t, step, Inputs{FanoutReaders: fixtureReaders})
			require.Empty(t, accountsMissingINFO(l))

			mutated := declared(t, step, Inputs{FanoutReaders: fixtureReaders})
			for i := range mutated.Accounts {
				if mutated.Accounts[i].Name == "FANOUT" {
					mutated.Accounts[i].ServiceImports = slices.DeleteFunc(mutated.Accounts[i].ServiceImports, func(imp ServiceImport) bool {
						return imp.Subject == "$JS.API.INFO"
					})
				}
			}
			require.Equal(t, []string{"FANOUT"}, accountsMissingINFO(mutated))
		})
	}
}

// Every account says why it cannot join its neighbours, each in words of its own, and an account
// that says nothing is refused.
func TestEveryAccountSaysWhyItStandsApart(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := declared(t, step, Inputs{})
			seen := map[string]string{}
			for _, a := range l.Accounts {
				require.NotEmpty(t, strings.TrimSpace(a.Why), "%s says nothing", a.Name)
				other, twice := seen[a.Why]
				require.False(t, twice, "%s and %s say the same", other, a.Name)
				seen[a.Why] = a.Name
			}
			l.Accounts[1].Why = ""
			err := validate(l)
			require.ErrorContains(t, err, l.Accounts[1].Name)
		})
	}
}

// An edge machine id the edge refuses is refused as an *EdgeMachineError naming its index and the
// id: an empty id and one holding a wildcard, a space or a control character, whose inbox prefix is
// no one subject token; one the edge listener refuses, for the escape character '%', which could
// spell another machine's prefix, or for a durable over NATS's 255-byte limit; and one named twice,
// at its second mention. A dotted id is spelled as one token.
func TestDeclaredRefusesAnEdgeMachineTheEdgeRefuses(t *testing.T) {
	t.Parallel()
	type row struct {
		ids   []string
		index int
		id    string
	}
	overLong := strings.Repeat("a", natsserver.JSMaxNameLen+1-len(bus.ListenerDurable("")))
	var rows []row
	for _, id := range []string{"", "a b", "*", ">", "m.*", "a\tb", "host%2Eexample", overLong} {
		rows = append(rows, row{[]string{"m1", id}, 1, id})
	}
	rows = append(rows, row{[]string{"m1", "m2", "m1"}, 2, "m1"})
	for _, step := range declaredSteps {
		for _, r := range rows {
			_, err := Declared(step, Inputs{EdgeMachines: r.ids})
			var refused *EdgeMachineError
			require.ErrorAs(t, err, &refused, "%s took the edge machines %q", step, r.ids)
			require.Equal(t, r.index, refused.Index, "%s: the index refused of %q", step, r.ids)
			require.Equal(t, r.id, refused.ID, "%s: the id refused of %q", step, r.ids)
		}
		declared(t, step, Inputs{EdgeMachines: []string{"m1", "host.example"}})
	}
}

// No step places an occupant twice, and a layout that does is refused naming the occupant.
func TestNoOccupantIsPlacedTwice(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		l := declared(t, step, Inputs{})
		seen := map[Occupant]bool{}
		for _, p := range l.Placements {
			require.False(t, seen[p.Occupant], "%s places %s/%s twice", step, p.Kind, p.User)
			seen[p.Occupant] = true
		}
		twice := Placement{Occupant: Occupant{Kind: natsgrant.KindDispatch, User: natscred.ServiceUser}, Account: ClientsAccount}
		l.Placements = append(l.Placements, twice)
		err := validate(l)
		require.ErrorContains(t, err, natsgrant.KindDispatch)
	}
}

// No step declares an account twice, and a layout that does is refused naming the account.
func TestNoAccountIsDeclaredTwice(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		l := declared(t, step, Inputs{})
		seen := map[string]bool{}
		for _, a := range l.Accounts {
			require.False(t, seen[a.Name], "%s declares %s twice", step, a.Name)
			seen[a.Name] = true
		}
		clients := mustAccount(t, l, ClientsAccount)
		clients.Why += " (again)"
		l.Accounts = append(l.Accounts, clients)
		require.ErrorContains(t, validate(l), ClientsAccount)
	}
}

type streamRow struct{ account, kind, subject, peer string }

func streamRows(l Layout) []streamRow {
	var rows []streamRow
	for _, a := range l.Accounts {
		for _, e := range a.StreamExports {
			rows = append(rows, streamRow{a.Name, "export", e.Subject, strings.Join(e.To, ",")})
		}
		for _, i := range a.StreamImports {
			rows = append(rows, streamRow{a.Name, "import", i.Subject, i.From})
		}
	}
	return rows
}

func without(rows, drop []streamRow) []streamRow {
	return slices.DeleteFunc(slices.Clone(rows), func(r streamRow) bool { return slices.Contains(drop, r) })
}

// Edge machines change only the delivery exports to CLIENTS and CLIENTS' imports of them, under
// each machine's spelled inbox prefix: at the first hold JETSTREAM's export of the whole prefix,
// and at the containment cut one export of <prefix>.<account word>.> from each store account that
// holds a stream the edge listener creates consumers on, written here as literals. Every placement,
// service crossing and other stream crossing stays.
func TestEdgeMachinesChangeExportsAndNoPlacement(t *testing.T) {
	t.Parallel()
	prefixes := []string{"_INBOX_envoy_edge_m1", "_INBOX_envoy_edge_host%2Eexample"}
	edgeWords := map[string]string{"JETSTREAM": "notifications", "LEGACY": "legacy", "ROLECLAIMS": "roleclaims", "CISTATE": "cistate"}
	var first, contained []streamRow
	for _, prefix := range prefixes {
		first = append(first, streamRow{"JETSTREAM", "export", prefix + ".>", "CLIENTS"}, streamRow{"CLIENTS", "import", prefix + ".>", "JETSTREAM"})
		for account, word := range edgeWords {
			subject := prefix + "." + word + ".>"
			contained = append(contained, streamRow{account, "export", subject, "CLIENTS"}, streamRow{"CLIENTS", "import", subject, account})
		}
	}
	for _, row := range []struct {
		step  Step
		added []streamRow
	}{
		{StepFirstHold, first},
		{StepContainment, contained},
	} {
		t.Run(string(row.step), func(t *testing.T) {
			t.Parallel()
			bare := declared(t, row.step, Inputs{})
			edged := declared(t, row.step, Inputs{EdgeMachines: []string{"m1", "host.example"}})
			require.Equal(t, bare.Placements, edged.Placements)
			require.Equal(t, bare.Moves, edged.Moves)
			require.ElementsMatch(t, streamRows(bare), without(streamRows(edged), row.added))
			require.Subset(t, streamRows(edged), row.added)
			for i := range edged.Accounts {
				edged.Accounts[i].StreamExports, edged.Accounts[i].StreamImports = nil, nil
				bare.Accounts[i].StreamExports, bare.Accounts[i].StreamImports = nil, nil
			}
			require.Equal(t, bare.Accounts, edged.Accounts)
		})
	}
}

// The containment cut's edge exports come from exactly the store accounts that hold a stream the
// edge listener's own grant creates consumers on (natsgrant.Edge), by the containment holders
// written here.
func TestEdgeExportsComeFromTheAccountsItsGrantCreatesConsumersIn(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.Edge("m1", []string{"P1"})
	require.NoError(t, err)
	var consumed []string
	for _, allow := range grant.Publish {
		tokens := strings.Split(allow, ".")
		var stream string
		switch {
		case strings.HasPrefix(allow, "$JS.API.CONSUMER.CREATE.") && len(tokens) > 4:
			stream = tokens[4]
		case strings.HasPrefix(allow, "$JS.API.CONSUMER.DURABLE.CREATE.") && len(tokens) > 5:
			stream = tokens[5]
		default:
			continue
		}
		account, ok := containmentHolders[stream]
		require.True(t, ok, "the edge grant creates consumers on %s, which no containment store account holds", stream)
		if !slices.Contains(consumed, account) {
			consumed = append(consumed, account)
		}
	}
	require.ElementsMatch(t, []string{"JETSTREAM", "LEGACY", "ROLECLAIMS", "CISTATE"}, consumed)
	var exporters []string
	for _, a := range declared(t, StepContainment, Inputs{EdgeMachines: []string{"m1"}}).Accounts {
		for _, e := range a.StreamExports {
			if strings.HasPrefix(e.Subject, "_INBOX_envoy_edge_m1.") {
				exporters = append(exporters, a.Name)
			}
		}
	}
	require.ElementsMatch(t, consumed, exporters)
}

func heldUnion(accounts []Account) []string {
	var union []string
	for _, a := range accounts {
		if a.JetStream == nil {
			continue
		}
		for _, entry := range natsgrant.OperatorHeldIn(a.JetStream.Streams).Publish {
			if !slices.Contains(union, entry) {
				union = append(union, entry)
			}
		}
	}
	return union
}

// At each step the operator users of the store accounts together hold the whole held grant, so no
// stream the held grant names is left out of the declaration. A store left out of every account
// leaves its held rows with no operator user.
func TestEachStepsOperatorUsersTogetherHoldTheHeldGrant(t *testing.T) {
	t.Parallel()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := declared(t, step, Inputs{})
			require.ElementsMatch(t, held, heldUnion(l.Accounts))

			holder := holderOf(l, "ENVOY_MEASURE")
			for i := range l.Accounts {
				if l.Accounts[i].Name == holder {
					l.Accounts[i].JetStream.Streams = slices.DeleteFunc(l.Accounts[i].JetStream.Streams, func(s string) bool { return s == "ENVOY_MEASURE" })
				}
			}
			require.NotSubset(t, heldUnion(l.Accounts), held)
		})
	}
}

// A response threshold needs a response type: the declaration's thresholds each carry one, catch-up's
// session export CatchupSessionResponseThreshold and each reader export two minutes, and an export
// with a threshold and no type is refused naming its subject.
func TestAThresholdNeedsAResponseType(t *testing.T) {
	t.Parallel()
	require.Equal(t, 30*time.Minute, CatchupSessionResponseThreshold)
	for _, step := range declaredSteps {
		l := declared(t, step, Inputs{})
		for _, a := range l.Accounts {
			for _, e := range a.ServiceExports {
				if e.Response.Threshold != 0 {
					require.NotZero(t, e.Response.Type, "%s's export %s", a.Name, e.Subject)
				}
				if strings.HasPrefix(a.Name, "READER_") || slices.ContainsFunc(e.To, func(to string) bool { return strings.HasPrefix(to, "READER_") }) {
					require.Equal(t, Response{Type: topology.ResponseSingleton, Threshold: 2 * time.Minute}, e.Response, "%s's export %s", a.Name, e.Subject)
				}
			}
		}
		serving := mustAccount(t, l, "SERVING")
		i := slices.IndexFunc(serving.ServiceExports, func(e ServiceExport) bool { return e.Subject == "envoy.catchup.v1.*.session.>" })
		require.GreaterOrEqual(t, i, 0, "%s: SERVING exports no session subjects", step)
		require.Equal(t, Response{Type: topology.ResponseSingleton, Threshold: CatchupSessionResponseThreshold}, serving.ServiceExports[i].Response)
		require.Equal(t, []string{ClientsAccount}, serving.ServiceExports[i].To)

		serving.ServiceExports[i].Response.Type = 0
		for j := range l.Accounts {
			if l.Accounts[j].Name == "SERVING" {
				l.Accounts[j] = serving
			}
		}
		require.ErrorContains(t, validate(l), "envoy.catchup.v1.*.session.>")
	}
}

// Every export names the accounts it reaches, and an export with none, which the server would
// read as public, is refused naming its subject, a service export and a stream export alike.
func TestEveryExportHasExplicitDestinations(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		in, err := topologyInputs(nil, fixtureContextRows, []string{"m1"})
		require.NoError(t, err)
		l := declared(t, step, in)
		for _, a := range l.Accounts {
			for _, e := range a.ServiceExports {
				require.NotEmpty(t, e.To, "%s's service export %s", a.Name, e.Subject)
			}
			for _, e := range a.StreamExports {
				require.NotEmpty(t, e.To, "%s's stream export %s", a.Name, e.Subject)
			}
		}
		require.NoError(t, validate(l))

		service := declared(t, step, in)
		service.Accounts[0].ServiceExports[0].To = nil
		require.ErrorContains(t, validate(service), service.Accounts[0].ServiceExports[0].Subject)

		stream := declared(t, step, in)
		stream.Accounts[0].StreamExports[0].To = nil
		require.ErrorContains(t, validate(stream), stream.Accounts[0].StreamExports[0].Subject)
	}
}

// A context-source service row with no response type is refused, naming its subject.
func TestTopologyInputsRefusesAZeroResponseType(t *testing.T) {
	t.Parallel()
	rows := topology.ContextSourceRows{Services: slices.Clone(fixtureContextRows.Services)}
	rows.Services[1].Response = 0
	_, err := topologyInputs(nil, rows, nil)
	require.ErrorContains(t, err, rows.Services[1].Subject)
}

// A context-source service row with no local subject is refused, naming its subject.
func TestTopologyInputsRefusesAnEmptyLocal(t *testing.T) {
	t.Parallel()
	rows := topology.ContextSourceRows{Services: slices.Clone(fixtureContextRows.Services)}
	rows.Services[0].Local = ""
	_, err := topologyInputs(nil, rows, nil)
	require.ErrorContains(t, err, rows.Services[0].Subject)
}

func TestFanoutReaders(t *testing.T) {
	t.Parallel()
	in, err := topologyInputs([]topology.FixedReader{fanoutReader(fixtureReaders[0]), fanoutReader(fixtureReaders[1]), fanoutReader(fixtureReaders[2])},
		topology.ContextSourceRows{}, nil)
	require.NoError(t, err)
	require.Equal(t, fixtureReaders, in.FanoutReaders)

	var want []Reader
	for slice := range 8 {
		want = append(want, Reader{Stream: "KV_envoy_fanout", Durable: fmt.Sprintf("fanout-rows-%d", slice)})
	}
	for slice := range 8 {
		want = append(want, Reader{Stream: "ENVOY_NOTIFICATIONS", Durable: fmt.Sprintf("fanout-log-%d", slice)},
			Reader{Stream: "ENVOY_NOTIFICATIONS", Durable: fmt.Sprintf("fanout-oldlog-%d", slice)})
	}
	production, err := TopologyInputs(nil)
	require.NoError(t, err)
	require.Equal(t, want, production.FanoutReaders)
	require.Empty(t, production.ContextSourceServices)
	require.Empty(t, production.ContextSourceStreams)

	for _, step := range declaredSteps {
		for _, inputs := range []Inputs{production, in, {}} {
			var calls, imported []string
			for _, r := range inputs.FanoutReaders {
				calls = append(calls, "$JS.API.CONSUMER.RESET."+r.Stream+"."+r.Durable, "$JS.API.CONSUMER.MSG.NEXT."+r.Stream+"."+r.Durable)
			}
			for _, i := range mustAccount(t, declared(t, step, inputs), "FANOUT").ServiceImports {
				if strings.HasPrefix(i.Subject, "$JS.API.CONSUMER.") {
					imported = append(imported, i.Subject)
				}
			}
			require.ElementsMatch(t, calls, imported, "%s with %d readers", step, len(inputs.FanoutReaders))
		}
	}
}

func fanoutReader(r Reader) topology.FixedReader {
	reader := topology.FanoutLogReaders()[0]
	reader.Stream, reader.Consumer.Config.Durable = r.Stream, r.Durable
	return reader
}

func TestEachCallOfFanoutsGrantCrosses(t *testing.T) {
	t.Parallel()
	in, err := TopologyInputs(nil)
	require.NoError(t, err)
	want := []string{"$JS.API.INFO", "notifications.envoy.mailbox.fence.>", "notifications.envoy.fanout.>", "notifications.envoy.authority.>", "notifications.envoy.retire.>"}
	for _, call := range natsgrant.Fanout().Publish {
		if call != natsgrant.LoginSubject {
			want = append(want, call)
		}
	}
	for _, step := range declaredSteps {
		l := declared(t, step, in)
		var imported []string
		for _, i := range mustAccount(t, l, "FANOUT").ServiceImports {
			require.Empty(t, i.Alias, i.Subject)
			imported = append(imported, i.Subject)
			for _, stream := range []string{"KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_presence", "KV_envoy_session_records", "KV_envoy_private_projects"} {
				if slices.Contains(strings.Split(i.Subject, "."), stream) {
					require.Equal(t, containmentHolderAt(step, stream), i.From, i.Subject)
				}
			}
		}
		require.ElementsMatch(t, want, imported, step)
	}
}

func TestTheImporterOfFanoutsWritesHasANameWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		writers := map[string]bool{}
		for _, account := range declared(t, step, Inputs{}).Accounts {
			for _, i := range account.ServiceImports {
				if natsgrant.SubjectsOverlap(i.Subject, "$KV.envoy_fanout.>") {
					writers[account.Name] = true
					require.LessOrEqual(t, len(account.Name), topology.ImportingAccountNameMaxBytes, "%s: %s imports %s", step, account.Name, i.Subject)
				}
			}
		}
		require.True(t, writers["FANOUT"], "%s: no write of fan-out's crosses", step)
	}
}

func TestTopologyInputsRefusesAMalformedStreamOrReaderRow(t *testing.T) {
	t.Parallel()
	stream := func(subject string) ([]topology.FixedReader, topology.ContextSourceRows) {
		return nil, topology.ContextSourceRows{Services: fixtureContextRows.Services, Streams: []topology.StreamCrossingRow{{Subject: subject}}}
	}
	reader := func(stream string) func(string) ([]topology.FixedReader, topology.ContextSourceRows) {
		return func(durable string) ([]topology.FixedReader, topology.ContextSourceRows) {
			return []topology.FixedReader{fanoutReader(Reader{Stream: stream, Durable: durable})}, fixtureContextRows
		}
	}
	for _, row := range []struct {
		name         string
		table        func(value string) ([]topology.FixedReader, topology.ContextSourceRows)
		sound, fault string
	}{
		{"stream-no-subject", stream, "envoyctx.deliver.>", ""},
		{"rows-durable-dotted", reader("KV_envoy_fanout"), "fanout-rows-0", "a.b"},
		{"log-durable-dotted", reader("ENVOY_NOTIFICATIONS"), "fanout-log-0", "fanout.log"},
		{"durable-wildcard", reader("KV_envoy_fanout"), "fanout-rows-0", "fanout-*"},
		{"durable-empty", reader("KV_envoy_fanout"), "fanout-rows-0", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			readers, rows := row.table(row.sound)
			_, err := topologyInputs(readers, rows, nil)
			require.NoError(t, err, "the sound twin must convert for the row's refusal to mean anything")
			readers, rows = row.table(row.fault)
			in, err := topologyInputs(readers, rows, nil)
			require.Error(t, err)
			require.Equal(t, Inputs{}, in)
		})
	}
}

// A context-source service row whose subject an earlier row names, with another response or the
// same, and a row whose alias holds a token that is no one subject token, are refused where
// topologyInputs converts the rows, so a fault of topology's own rows never reaches a declaration,
// whose builder refuses an export with two responses and whose input check (checkInputs) refuses
// such an alias. Each row's sound twin, the row under another subject and a well-formed alias,
// converts.
func TestTopologyInputsRefusesARepeatedSubjectOrAMalformedAlias(t *testing.T) {
	t.Parallel()
	info := fixtureContextRows.Services[0]
	const (
		other      = "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-2"
		otherLocal = "$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-2"
	)
	with := func(service topology.ServiceCrossingRow) topology.ContextSourceRows {
		return topology.ContextSourceRows{Services: append(slices.Clone(fixtureContextRows.Services), service), Streams: fixtureContextRows.Streams}
	}
	twin := func(fault topology.ServiceCrossingRow) topology.ServiceCrossingRow {
		fault.Subject, fault.Local = other, otherLocal
		return fault
	}
	for _, row := range []struct {
		name  string
		fault topology.ServiceCrossingRow
	}{
		{"two-responses", topology.ServiceCrossingRow{Subject: info.Subject, Local: info.Local, Response: topology.ResponseStream}},
		{"named-twice", info},
		{"alias-token-space", topology.ServiceCrossingRow{Subject: other, Local: "$JS.envoy ctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-2", Response: info.Response}},
		{"alias-token-empty", topology.ServiceCrossingRow{Subject: other, Local: "$JS..API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-2", Response: info.Response}},
		{"alias-token-wildcard", topology.ServiceCrossingRow{Subject: other, Local: "$JS.*.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-2", Response: info.Response}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := topologyInputs(nil, with(twin(row.fault)), nil)
			require.NoError(t, err, "the sound twin must convert for the row's refusal to mean anything")
			in, err := topologyInputs(nil, with(row.fault), nil)
			require.Error(t, err)
			require.Equal(t, Inputs{}, in)
		})
	}
}

func TestDeclaredRefusesAMalformedStreamOrReaderItIsHanded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fault func(in *Inputs)
	}{
		{"stream-no-subject", func(in *Inputs) { in.ContextSourceStreams = append(in.ContextSourceStreams, ContextStream{}) }},
		{"reader-other-stream", func(in *Inputs) {
			in.FanoutReaders = append(in.FanoutReaders, Reader{Stream: "KV_envoy_interests", Durable: "fanout-interests-0"})
		}},
		{"reader-presence", func(in *Inputs) {
			in.FanoutReaders = append(in.FanoutReaders, Reader{Stream: "KV_envoy_presence", Durable: "fanout-presence-0"})
		}},
		{"reader-durable-dotted", func(in *Inputs) {
			in.FanoutReaders = append(in.FanoutReaders, Reader{Stream: "KV_envoy_fanout", Durable: "a.b"})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, step := range declaredSteps {
				t.Run(string(step), func(t *testing.T) {
					t.Parallel()
					in, err := topologyInputs(nil, fixtureContextRows, []string{"m1"})
					require.NoError(t, err)
					in.FanoutReaders = slices.Clone(fixtureReaders)
					declared(t, step, in)
					row.fault(&in)
					_, err = Declared(step, in)
					require.Error(t, err)
				})
			}
		})
	}
}

// Declared refuses, at each step, a context-source service row whose alias holds a token past its
// alias token that natsgrant.SessionToken refuses, a space or an empty token, when a caller hands
// it to Declared directly rather than through topologyInputs: the verifier's jsapi-alias rule
// judges the alias token alone. Each row's sound twin, the same row under the alias the fixture's
// info row takes for its own epoch, is declared.
func TestDeclaredRefusesAMalformedAliasItIsHanded(t *testing.T) {
	t.Parallel()
	const (
		subject = "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-2"
		sound   = "$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-2"
	)
	base, err := topologyInputs(nil, fixtureContextRows, []string{"m1"})
	require.NoError(t, err)
	with := func(alias string) Inputs {
		in := base
		in.ContextSourceServices = append(slices.Clone(base.ContextSourceServices), ContextService{Subject: subject, Local: alias, Response: Response{Type: topology.ResponseSingleton}})
		return in
	}
	for _, row := range []struct{ name, alias string }{
		{"alias-late-token-space", "$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx epoch-2"},
		{"alias-late-token-empty", "$JS.envoyctx.API.CONSUMER.INFO..ctx-epoch-2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, step := range declaredSteps {
				t.Run(string(step), func(t *testing.T) {
					t.Parallel()
					declared(t, step, with(sound))
					_, err := Declared(step, with(row.alias))
					require.Error(t, err)
				})
			}
		})
	}
}

// The first hold moves every store from the global account into JETSTREAM. The containment cut
// moves from JETSTREAM exactly the stores whose account it changes, each into that account, and
// none from the global account.
func TestEachStepDeclaresItsMoves(t *testing.T) {
	t.Parallel()
	var first, contained []Move
	for stream, account := range containmentHolders {
		first = append(first, Move{Store: stream, From: SourceGlobal, To: "JETSTREAM"})
		if account != "JETSTREAM" {
			contained = append(contained, Move{Store: stream, From: "JETSTREAM", To: account})
		}
	}
	first = append(first, Move{Store: handledWebhookStream, From: SourceGlobal, To: "JETSTREAM"})
	require.ElementsMatch(t, first, declared(t, StepFirstHold, Inputs{}).Moves)
	layout := declared(t, StepContainment, Inputs{})
	var existing []Move
	handledMoves := 0
	for _, m := range layout.Moves {
		require.NotEqual(t, SourceGlobal, m.From)
		if m.Store == handledWebhookStream {
			handledMoves++
			require.Equal(t, "JETSTREAM", m.From)
			require.Equal(t, holderOf(layout, handledWebhookStream), m.To)
		} else {
			existing = append(existing, m)
		}
	}
	require.Equal(t, 1, handledMoves, "the handled bucket moves once at containment")
	require.ElementsMatch(t, contained, existing)
}

// The stores a step moves out of the global account are every store at the first hold, each once
// and named by its stream, and none at the containment cut, whose moves all leave JETSTREAM; with no
// layout there are none.
func TestGlobalSourceStoresAreTheMovesOutOfG(t *testing.T) {
	t.Parallel()
	var every []string
	for stream := range containmentHolders {
		every = append(every, stream)
	}
	require.ElementsMatch(t, append(every, handledWebhookStream), declared(t, StepFirstHold, Inputs{}).GlobalSourceStores())
	require.Empty(t, declared(t, StepContainment, Inputs{}).GlobalSourceStores())
	require.Empty(t, Layout{}.GlobalSourceStores())
	mixed := Layout{Moves: []Move{
		{Store: "ENVOY_MAILBOXES", From: SourceGlobal, To: JetStreamAccount},
		{Store: "KV_envoy_interests", From: JetStreamAccount, To: LegacyAccount},
		{Store: "KV_envoy_roles", From: SourceGlobal, To: JetStreamAccount},
	}}
	require.Equal(t, []string{"ENVOY_MAILBOXES", "KV_envoy_roles"}, mixed.GlobalSourceStores(), "the stores of the moves out of the global account, in the moves' order")
}

// A move is refused, naming what is wrong with it, when its store is none the step declares, its
// destination no account of the step, its source its destination, or its destination the global
// account, which is only ever a source.
func TestAMoveRefusesInvalidEndpoints(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		mutate func(*Move)
		named  string
	}{
		{"unknown-store", func(m *Move) { m.Store = "ENVOY_NO_SUCH_STORE" }, "ENVOY_NO_SUCH_STORE"},
		{"unknown-destination", func(m *Move) { m.To = "NO_SUCH_ACCOUNT" }, "NO_SUCH_ACCOUNT"},
		{"equal-endpoints", func(m *Move) { m.From = m.To }, "LEGACY"},
		{"global-destination", func(m *Move) { m.To = SourceGlobal }, SourceGlobal},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := declared(t, StepContainment, Inputs{})
			require.NoError(t, validate(l))
			i := slices.IndexFunc(l.Moves, func(m Move) bool { return m.Store == "KV_envoy_interests" })
			require.GreaterOrEqual(t, i, 0)
			row.mutate(&l.Moves[i])
			require.ErrorContains(t, validate(l), row.named)
		})
	}
}

// Each store account of the containment cut exports to CLIENTS the listener's per-account reply
// prefix of its word, _INBOX_envoy.listener.<id>.<account word>, and CLIENTS imports each from its
// account; JETSTREAM's delivery exports narrow from the reply roots to <prefix>.notifications, and
// each store account envoy-dispatch's watches read exports _INBOX.<account word>.> beside them. At
// each step the account that holds ENVOY_CI_COPIES exports its create and delete advisories to
// CLIENTS, which the webhook listener host watches, the account that holds the leases exports the one
// inbox prefix of their watch to ROLE, and the account that holds ENVOY_MAILBOXES exports the live
// names of the copies it stores to CLIENTS.
func TestEachStoreAccountExportsItsListenerRepliesToCLIENTS(t *testing.T) {
	t.Parallel()
	first := declared(t, StepFirstHold, Inputs{})
	require.ElementsMatch(t, append([]streamRow{
		{"JETSTREAM", "export", "_INBOX.>", "CLIENTS"},
		{"JETSTREAM", "export", "_INBOX_envoy.>", "CLIENTS"},
		{"CLIENTS", "import", "_INBOX.>", "JETSTREAM"},
		{"CLIENTS", "import", "_INBOX_envoy.>", "JETSTREAM"},
		{"JETSTREAM", "export", "envoy.live.session.>", "CLIENTS"},
		{"CLIENTS", "import", "envoy.live.session.>", "JETSTREAM"},
	}, append(ciCopyAdvisoryRows("JETSTREAM"), leaseWatchRows("JETSTREAM")...)...), streamRows(first))

	want := []streamRow{
		{"JETSTREAM", "export", "_INBOX.notifications.>", "CLIENTS"},
		{"JETSTREAM", "export", "_INBOX_envoy.notifications.>", "CLIENTS"},
		{"CLIENTS", "import", "_INBOX.notifications.>", "JETSTREAM"},
		{"CLIENTS", "import", "_INBOX_envoy.notifications.>", "JETSTREAM"},
		{"MAILBOXES", "export", "envoy.live.session.>", "CLIENTS"},
		{"CLIENTS", "import", "envoy.live.session.>", "MAILBOXES"},
	}
	for account, word := range containmentWords {
		require.Equal(t, word, AccountWord(account))
		pattern := "_INBOX_envoy.listener.*." + word + ".>"
		require.Equal(t, pattern, natsgrant.ListenerAccountReplyPattern(word))
		want = append(want, streamRow{account, "export", pattern, "CLIENTS"}, streamRow{"CLIENTS", "import", pattern, account})
	}
	for account, word := range defaultInboxWords {
		subject := "_INBOX." + word + ".>"
		want = append(want, streamRow{account, "export", subject, "CLIENTS"}, streamRow{"CLIENTS", "import", subject, account})
	}
	want = slices.Concat(want, ciCopyAdvisoryRows("STORE"), leaseWatchRows("ROLELEASES"))
	require.ElementsMatch(t, want, streamRows(declared(t, StepContainment, Inputs{})))
}

func leaseWatchRows(holder string) []streamRow {
	const inbox = "_INBOX_envoy.role-storage.service.roleleases.>"
	return []streamRow{{holder, "export", inbox, "ROLE"}, {"ROLE", "import", inbox, holder}}
}

func ciCopyAdvisoryRows(holder string) []streamRow {
	var rows []streamRow
	for _, subject := range []string{"$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES", "$JS.EVENT.ADVISORY.STREAM.DELETED.ENVOY_CI_COPIES"} {
		rows = append(rows, streamRow{holder, "export", subject, "CLIENTS"}, streamRow{"CLIENTS", "import", subject, holder})
	}
	return rows
}

var defaultInboxWords = map[string]string{"CISTATE": "cistate", "REDELIVERY": "redelivery"}

// From the containment cut, a push consumer's deliveries to a default-inbox client cross into
// CLIENTS only under _INBOX.<account word>.>: each account of defaultInboxWords, and JETSTREAM
// under its word notifications, exports exactly that to CLIENTS and no other account exports an
// _INBOX. subject; at the first hold JETSTREAM's _INBOX.> alone crosses.
func TestTheDefaultInboxCrossesFromDispatchsWatchedAccountsAlone(t *testing.T) {
	t.Parallel()
	inboxExports := func(l Layout) map[string][]string {
		exports := map[string][]string{}
		for _, a := range l.Accounts {
			for _, e := range a.StreamExports {
				if strings.HasPrefix(e.Subject, "_INBOX.") {
					require.Equal(t, []string{"CLIENTS"}, e.To, "%s's export of %s", a.Name, e.Subject)
					exports[a.Name] = append(exports[a.Name], e.Subject)
				}
			}
		}
		return exports
	}
	require.Equal(t, map[string][]string{"JETSTREAM": {"_INBOX.>"}}, inboxExports(declared(t, StepFirstHold, Inputs{})))
	want := map[string][]string{"JETSTREAM": {"_INBOX.notifications.>"}}
	for account, word := range defaultInboxWords {
		want[account] = []string{"_INBOX." + word + ".>"}
	}
	require.Equal(t, want, inboxExports(declared(t, StepContainment, Inputs{})))
}

// The context source's rows cross at the containment cut from the account that holds the context
// records into Notifications alone: each service under its local subject, the epoch consumer's
// requests under their alias, each source subject as a stream, and the two flow-control forms as
// the one listed disjoint pair, with the flow-control deny as its client deny. No other export of
// any account to another than Notifications overlaps a flow-control form. The first hold, where the
// bucket sits beside the notification stream, crosses none of them.
func TestTheContextSourceRowsCrossIntoNotificationsAlone(t *testing.T) {
	t.Parallel()
	in, err := topologyInputs(nil, fixtureContextRows, nil)
	require.NoError(t, err)
	l := declared(t, StepContainment, in)
	require.Equal(t, in.ContextSourceServices, l.ContextSourceServices)
	require.Equal(t, in.ContextSourceStreams, l.ContextSourceStreams)

	notifications := mustAccount(t, l, "JETSTREAM")
	require.ElementsMatch(t, []ServiceImport{
		{Subject: "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1", From: "STORE", Alias: "$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"},
		{Subject: "$JS.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1", From: "STORE", Alias: "$JS.envoyctx.API.CONSUMER.RESET.KV_envoy_context_records.ctx-epoch-1"},
		{Subject: "$JS.FC.KV_envoy_context_records.>", From: "STORE"},
		{Subject: "$JS.FC.*.*.KV_envoy_context_records.>", From: "STORE"},
	}, notifications.ServiceImports)
	require.Equal(t, "$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1", notifications.ServiceImports[0].LocalSubject())
	require.Equal(t, "$JS.FC.KV_envoy_context_records.>", notifications.ServiceImports[2].LocalSubject())
	require.Contains(t, notifications.StreamImports, StreamImport{Subject: "envoyctx.deliver.>", From: "STORE", Local: SameName()})
	store := mustAccount(t, l, "STORE")
	for _, row := range fixtureContextRows.Services {
		i := slices.IndexFunc(store.ServiceExports, func(e ServiceExport) bool { return e.Subject == row.Subject })
		require.GreaterOrEqual(t, i, 0, "STORE exports no %s", row.Subject)
		require.Equal(t, ServiceExport{Subject: row.Subject, To: []string{"JETSTREAM"}, Response: Response{Type: topology.ResponseSingleton}}, store.ServiceExports[i])
	}
	require.Contains(t, store.StreamExports, StreamExport{Subject: "envoyctx.deliver.>", To: []string{"JETSTREAM"}})
	require.Equal(t, []DisjointPair{{
		Account:    "JETSTREAM",
		First:      "$JS.FC.KV_envoy_context_records.>",
		Second:     "$JS.FC.*.*.KV_envoy_context_records.>",
		FirstForm:  "$JS.FC.KV_envoy_context_records.*.*",
		SecondForm: "$JS.FC._.*.KV_envoy_context_records.*.*",
		ClientDeny: []string{"$JS.FC.KV_envoy_context_records.>", "$JS.FC._.*.KV_envoy_context_records.>"},
	}}, l.Disjoint)
	for _, a := range l.Accounts {
		for _, e := range a.ServiceExports {
			if natsgrant.OverlapsFlowControlForm(e.Subject) {
				require.Equal(t, []string{"JETSTREAM"}, e.To, "%s exports %s", a.Name, e.Subject)
			}
		}
	}

	bare := declared(t, StepContainment, Inputs{})
	require.Empty(t, bare.Disjoint)
	require.Empty(t, mustAccount(t, bare, "JETSTREAM").ServiceImports)

	first := declared(t, StepFirstHold, in)
	require.Empty(t, first.Disjoint)
	require.Empty(t, mustAccount(t, first, "JETSTREAM").ServiceImports)
	require.Empty(t, mustAccount(t, first, "JETSTREAM").StreamImports)
}

// The intake receiver sits in INTAKE at each step, an account with no JetStream, which imports
// exactly the receiver's own calls, each same-name from the account that holds the store it names,
// with $JS.API.INFO from JETSTREAM: its stored publishes on each route's deliveries and on its
// object store's chunks and metadata, never the deliveries' fence, and its JetStream API calls,
// both stores' infos, the two route durables' infos and the body stream's stored-message get and
// purge. No other account imports a subject of its stored publishes, and at the containment cut
// none imports one of its calls; at the first hold CLIENTS' whole-API import still reaches them.
func TestTheIntakeReceiverCrossesExactlyItsCalls(t *testing.T) {
	t.Parallel()
	deliveries, bodies := bus.IntakeDeliveriesStream, "OBJ_"+bus.IntakeBodiesBucket
	publishes := []string{
		bus.IntakeDeliverySubjects + ".github.>",
		bus.IntakeDeliverySubjects + ".slack.>",
		"$O." + bus.IntakeBodiesBucket + ".C.>",
		"$O." + bus.IntakeBodiesBucket + ".M.>",
	}
	calls := []string{
		"$JS.API.STREAM.INFO." + deliveries,
		"$JS.API.CONSUMER.INFO." + deliveries + "." + bus.IntakeGitHubDurable,
		"$JS.API.CONSUMER.INFO." + deliveries + "." + bus.IntakeSlackDurable,
		"$JS.API.STREAM.INFO." + bodies,
		"$JS.API.STREAM.MSG.GET." + bodies,
		"$JS.API.STREAM.PURGE." + bodies,
	}
	storeOf := func(subject string) string {
		if strings.HasPrefix(subject, bus.IntakeDeliverySubjects+".") || slices.Contains(strings.Split(subject, "."), deliveries) {
			return deliveries
		}
		return bodies
	}
	for _, step := range []Step{StepFirstHold, StepContainment} {
		l := declared(t, step, Inputs{})
		require.Equal(t, containmentHolderAt(step, deliveries), holderOf(l, deliveries), "%s holds %s", step, deliveries)
		require.Equal(t, containmentHolderAt(step, bodies), holderOf(l, bodies), "%s holds %s", step, bodies)
		intake := mustAccount(t, l, IntakeAccount)
		require.Nil(t, intake.JetStream, "%s: INTAKE holds JetStream", step)
		require.Equal(t, IntakeAccount, l.Place(Occupant{Kind: natsgrant.KindIntakeReceiver, User: natscred.ServiceUser}), "%s places the intake receiver", step)
		var got []string
		for _, i := range intake.ServiceImports {
			require.Empty(t, i.Alias, "%s: INTAKE imports %s under an alias", step, i.Subject)
			if i.Subject == "$JS.API.INFO" {
				require.Equal(t, JetStreamAccount, i.From, "%s: INTAKE imports $JS.API.INFO from %s", step, i.From)
				continue
			}
			require.Equal(t, holderOf(l, storeOf(i.Subject)), i.From, "%s: INTAKE imports %s from %s, which does not hold its store", step, i.Subject, i.From)
			got = append(got, i.Subject)
		}
		require.ElementsMatch(t, slices.Concat(publishes, calls), got, "%s", step)
		require.Empty(t, intake.StreamImports, "%s: INTAKE imports a stream", step)
		for _, a := range l.Accounts {
			if a.Name == IntakeAccount {
				continue
			}
			for _, i := range a.ServiceImports {
				for _, subject := range slices.Concat(publishes, []string{bus.IntakeDeliveryFenceSubject}) {
					require.False(t, natsgrant.SubjectsOverlap(i.Subject, subject), "%s: %s imports %s, which carries %s", step, a.Name, i.Subject, subject)
				}
				for _, call := range calls {
					reads := strings.HasPrefix(call, "$JS.API.STREAM.INFO.") || strings.HasPrefix(call, "$JS.API.CONSUMER.INFO.")
					reaches := i.From == holderOf(l, storeOf(call)) && natsgrant.SubjectsOverlap(i.Subject, call)
					require.False(t, step == StepContainment && reaches && !(reads && strings.HasPrefix(a.Name, readerAccountPrefix)), "%s: %s imports %s from %s, which carries %s", step, a.Name, i.Subject, i.From, call)
				}
			}
		}
	}
}

// The move tool sits alone in MOVETOOL at each step, an account with no JetStream, which imports
// exactly the tool's own calls, each same-name from the account that holds the store it names, with
// $JS.API.INFO from JETSTREAM. A put of a record of a move crosses into it and into no other
// account, CLIENTS among them. CLIENTS takes the two leader reads of the records: at the first hold
// through its whole-API import, and at the containment cut as two same-name imports from STORE, the
// only imports of its own that reach the bucket's stream. Past the reader accounts' stream info no
// other account's import reaches it. The calls are written here as literals.
func TestTheRecordsOfMovesCrossAsTheMoveToolsCallsAndTheListenersTwoReadsAlone(t *testing.T) {
	t.Parallel()
	const records, puts = "KV_envoy_transfers", "$KV.envoy_transfers.>"
	reads := []string{"$JS.API.STREAM.INFO.KV_envoy_transfers", "$JS.API.STREAM.MSG.GET.KV_envoy_transfers"}
	calls := map[string]string{
		puts:     records,
		reads[0]: records,
		reads[1]: records,
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS":           "ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS":        "ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*":       "ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers": "KV_envoy_session_consumers",
		"$JS.API.STREAM.MSG.GET.KV_envoy_interests":         "KV_envoy_interests",
		"$JS.API.STREAM.MSG.GET.KV_envoy_known_sessions":    "KV_envoy_known_sessions",
	}
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := declared(t, step, Inputs{})
			tool := mustAccount(t, l, "MOVETOOL")
			require.Nil(t, tool.JetStream, "MOVETOOL holds JetStream")
			var placed []Occupant
			for _, p := range l.Placements {
				if p.Account == "MOVETOOL" {
					placed = append(placed, p.Occupant)
				}
			}
			require.Equal(t, []Occupant{{Kind: "session-move", User: natscred.ServiceUser}}, placed, "MOVETOOL's occupants")

			want := []ServiceImport{{Subject: "$JS.API.INFO", From: "JETSTREAM"}}
			for call, stream := range calls {
				holder := containmentHolderAt(step, stream)
				want = append(want, ServiceImport{Subject: call, From: holder})
				exporter := mustAccount(t, l, holder)
				k := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == call })
				require.GreaterOrEqual(t, k, 0, "%s exports no %s", holder, call)
				require.Contains(t, exporter.ServiceExports[k].To, "MOVETOOL", "%s's export of %s", holder, call)
				require.Equal(t, Response{}, exporter.ServiceExports[k].Response, "the response of %s's export of %s", holder, call)
			}
			require.ElementsMatch(t, want, tool.ServiceImports, "MOVETOOL's service imports")
			require.Empty(t, tool.StreamImports, "MOVETOOL's stream imports")

			for _, a := range l.Accounts {
				for _, i := range a.ServiceImports {
					require.False(t, a.Name != "MOVETOOL" && natsgrant.SubjectsOverlap(i.Subject, puts), "%s imports %s, which carries a put of a record", a.Name, i.Subject)
				}
				services, streams := importsReaching(t, l, a.Name, records, puts)
				require.Empty(t, streams, "%s's stream imports that reach %s", a.Name, records)
				switch {
				case a.Name == "MOVETOOL", strings.HasPrefix(a.Name, readerAccountPrefix):
				case a.Name != "CLIENTS":
					require.Empty(t, services, "%s's service imports that reach %s", a.Name, records)
				case step == StepFirstHold:
					for _, read := range reads {
						k := slices.IndexFunc(services, func(i ServiceImport) bool { return bus.SubjectContains(i.Subject, read) })
						require.GreaterOrEqual(t, k, 0, "no import of CLIENTS carries %s", read)
						require.Equal(t, ServiceImport{Subject: "$JS.API.>", From: "JETSTREAM"}, services[k], "CLIENTS' import that carries %s", read)
					}
				default:
					require.ElementsMatch(t, []ServiceImport{{Subject: reads[0], From: "STORE"}, {Subject: reads[1], From: "STORE"}}, services, "CLIENTS' service imports that reach %s", records)
				}
			}
		})
	}
}

func containmentHolderAt(step Step, stream string) string {
	if step == StepFirstHold {
		return "JETSTREAM"
	}
	return containmentHolders[stream]
}

var writerFamilyRows = []struct {
	family, stream string
	writers        []string
}{
	{"notifications.envoy.brokerwake.*", "ENVOY_NOTIFICATIONS", []string{"BROKER_WAKE"}},
	{"notifications.envoy.mailbox.session.>", "ENVOY_MAILBOXES", []string{"FANOUT"}},
	{"notifications.envoy.mailbox.fence.>", "ENVOY_MAILBOXES", []string{"FANOUT"}},
	{"notifications.envoy.fanout.>", "ENVOY_NOTIFICATIONS", []string{"FANOUT"}},
	{"notifications.envoy.authority.>", "ENVOY_NOTIFICATIONS", []string{"FANOUT"}},
	{"notifications.envoy.retire.>", "ENVOY_NOTIFICATIONS", []string{"FANOUT"}},
	{"notifications.envoy.mailbox.role.*.*.*", "ENVOY_ROLE_MAILBOXES", []string{"ROLE"}},
	{"notifications.envoy.kept.daemon.>", "ENVOY_NOTIFICATIONS", []string{"ROLE"}},
	{"notifications.envoy.kept.expired.>", "ENVOY_NOTIFICATIONS", []string{"CLIENTS", "ROLE"}},
	{"notifications.envoy.notice.>", "ENVOY_NOTIFICATIONS", []string{"CLIENTS"}},
	{"notifications.envoy.notice.*.*", "ENVOY_NOTIFICATIONS", []string{"ROLE"}},
}

// Each protected family whose writer sits in FANOUT or ROLE, and the notice lane, crosses at each
// step from the account that holds its stream into its writers' accounts alone. The expiry notices
// cross into CLIENTS and ROLE both. The notice lane crosses whole into CLIENTS and, where the calls of
// catch-up's storage are given, into its account, and by a crossing of its own, of the two tokens of
// a notice, into ROLE. The holder exports each crossing once, as a same-name service whose one
// response carries the stored publish's acknowledgement, to exactly those accounts; each of them
// imports it from the holder under its own name; and no other import or export of any account carries
// a subject of a family. No other fixture input changes the crossings of the bare declaration.
func TestFanoutAndRoleFamiliesCrossIntoTheirWritersAlone(t *testing.T) {
	t.Parallel()
	fixtures, err := topologyInputs(nil, fixtureContextRows, []string{"m1"})
	require.NoError(t, err)
	fixtures.FanoutReaders = fixtureReaders
	inNoFamily := func(subject string) bool {
		for _, row := range writerFamilyRows {
			if natsgrant.SubjectsOverlap(subject, row.family) {
				return false
			}
		}
		return true
	}
	for _, step := range declaredSteps {
		for name, in := range map[string]Inputs{"bare": {}, "fixtures": fixtures} {
			t.Run(string(step)+"/"+name, func(t *testing.T) {
				t.Parallel()
				l := declared(t, step, in)
				imports, exports := map[string][]ServiceImport{}, map[string][]ServiceExport{}
				for _, row := range writerFamilyRows {
					holder := containmentHolderAt(step, row.stream)
					require.Equal(t, holder, holderOf(l, row.stream), "the account that holds %s", row.stream)
					writers := row.writers
					if slices.ContainsFunc(in.CatchupStorageCalls, func(c CatchupStorageCall) bool { return c.Call == row.family }) {
						writers = append([]string{"CATCHUP_STORE"}, writers...)
					}
					exports[holder] = append(exports[holder], ServiceExport{Subject: row.family, To: writers, Response: Response{}})
					for _, writer := range writers {
						mustAccount(t, l, writer)
						imports[writer] = append(imports[writer], ServiceImport{Subject: row.family, From: holder})
					}
				}
				for _, a := range l.Accounts {
					imported := slices.DeleteFunc(slices.Clone(a.ServiceImports), func(i ServiceImport) bool { return inNoFamily(i.Subject) })
					require.ElementsMatch(t, imports[a.Name], imported, "%s's imports that carry a family", a.Name)
					exported := slices.DeleteFunc(slices.Clone(a.ServiceExports), func(e ServiceExport) bool { return inNoFamily(e.Subject) })
					for i := range exported {
						exported[i].To = slices.Sorted(slices.Values(exported[i].To))
					}
					require.ElementsMatch(t, exports[a.Name], exported, "%s's exports that carry a family", a.Name)
					for _, i := range a.StreamImports {
						require.True(t, inNoFamily(i.Subject) && inNoFamily(i.LocalSubject()), "%s imports the stream %s, which carries a family", a.Name, i.Subject)
					}
					for _, e := range a.StreamExports {
						require.True(t, inNoFamily(e.Subject), "%s exports the stream %s, which carries a family", a.Name, e.Subject)
					}
				}
			})
		}
	}
}

// At each step ROLE imports exactly what the storage identity's grant sends: each request and key
// write from the account that holds the store it names, the notices and wakes from the notification
// stream's, and role mail by the three tokens of a copy, so neither the barrier nor another subject
// crosses. Two entries of the grant reach no store: the push to a session, and the connection's
// request about its own login, which the server answers in every account. Of the other accounts only the
// readers and CLIENTS import a request of the role service's own stores, CLIENTS at the containment cut
// exactly the listeners' reads: both copies of the groups' records, and the info of each other store.
func TestROLEImportsExactlyTheRoleStorageGrant(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.ReplyRoot+".role-storage.service."+AccountWord(RoleLeasesAccount), natsgrant.RoleStorageInbox)
	want := map[string]string{
		"$JS.API.INFO": "ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.PURGE.ENVOY_ROLE_MAILBOXES":      "ENVOY_ROLE_MAILBOXES",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES":       "ENVOY_ROLE_MAILBOXES",
		"$JS.API.STREAM.MSG.GET.ENVOY_ROLE_MAILBOXES":    "ENVOY_ROLE_MAILBOXES",
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS":        "ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.CREATE.KV_envoy_role_leases.>": "KV_envoy_role_leases",
		"$JS.API.CONSUMER.DELETE.KV_envoy_role_leases.>": "KV_envoy_role_leases",
		"$JS.FC.KV_envoy_role_leases.>":                  "KV_envoy_role_leases",
		"$KV.envoy_role_leases.>":                        "KV_envoy_role_leases",
		"$KV.envoy_role_succession.>":                    "KV_envoy_role_succession",
		"$KV.envoy_role_groups.group.*":                  "KV_envoy_role_groups",
		"$KV.envoy_role_groups_copy.group.*":             "KV_envoy_role_groups_copy",
		"$KV.envoy_role_outcomes.>":                      "KV_envoy_role_outcomes",
		"notifications.envoy.mailbox.role.*.*.*":         "ENVOY_ROLE_MAILBOXES",
		"notifications.envoy.kept.expired.>":             "ENVOY_NOTIFICATIONS",
		"notifications.envoy.kept.daemon.>":              "ENVOY_NOTIFICATIONS",
		"notifications.envoy.notice.*.*":                 "ENVOY_NOTIFICATIONS",
		"notifications.legion.wake":                      "ENVOY_NOTIFICATIONS",
		"notifications.legion.*.wake":                    "ENVOY_NOTIFICATIONS",
		"private.*.notifications.legion.wake":            "ENVOY_NOTIFICATIONS",
	}
	for _, stream := range []string{"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_groups", "KV_envoy_role_groups_copy"} {
		want["$JS.API.STREAM.PURGE."+stream] = stream
	}
	for _, stream := range []string{
		"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_groups", "KV_envoy_role_groups_copy", "KV_envoy_role_outcomes",
		"KV_envoy_presence", "KV_envoy_private_projects",
	} {
		want["$JS.API.STREAM.INFO."+stream] = stream
		want["$JS.API.STREAM.MSG.GET."+stream] = stream
	}
	listenerReads := []string{
		"$JS.API.STREAM.INFO.KV_envoy_role_groups", "$JS.API.STREAM.MSG.GET.KV_envoy_role_groups",
		"$JS.API.STREAM.INFO.KV_envoy_role_groups_copy", "$JS.API.STREAM.MSG.GET.KV_envoy_role_groups_copy",
		"$JS.API.STREAM.INFO.KV_envoy_role_leases", "$JS.API.STREAM.INFO.KV_envoy_role_succession", "$JS.API.STREAM.INFO.KV_envoy_role_outcomes",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_0", "$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_1",
		"$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_2", "$JS.API.STREAM.INFO.ENVOY_ROLE_MAILBOXES_3",
	}
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := declared(t, step, Inputs{})
			var imports []ServiceImport
			for subject, stream := range want {
				imports = append(imports, ServiceImport{Subject: subject, From: containmentHolderAt(step, stream)})
			}
			role := mustAccount(t, l, "ROLE")
			require.ElementsMatch(t, imports, role.ServiceImports)
			require.Equal(t, []StreamImport{{Subject: "_INBOX_envoy.role-storage.service.roleleases.>", From: containmentHolderAt(step, "KV_envoy_role_leases")}}, role.StreamImports)
			for _, entry := range natsgrant.RoleStorage().Publish {
				crosses := slices.ContainsFunc(role.ServiceImports, func(i ServiceImport) bool { return natsgrant.SubjectsOverlap(entry, i.Subject) })
				require.Equal(t, entry != "envoy.live.session.*.*" && entry != "$SYS.REQ.USER.INFO", crosses, "%s crosses", entry)
			}
			for _, a := range l.Accounts {
				if a.Name == "ROLE" || strings.HasPrefix(a.Name, readerAccountPrefix) || (a.Name == "CLIENTS" && step == StepFirstHold) {
					continue
				}
				var reads []string
				for _, i := range a.ServiceImports {
					if a.Name == "CLIENTS" && slices.Contains(listenerReads, i.Subject) {
						reads = append(reads, i.Subject)
						continue
					}
					for _, own := range []string{
						"$JS.API.*.*.ENVOY_ROLE_MAILBOXES", "$JS.API.*.*.ENVOY_ROLE_MAILBOXES.>", "$JS.API.STREAM.MSG.*.ENVOY_ROLE_MAILBOXES",
						"$JS.API.*.*.KV_envoy_role_outcomes", "$JS.API.*.*.KV_envoy_role_outcomes.>", "$JS.API.STREAM.MSG.*.KV_envoy_role_outcomes",
						"$JS.API.*.*.KV_envoy_role_groups", "$JS.API.*.*.KV_envoy_role_groups.>", "$JS.API.STREAM.MSG.*.KV_envoy_role_groups",
						"$JS.API.*.*.KV_envoy_role_groups_copy", "$JS.API.*.*.KV_envoy_role_groups_copy.>", "$JS.API.STREAM.MSG.*.KV_envoy_role_groups_copy",
						"$JS.FC.KV_envoy_role_groups_copy.>", "$KV.envoy_role_groups_copy.>",
						"$JS.FC.ENVOY_ROLE_MAILBOXES.>", "$JS.FC.KV_envoy_role_outcomes.>", "$JS.FC.KV_envoy_role_groups.>", "$KV.envoy_role_outcomes.>", "$KV.envoy_role_groups.>", "$KV.envoy_role_leases.>", "$KV.envoy_role_succession.>",
					} {
						require.False(t, natsgrant.SubjectsOverlap(i.Subject, own), "%s imports %s, which reaches %s", a.Name, i.Subject, own)
					}
				}
				if a.Name == "CLIENTS" {
					require.ElementsMatch(t, listenerReads, reads)
				}
			}
		})
	}
}

// withoutRoute are the rights of grant, on the role service and on stores, that lead nowhere from account: a
// request or a key write needs a service import from the account that holds the store it names, for one of the
// four streams of role mail, which no step holds, from that of the one stream before them. A call to the role
// service and its answer need that service in the same account, with no import that takes the call away.
func withoutRoute(l Layout, account string, grant natsgrant.Permissions) []string {
	importer, _ := l.Account(account)
	service := natsgrant.RoleService()
	beside := l.Place(Occupant{Kind: natsgrant.KindRoleService, User: natscred.RoleServiceUser}) == account
	carriedTo := func(right string) []string {
		var holders []string
		for _, i := range importer.ServiceImports {
			if bus.SubjectContains(i.LocalSubject(), right) {
				holders = append(holders, i.From)
			}
		}
		return holders
	}
	takes := func(entries []string, right string) bool {
		return slices.ContainsFunc(entries, func(entry string) bool {
			subject, _, _ := strings.Cut(entry, " ")
			return bus.SubjectContains(subject, right)
		})
	}
	var lost []string
	for _, right := range grant.Publish {
		tokens := strings.Split(right, ".")
		if tokens[0] == "$KV" {
			tokens[1] = "KV_" + tokens[1]
		}
		routed := beside && len(carriedTo(right)) == 0 && takes(service.Subscribe, right)
		for _, stream := range tokens {
			if strings.HasPrefix(stream, "ENVOY_ROLE_MAILBOXES_") {
				stream = "ENVOY_ROLE_MAILBOXES"
			}
			if containmentHolders[stream] != "" {
				routed = slices.Equal(carriedTo(right), []string{containmentHolderAt(l.Step, stream)})
			}
		}
		if !routed {
			lost = append(lost, right)
		}
	}
	for _, right := range grant.Subscribe {
		if !beside || !takes(service.Publish, right) {
			lost = append(lost, right)
		}
	}
	return lost
}

// Every kind of listener whose entry gives it natsgrant.RoleListener reaches, at each step, all that this
// grant lets it ask: both copies of the records that say who serves a role, the info of each other store of
// the role service, and the service itself. A right without a route gets no answer, and a listener that
// cannot read who serves a role answers each call for one with "try again". Each such right on a store is also
// among the reviewed operations of its kind, which the live tests drive.
func TestEachRightOfAListenerOnTheRoleServiceHasARouteAtEveryStep(t *testing.T) {
	t.Parallel()
	const machine, groups = "example.machine", "$JS.API.STREAM.MSG.GET.KV_envoy_role_groups"
	for _, step := range declaredSteps {
		for kind, projects := range map[string][]string{
			natsgrant.KindListener: nil, natsgrant.KindWebhookListener: nil, natsgrant.KindDispatchListener: nil, natsgrant.KindEdgeListener: {"P1", "P2"},
		} {
			t.Run(string(step)+"/"+kind, func(t *testing.T) {
				t.Parallel()
				scope, err := natsgrant.RoleListenerScope(machine, projects == nil, projects)
				require.NoError(t, err)
				rights, err := natsgrant.RoleListener(machine, scope)
				require.NoError(t, err)
				entry, err := natsgrant.ListenerEntry(kind, machine, StoreAccountWords(), projects == nil, projects)
				require.NoError(t, err)
				require.Subset(t, entry.Publish, rights.Publish, "the entry of kind %s", kind)
				require.Subset(t, entry.Subscribe, rights.Subscribe, "the entry of kind %s", kind)
				require.Contains(t, rights.Publish, groups)
				if running := "$KV.envoy_presence._listeners"; kind != natsgrant.KindDispatchListener {
					require.Contains(t, entry.Publish, running, "the entry of kind %s", kind)
					rights.Publish = append(rights.Publish, running)
				}

				l := declared(t, step, Inputs{EdgeMachines: []string{machine}})
				account := l.Place(Occupant{Kind: kind, User: natscred.ServiceUser})
				require.Empty(t, withoutRoute(l, account, rights), "the rights of kind %s in %s that have no route", kind, account)
				for _, right := range rights.Publish {
					named := func(o reviewed.SupportedOperation) bool { return o.Kind == kind && o.Subject == right }
					require.True(t, calledStream(right) == "" || slices.ContainsFunc(reviewed.SupportedOperations(), named), "the reviewed operations of kind %s lack %s", kind, right)
				}

				for i := range l.Accounts {
					l.Accounts[i].ServiceImports = slices.DeleteFunc(l.Accounts[i].ServiceImports, func(imported ServiceImport) bool {
						return l.Accounts[i].Name == account && bus.SubjectContains(imported.Subject, groups)
					})
				}
				require.Contains(t, withoutRoute(l, account, rights), groups, "a read whose import is gone")
				require.Contains(t, withoutRoute(l, RoleAccount, rights), rights.Publish[0], "a call from an account without the role service")
			})
		}
	}
}

const fixtureCatchupRequests = "layout.catchup.requests.>"

func fixtureCatchupInputs(t *testing.T) Inputs {
	t.Helper()
	in, err := TopologyInputs(nil)
	require.NoError(t, err)
	in.CatchupStreamSubjects["ENVOY_MAILBOXES"] = []string{fixtureCatchupRequests}
	in.CatchupStreamSubjects["ENVOY_NOTIFICATIONS"] = append(in.CatchupStreamSubjects["ENVOY_NOTIFICATIONS"], "notifications.envoy.catchup.visibility")
	return in
}

func TestTopologyInputsDerivesCatchupStorageCallsFromTheProductionGrant(t *testing.T) {
	t.Parallel()
	in, err := TopologyInputs(nil)
	require.NoError(t, err)
	single := topology.ResponseSingleton
	want := []CatchupStorageCall{
		{Call: "$KV.envoy_presence.>", Target: "KV_envoy_presence", Response: single},
		{Call: "$JS.API.DIRECT.GET.KV_envoy_presence.$KV.envoy_presence._read_service", Target: "KV_envoy_presence", Response: single},
		{Call: "$KV.envoy_session_records.>", Target: "KV_envoy_session_records", Response: single},
		{Call: "notifications.envoy.list.*", Target: "ENVOY_NOTIFICATIONS", Response: single},
		{Call: "notifications.envoy.deadletter.*.*", Target: "ENVOY_NOTIFICATIONS", Response: single},
		{Call: "notifications.envoy.notice.>", Target: "ENVOY_NOTIFICATIONS", Response: single},
		{Call: "$JS.API.CONSUMER.INFO.ENVOY_MAILBOXES.catchup-old-mail", Target: "ENVOY_MAILBOXES", Response: single},
		{Call: "$JS.API.CONSUMER.RESET.ENVOY_MAILBOXES.catchup-old-mail", Target: "ENVOY_MAILBOXES", Response: single},
		{Call: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_MAILBOXES.catchup-old-mail", Target: "ENVOY_MAILBOXES", Response: topology.ResponseStream},
		{Call: "$JS.API.CONSUMER.LEADER.STEPDOWN.ENVOY_MAILBOXES.catchup-old-mail", Target: "ENVOY_MAILBOXES", Response: single},
	}
	for _, stream := range []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "KV_envoy_session_records", "KV_envoy_fanout", "KV_envoy_private_projects", "KV_envoy_transfers", "KV_envoy_presence"} {
		want = append(want,
			CatchupStorageCall{Call: "$JS.API.STREAM.INFO." + stream, Target: stream, Response: single},
			CatchupStorageCall{Call: "$JS.API.STREAM.MSG.GET." + stream, Target: stream, Response: single},
		)
	}
	require.ElementsMatch(t, want, in.CatchupStorageCalls)
	publishes := make([]string, 0, len(want))
	for _, call := range in.CatchupStorageCalls {
		publishes = append(publishes, call.Call)
	}
	require.ElementsMatch(t, natsgrant.CatchupStore().Publish, publishes)
	require.Equal(t, map[string][]string{
		"ENVOY_NOTIFICATIONS": {"notifications.envoy.list.*", "notifications.envoy.deadletter.*.*"},
	}, in.CatchupStreamSubjects)
}

func TestEachCatchupStorageCallTakesItsResponseFromTheCall(t *testing.T) {
	t.Parallel()
	single, stream := topology.ResponseSingleton, topology.ResponseStream
	for _, row := range []struct {
		name     string
		call     CatchupStorageCall
		exported Response
		beside   []string
	}{
		{"put", CatchupStorageCall{Call: "$KV.envoy_session_records.k1", Target: "KV_envoy_session_records", Response: single}, Response{}, nil},
		{"stream-info", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.KV_envoy_session_records", Target: "KV_envoy_session_records", Response: single}, Response{}, []string{"FANOUT"}},
		{"leader-get", CatchupStorageCall{Call: "$JS.API.STREAM.MSG.GET.KV_envoy_session_records", Target: "KV_envoy_session_records", Response: single}, Response{}, []string{"FANOUT"}},
		{"direct-get-of-a-key", CatchupStorageCall{Call: "$JS.API.DIRECT.GET.KV_envoy_session_records.$KV.envoy_session_records.k1", Target: "KV_envoy_session_records", Response: single}, Response{}, nil},
		{"pull", CatchupStorageCall{Call: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_MAILBOXES.fixture-reader", Target: "ENVOY_MAILBOXES", Response: stream}, Response{Type: stream}, nil},
		{"consumer-info", CatchupStorageCall{Call: "$JS.API.CONSUMER.INFO.ENVOY_MAILBOXES.fixture-reader", Target: "ENVOY_MAILBOXES", Response: single}, Response{}, nil},
		{"consumer-reset", CatchupStorageCall{Call: "$JS.API.CONSUMER.RESET.ENVOY_MAILBOXES.fixture-reader", Target: "ENVOY_MAILBOXES", Response: single}, Response{}, nil},
		{"consumer-step-down", CatchupStorageCall{Call: "$JS.API.CONSUMER.LEADER.STEPDOWN.ENVOY_MAILBOXES.fixture-reader", Target: "ENVOY_MAILBOXES", Response: single}, Response{}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in, err := catchupStorageInputs([]string{row.call.Call})
			require.NoError(t, err)
			require.Equal(t, []CatchupStorageCall{row.call}, in.CatchupStorageCalls)
			for _, step := range declaredSteps {
				exporter := mustAccount(t, declared(t, step, in), containmentHolderAt(step, row.call.Target))
				require.Contains(t, exporter.ServiceExports, ServiceExport{Subject: row.call.Call, To: append(slices.Clone(row.beside), "CATCHUP_STORE"), Response: row.exported}, "%s's exports at %s", exporter.Name, step)
			}
		})
	}

	for _, row := range []struct{ name, call string }{
		{"unknown-purge", "$JS.API.STREAM.PURGE.KV_envoy_session_records"},
		{"unknown-consumer-create", "$JS.API.CONSUMER.CREATE.ENVOY_MAILBOXES.fixture-reader"},
		{"unknown-consumer-delete", "$JS.API.CONSUMER.DELETE.ENVOY_MAILBOXES.fixture-reader"},
		{"unknown-batch-get", "$JS.API.DIRECT.GET.KV_envoy_transfers"},
		{"unknown-acknowledgement", "$JS.ACK.ENVOY_MAILBOXES.fixture-reader.>"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := catchupStorageInputs([]string{row.call})
			require.ErrorContains(t, err, row.call)
		})
	}
}

func TestEachCatchupPublishGoesToTheStreamWhoseCaptureHoldsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, publish, target string
		added                 map[string][]string
	}{
		{"a-buckets-key", "$KV.envoy_session_records.k1", "KV_envoy_session_records", map[string][]string{}},
		{"the-control-store", "notifications.envoy.control.catchup.witness", "ENVOY_CONTROL", map[string][]string{}},
		{"a-lane-the-log-declares", "notifications.agent.p1.s1", "ENVOY_NOTIFICATIONS", map[string][]string{}},
		{"a-lane-the-log-can-take", "notifications.envoy.notice.>", "ENVOY_NOTIFICATIONS", map[string][]string{}},
		{"no-capture", "notifications.envoy.catchup.visibility", "ENVOY_NOTIFICATIONS", map[string][]string{"ENVOY_NOTIFICATIONS": {"notifications.envoy.catchup.visibility"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in, err := catchupStorageInputs([]string{row.publish})
			require.NoError(t, err)
			require.Equal(t, []CatchupStorageCall{{Call: row.publish, Target: row.target, Response: topology.ResponseSingleton}}, in.CatchupStorageCalls)
			require.Equal(t, row.added, in.CatchupStreamSubjects)
			for _, step := range declaredSteps {
				store := mustAccount(t, declared(t, step, in), "CATCHUP_STORE")
				require.Contains(t, store.ServiceImports, ServiceImport{Subject: row.publish, From: containmentHolderAt(step, row.target)}, "CATCHUP_STORE's imports at %s", step)
			}
		})
	}

	for _, row := range []struct {
		name, publish string
		named         []string
	}{
		{"overlapping-a-capture", "notifications.envoy.exceptions.>", []string{"ENVOY_NOTIFICATIONS", "notifications.envoy.exceptions.notifications.agent.>"}},
		{"a-mailbox-family", "notifications.envoy.mailbox.session.s1", []string{"ENVOY_MAILBOXES"}},
		{"an-undeclared-bucket", "$KV.unknown.k1", nil},
		{"a-reply", "_INBOX_envoy.session.s1.c1.catchup.r1", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := catchupStorageInputs([]string{row.publish})
			require.ErrorContains(t, err, row.publish)
			for _, named := range row.named {
				require.ErrorContains(t, err, named)
			}
		})
	}
}

func TestOnlyTheMailboxHolderExportsSessionLiveFrames(t *testing.T) {
	t.Parallel()
	const live = "envoy.live.session.>"
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			in, err := TopologyInputs(nil)
			require.NoError(t, err)
			l := declared(t, step, in)
			holder := containmentHolderAt(step, "ENVOY_MAILBOXES")
			var exports []string
			var imports []string
			for _, a := range l.Accounts {
				for _, e := range a.StreamExports {
					if natsgrant.SubjectsOverlap(e.Subject, live) {
						require.Equal(t, StreamExport{Subject: live, To: []string{"CLIENTS"}}, e)
						exports = append(exports, a.Name)
					}
				}
				for _, i := range a.StreamImports {
					if natsgrant.SubjectsOverlap(i.Subject, live) || natsgrant.SubjectsOverlap(i.LocalSubject(), live) {
						require.Equal(t, StreamImport{Subject: live, From: holder, Local: SameName()}, i)
						imports = append(imports, a.Name)
					}
				}
			}
			require.Equal(t, []string{holder}, exports)
			require.Equal(t, []string{"CLIENTS"}, imports)
		})
	}
}

func TestTheCatchupStorageCallsCrossIntoTheCatchupStoreAccountAlone(t *testing.T) {
	t.Parallel()
	in, err := TopologyInputs(nil)
	require.NoError(t, err)
	in.CatchupStorageCalls = append(in.CatchupStorageCalls, CatchupStorageCall{Call: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_MAILBOXES.fixture-reader", Target: "ENVOY_MAILBOXES", Response: topology.ResponseStream})
	info := ServiceImport{Subject: "$JS.API.INFO", From: "JETSTREAM"}
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			bare, l := declared(t, step, Inputs{FanoutReaders: in.FanoutReaders}), declared(t, step, in)
			for _, stream := range []string{"KV_envoy_session_records"} {
				require.Equal(t, containmentHolderAt(step, stream), holderOf(l, stream), "%s holds %s", step, stream)
			}
			store := mustAccount(t, l, "CATCHUP_STORE")
			require.Nil(t, store.JetStream, "CATCHUP_STORE holds JetStream")
			for _, p := range l.Placements {
				if p.Account == "CATCHUP_STORE" {
					require.Equal(t, Occupant{Kind: natsgrant.KindCatchupStore, User: natscred.CatchupStoreUser}, p.Occupant, "CATCHUP_STORE holds another occupant")
				}
			}
			require.Equal(t, "CATCHUP_STORE", l.Place(Occupant{Kind: natsgrant.KindCatchupStore, User: natscred.CatchupStoreUser}))

			want := []ServiceImport{info}
			for _, c := range in.CatchupStorageCalls {
				stream := c.Target
				holder := holderOf(l, stream)
				want = append(want, ServiceImport{Subject: c.Call, From: holder})
				exporter := mustAccount(t, l, holder)
				k := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == c.Call })
				require.GreaterOrEqual(t, k, 0, "%s exports no %s", holder, c.Call)
				require.Contains(t, exporter.ServiceExports[k].To, "CATCHUP_STORE", "%s's export of %s", holder, c.Call)
				require.Equal(t, c.Response == topology.ResponseStream, exporter.ServiceExports[k].Response.Type == topology.ResponseStream, "the response of %s's export of %s", holder, c.Call)
			}
			require.ElementsMatch(t, want, store.ServiceImports)
			require.Empty(t, store.StreamImports)
			require.Equal(t, []ServiceImport{info}, mustAccount(t, bare, "CATCHUP_STORE").ServiceImports, "CATCHUP_STORE's imports with no calls")

			shared := map[string][]string{
				"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS": {"MOVETOOL", "ROLE", "FANOUT"},
				"$JS.API.STREAM.INFO.KV_envoy_transfers":  {"MOVETOOL"},
			}
			if step == StepContainment {
				for _, stream := range []string{"ENVOY_NOTIFICATIONS", "KV_envoy_transfers"} {
					call := "$JS.API.STREAM.INFO." + stream
					shared[call] = append(shared[call], "CLIENTS")
				}
			}
			for subject, others := range shared {
				exporter := mustAccount(t, l, holderOf(l, strings.TrimPrefix(subject, "$JS.API.STREAM.INFO.")))
				k := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == subject })
				require.GreaterOrEqual(t, k, 0, "%s exports no %s", exporter.Name, subject)
				require.ElementsMatch(t, append(slices.Clone(others), "CATCHUP_STORE"), exporter.ServiceExports[k].To, "%s's export of %s", exporter.Name, subject)
				require.Equal(t, Response{}, exporter.ServiceExports[k].Response, "the response %q and CATCHUP_STORE share on %s", others, subject)
			}

			require.Len(t, l.Accounts, len(bare.Accounts))
			for k, a := range l.Accounts {
				if a.Name == "CATCHUP_STORE" {
					continue
				}
				require.Equal(t, bare.Accounts[k].Name, a.Name)
				require.Equal(t, bare.Accounts[k].ServiceImports, a.ServiceImports, "%s's service imports", a.Name)
				require.Equal(t, bare.Accounts[k].StreamImports, a.StreamImports, "%s's stream imports", a.Name)
			}
			if step != StepContainment {
				return
			}
			for _, a := range l.Accounts {
				if a.Name == "CATCHUP_STORE" || strings.HasPrefix(a.Name, readerAccountPrefix) {
					continue
				}
				for _, i := range a.ServiceImports {
					if a.Name == "FANOUT" && slices.Contains([]string{"$JS.API.STREAM.INFO.KV_envoy_session_records", "$JS.API.STREAM.MSG.GET.KV_envoy_session_records"}, i.Subject) {
						continue
					}
					named, _ := jsNames(i.Subject)
					for _, own := range []string{"KV_envoy_session_records"} {
						bucket, kv := strings.CutPrefix(own, "KV_")
						reaches := named == own || natsgrant.SubjectsOverlap(i.Subject, "$JS.FC."+own+".>") || (kv && natsgrant.SubjectsOverlap(i.Subject, "$KV."+bucket+".>"))
						require.False(t, reaches, "%s imports %s, which reaches %s", a.Name, i.Subject, own)
					}
				}
			}
		})
	}
}

func TestDeclaredRefusesACatchupStorageRowThatDoesNotNameItsTarget(t *testing.T) {
	t.Parallel()
	single := topology.ResponseSingleton
	for _, row := range []struct {
		name    string
		call    CatchupStorageCall
		streams map[string][]string
		named   []string
	}{
		{"no-catchup-store", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.KV_envoy_role_outcomes", Target: "KV_envoy_role_outcomes", Response: single}, nil, []string{"$JS.API.STREAM.INFO.KV_envoy_role_outcomes", "KV_envoy_role_outcomes"}},
		{"control-direct-get", CatchupStorageCall{Call: "$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.witness", Target: "ENVOY_CONTROL", Response: single}, nil, []string{"$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.witness", "ENVOY_CONTROL"}},
		{"control-stream-level-direct-get", CatchupStorageCall{Call: "$JS.API.DIRECT.GET.ENVOY_CONTROL", Target: "ENVOY_CONTROL", Response: single}, nil, []string{"$JS.API.DIRECT.GET.ENVOY_CONTROL", "ENVOY_CONTROL"}},
		{"a-record-of-moves-put", CatchupStorageCall{Call: "$KV.envoy_transfers.k1", Target: "KV_envoy_transfers", Response: single}, nil, []string{"$KV.envoy_transfers.k1 is no read of KV_envoy_transfers"}},
		{"every-record-of-moves-put", CatchupStorageCall{Call: "$KV.envoy_transfers.>", Target: "KV_envoy_transfers", Response: single}, nil, []string{"$KV.envoy_transfers.> is no read of KV_envoy_transfers"}},
		{"records-of-moves-purge", CatchupStorageCall{Call: "$JS.API.STREAM.PURGE.KV_envoy_transfers", Target: "KV_envoy_transfers", Response: single}, nil, []string{"$JS.API.STREAM.PURGE.KV_envoy_transfers is no read of KV_envoy_transfers"}},
		{"records-of-moves-consumer", CatchupStorageCall{Call: "$JS.API.CONSUMER.CREATE.KV_envoy_transfers.c1", Target: "KV_envoy_transfers", Response: single}, nil, []string{"$JS.API.CONSUMER.CREATE.KV_envoy_transfers.c1 is no read of KV_envoy_transfers"}},
		{"another-stores-info", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.KV_envoy_presence", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"$JS.API.STREAM.INFO.KV_envoy_presence", "ENVOY_MAILBOXES"}},
		{"retired-durable", CatchupStorageCall{Call: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_CATCHUP_REQUESTS.envoy-catchup", Target: "envoy-catchup", Response: topology.ResponseStream}, nil, []string{"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CATCHUP_REQUESTS.envoy-catchup", "envoy-catchup"}},
		{"retired-requests", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.ENVOY_CATCHUP_REQUESTS", Target: "ENVOY_CATCHUP_REQUESTS", Response: single}, nil, []string{"$JS.API.STREAM.INFO.ENVOY_CATCHUP_REQUESTS", "ENVOY_CATCHUP_REQUESTS"}},
		{"retired-budget", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.KV_envoy_sender_budget", Target: "KV_envoy_sender_budget", Response: single}, nil, []string{"$JS.API.STREAM.INFO.KV_envoy_sender_budget", "KV_envoy_sender_budget"}},
		{"wildcard-stream-token", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.*", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"$JS.API.STREAM.INFO.*", "ENVOY_MAILBOXES"}},
		{"wildcard-verb", CatchupStorageCall{Call: "$JS.API.STREAM.*.ENVOY_MAILBOXES", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"$JS.API.STREAM.*.ENVOY_MAILBOXES", "ENVOY_MAILBOXES"}},
		{"account-info", CatchupStorageCall{Call: "$JS.API.INFO", Target: "ENVOY_NOTIFICATIONS", Response: single}, nil, []string{"$JS.API.INFO", "ENVOY_NOTIFICATIONS"}},
		{"another-buckets-put", CatchupStorageCall{Call: "$KV.envoy_presence.k1", Target: "KV_envoy_session_records", Response: single}, nil, []string{"$KV.envoy_presence.k1", "KV_envoy_session_records"}},
		{"a-put-on-a-stream", CatchupStorageCall{Call: "$KV.envoy_transfers.k1", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"$KV.envoy_transfers.k1", "ENVOY_MAILBOXES"}},
		{"census-publish", CatchupStorageCall{Call: "envoy.catchup.census", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"envoy.catchup.census", "ENVOY_MAILBOXES"}},
		{"uncaptured-publish", CatchupStorageCall{Call: "layout.catchup.other.x", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"layout.catchup.other.x", "ENVOY_MAILBOXES"}},
		{"publish-overlapping-its-capture", CatchupStorageCall{Call: "layout.catchup.>", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"layout.catchup.>", "ENVOY_MAILBOXES"}},
		{"publish-overlapping-an-added-capture", CatchupStorageCall{Call: "notifications.envoy.>", Target: "ENVOY_NOTIFICATIONS", Response: single}, nil, []string{"notifications.envoy.>", "ENVOY_NOTIFICATIONS"}},
		{"publish-another-stream-captures", CatchupStorageCall{Call: "notifications.agent.p1.s1", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"notifications.agent.p1.s1", "ENVOY_MAILBOXES"}},
		{"requests-with-no-subjects", CatchupStorageCall{Call: fixtureCatchupRequests, Target: "ENVOY_MAILBOXES", Response: single}, map[string][]string{"ENVOY_MAILBOXES": nil}, []string{fixtureCatchupRequests, "ENVOY_MAILBOXES"}},
		{"publish-with-no-capture-added", CatchupStorageCall{Call: "notifications.envoy.catchup.unplanned", Target: "ENVOY_NOTIFICATIONS", Response: single}, nil, []string{"notifications.envoy.catchup.unplanned", "ENVOY_NOTIFICATIONS"}},
		{"retired-retirements", CatchupStorageCall{Call: "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.catchup-retirements", Target: "catchup-retirements", Response: single}, nil, []string{"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.catchup-retirements", "catchup-retirements"}},
		{"no-response-type", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.ENVOY_MAILBOXES", Target: "ENVOY_MAILBOXES"}, nil, []string{"$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "response"}},
		{"no-call", CatchupStorageCall{Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"names no call", "ENVOY_MAILBOXES"}},
		{"subjects-of-a-bucket", CatchupStorageCall{}, map[string][]string{"KV_envoy_transfers": {"$KV.envoy_transfers.>"}}, []string{"KV_envoy_transfers"}},
		{"subjects-of-a-durable", CatchupStorageCall{}, map[string][]string{"envoy-catchup": {"layout.catchup.durable.>"}}, []string{"envoy-catchup"}},
		{"empty-stream-subject", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {fixtureCatchupRequests, ""}}, []string{"ENVOY_MAILBOXES", "empty subject"}},
		{"census-capture", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"envoy.catchup.census"}}, []string{"ENVOY_MAILBOXES", "envoy.catchup.census"}},
		{"census-wildcard-capture", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {fixtureCatchupRequests, "envoy.catchup.>"}}, []string{"ENVOY_MAILBOXES", "envoy.catchup.>", "envoy.catchup.census"}},
		{"capture-of-another-stream", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"notifications.agent.>"}}, []string{"ENVOY_MAILBOXES", "notifications.agent.>", "ENVOY_NOTIFICATIONS"}},
		{"capture-of-a-lane-another-stream-can-take", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"notifications.envoy.notice.>"}}, []string{"ENVOY_MAILBOXES", "notifications.envoy.notice.>", "ENVOY_NOTIFICATIONS"}},
		{"capture-of-the-brokers-wake-lane", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"notifications.envoy.brokerwake.>"}}, []string{"ENVOY_MAILBOXES", "notifications.envoy.brokerwake.>", "ENVOY_NOTIFICATIONS"}},
		{"capture-of-a-bucket", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {fixtureCatchupRequests, "$KV.envoy_transfers.k1"}}, []string{"ENVOY_MAILBOXES", "$KV.envoy_transfers.k1", "KV_envoy_transfers"}},
		{"capture-of-an-object-store", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"$O.envoy_intake_bodies.C.x"}}, []string{"ENVOY_MAILBOXES", "$O.envoy_intake_bodies.C.x", "OBJ_envoy_intake_bodies"}},
		{"capture-of-another-added", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"notifications.envoy.catchup.*"}}, []string{"notifications.envoy.catchup.*", "ENVOY_NOTIFICATIONS"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := fixtureCatchupInputs(t)
			if row.call != (CatchupStorageCall{}) {
				in.CatchupStorageCalls = append(in.CatchupStorageCalls, row.call)
			}
			for stream, subjects := range row.streams {
				in.CatchupStreamSubjects[stream] = subjects
			}
			for _, step := range declaredSteps {
				_, err := Declared(step, in)
				require.Error(t, err, "%s declares the row", step)
				for _, named := range row.named {
					require.ErrorContains(t, err, named, "%s's refusal", step)
				}
			}
		})
	}

	for _, row := range []CatchupStorageCall{
		{Call: "layout.catchup.requests.r1", Target: "ENVOY_MAILBOXES", Response: single},
		{Call: "notifications.envoy.mailbox.session.s1", Target: "ENVOY_MAILBOXES", Response: single},
		{Call: "notifications.envoy.catchup.unplanned", Target: "ENVOY_NOTIFICATIONS", Response: single},
	} {
		t.Run("no-captures-added/"+row.Target, func(t *testing.T) {
			t.Parallel()
			for _, step := range declaredSteps {
				_, err := Declared(step, Inputs{CatchupStorageCalls: []CatchupStorageCall{row}})
				require.Error(t, err, "%s declares %s with no captures added", step, row.Call)
				require.ErrorContains(t, err, row.Call)
				require.ErrorContains(t, err, row.Target)
			}
		})
	}

	t.Run("control-leader-reads", func(t *testing.T) {
		t.Parallel()
		in := fixtureCatchupInputs(t)
		for _, read := range []string{"$JS.API.STREAM.INFO.ENVOY_CONTROL", "$JS.API.STREAM.MSG.GET.ENVOY_CONTROL"} {
			in.CatchupStorageCalls = append(in.CatchupStorageCalls, CatchupStorageCall{Call: read, Target: "ENVOY_CONTROL", Response: single})
		}
		for _, step := range declaredSteps {
			_, err := Declared(step, in)
			require.NoError(t, err, "%s refuses the control store's leader reads", step)
		}
	})

	t.Run("record-of-moves-reads", func(t *testing.T) {
		t.Parallel()
		in := fixtureCatchupInputs(t)
		for _, read := range []string{"$JS.API.STREAM.MSG.GET.KV_envoy_transfers", "$JS.API.DIRECT.GET.KV_envoy_transfers"} {
			in.CatchupStorageCalls = append(in.CatchupStorageCalls, CatchupStorageCall{Call: read, Target: "KV_envoy_transfers", Response: single})
		}
		for _, step := range declaredSteps {
			_, err := Declared(step, in)
			require.NoError(t, err, "%s refuses a read of the records of moves", step)
		}
	})

	t.Run("consumer-peer-calls", func(t *testing.T) {
		t.Parallel()
		in := fixtureCatchupInputs(t)
		for _, verb := range []string{"REMOVE", "EVACUATE"} {
			in.CatchupStorageCalls = append(in.CatchupStorageCalls, CatchupStorageCall{Call: "$JS.API.CONSUMER.PEER." + verb + ".ENVOY_MAILBOXES.fixture-reader", Target: "ENVOY_MAILBOXES", Response: single})
		}
		for _, step := range declaredSteps {
			_, err := Declared(step, in)
			require.NoError(t, err, "%s refuses a peer call that names its target", step)
		}
	})
}

// The control store sits in JETSTREAM at the first hold, where CLIENTS' whole-API import from
// JETSTREAM carries Dispatch's two reads of it, and in STORE at the containment cut, where CLIENTS
// imports from STORE exactly those two reads, each same-name, the stream's info and its
// stored-message get, whose exports answer once, nats-server's one answer: no flow control,
// acknowledgement, key, publish or other call of the stream crosses into CLIENTS. The reads are
// written here as literals.
func TestTheControlStoreCrossesIntoCLIENTSAsDispatchsTwoReadsAlone(t *testing.T) {
	t.Parallel()
	const control = "ENVOY_CONTROL"
	reads := []string{"$JS.API.STREAM.INFO.ENVOY_CONTROL", "$JS.API.STREAM.MSG.GET.ENVOY_CONTROL"}

	first := declared(t, StepFirstHold, Inputs{})
	require.Equal(t, "JETSTREAM", holderOf(first, control), "the first hold's holder of %s", control)
	clients := mustAccount(t, first, "CLIENTS")
	for _, read := range reads {
		k := slices.IndexFunc(clients.ServiceImports, func(i ServiceImport) bool { return bus.SubjectContains(i.Subject, read) })
		require.GreaterOrEqual(t, k, 0, "no import of CLIENTS carries %s at the first hold", read)
		require.Equal(t, ServiceImport{Subject: "$JS.API.>", From: "JETSTREAM"}, clients.ServiceImports[k], "the first hold's import that carries %s", read)
	}

	contained := declared(t, StepContainment, Inputs{})
	require.Equal(t, "STORE", holderOf(contained, control), "the containment cut's holder of %s", control)
	services, streams := importsReaching(t, contained, "CLIENTS", control, "notifications.envoy.control.>")
	require.ElementsMatch(t, []ServiceImport{{Subject: reads[0], From: "STORE"}, {Subject: reads[1], From: "STORE"}}, services, "CLIENTS' imports of %s's calls", control)
	require.Empty(t, streams, "CLIENTS' stream imports that reach %s", control)
	store := mustAccount(t, contained, "STORE")
	for _, read := range reads {
		k := slices.IndexFunc(store.ServiceExports, func(e ServiceExport) bool { return e.Subject == read })
		require.GreaterOrEqual(t, k, 0, "STORE exports no %s", read)
		require.Contains(t, store.ServiceExports[k].To, "CLIENTS", "STORE's export of %s", read)
		require.Equal(t, Response{}, store.ServiceExports[k].Response, "the response of STORE's export of %s", read)
	}
}

func TestThePresenceBucketCrossesIntoCLIENTSWithNoConsumerCall(t *testing.T) {
	t.Parallel()
	contained := declared(t, StepContainment, Inputs{})
	require.Equal(t, "PRESENCE", holderOf(contained, "KV_envoy_presence"))
	crossed := map[string]Response{}
	for _, e := range mustAccount(t, contained, "PRESENCE").ServiceExports {
		if slices.Contains(e.To, "CLIENTS") {
			crossed[e.Subject] = e.Response
		}
	}
	require.Equal(t, map[string]Response{
		"$JS.FC.KV_envoy_presence.>":               {},
		"$KV.envoy_presence.>":                     {},
		"$JS.API.STREAM.INFO.KV_envoy_presence":    {},
		"$JS.API.STREAM.MSG.GET.KV_envoy_presence": {},
		"$JS.API.DIRECT.GET.KV_envoy_presence":     {Type: topology.ResponseStream},
	}, crossed, "the services PRESENCE exports to CLIENTS; a consumer call among them could change another account's reader")
}

func storeCalls(stream string) []string {
	calls := []string{
		fmt.Sprintf(natsserver.JSApiRequestNextT, stream, "*"), fmt.Sprintf(natsserver.JSApiConsumerResetT, stream, "*"),
		"$JS.ACK." + stream + ".>", "$JS.ACK._.*." + stream + ".>",
		"$JS.FC." + stream + ".>", "$JS.FC._.*." + stream + ".>",
		"$JS.SNAPSHOT.ACK." + stream + ".>", "$JS.SNAPSHOT.RESTORE." + stream + ".>",
	}
	for _, call := range []string{
		natsserver.JSApiStreamInfo, natsserver.JSApiConsumers, natsserver.JSApiConsumerList, natsserver.JSApiConsumerInfo,
		natsserver.JSApiStreamCreate, natsserver.JSApiStreamUpdate, natsserver.JSApiStreamDelete, natsserver.JSApiStreamPurge,
		natsserver.JSApiStreamSnapshot, natsserver.JSApiStreamRestore, natsserver.JSApiStreamRemovePeer, natsserver.JSApiStreamEvacuatePeer,
		natsserver.JSApiStreamCancelMove, natsserver.JSApiStreamLeaderStepDown, natsserver.JSApiConsumerLeaderStepDown,
		natsserver.JSApiConsumerRemovePeer, natsserver.JSApiConsumerEvacuatePeer, natsserver.JSApiMsgDelete, natsserver.JSApiMsgGet,
		natsserver.JSApiConsumerCreateEx, natsserver.JSApiConsumerCreate, natsserver.JSApiDurableCreate, natsserver.JSApiConsumerDelete,
		natsserver.JSApiConsumerPause, natsserver.JSApiConsumerUnpin,
		natsserver.JSDirectMsgGet, natsserver.JSDirectGetLastBySubject,
	} {
		calls = append(calls, strings.Replace(call, "*", stream, 1))
	}
	for _, call := range []string{natsserver.JSApiServerStreamMoveT, natsserver.JSApiServerStreamCancelMoveT} {
		calls = append(calls, fmt.Sprintf(call, "*", stream))
	}
	return calls
}

func importsReaching(t *testing.T, l Layout, account, stream string, own ...string) ([]ServiceImport, []StreamImport) {
	t.Helper()
	forms := append(storeCalls(stream), own...)
	reaches := func(subjects ...string) bool {
		return slices.ContainsFunc(subjects, func(subject string) bool {
			named, _ := jsNames(subject)
			return named == stream || slices.ContainsFunc(forms, func(form string) bool { return natsgrant.SubjectsOverlap(subject, form) })
		})
	}
	var services []ServiceImport
	var streams []StreamImport
	a := mustAccount(t, l, account)
	for _, i := range a.ServiceImports {
		if reaches(i.Subject, i.LocalSubject()) {
			services = append(services, i)
		}
	}
	for _, i := range a.StreamImports {
		if reaches(i.Subject, i.LocalSubject()) {
			streams = append(streams, i)
		}
	}
	return services, streams
}

// An import whose stream token is a wildcard names no stream, so only its overlap with a call of the
// stream finds it (storeCalls: each call that nats-server v2.15.4 registers with a stream token in
// jetstream_api.go's pairs and infopairs, the move of an account's stream and its cancel, the direct
// gets, a consumer's next and reset requests, and the acknowledgement, flow-control and snapshot
// subjects). The subjects here are literals.
func TestImportsReachingFindsAWildcardImport(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{
		"$JS.API.STREAM.LEADER.STEPDOWN.*", "$JS.API.STREAM.PEER.REMOVE.*", "$JS.API.STREAM.PEER.EVACUATE.*",
		"$JS.API.CONSUMER.LEADER.STEPDOWN.*.>", "$JS.API.CONSUMER.PEER.REMOVE.*.*", "$JS.API.CONSUMER.PEER.EVACUATE.*.*",
		"$JS.API.CONSUMER.PEER.REMOVE.ENVOY_CONTROL.c1", "$JS.API.CONSUMER.PEER.EVACUATE.ENVOY_CONTROL.c1",
		"$JS.API.ACCOUNT.STREAM.MOVE.*.*", "$JS.API.ACCOUNT.STREAM.CANCEL_MOVE.*.*",
		"$JS.API.ACCOUNT.STREAM.MOVE.STORE.ENVOY_CONTROL", "$JS.API.ACCOUNT.STREAM.CANCEL_MOVE.STORE.ENVOY_CONTROL",
	} {
		want := []ServiceImport{{Subject: subject, From: "STORE"}}
		services, streams := importsReaching(t, Layout{Accounts: []Account{{Name: "CLIENTS", ServiceImports: want}}}, "CLIENTS", "ENVOY_CONTROL")
		require.Equal(t, want, services, subject)
		require.Empty(t, streams, subject)
	}
}

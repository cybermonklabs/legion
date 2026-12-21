package natslayout

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

// declaredSteps are the steps the declaration carries.
var declaredSteps = []Step{StepFirstHold, StepContainment}

// containmentHolders is the account the containment cut places each store in, as the ten-account
// table of the consumer-create containment writes it, the stores named by the names this module
// defines. Every store sits in JETSTREAM at the first hold.
var containmentHolders = map[string]string{
	"ENVOY_NOTIFICATIONS":         "JETSTREAM",
	"ENVOY_HOLD_BARRIER":          "JETSTREAM",
	"ENVOY_MAILBOXES":             "MAILBOXES",
	"KV_envoy_interests":          "LEGACY",
	"KV_envoy_sessions":           "LEGACY",
	"KV_envoy_known_sessions":     "LEGACY",
	"KV_legion_agents":            "LEGACY",
	"KV_envoy_dpop_proofs":        "LEGACY",
	"KV_envoy_roles":              "ROLECLAIMS",
	"KV_envoy_ci_state":           "CISTATE",
	"KV_envoy_merge_state":        "CISTATE",
	"ENVOY_INTAKE_DELIVERIES":     "STORE",
	"OBJ_envoy_intake_bodies":     "STORE",
	"KV_envoy_role_leases":        "ROLELEASES",
	"KV_envoy_role_succession":    "ROLESUCCESSION",
	"KV_envoy_presence":           "PRESENCE",
	"KV_envoy_webhook_redelivery": "REDELIVERY",
	"KV_envoy_listener":           "STORE",
	"KV_envoy_last_seen":          "STORE",
	"KV_envoy_private_projects":   "STORE",
	"ENVOY_CI_REVISIONS":          "STORE",
	"ENVOY_MEASURE":               "STORE",
	"KV_legion_tasks":             "STORE",
	"ENVOY_CI_EVENTS":             "STORE",
	"KV_envoy_fanout":             "STORE",
	"KV_envoy_fanout_liveness":    "STORE",
	"KV_envoy_session_consumers":  "STORE",
	"KV_envoy_session_positions":  "STORE",
	"KV_envoy_context_records":    "STORE",
}

// containmentWords are the containment cut's store accounts, each with its account word.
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

// fixtureContextRows are context-source crossing rows in the shape the context source's rows take,
// for a fixture epoch consumer: its info and reset under the envoyctx alias, both flow-control forms
// under their own names, and one source subject.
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

// fixtureReaders are fan-out's provisioned readers as fixture rows: two on the presence bucket and
// one on the position bucket.
var fixtureReaders = []Reader{
	{Stream: "KV_envoy_presence", Durable: "fanout-presence-0"},
	{Stream: "KV_envoy_presence", Durable: "fanout-presence-1"},
	{Stream: "KV_envoy_session_positions", Durable: "fanout-positions-0"},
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

// holderOf is the account whose JetStream holds stream, "" for none.
func holderOf(l Layout, stream string) string {
	for _, a := range l.Accounts {
		if a.JetStream != nil && slices.Contains(a.JetStream.Streams, stream) {
			return a.Name
		}
	}
	return ""
}

// Each step places every occupant where the reviewed list says: at the first hold the global
// account holds none, and no user but the notification stream's operator user sits in JETSTREAM,
// since no retirement window is open in a declaration.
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

// With no layout the declaration is empty: no account, no placement and no callout account, so a
// caller places every user as it does without a layout, whatever inputs it passes.
func TestNoLayoutPlacesNothing(t *testing.T) {
	t.Parallel()
	in, err := topologyInputs(nil, fixtureContextRows, []string{"m1"})
	require.NoError(t, err)
	in.FanoutReaders = fixtureReaders
	in.CatchupLiveSubjects = []string{"envoy.live.session.>"}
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
			require.ElementsMatch(t, every, held, "each store is held once")
			for _, stream := range every {
				require.Equal(t, row.holder(stream), holderOf(l, stream), "the holder of %s", stream)
			}
		})
	}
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

// accountsMissingINFO are the JetStream-disabled accounts of l that import a $JS.API. subject with
// no import covering $JS.API.INFO from the account they must take it from: a reader account's
// store account, and JETSTREAM for every other.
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

// An edge machine id is refused, naming it, unless its inbox prefix is one subject token: an empty
// id, one holding a wildcard, a space or a control character, and one holding the escape character
// '%', which could spell another machine's prefix. A dotted id is spelled as one token.
func TestDeclaredRefusesAnEdgeMachineThatIsNoToken(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		for _, id := range []string{"", "a b", "*", ">", "m.*", "a\tb", "host%2Eexample"} {
			_, err := Declared(step, Inputs{EdgeMachines: []string{"m1", id}})
			require.Error(t, err, "%s took the edge machine %q", step, id)
			require.ErrorContains(t, err, fmt.Sprintf("%q", id))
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

// streamRow is one stream export or import of an account: the account, which of the two, the
// subject and the other account or accounts.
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

// Edge machines change only JETSTREAM's delivery exports to CLIENTS and CLIENTS' imports of them,
// one per machine, under its spelled inbox prefix: every placement, service crossing and other
// stream crossing stays.
func TestEdgeMachinesChangeExportsAndNoPlacement(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		step     Step
		prefixes []string
	}{
		{StepFirstHold, []string{"_INBOX_envoy_edge_m1.>", "_INBOX_envoy_edge_host%2Eexample.>"}},
		{StepContainment, []string{"_INBOX_envoy_edge_m1.notifications.>", "_INBOX_envoy_edge_host%2Eexample.notifications.>"}},
	} {
		t.Run(string(row.step), func(t *testing.T) {
			t.Parallel()
			bare := declared(t, row.step, Inputs{})
			edged := declared(t, row.step, Inputs{EdgeMachines: []string{"m1", "host.example"}})
			require.Equal(t, bare.Placements, edged.Placements)
			require.Equal(t, bare.Moves, edged.Moves)
			var added []streamRow
			for _, prefix := range row.prefixes {
				added = append(added, streamRow{"JETSTREAM", "export", prefix, "CLIENTS"}, streamRow{"CLIENTS", "import", prefix, "JETSTREAM"})
			}
			require.ElementsMatch(t, streamRows(bare), without(streamRows(edged), added))
			require.Subset(t, streamRows(edged), added)
			for i := range edged.Accounts {
				edged.Accounts[i].StreamExports, edged.Accounts[i].StreamImports = nil, nil
				bare.Accounts[i].StreamExports, bare.Accounts[i].StreamImports = nil, nil
			}
			require.Equal(t, bare.Accounts, edged.Accounts)
		})
	}
}

// heldUnion is the union of OperatorHeldIn over the streams of each store account of accounts.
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
// session export the threshold R and each reader export two minutes, and an export with a threshold
// and no type is refused naming its subject.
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
		in.CatchupLiveSubjects = []string{"envoy.live.session.>"}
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

// Fan-out's readers are exactly the consumers the topology rows declare on the presence and
// position buckets, each named by its stream and durable; a consumer of any other store is none,
// and with no consumer rows there is no reader and fan-out's account imports no consumer call.
// Production's table declares none yet.
func TestTopologyInputsReadsProvisionedFanoutReaders(t *testing.T) {
	t.Parallel()
	consumer := func(durable string) topology.Consumer {
		return topology.Consumer{Config: nats.ConsumerConfig{Durable: durable}}
	}
	stores := []topology.Store{
		{Bucket: &nats.KeyValueConfig{Bucket: "envoy_presence"}, Consumers: []topology.Consumer{consumer("fanout-presence-0"), consumer("fanout-presence-1")}},
		{Bucket: &nats.KeyValueConfig{Bucket: "envoy_session_positions"}, Consumers: []topology.Consumer{consumer("fanout-positions-0")}},
		{Stream: &nats.StreamConfig{Name: "ENVOY_CI_EVENTS"}, Consumers: []topology.Consumer{consumer("clickhouse-ci")}},
		{Bucket: &nats.KeyValueConfig{Bucket: "envoy_interests"}, Consumers: []topology.Consumer{consumer("unrelated")}},
	}
	in, err := topologyInputs(stores, topology.ContextSourceRows{}, nil)
	require.NoError(t, err)
	require.Equal(t, fixtureReaders, in.FanoutReaders)

	none, err := topologyInputs(stores[2:], topology.ContextSourceRows{}, nil)
	require.NoError(t, err)
	require.Empty(t, none.FanoutReaders)

	production, err := TopologyInputs(nil)
	require.NoError(t, err)
	require.Empty(t, production.FanoutReaders)
	require.Empty(t, production.ContextSourceServices)
	require.Empty(t, production.ContextSourceStreams)

	for _, step := range declaredSteps {
		consumerCalls := func(l Layout) []string {
			var calls []string
			for _, i := range mustAccount(t, l, "FANOUT").ServiceImports {
				if strings.HasPrefix(i.Subject, "$JS.API.CONSUMER.") {
					calls = append(calls, i.Subject)
				}
			}
			return calls
		}
		require.ElementsMatch(t, []string{
			"$JS.API.CONSUMER.RESET.KV_envoy_presence.fanout-presence-0",
			"$JS.API.CONSUMER.INFO.KV_envoy_presence.fanout-presence-0",
			"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_presence.fanout-presence-0",
			"$JS.API.CONSUMER.RESET.KV_envoy_presence.fanout-presence-1",
			"$JS.API.CONSUMER.INFO.KV_envoy_presence.fanout-presence-1",
			"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_presence.fanout-presence-1",
			"$JS.API.CONSUMER.RESET.KV_envoy_session_positions.fanout-positions-0",
			"$JS.API.CONSUMER.INFO.KV_envoy_session_positions.fanout-positions-0",
			"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_positions.fanout-positions-0",
		}, consumerCalls(declared(t, step, in)), step)
		require.Empty(t, consumerCalls(declared(t, step, none)), step)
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
	require.ElementsMatch(t, first, declared(t, StepFirstHold, Inputs{}).Moves)
	moves := declared(t, StepContainment, Inputs{}).Moves
	require.ElementsMatch(t, contained, moves)
	for _, m := range moves {
		require.NotEqual(t, SourceGlobal, m.From)
	}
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
	require.ElementsMatch(t, every, declared(t, StepFirstHold, Inputs{}).GlobalSourceStores())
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
// account; JETSTREAM's delivery exports narrow from the reply roots to <prefix>.notifications.
func TestEachStoreAccountExportsItsListenerRepliesToCLIENTS(t *testing.T) {
	t.Parallel()
	first := declared(t, StepFirstHold, Inputs{})
	require.ElementsMatch(t, []streamRow{
		{"JETSTREAM", "export", "_INBOX.>", "CLIENTS"},
		{"JETSTREAM", "export", "_INBOX_envoy.>", "CLIENTS"},
		{"CLIENTS", "import", "_INBOX.>", "JETSTREAM"},
		{"CLIENTS", "import", "_INBOX_envoy.>", "JETSTREAM"},
	}, streamRows(first))

	want := []streamRow{
		{"JETSTREAM", "export", "_INBOX.notifications.>", "CLIENTS"},
		{"JETSTREAM", "export", "_INBOX_envoy.notifications.>", "CLIENTS"},
		{"CLIENTS", "import", "_INBOX.notifications.>", "JETSTREAM"},
		{"CLIENTS", "import", "_INBOX_envoy.notifications.>", "JETSTREAM"},
	}
	for account, word := range containmentWords {
		require.Equal(t, word, AccountWord(account))
		pattern := "_INBOX_envoy.listener.*." + word + ".>"
		require.Equal(t, pattern, natsgrant.ListenerAccountReplyPattern(word))
		want = append(want, streamRow{account, "export", pattern, "CLIENTS"}, streamRow{"CLIENTS", "import", pattern, account})
	}
	require.ElementsMatch(t, want, streamRows(declared(t, StepContainment, Inputs{})))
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

// containmentHolderAt is the account that holds stream at step, as containmentHolders writes it:
// JETSTREAM at the first hold.
func containmentHolderAt(step Step, stream string) string {
	if step == StepFirstHold {
		return "JETSTREAM"
	}
	return containmentHolders[stream]
}

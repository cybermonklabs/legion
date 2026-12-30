package natslayout

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

var declaredSteps = []Step{StepSession}

var globalStores = []string{
	"ENVOY_NOTIFICATIONS",
	"ENVOY_MEASURE",
	"ENVOY_CI_EVENTS",
	"ENVOY_CI_COPIES",
	"ENVOY_CI_RECEIPTS",
	"ENVOY_INTAKE_DELIVERIES",
	"OBJ_envoy_intake_bodies",
	"KV_envoy_sessions",
	"KV_envoy_known_sessions",
	"KV_envoy_interests",
	"KV_envoy_roles",
	"KV_envoy_ci_state",
	"KV_envoy_merge_state",
	"KV_envoy_private_projects",
	"KV_envoy_webhook_redelivery",
	"KV_envoy_dpop_proofs",
	"KV_envoy_listener",
	"KV_envoy_presence",
	"KV_legion_agents",
	"KV_legion_tasks",
	"KV_envoy_privacy_answer",
	"KV_envoy_waiting_items",
	"KV_envoy_last_seen",
}

var newStoreHolders = map[string]string{
	"ENVOY_MAILBOXES":            "MAILBOXES",
	"KV_envoy_role_leases":       "ROLELEASES",
	"KV_envoy_role_succession":   "ROLESUCCESSION",
	"ENVOY_CONTROL":              "STORE",
	"ENVOY_CATCHUP_REQUESTS":     "STORE",
	"KV_envoy_refusals":          "STORE",
	"KV_envoy_session_consumers": "STORE",
	"KV_envoy_consumer_repairs":  "STORE",
	"KV_envoy_fanout":            "STORE",
	"KV_envoy_fanout_liveness":   "STORE",
	"KV_envoy_session_positions": "STORE",
	"KV_envoy_session_marks":     "STORE",
	"KV_envoy_context_records":   "STORE",
	"KV_envoy_transfers":         "STORE",
	"KV_envoy_sender_budget":     "STORE",
}

func sessionHolders() map[string]string {
	holders := maps.Clone(newStoreHolders)
	for _, stream := range globalStores {
		holders[stream] = "$G"
	}
	return holders
}

var sessionWords = map[string]string{
	"$G":             "notifications",
	"MAILBOXES":      "mailboxes",
	"ROLELEASES":     "roleleases",
	"ROLESUCCESSION": "rolesuccession",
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

func holderOf(l Layout, stream string) string {
	for _, a := range l.Accounts {
		if a.JetStream != nil && slices.Contains(a.JetStream.Streams, stream) {
			return a.Name
		}
	}
	return ""
}

func changedOver(kinds ...string) Changed {
	var k Kinds
	for _, kind := range kinds {
		k.words = append(k.words, kindWord{text: kind, kind: kind})
	}
	return k.At(time.Now())
}

func everyKind() Changed {
	var kinds []string
	for _, p := range reviewed.Placements(string(StepSession)) {
		kinds = append(kinds, p.Kind)
	}
	return changedOver(kinds...)
}

// Each step places every occupant where the reviewed list says once its kind has changed over, and
// in $G before that, unless the list says it always sits there: a static user, the administrator's
// users of the store accounts and the hold's census.
// A user no row names sits in $G, whatever has changed over.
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
				got = append(got, reviewed.Placement{Occupant: reviewed.Occupant{Kind: p.Kind, User: p.User}, Account: p.Account, Always: p.Always})
			}
			require.ElementsMatch(t, want, got)
			for _, p := range want {
				occupant := Occupant{Kind: p.Kind, User: p.User}
				before := "$G"
				if p.Always {
					before = p.Account
				}
				require.Equal(t, before, l.Place(occupant, changedOver()), "Place(%s/%s) before its kind changes over", p.Kind, p.User)
				require.Equal(t, p.Account, l.Place(occupant, changedOver(p.Kind)), "Place(%s/%s) once its kind has changed over", p.Kind, p.User)
			}
			require.Equal(t, "$G", l.CalloutAccount)
			require.Equal(t, "$G", l.Place(Occupant{Kind: natsgrant.KindListener, User: "an-unlisted-user"}, everyKind()))
		})
	}
}

// A kind that has not changed over sits in $G although another one has.
func TestOneKindChangesOverAlone(t *testing.T) {
	t.Parallel()
	l := declared(t, StepSession, Inputs{})
	changed := changedOver(KindSession)
	require.Equal(t, "SESSION", l.Place(Occupant{Kind: KindSession}, changed))
	for _, kind := range []string{natsgrant.KindDaemon, natsgrant.KindListener, natsgrant.KindDispatch, natsgrant.KindIntakeReceiver, natsgrant.KindTopology} {
		require.Equal(t, "$G", l.Place(Occupant{Kind: kind, User: natscred.ServiceUser}, changed), kind)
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
			require.Empty(t, l.Place(Occupant{Kind: p.Kind, User: p.User}, everyKind()), "Place(%s/%s) with no layout", p.Kind, p.User)
		}
	}
	require.Empty(t, l.StoreAccounts())
	_, ok := l.Account(ClientsAccount)
	require.False(t, ok)
}

// The account that holds the notification stream is $G at every step, whose word is notifications,
// so its operator user is operator-notifications.
func TestNotificationsIsTheGlobalAccountInEveryStep(t *testing.T) {
	t.Parallel()
	require.Equal(t, "$G", GlobalAccount)
	require.Equal(t, "notifications", AccountWord(GlobalAccount))
	require.Equal(t, "READER_NOTIFICATIONS", ReaderAccount(GlobalAccount))
	for _, step := range declaredSteps {
		l := declared(t, step, Inputs{})
		require.Equal(t, GlobalAccount, holderOf(l, bus.Stream))
	}
}

// $G holds exactly the stores a stack had before the step, and four accounts hold each store it had
// not. No other account holds JetStream.
func TestOnlyStoreAccountsHoldJetStream(t *testing.T) {
	t.Parallel()
	l := declared(t, StepSession, Inputs{})
	require.ElementsMatch(t, globalStores, mustAccount(t, l, "$G").JetStream.Streams)
	got := map[string]string{}
	var withJetStream, stores []string
	for _, a := range l.Accounts {
		if a.JetStream != nil {
			withJetStream = append(withJetStream, a.Name)
			for _, stream := range a.JetStream.Streams {
				require.NotContains(t, got, stream, "%s is held twice", stream)
				got[stream] = a.Name
			}
		}
	}
	require.Equal(t, sessionHolders(), got)
	require.Equal(t, sessionHolders(), reviewed.Stores(string(StepSession)), "the reviewed list of stores")
	for _, a := range l.StoreAccounts() {
		stores = append(stores, a.Name)
	}
	want := slices.Collect(maps.Keys(sessionWords))
	require.ElementsMatch(t, want, withJetStream)
	require.ElementsMatch(t, want, stores)
}

// The step declares these accounts and no other: $G, the four with new stores, a reader account for
// each of the five, and eight without a store or a reader's kind beside CLIENTS.
func TestTheStepDeclaresTheseAccounts(t *testing.T) {
	t.Parallel()
	var got []string
	for _, a := range declared(t, StepSession, Inputs{}).Accounts {
		got = append(got, a.Name)
	}
	require.ElementsMatch(t, []string{
		"$G", "MAILBOXES", "ROLELEASES", "ROLESUCCESSION", "STORE",
		"CLIENTS", "SESSION", "CLICKHOUSE", "ROLE", "FANOUT", "CATCHUP_STORE", "INTAKE", "BROKER_WAKE", "TOPOLOGY",
		"READER_NOTIFICATIONS", "READER_MAILBOXES", "READER_ROLELEASES", "READER_ROLESUCCESSION", "READER_STORE",
	}, got)
}

func responseText(r Response) string {
	kind := map[topology.ResponseType]string{topology.ResponseSingleton: "singleton", topology.ResponseStream: "stream"}[r.Type]
	switch {
	case r.Type == 0:
		return "-"
	case r.Threshold != 0:
		return kind + " " + r.Threshold.String()
	}
	return kind
}

// Between $G, CLIENTS and the sessions' account exactly the crossings of
// testdata/session-crossings.txt stand, each on a line with its kind, the account it comes from, the
// one it goes to, its subject and its response. For a service these are the exporter and the
// importer. The table is written apart from the declaration. No subject crosses both ways.
func TestTheCrossingsBetweenGlobalClientsAndSessionAreTheTables(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/session-crossings.txt")
	require.NoError(t, err)
	want := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	l := declared(t, StepSession, Inputs{EdgeMachines: []string{"m1"}})
	three := []string{"$G", "CLIENTS", "SESSION"}
	var imported, exported []string
	for _, name := range three {
		a := mustAccount(t, l, name)
		for _, i := range a.ServiceImports {
			if slices.Contains(three, i.From) {
				exporter := mustAccount(t, l, i.From)
				k := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == i.Subject })
				require.Empty(t, i.Alias, "%s's import of %s", name, i.Subject)
				imported = append(imported, strings.Join([]string{"service", i.From, name, i.Subject, responseText(exporter.ServiceExports[k].Response)}, "\t"))
			}
		}
		for _, i := range a.StreamImports {
			if slices.Contains(three, i.From) {
				require.Equal(t, SameName(), i.Local, "%s's import of %s", name, i.Subject)
				imported = append(imported, strings.Join([]string{"stream", i.From, name, i.Subject, "-"}, "\t"))
			}
		}
		for _, e := range a.ServiceExports {
			for _, to := range e.To {
				if slices.Contains(three, to) {
					exported = append(exported, strings.Join([]string{"service", name, to, e.Subject, responseText(e.Response)}, "\t"))
				}
			}
		}
		for _, e := range a.StreamExports {
			for _, to := range e.To {
				if slices.Contains(three, to) {
					exported = append(exported, strings.Join([]string{"stream", name, to, e.Subject, "-"}, "\t"))
				}
			}
		}
	}
	slices.Sort(imported)
	slices.Sort(exported)
	require.Equal(t, strings.Join(want, "\n"), strings.Join(imported, "\n"), "the imports")
	require.Equal(t, strings.Join(want, "\n"), strings.Join(exported, "\n"), "the exports")
	for _, row := range want {
		fields := strings.Split(row, "\t")
		if fields[0] == "stream" {
			require.NotContains(t, want, strings.Join([]string{"stream", fields[2], fields[1], fields[3], fields[4]}, "\t"), "%s crosses both ways", fields[3])
		}
	}
}

// Each store account of each step places its own operator user in it, operator-<account word>,
// and OperatorUsers names exactly those of every step.
func TestEveryStoreAccountOfEveryStepHasItsOperatorUser(t *testing.T) {
	t.Parallel()
	require.Equal(t, "operator-rolesuccession", OperatorUser("ROLESUCCESSION"))
	var users []string
	for _, step := range declaredSteps {
		l := declared(t, step, Inputs{})
		for _, a := range l.StoreAccounts() {
			user := OperatorUser(a.Name)
			require.Equal(t, a.Name, l.Place(Occupant{Kind: natsgrant.KindOperator, User: user}, changedOver()), "%s places %s", step, user)
			require.Contains(t, l.Placements, Placement{Occupant: Occupant{Kind: natsgrant.KindOperator, User: user}, Account: a.Name, Always: true})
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
		"operator-notifications", "operator-mailboxes", "operator-roleleases", "operator-rolesuccession", "operator-store",
	}, users)
	require.ElementsMatch(t, users, OperatorUsers())
}

// Each store account, $G among them, has a reader of its own, jsread-<account word>, which its kind's
// changeover places in its reader account. The kind's service user is no reader of an account.
func TestEveryStoreAccountHasItsReader(t *testing.T) {
	t.Parallel()
	require.ElementsMatch(t, []string{"jsread-notifications", "jsread-mailboxes", "jsread-roleleases", "jsread-rolesuccession", "jsread-store"}, JSReadUsers())
	require.False(t, IsReaderUser("service"))
	l := declared(t, StepSession, Inputs{})
	for _, a := range l.StoreAccounts() {
		reader := Occupant{Kind: natsgrant.KindJSRead, User: ReaderUser(a.Name)}
		require.Equal(t, ReaderAccount(a.Name), l.Place(reader, changedOver(natsgrant.KindJSRead)), a.Name)
	}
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
		from := "$G"
		if word, reader := strings.CutPrefix(a.Name, "READER_"); reader && word != "NOTIFICATIONS" {
			from = word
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
// other account from $G. Fan-out's account with its info import dropped is missing it.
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
// each machine's spelled inbox prefix: one export of <prefix>.notifications.> from $G, the one
// account that holds a stream the edge listener creates consumers on.
// Every placement, service crossing and other stream crossing stays.
func TestEdgeMachinesChangeExportsAndNoPlacement(t *testing.T) {
	t.Parallel()
	prefixes := []string{"_INBOX_envoy_edge_m1", "_INBOX_envoy_edge_host%2Eexample"}
	var added []streamRow
	for _, prefix := range prefixes {
		subject := prefix + ".notifications.>"
		added = append(added, streamRow{"$G", "export", subject, "CLIENTS"}, streamRow{"CLIENTS", "import", subject, "$G"})
	}
	bare := declared(t, StepSession, Inputs{})
	edged := declared(t, StepSession, Inputs{EdgeMachines: []string{"m1", "host.example"}})
	require.Equal(t, bare.Placements, edged.Placements)
	require.ElementsMatch(t, streamRows(bare), without(streamRows(edged), added))
	require.Subset(t, streamRows(edged), added)
	for i := range edged.Accounts {
		edged.Accounts[i].StreamExports, edged.Accounts[i].StreamImports = nil, nil
		bare.Accounts[i].StreamExports, bare.Accounts[i].StreamImports = nil, nil
	}
	require.Equal(t, bare.Accounts, edged.Accounts)
}

// The step's edge exports come from exactly the store accounts that hold a stream the edge
// listener's own grant creates consumers on (natsgrant.Edge), by the holders written here.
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
		account, ok := sessionHolders()[stream]
		require.True(t, ok, "the edge grant creates consumers on %s, which no store account holds", stream)
		if !slices.Contains(consumed, account) {
			consumed = append(consumed, account)
		}
	}
	require.Equal(t, []string{"$G"}, consumed)
	var exporters []string
	for _, a := range declared(t, StepSession, Inputs{EdgeMachines: []string{"m1"}}).Accounts {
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

// A response threshold needs a response type: each reader export carries two minutes with one, and
// an export with a threshold and no type is refused naming its subject.
func TestAThresholdNeedsAResponseType(t *testing.T) {
	t.Parallel()
	for _, step := range declaredSteps {
		l := declared(t, step, Inputs{})
		for _, a := range l.Accounts {
			for _, e := range a.ServiceExports {
				if e.Response.Threshold != 0 {
					require.NotZero(t, e.Response.Type, "%s's export %s", a.Name, e.Subject)
				}
				if slices.ContainsFunc(e.To, func(to string) bool { return strings.HasPrefix(to, "READER_") }) {
					require.Equal(t, Response{Type: topology.ResponseSingleton, Threshold: 2 * time.Minute}, e.Response, "%s's export %s", a.Name, e.Subject)
				}
			}
		}
		k := slices.IndexFunc(l.Accounts[0].ServiceExports, func(e ServiceExport) bool { return e.Response.Threshold != 0 })
		require.GreaterOrEqual(t, k, 0, "%s exports nothing with a threshold", l.Accounts[0].Name)
		l.Accounts[0].ServiceExports[k].Response.Type = 0
		require.ErrorContains(t, validate(l), l.Accounts[0].ServiceExports[k].Subject)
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

// Fan-out's readers are exactly the consumers the topology rows declare on the presence and
// position buckets, each named by its stream and durable; a consumer of any other store is none,
// and with no consumer rows there is no reader and fan-out's account imports no consumer call.
// Production's table declares none.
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

// A context-source stream row with no subject, and a consumer on the presence or position bucket
// whose durable is no one subject token, are refused where topologyInputs converts the rows, so
// a fault of topology's own rows never reaches a declaration. Each row's sound twin, the same
// table with the subject or durable a fixture names, converts.
func TestTopologyInputsRefusesAMalformedStreamOrReaderRow(t *testing.T) {
	t.Parallel()
	stream := func(subject string) ([]topology.Store, topology.ContextSourceRows) {
		return nil, topology.ContextSourceRows{Services: fixtureContextRows.Services, Streams: []topology.StreamCrossingRow{{Subject: subject}}}
	}
	reader := func(bucket string) func(string) ([]topology.Store, topology.ContextSourceRows) {
		return func(durable string) ([]topology.Store, topology.ContextSourceRows) {
			consumers := []topology.Consumer{{Config: nats.ConsumerConfig{Durable: durable}}}
			return []topology.Store{{Bucket: &nats.KeyValueConfig{Bucket: bucket}, Consumers: consumers}}, fixtureContextRows
		}
	}
	for _, row := range []struct {
		name         string
		table        func(value string) ([]topology.Store, topology.ContextSourceRows)
		sound, fault string
	}{
		{"stream-no-subject", stream, "envoyctx.deliver.>", ""},
		{"presence-durable-dotted", reader("envoy_presence"), "fanout-presence-0", "a.b"},
		{"positions-durable-dotted", reader("envoy_session_positions"), "fanout-positions-0", "fanout.positions"},
		{"durable-wildcard", reader("envoy_presence"), "fanout-presence-0", "fanout-*"},
		{"durable-empty", reader("envoy_presence"), "fanout-presence-0", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stores, rows := row.table(row.sound)
			_, err := topologyInputs(stores, rows, nil)
			require.NoError(t, err, "the sound twin must convert for the row's refusal to mean anything")
			stores, rows = row.table(row.fault)
			in, err := topologyInputs(stores, rows, nil)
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

// Declared refuses, at each step, a context-source stream row with no subject, a fan-out reader of
// a stream that is neither the presence nor the position bucket's, and a reader whose durable is no
// one subject token, when a caller hands them to it directly rather than through topologyInputs.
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
		{"reader-durable-dotted", func(in *Inputs) {
			in.FanoutReaders = append(in.FanoutReaders, Reader{Stream: "KV_envoy_presence", Durable: "a.b"})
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

// The crossings have the forms that a comparison of a server's accounts with its file reads: each
// import names an export by exactly the same subject, patterns included, in an account that the step
// declares, which offers it to the importer. An import has another name only where both are literal,
// and no crossing has a prefix or a placeholder.
func TestEveryImportNamesItsExportExactly(t *testing.T) {
	t.Parallel()
	in := Inputs{EdgeMachines: []string{"m1"}, FanoutReaders: fixtureReaders}
	context, err := topologyInputs(nil, fixtureContextRows, nil)
	require.NoError(t, err)
	in.ContextSourceServices, in.ContextSourceStreams = context.ContextSourceServices, context.ContextSourceStreams
	l := declared(t, StepSession, in)
	mapped := 0
	for _, a := range l.Accounts {
		for _, i := range a.ServiceImports {
			require.True(t, slices.ContainsFunc(mustAccount(t, l, i.From).ServiceExports, func(e ServiceExport) bool {
				return e.Subject == i.Subject && slices.Contains(e.To, a.Name)
			}), "%s imports the service %s, which %s does not offer it by that subject", a.Name, i.Subject, i.From)
			if i.Alias != "" {
				mapped++
				require.NotRegexp(t, `[*>]|\$[0-9]|\{\{`, i.Subject+" "+i.Alias, "%s's import under another name", a.Name)
			}
		}
		for _, i := range a.StreamImports {
			require.True(t, slices.ContainsFunc(mustAccount(t, l, i.From).StreamExports, func(e StreamExport) bool {
				return e.Subject == i.Subject && slices.Contains(e.To, a.Name)
			}), "%s imports the stream %s, which %s does not offer it by that subject", a.Name, i.Subject, i.From)
			require.Equal(t, SameName(), i.Local, "%s's import of the stream %s", a.Name, i.Subject)
		}
	}
	require.Equal(t, 2, mapped, "the context source's two calls of the consumer API cross under other names")
}

// Each store account exports to CLIENTS the listener's reply prefix of its word,
// _INBOX_envoy.listener.<id>.<account word>, and CLIENTS imports each from its account, so a
// listener reads the stores of several accounts at once.
func TestEachStoreAccountExportsItsListenerRepliesToCLIENTS(t *testing.T) {
	t.Parallel()
	rows := streamRows(declared(t, StepSession, Inputs{}))
	for account, word := range sessionWords {
		require.Equal(t, word, AccountWord(account))
		pattern := "_INBOX_envoy.listener.*." + word + ".>"
		require.Equal(t, pattern, natsgrant.ListenerAccountReplyPattern(word))
		require.Contains(t, rows, streamRow{account, "export", pattern, "CLIENTS"})
		require.Contains(t, rows, streamRow{"CLIENTS", "import", pattern, account})
	}
}

// A session reaches no store: its account holds none and takes no service. It hears CLIENTS on the
// native path through the three services its account offers to CLIENTS alone, and its live subjects
// come as a stream from the mailboxes' account alone, which republishes them.
func TestTheSessionAccountOffersItsLiveSubjectsAndItsAnswerAddresses(t *testing.T) {
	t.Parallel()
	l := declared(t, StepSession, Inputs{EdgeMachines: []string{"m1"}})
	session := mustAccount(t, l, "SESSION")
	require.Nil(t, session.JetStream)
	require.Empty(t, session.ServiceImports)
	require.ElementsMatch(t, []ServiceExport{
		{Subject: "envoy.live.session.*.*", To: []string{"CLIENTS"}},
		{Subject: "_INBOX_envoy.session.*.*.catchup.>", To: []string{"CLIENTS"}},
		{Subject: "_INBOX_envoy.session.*.*.roles.>", To: []string{"CLIENTS"}},
	}, session.ServiceExports)
	var live []string
	for _, row := range streamRows(l) {
		if row.kind == "import" && natsgrant.SubjectsOverlap(row.subject, "envoy.live.session.>") {
			live = append(live, row.account+" from "+row.peer+" "+row.subject)
		}
	}
	require.Equal(t, []string{"SESSION from MAILBOXES envoy.live.session.*.*"}, live)
}

// The deploy job sits alone in TOPOLOGY, which imports exactly the calls of its grant, each from the
// account that holds the store it names, and $JS.API.INFO from $G. The first value of the privacy
// answer crosses by the pattern of that bucket's keys, so an answer that the server is told to send
// there stays in $G. No other account imports a store's create or update.
func TestTheDeployJobCrossesExactlyItsCalls(t *testing.T) {
	t.Parallel()
	l := declared(t, StepSession, Inputs{})
	var got []string
	for _, i := range mustAccount(t, l, "TOPOLOGY").ServiceImports {
		want := "$G"
		if stream, _ := jsNames(i.Subject); stream != "" {
			want = sessionHolders()[stream]
		}
		require.Equal(t, want, i.From, i.Subject)
		got = append(got, i.Subject)
	}
	require.Contains(t, got, "$KV.envoy_privacy_answer.*")
	got[slices.Index(got, "$KV.envoy_privacy_answer.*")] = "$KV.envoy_privacy_answer.answer"
	require.ElementsMatch(t, natsgrant.Topology().Publish, got)
	require.Empty(t, mustAccount(t, l, "TOPOLOGY").StreamImports)
	for _, a := range l.Accounts {
		for _, i := range a.ServiceImports {
			if a.Name != "TOPOLOGY" {
				require.False(t, natsgrant.SubjectsOverlap(i.Subject, "$JS.API.STREAM.CREATE.>") || natsgrant.SubjectsOverlap(i.Subject, "$JS.API.STREAM.UPDATE.>"), "%s imports %s", a.Name, i.Subject)
			}
		}
	}
	for _, p := range l.Placements {
		require.Equal(t, p.Account == "TOPOLOGY", p.Kind == natsgrant.KindTopology, "%s/%s sits in %s", p.Kind, p.User, p.Account)
	}
}

// The context source's rows cross at the step from the account that holds the context
// records into Notifications alone: each service under its local subject, the epoch consumer's
// requests under their alias, each source subject as a stream, and the two flow-control forms as
// the one listed disjoint pair, with the flow-control deny as its client deny. No other export of
// any account to another than Notifications overlaps a flow-control form.
func TestTheContextSourceRowsCrossIntoNotificationsAlone(t *testing.T) {
	t.Parallel()
	in, err := topologyInputs(nil, fixtureContextRows, nil)
	require.NoError(t, err)
	l := declared(t, StepSession, in)
	require.Equal(t, in.ContextSourceServices, l.ContextSourceServices)
	require.Equal(t, in.ContextSourceStreams, l.ContextSourceStreams)

	notifications := mustAccount(t, l, "$G")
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
		require.Equal(t, ServiceExport{Subject: row.Subject, To: []string{"$G"}, Response: Response{Type: topology.ResponseSingleton}}, store.ServiceExports[i])
	}
	require.Contains(t, store.StreamExports, StreamExport{Subject: "envoyctx.deliver.>", To: []string{"$G"}})
	require.Equal(t, []DisjointPair{{
		Account:    "$G",
		First:      "$JS.FC.KV_envoy_context_records.>",
		Second:     "$JS.FC.*.*.KV_envoy_context_records.>",
		FirstForm:  "$JS.FC.KV_envoy_context_records.*.*",
		SecondForm: "$JS.FC._.*.KV_envoy_context_records.*.*",
		ClientDeny: []string{"$JS.FC.KV_envoy_context_records.>", "$JS.FC._.*.KV_envoy_context_records.>"},
	}}, l.Disjoint)
	for _, a := range l.Accounts {
		for _, e := range a.ServiceExports {
			if natsgrant.OverlapsFlowControlForm(e.Subject) {
				require.Equal(t, []string{"$G"}, e.To, "%s exports %s", a.Name, e.Subject)
			}
		}
	}

	bare := declared(t, StepSession, Inputs{})
	require.Empty(t, bare.Disjoint)
	require.Empty(t, mustAccount(t, bare, "$G").ServiceImports)
}

// The intake receiver sits in INTAKE at each step, an account with no JetStream, which imports
// exactly the receiver's own calls, each same-name from the account that holds the store it names,
// with $JS.API.INFO from $G: its stored publishes on each route's deliveries and on its
// object store's chunks and metadata, never the deliveries' fence, and its JetStream API calls,
// both stores' infos, the two route durables' infos and the body stream's stored-message get and
// purge. No other account imports a subject of its stored publishes, nor, but a reader account the
// infos, one of its calls.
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
	for _, step := range declaredSteps {
		l := declared(t, step, Inputs{})
		require.Equal(t, sessionHolders()[deliveries], holderOf(l, deliveries), "%s holds %s", step, deliveries)
		require.Equal(t, sessionHolders()[bodies], holderOf(l, bodies), "%s holds %s", step, bodies)
		intake := mustAccount(t, l, IntakeAccount)
		require.Nil(t, intake.JetStream, "%s: INTAKE holds JetStream", step)
		require.Equal(t, IntakeAccount, l.Place(Occupant{Kind: natsgrant.KindIntakeReceiver, User: natscred.ServiceUser}, everyKind()), "%s places the intake receiver", step)
		var got []string
		for _, i := range intake.ServiceImports {
			require.Empty(t, i.Alias, "%s: INTAKE imports %s under an alias", step, i.Subject)
			if i.Subject == "$JS.API.INFO" {
				require.Equal(t, GlobalAccount, i.From, "%s: INTAKE imports $JS.API.INFO from %s", step, i.From)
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
					reader := strings.HasPrefix(a.Name, readerAccountPrefix) || a.Name == "TOPOLOGY"
					require.False(t, reaches && !(reads && reader), "%s: %s imports %s from %s, which carries %s", step, a.Name, i.Subject, i.From, call)
				}
			}
		}
	}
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
	{"notifications.envoy.mailbox.role.>", "ENVOY_MAILBOXES", []string{"ROLE"}},
	{"notifications.envoy.kept.session.>", "ENVOY_NOTIFICATIONS", []string{"ROLE"}},
	{"notifications.envoy.kept.daemon.>", "ENVOY_NOTIFICATIONS", []string{"ROLE"}},
	{"notifications.envoy.deadletter.r.*.*", "ENVOY_NOTIFICATIONS", []string{"ROLE"}},
	{"notifications.envoy.kept.expired.>", "ENVOY_NOTIFICATIONS", []string{"CLIENTS", "ROLE"}},
}

// Each protected family whose writer sits in FANOUT or ROLE crosses at each step from the account
// that holds its stream into its writers' accounts alone, the expiry notices into CLIENTS and ROLE
// both: the holder exports it once, as a same-name service whose one response carries the stored
// publish's acknowledgement, to exactly those accounts; each of them imports it from the holder
// under its own name; and no other import or export of any account carries a subject of it. Every
// fixture input leaves the crossings as the bare declaration has them.
func TestFanoutAndRoleFamiliesCrossIntoTheirWritersAlone(t *testing.T) {
	t.Parallel()
	fixtures, err := topologyInputs(nil, fixtureContextRows, []string{"m1"})
	require.NoError(t, err)
	catchup := fixtureCatchupInputs()
	fixtures.FanoutReaders = fixtureReaders
	fixtures.CatchupStorageCalls, fixtures.CatchupStreamSubjects = catchup.CatchupStorageCalls, catchup.CatchupStreamSubjects
	for _, step := range declaredSteps {
		for name, in := range map[string]Inputs{"bare": {}, "fixtures": fixtures} {
			t.Run(string(step)+"/"+name, func(t *testing.T) {
				t.Parallel()
				l := declared(t, step, in)
				for _, row := range writerFamilyRows {
					holder := sessionHolders()[row.stream]
					require.Equal(t, holder, holderOf(l, row.stream), "the account that holds %s", row.stream)
					exports := 0
					for _, a := range l.Accounts {
						for _, i := range a.ServiceImports {
							if natsgrant.SubjectsOverlap(i.Subject, row.family) {
								require.Contains(t, row.writers, a.Name, "%s imports %s, which carries %s", a.Name, i.Subject, row.family)
								require.Equal(t, ServiceImport{Subject: row.family, From: holder}, i, "%s's import that carries %s", a.Name, row.family)
							}
						}
						for _, i := range a.StreamImports {
							require.False(t, natsgrant.SubjectsOverlap(i.Subject, row.family) || natsgrant.SubjectsOverlap(i.LocalSubject(), row.family),
								"%s imports the stream %s, which carries %s", a.Name, i.Subject, row.family)
						}
						for _, e := range a.ServiceExports {
							if natsgrant.SubjectsOverlap(e.Subject, row.family) {
								exports++
								require.Equal(t, ServiceExport{Subject: row.family, To: e.To, Response: Response{}}, e, "%s's export that carries %s", a.Name, row.family)
								require.Equal(t, holder, a.Name, "%s exports %s", a.Name, row.family)
								require.ElementsMatch(t, row.writers, e.To, "the accounts %s's export of %s reaches", a.Name, row.family)
							}
						}
						for _, e := range a.StreamExports {
							require.False(t, natsgrant.SubjectsOverlap(e.Subject, row.family), "%s exports the stream %s, which carries %s", a.Name, e.Subject, row.family)
						}
					}
					require.Equal(t, 1, exports, "the exports that carry %s", row.family)
					for _, writer := range row.writers {
						require.Contains(t, mustAccount(t, l, writer).ServiceImports, ServiceImport{Subject: row.family, From: holder}, "%s's imports", writer)
					}
				}
			})
		}
	}
}

const fixtureCatchupRequests = "layout.catchup.requests.>"

var catchupDurables = map[string]string{"envoy-catchup": "ENVOY_CATCHUP_REQUESTS", "catchup-retirements": "ENVOY_NOTIFICATIONS"}

func fixtureCatchupInputs() Inputs {
	single, streamed := topology.ResponseSingleton, topology.ResponseStream
	calls := []CatchupStorageCall{
		{Call: "notifications.envoy.catchup.visibility", Target: "ENVOY_NOTIFICATIONS", Response: single},
		{Call: "notifications.envoy.deadletter.*.*", Target: "ENVOY_NOTIFICATIONS", Response: single},
		{Call: fixtureCatchupRequests, Target: "ENVOY_CATCHUP_REQUESTS", Response: single},
	}
	for _, stream := range []string{"ENVOY_MAILBOXES", "ENVOY_NOTIFICATIONS", "KV_envoy_context_records", "ENVOY_CATCHUP_REQUESTS", "KV_envoy_transfers", "KV_envoy_session_positions", "KV_envoy_sender_budget"} {
		calls = append(calls, CatchupStorageCall{Call: "$JS.API.STREAM.INFO." + stream, Target: stream, Response: single})
		if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
			calls = append(calls,
				CatchupStorageCall{Call: "$KV." + bucket + ".>", Target: stream, Response: single},
				CatchupStorageCall{Call: "$JS.API.DIRECT.GET." + stream + ".$KV." + bucket + ".>", Target: stream, Response: single},
			)
		}
	}
	for _, durable := range []string{"envoy-catchup", "catchup-retirements"} {
		consumer := catchupDurables[durable] + "." + durable
		calls = append(calls,
			CatchupStorageCall{Call: "$JS.API.CONSUMER.INFO." + consumer, Target: durable, Response: single},
			CatchupStorageCall{Call: "$JS.API.CONSUMER.MSG.NEXT." + consumer, Target: durable, Response: streamed},
			CatchupStorageCall{Call: "$JS.ACK." + consumer + ".>", Target: durable, Response: single},
		)
	}
	return Inputs{
		CatchupStorageCalls: calls,
		CatchupStreamSubjects: map[string][]string{
			"ENVOY_CATCHUP_REQUESTS": {fixtureCatchupRequests},
			"ENVOY_NOTIFICATIONS":    {"notifications.envoy.catchup.visibility", "notifications.envoy.deadletter.*.*"},
		},
	}
}

// At each step the catch-up storage account holds catch-up's storage alone and no JetStream, and
// with catch-up's storage calls it imports exactly each call, same-name from the account that
// holds the store it targets, a durable's stream for a durable, with $JS.API.INFO from $G;
// each call's export answers a pull with a stream of responses and every other call with one. A
// call another account imports too, fan-out's info of the position bucket and CLIENTS' info of the
// notification stream, shares that account's export and its zero response. With no calls it imports
// $JS.API.INFO alone, and every other account imports the same with the calls as without them.
// Catch-up's three stores sit in STORE, where no account but CATCHUP_STORE and the reader accounts
// imports a JetStream API call, a key or the flow control of one of them: CLIENTS imports none.
func TestTheCatchupStorageCallsCrossIntoTheCatchupStoreAccountAlone(t *testing.T) {
	t.Parallel()
	in := fixtureCatchupInputs()
	info := ServiceImport{Subject: "$JS.API.INFO", From: "$G"}
	for _, step := range declaredSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			bare, l := declared(t, step, Inputs{}), declared(t, step, in)
			for _, stream := range []string{"ENVOY_CATCHUP_REQUESTS", "KV_envoy_transfers", "KV_envoy_sender_budget"} {
				require.Equal(t, sessionHolders()[stream], holderOf(l, stream), "%s holds %s", step, stream)
			}
			store := mustAccount(t, l, "CATCHUP_STORE")
			require.Nil(t, store.JetStream, "CATCHUP_STORE holds JetStream")
			for _, p := range l.Placements {
				if p.Account == "CATCHUP_STORE" {
					require.Equal(t, Occupant{Kind: natsgrant.KindCatchupStore, User: natscred.ServiceUser}, p.Occupant, "CATCHUP_STORE holds another occupant")
				}
			}
			require.Equal(t, "CATCHUP_STORE", l.Place(Occupant{Kind: natsgrant.KindCatchupStore, User: natscred.ServiceUser}, everyKind()))

			want := []ServiceImport{info}
			for _, c := range in.CatchupStorageCalls {
				stream := c.Target
				if s, durable := catchupDurables[c.Target]; durable {
					stream = s
				}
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

			shared := map[string]string{
				"$JS.API.STREAM.INFO.KV_envoy_session_positions": "FANOUT",
				"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS":        "CLIENTS",
			}
			for subject, other := range shared {
				exporter := mustAccount(t, l, holderOf(l, strings.TrimPrefix(subject, "$JS.API.STREAM.INFO.")))
				k := slices.IndexFunc(exporter.ServiceExports, func(e ServiceExport) bool { return e.Subject == subject })
				require.GreaterOrEqual(t, k, 0, "%s exports no %s", exporter.Name, subject)
				require.ElementsMatch(t, []string{other, "CATCHUP_STORE"}, exporter.ServiceExports[k].To, "%s's export of %s", exporter.Name, subject)
				require.Equal(t, Response{}, exporter.ServiceExports[k].Response, "the response %s and CATCHUP_STORE share on %s", other, subject)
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
			for _, a := range l.Accounts {
				if a.Name == "CATCHUP_STORE" || strings.HasPrefix(a.Name, readerAccountPrefix) {
					continue
				}
				for _, i := range a.ServiceImports {
					named, _ := jsNames(i.Subject)
					for _, own := range []string{"ENVOY_CATCHUP_REQUESTS", "KV_envoy_transfers", "KV_envoy_sender_budget"} {
						bucket, kv := strings.CutPrefix(own, "KV_")
						reaches := named == own || natsgrant.SubjectsOverlap(i.Subject, "$JS.FC."+own+".>") || (kv && natsgrant.SubjectsOverlap(i.Subject, "$KV."+bucket+".>"))
						require.False(t, reaches, "%s imports %s, which reaches %s", a.Name, i.Subject, own)
					}
				}
			}
		})
	}
}

// A catch-up storage row is refused, naming its call and its target, when its target is none of
// catch-up's eight stores and two durables, or its call does not name its target: a JetStream API
// request or an acknowledgement whose stream token is not its target's stream, or, for a durable,
// whose consumer token is not the durable, and any other call, a put or a stored publish, that no
// capture of its target's stream holds whole, a durable's included; a call that only overlaps a
// capture is refused too. A direct get of the control store is refused, naming it, while its two
// leader reads are taken. A row with no call or no response type is refused. A stream subject the
// input adds is refused, naming it, when it is given for a bucket, a durable or no stream of
// catch-up's, is empty, or overlaps a capture of another stream, a bucket's keys, an object store's
// subjects and another added subject among them. With no captures added, a stored publish on the
// requests stream, on the mailbox stream, or on a notification subject no stream captures is
// refused.
func TestDeclaredRefusesACatchupStorageRowThatDoesNotNameItsTarget(t *testing.T) {
	t.Parallel()
	single := topology.ResponseSingleton
	for _, row := range []struct {
		name    string
		call    CatchupStorageCall
		streams map[string][]string
		named   []string
	}{
		{"no-catchup-store", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.KV_envoy_presence", Target: "KV_envoy_presence", Response: single}, nil, []string{"$JS.API.STREAM.INFO.KV_envoy_presence", "KV_envoy_presence"}},
		{"control-direct-get", CatchupStorageCall{Call: "$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.witness", Target: "ENVOY_CONTROL", Response: single}, nil, []string{"$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.witness", "ENVOY_CONTROL"}},
		{"control-stream-level-direct-get", CatchupStorageCall{Call: "$JS.API.DIRECT.GET.ENVOY_CONTROL", Target: "ENVOY_CONTROL", Response: single}, nil, []string{"$JS.API.DIRECT.GET.ENVOY_CONTROL", "ENVOY_CONTROL"}},
		{"another-stores-info", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.KV_envoy_presence", Target: "KV_envoy_transfers", Response: single}, nil, []string{"$JS.API.STREAM.INFO.KV_envoy_presence", "KV_envoy_transfers"}},
		{"another-streams-durable", CatchupStorageCall{Call: "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_presence.envoy-catchup", Target: "envoy-catchup", Response: topology.ResponseStream}, nil, []string{"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_presence.envoy-catchup", "envoy-catchup"}},
		{"another-durable", CatchupStorageCall{Call: "$JS.API.CONSUMER.INFO.ENVOY_CATCHUP_REQUESTS.other", Target: "envoy-catchup", Response: single}, nil, []string{"$JS.API.CONSUMER.INFO.ENVOY_CATCHUP_REQUESTS.other", "envoy-catchup"}},
		{"a-streams-call-for-a-durable", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", Target: "catchup-retirements", Response: single}, nil, []string{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "catchup-retirements"}},
		{"another-streams-ack", CatchupStorageCall{Call: "$JS.ACK.ENVOY_NOTIFICATIONS.envoy-catchup.>", Target: "envoy-catchup", Response: single}, nil, []string{"$JS.ACK.ENVOY_NOTIFICATIONS.envoy-catchup.>", "envoy-catchup"}},
		{"wildcard-stream-token", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.*", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"$JS.API.STREAM.INFO.*", "ENVOY_MAILBOXES"}},
		{"wildcard-verb", CatchupStorageCall{Call: "$JS.API.STREAM.*.ENVOY_MAILBOXES", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"$JS.API.STREAM.*.ENVOY_MAILBOXES", "ENVOY_MAILBOXES"}},
		{"account-info", CatchupStorageCall{Call: "$JS.API.INFO", Target: "ENVOY_NOTIFICATIONS", Response: single}, nil, []string{"$JS.API.INFO", "ENVOY_NOTIFICATIONS"}},
		{"another-buckets-put", CatchupStorageCall{Call: "$KV.envoy_presence.k1", Target: "KV_envoy_transfers", Response: single}, nil, []string{"$KV.envoy_presence.k1", "KV_envoy_transfers"}},
		{"a-put-on-a-stream", CatchupStorageCall{Call: "$KV.envoy_transfers.k1", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"$KV.envoy_transfers.k1", "ENVOY_MAILBOXES"}},
		{"uncaptured-publish", CatchupStorageCall{Call: "layout.catchup.other.x", Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"layout.catchup.other.x", "ENVOY_MAILBOXES"}},
		{"publish-overlapping-its-capture", CatchupStorageCall{Call: "layout.catchup.>", Target: "ENVOY_CATCHUP_REQUESTS", Response: single}, nil, []string{"layout.catchup.>", "ENVOY_CATCHUP_REQUESTS"}},
		{"publish-overlapping-an-added-capture", CatchupStorageCall{Call: "notifications.envoy.>", Target: "ENVOY_NOTIFICATIONS", Response: single}, nil, []string{"notifications.envoy.>", "ENVOY_NOTIFICATIONS"}},
		{"publish-another-stream-captures", CatchupStorageCall{Call: "notifications.agent.p1.s1", Target: "ENVOY_CATCHUP_REQUESTS", Response: single}, nil, []string{"notifications.agent.p1.s1", "ENVOY_CATCHUP_REQUESTS"}},
		{"requests-with-no-subjects", CatchupStorageCall{}, map[string][]string{"ENVOY_CATCHUP_REQUESTS": nil}, []string{fixtureCatchupRequests, "ENVOY_CATCHUP_REQUESTS"}},
		{"publish-with-no-capture-added", CatchupStorageCall{Call: "notifications.envoy.catchup.unplanned", Target: "ENVOY_NOTIFICATIONS", Response: single}, nil, []string{"notifications.envoy.catchup.unplanned", "ENVOY_NOTIFICATIONS"}},
		{"publish-on-a-durable", CatchupStorageCall{Call: "notifications.envoy.catchup.visibility", Target: "catchup-retirements", Response: single}, nil, []string{"notifications.envoy.catchup.visibility", "catchup-retirements"}},
		{"no-response-type", CatchupStorageCall{Call: "$JS.API.STREAM.INFO.ENVOY_MAILBOXES", Target: "ENVOY_MAILBOXES"}, nil, []string{"$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "response"}},
		{"no-call", CatchupStorageCall{Target: "ENVOY_MAILBOXES", Response: single}, nil, []string{"names no call", "ENVOY_MAILBOXES"}},
		{"subjects-of-a-bucket", CatchupStorageCall{}, map[string][]string{"KV_envoy_transfers": {"$KV.envoy_transfers.>"}}, []string{"KV_envoy_transfers"}},
		{"subjects-of-a-durable", CatchupStorageCall{}, map[string][]string{"envoy-catchup": {"layout.catchup.durable.>"}}, []string{"envoy-catchup"}},
		{"empty-stream-subject", CatchupStorageCall{}, map[string][]string{"ENVOY_CATCHUP_REQUESTS": {fixtureCatchupRequests, ""}}, []string{"ENVOY_CATCHUP_REQUESTS", "empty subject"}},
		{"capture-of-another-stream", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"notifications.agent.>"}}, []string{"ENVOY_MAILBOXES", "notifications.agent.>", "ENVOY_NOTIFICATIONS"}},
		{"capture-of-a-bucket", CatchupStorageCall{}, map[string][]string{"ENVOY_CATCHUP_REQUESTS": {fixtureCatchupRequests, "$KV.envoy_transfers.k1"}}, []string{"ENVOY_CATCHUP_REQUESTS", "$KV.envoy_transfers.k1", "KV_envoy_transfers"}},
		{"capture-of-an-object-store", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"$O.envoy_intake_bodies.C.x"}}, []string{"ENVOY_MAILBOXES", "$O.envoy_intake_bodies.C.x", "OBJ_envoy_intake_bodies"}},
		{"capture-of-another-added", CatchupStorageCall{}, map[string][]string{"ENVOY_MAILBOXES": {"layout.catchup.*.r1"}}, []string{"layout.catchup.*.r1", fixtureCatchupRequests}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := fixtureCatchupInputs()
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
		{Call: "layout.catchup.requests.r1", Target: "ENVOY_CATCHUP_REQUESTS", Response: single},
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
		in := fixtureCatchupInputs()
		for _, read := range []string{"$JS.API.STREAM.INFO.ENVOY_CONTROL", "$JS.API.STREAM.MSG.GET.ENVOY_CONTROL"} {
			in.CatchupStorageCalls = append(in.CatchupStorageCalls, CatchupStorageCall{Call: read, Target: "ENVOY_CONTROL", Response: single})
		}
		for _, step := range declaredSteps {
			_, err := Declared(step, in)
			require.NoError(t, err, "%s refuses the control store's leader reads", step)
		}
	})

	t.Run("consumer-peer-calls", func(t *testing.T) {
		t.Parallel()
		in := fixtureCatchupInputs()
		for _, verb := range []string{"REMOVE", "EVACUATE"} {
			in.CatchupStorageCalls = append(in.CatchupStorageCalls, CatchupStorageCall{Call: "$JS.API.CONSUMER.PEER." + verb + ".ENVOY_CATCHUP_REQUESTS.envoy-catchup", Target: "envoy-catchup", Response: single})
		}
		for _, step := range declaredSteps {
			_, err := Declared(step, in)
			require.NoError(t, err, "%s refuses a peer call that names its target", step)
		}
	})
}

// The control store sits in STORE, and CLIENTS imports from STORE exactly Dispatch's two reads of it,
// each same-name, the stream's info and its stored-message get, whose exports answer once,
// nats-server's one answer: no flow control, acknowledgement, key, publish or other call of the
// stream crosses into CLIENTS. The reads are written here as literals.
func TestTheControlStoreCrossesIntoCLIENTSAsDispatchsTwoReadsAlone(t *testing.T) {
	t.Parallel()
	const control = "ENVOY_CONTROL"
	reads := []string{"$JS.API.STREAM.INFO.ENVOY_CONTROL", "$JS.API.STREAM.MSG.GET.ENVOY_CONTROL"}

	contained := declared(t, StepSession, Inputs{})
	require.Equal(t, "STORE", holderOf(contained, control), "the holder of %s", control)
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

func TestTheMarkStoreHasNoOrdinaryCLIENTSImports(t *testing.T) {
	t.Parallel()
	const bucket, stream = "envoy_session_marks", "KV_envoy_session_marks"
	contained := declared(t, StepSession, Inputs{})
	require.Equal(t, "STORE", holderOf(contained, stream))
	services, streams := importsReaching(t, contained, "CLIENTS", stream, "$KV."+bucket+".>")
	require.Empty(t, services, "CLIENTS' service imports that reach %s", stream)
	require.Empty(t, streams, "CLIENTS' stream imports that reach %s", stream)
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
		"$JS.API.CONSUMER.PEER.REMOVE.KV_envoy_session_marks.c1", "$JS.API.CONSUMER.PEER.EVACUATE.KV_envoy_session_marks.c1",
		"$JS.API.ACCOUNT.STREAM.MOVE.*.*", "$JS.API.ACCOUNT.STREAM.CANCEL_MOVE.*.*",
		"$JS.API.ACCOUNT.STREAM.MOVE.STORE.KV_envoy_session_marks", "$JS.API.ACCOUNT.STREAM.CANCEL_MOVE.STORE.KV_envoy_session_marks",
	} {
		want := []ServiceImport{{Subject: subject, From: "STORE"}}
		services, streams := importsReaching(t, Layout{Accounts: []Account{{Name: "CLIENTS", ServiceImports: want}}}, "CLIENTS", "KV_envoy_session_marks")
		require.Equal(t, want, services, subject)
		require.Empty(t, streams, subject)
	}
}

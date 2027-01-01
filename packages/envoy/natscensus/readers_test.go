package natscensus_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
)

func push(name, deliver string) *server.ConsumerInfo {
	return &server.ConsumerInfo{Name: name, Config: &server.ConsumerConfig{Name: name, DeliverSubject: deliver}}
}

func direct(name, deliver string) *server.ConsumerInfo {
	info := push(name, deliver)
	info.Config.Direct = true
	return info
}

func stream(name string, subjects []string, consumers ...*server.ConsumerInfo) server.StreamDetail {
	detail := server.StreamDetail{Name: name, Config: &server.StreamConfig{Name: name, Subjects: subjects, Storage: server.FileStorage}}
	for _, consumer := range consumers {
		if consumer.Config != nil && consumer.Config.Direct {
			detail.DirectConsumer = append(detail.DirectConsumer, consumer)
			continue
		}
		detail.Consumer = append(detail.Consumer, consumer)
		detail.State.Consumers++
	}
	return detail
}

func account(name string, streams ...server.StreamDetail) *server.AccountDetail {
	return &server.AccountDetail{Name: name, Id: name, Streams: streams}
}

func jetStreamOf(id string, accounts ...*server.AccountDetail) *server.JSInfo {
	info := &server.JSInfo{ID: id, Total: len(accounts), AccountDetails: accounts, Meta: &server.MetaClusterInfo{Size: 3}}
	for _, a := range accounts {
		info.Streams += len(a.Streams)
		for _, s := range a.Streams {
			info.Consumers += s.State.Consumers
		}
	}
	return info
}

func jsz(t *testing.T, name string, info *server.JSInfo) natscensus.JSZ {
	t.Helper()
	data, err := json.Marshal(info)
	require.NoError(t, err)
	return natscensus.JSZ{Server: name, Data: data}
}

func threeServers(t *testing.T, held ...[]*server.AccountDetail) []natscensus.JSZ {
	t.Helper()
	answers := make([]natscensus.JSZ, len(names))
	for i, name := range names {
		accounts := []*server.AccountDetail{account("$G")}
		if i < len(held) {
			accounts = held[i]
		}
		answers[i] = jsz(t, name, jetStreamOf("ID-"+name, accounts...))
	}
	return answers
}

func answered() []natscensus.AnsweredServer {
	servers := make([]natscensus.AnsweredServer, len(names))
	for i, name := range names {
		servers[i] = natscensus.AnsweredServer{Name: name, ID: "ID-" + name}
	}
	return servers
}

func unchanged() []natscensus.Store {
	return []natscensus.Store{{Account: "$G", Name: "AUDIT", Subjects: []string{"audit.*"}}}
}

func TestAReaderOfALiveStoreIsFoundOnceForAllItsCopies(t *testing.T) {
	t.Parallel()
	hub := []*server.AccountDetail{account("$G",
		stream("AUDIT", []string{"audit.*"}),
		stream("ORDERS", []string{"orders.>"}, push("copier", "audit.in"), push("inbox", "_INBOX.1.2"), push("pull", "")))}
	found, err := natscensus.FindStoredReaders(names, threeServers(t, hub, hub, hub), unchanged())
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	require.NotErrorIs(t, err, natscensus.ErrPartial)
	require.Equal(t, natscensus.StoredReaders{
		Servers: answered(),
		Readers: []natscensus.StoredReader{{Server: "n-1", Account: "$G", Stream: "ORDERS", Name: "copier", DeliverSubject: "audit.in", Store: "AUDIT"}},
	}, found)
}

func TestADirectReaderOfTheLastServerIsFound(t *testing.T) {
	t.Parallel()
	hub := func(consumers ...*server.ConsumerInfo) []*server.AccountDetail {
		return []*server.AccountDetail{account("$G", stream("AUDIT", []string{"audit.*"}), stream("ORDERS", []string{"orders.>"}, consumers...))}
	}
	found, err := natscensus.FindStoredReaders(names, threeServers(t, hub(), hub(), hub(direct("tap", "audit.in"))), unchanged())
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	require.Equal(t, []natscensus.StoredReader{
		{Server: "n-10", Account: "$G", Stream: "ORDERS", Name: "tap", DeliverSubject: "audit.in", Store: "AUDIT", Direct: true},
	}, found.Readers)
}

func TestAReaderThatOnlyTheDeclaredSubjectsTakeIsFoundForAfterTheDeploy(t *testing.T) {
	t.Parallel()
	hub := []*server.AccountDetail{account("$G", stream("AUDIT", []string{"audit.*"}), stream("ORDERS", []string{"orders.>"}, direct("tap", "ledger.in")))}
	answers := threeServers(t, hub)

	found, err := natscensus.FindStoredReaders(names, answers, unchanged())
	require.NoError(t, err, "control: the subjects that the store has now take no reader")
	require.Empty(t, found.Readers)

	for name, declared := range map[string]natscensus.Store{
		"a new subject of a live store": {Account: "$G", Name: "AUDIT", Subjects: []string{"audit.*", "ledger.>"}},
		"a store that is new":           {Account: "$G", Name: "LEDGER", Subjects: []string{"ledger.>"}},
		"a store with no account":       {Name: "LEDGER", Subjects: []string{"ledger.>"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			found, err := natscensus.FindStoredReaders(names, answers, []natscensus.Store{declared})
			require.ErrorIs(t, err, natscensus.ErrStoredReader)
			require.Equal(t, []natscensus.StoredReader{
				{Server: "n-1", Account: "$G", Stream: "ORDERS", Name: "tap", DeliverSubject: "ledger.in", Store: declared.Name, Direct: true, AfterDeploy: true},
			}, found.Readers)
		})
	}
}

func TestAStoreWithNoAccountIsJudgedWhereItsStreamIs(t *testing.T) {
	t.Parallel()
	hub := []*server.AccountDetail{
		account(alpha, stream("AUDIT", []string{"audit.*"}), stream("ORDERS", []string{"orders.>"}, push("in-alpha", "ledger.in"))),
		account(beta, stream("BILLS", []string{"bills.>"}, push("in-beta", "ledger.in"))),
	}
	found, err := natscensus.FindStoredReaders(names, threeServers(t, hub), []natscensus.Store{{Name: "AUDIT", Subjects: []string{"ledger.>"}}})
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	require.Equal(t, []natscensus.StoredReader{
		{Server: "n-1", Account: alpha, Stream: "ORDERS", Name: "in-alpha", DeliverSubject: "ledger.in", Store: "AUDIT", AfterDeploy: true},
	}, found.Readers)
}

func TestAStoreThatTheDeployDoesNotMakeCountsOnlyWhereAnAccountHasIt(t *testing.T) {
	t.Parallel()
	declared := []natscensus.Store{
		{Name: "AUDIT", Subjects: []string{"ledger.>"}, OnlyWhereHeld: true},
		{Account: alpha, Name: "AUDIT", Subjects: []string{"ledger.>"}, OnlyWhereHeld: true},
	}
	reader := stream("ORDERS", []string{"orders.>"}, push("reader", "ledger.in"))
	found, err := natscensus.FindStoredReaders(names, threeServers(t, []*server.AccountDetail{account(alpha, reader), account(beta, reader)}), declared)
	require.NoError(t, err)
	require.Equal(t, natscensus.StoredReaders{Servers: answered()}, found)

	hub := []*server.AccountDetail{account(alpha, stream("AUDIT", []string{"audit.*"}), reader), account(beta, reader)}
	for _, store := range declared {
		found, err = natscensus.FindStoredReaders(names, threeServers(t, hub), []natscensus.Store{store})
		require.ErrorIs(t, err, natscensus.ErrStoredReader)
		require.Equal(t, []natscensus.StoredReader{
			{Server: "n-1", Account: alpha, Stream: "ORDERS", Name: "reader", DeliverSubject: "ledger.in", Store: "AUDIT", AfterDeploy: true},
		}, found.Readers)
	}
}

func TestAStoreTakesAReadersSubjectAsNATSMatchesSubjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		store, deliver string
		taken          bool
	}{
		{"a.b", "a.b", true},
		{"a.*", "a.b", true},
		{"a.>", "a.b", true},
		{"a.>", "a.b.c", true},
		{"*.b", "a.b", true},
		{">", "a.b", true},
		{"a.*", "a.b.c", false},
		{"a.*", "a", false},
		{"a.>", "a", false},
		{"a.>", "ab.c", false},
		{"a.b", "a.c", false},
	} {
		t.Run(row.store+" and "+row.deliver, func(t *testing.T) {
			t.Parallel()
			live := []*server.AccountDetail{account("$G", stream("TAKER", []string{"other", row.store}), stream("ORDERS", []string{"orders.>"}, push("reader", row.deliver)))}
			found, err := natscensus.FindStoredReaders(names, threeServers(t, live), unchanged())
			require.Equal(t, row.taken, len(found.Readers) == 1, "the store's subject now: %+v, %v", found.Readers, err)
			require.Equal(t, row.taken, err != nil)

			later := []*server.AccountDetail{account("$G", stream("ORDERS", []string{"orders.>"}, push("reader", row.deliver)))}
			found, err = natscensus.FindStoredReaders(names, threeServers(t, later), []natscensus.Store{{Account: "$G", Name: "TAKER", Subjects: []string{"other", row.store}}})
			require.Equal(t, row.taken, len(found.Readers) == 1, "the store's subject after the deploy: %+v, %v", found.Readers, err)
			require.Equal(t, row.taken, err != nil)
		})
	}
}

func TestAStoreOfAnotherAccountTakesNoReader(t *testing.T) {
	t.Parallel()
	hub := []*server.AccountDetail{
		account(alpha, stream("ORDERS", []string{"orders.>"}, push("copier", "audit.in"), direct("tap", "ledger.in"))),
		account(beta, stream("AUDIT", []string{"audit.*"})),
	}
	declared := []natscensus.Store{{Account: beta, Name: "LEDGER", Subjects: []string{"ledger.>"}}}
	found, err := natscensus.FindStoredReaders(names, threeServers(t, hub), declared)
	require.NoError(t, err)
	require.Equal(t, natscensus.StoredReaders{Servers: answered()}, found)
}

func TestTheErrorCountsTheReadersOfEachStoreAndNamesNone(t *testing.T) {
	t.Parallel()
	hub := []*server.AccountDetail{account("$G",
		stream("AUDIT", []string{"audit.*"}),
		stream("ORDERS", []string{"orders.>"}, push("secret-a", "audit.secret"), direct("secret-b", "audit.secret"), push("secret-c", "ledger.secret")))}
	declared := []natscensus.Store{{Account: "$G", Name: "AUDIT", Subjects: []string{"audit.*", "ledger.*"}}, {Account: "$G", Name: "LEDGER", Subjects: []string{"ledger.>"}}}
	found, err := natscensus.FindStoredReaders(names, threeServers(t, hub), declared)
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	require.Len(t, found.Readers, 4)
	require.EqualError(t, err, natscensus.ErrStoredReader.Error()+
		`: readers by store: store "AUDIT" of account "$G": 3, of which 1 only after the deploy; store "LEDGER" of account "$G": 1, of which 1 only after the deploy`)
}

func TestAMissingAnswerIsNoEmptyResult(t *testing.T) {
	t.Parallel()
	answers := threeServers(t)
	for i, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			found, err := natscensus.FindStoredReaders(names, slices.Delete(slices.Clone(answers), i, i+1), unchanged())
			requireSilent(t, err, name)
			require.Zero(t, found)
		})
	}
	found, err := natscensus.FindStoredReaders(names, nil, unchanged())
	requireSilent(t, err, names...)
	require.Zero(t, found)
}

func TestACallThatDeclaresNoServerOrNoStoreIsRefused(t *testing.T) {
	t.Parallel()
	_, err := natscensus.FindStoredReaders(nil, nil, unchanged())
	require.ErrorIs(t, err, natscensus.ErrNoServer)
	_, err = natscensus.FindStoredReaders(names, threeServers(t), nil)
	require.ErrorIs(t, err, natscensus.ErrNoStore)
}

func TestAnAnswerThatLeavesSomethingOutIsRefused(t *testing.T) {
	t.Parallel()
	bare := stream("ORDERS", nil)
	bare.Config = nil
	for _, row := range []struct {
		name   string
		change func(answers []natscensus.JSZ) []natscensus.JSZ
		named  string
	}{
		{"no JSON", func(a []natscensus.JSZ) []natscensus.JSZ { a[1].Data = []byte("404 page not found"); return a }, `"n-2"'s JSZ`},
		{"no data", func(a []natscensus.JSZ) []natscensus.JSZ { a[1].Data = []byte("null"); return a }, `"n-2"'s JSZ has no server id`},
		{"JetStream is off", func(a []natscensus.JSZ) []natscensus.JSZ {
			a[1] = jsz(t, "n-2", &server.JSInfo{ID: "ID-n-2", Disabled: true})
			return a
		}, `"n-2"'s JSZ has JetStream disabled`},
		{"no accounts", func(a []natscensus.JSZ) []natscensus.JSZ {
			a[1] = jsz(t, "n-2", &server.JSInfo{ID: "ID-n-2", Total: 2})
			return a
		}, `"n-2"'s JSZ has 0 of its 2 accounts`},
		{"no streams", func(a []natscensus.JSZ) []natscensus.JSZ {
			info := jetStreamOf("ID-n-2", account("$G"))
			info.Streams = 4
			a[1] = jsz(t, "n-2", info)
			return a
		}, `"n-2"'s JSZ has none of its 4 streams`},
		{"no consumers", func(a []natscensus.JSZ) []natscensus.JSZ {
			info := jetStreamOf("ID-n-2", account("$G", stream("ORDERS", []string{"orders.>"})))
			info.Consumers = 5
			a[1] = jsz(t, "n-2", info)
			return a
		}, `"n-2"'s JSZ has none of its 5 consumers`},
		{"no stream configuration", func(a []natscensus.JSZ) []natscensus.JSZ {
			a[1] = jsz(t, "n-2", jetStreamOf("ID-n-2", account("$G", bare)))
			return a
		}, `"n-2"'s JSZ has the stream "ORDERS" without its configuration`},
		{"no consumer configuration", func(a []natscensus.JSZ) []natscensus.JSZ {
			a[1] = jsz(t, "n-2", jetStreamOf("ID-n-2", account("$G", stream("ORDERS", []string{"orders.>"}, &server.ConsumerInfo{Name: "secret"}))))
			return a
		}, `"n-2"'s JSZ has a consumer of the stream "ORDERS" without its configuration`},
		{"a server that is not declared", func(a []natscensus.JSZ) []natscensus.JSZ { a[1].Server = "n-3"; return a }, `"n-3" is no declared server`},
		{"a server that answered twice", func(a []natscensus.JSZ) []natscensus.JSZ { return append(a, jsz(t, "n-2", jetStreamOf("ID-again"))) }, `"n-2" answered twice`},
		{"two names for one server", func(a []natscensus.JSZ) []natscensus.JSZ {
			a[1] = jsz(t, "n-2", jetStreamOf("ID-n-1"))
			return a
		}, `"n-1" and "n-2" are one server`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			found, err := natscensus.FindStoredReaders(names, row.change(threeServers(t)), unchanged())
			require.ErrorIs(t, err, natscensus.ErrPartial)
			require.NotErrorIs(t, err, natscensus.ErrServerSilent)
			require.NotErrorIs(t, err, natscensus.ErrStoredReader)
			require.ErrorContains(t, err, row.named)
			require.NotContains(t, err.Error(), "secret")
			require.Zero(t, found)
		})
	}
}

func TestAClusterLargerThanTheDeclaredServersIsRefused(t *testing.T) {
	t.Parallel()
	found, err := natscensus.FindStoredReaders(names[:2], threeServers(t)[:2], unchanged())
	require.ErrorIs(t, err, natscensus.ErrPartial)
	require.ErrorContains(t, err, `"n-1" is in a cluster of 3 JetStream servers, and 2 are declared`)
	require.Zero(t, found)
}

// JetStream still counts three servers, and the caller has seen that one of them has gone. The look at the
// other two is complete, and each of them still has to answer.
func TestACallerThatKnowsWhichServersRunIsNotRefusedForOneThatHasGone(t *testing.T) {
	t.Parallel()
	found, err := natscensus.FindStoredReadersOnRunning(names[:2], threeServers(t)[:2], unchanged())
	require.NoError(t, err)
	require.Len(t, found.Servers, 2)
	found, err = natscensus.FindStoredReadersOnRunning(names[:2], threeServers(t)[:1], unchanged())
	require.ErrorIs(t, err, natscensus.ErrServerSilent)
	require.Zero(t, found)
}

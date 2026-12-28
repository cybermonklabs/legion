package natscensus

import (
	"cmp"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// capturedAnswers is what the one server of a captured census answers: its CONNZ page as connz
// changes it, for an account that graphOf holds the graph of the account named there, nothing for
// the account mute, and no account's graph before hold of them are asked.
type capturedAnswers struct {
	connz   func(data map[string]any)
	graphOf map[string]string
	mute    string
	hold    int
}

func whole(data map[string]any) { data["total"] = 3 }

func readCaptured(t *testing.T, given capturedAnswers) (Census, error) {
	t.Helper()
	list := captured(t, "accountz-list.json")
	page := captured(t, "connz-page.json")
	if given.connz != nil {
		page = rewritten(t, page, given.connz)
	}
	graphs := map[string][]byte{}
	for _, account := range []string{"SYS", "ALPHA", "BETA", globalAccount} {
		graphs[account] = rewritten(t, captured(t, "accountz-account.json"), func(data map[string]any) {
			data["account_detail"].(map[string]any)["account_name"] = cmp.Or(given.graphOf[account], account)
		})
	}

	srv, err := server.NewServer(&server.Options{Host: testport.LoopbackIP().String(), Port: server.RANDOM_PORT, NoLog: true, NoSigs: true, NoSystemAccount: true})
	require.NoError(t, err)
	go srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(testwait.UntilGiveUp(t)), "the server did not start")
	dial := func(name string) *nats.Conn {
		nc, err := nats.Connect(srv.ClientURL(), nats.Name(name), nats.NoReconnect())
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
	responder := dial("responder")
	_, err = responder.Subscribe(natsgrant.HoldCensusConnz, func(msg *nats.Msg) { _ = msg.Respond(page) })
	require.NoError(t, err)
	var held []func()
	_, err = responder.Subscribe(natsgrant.HoldCensusAccountz, func(msg *nats.Msg) {
		var request accountzRequest
		if json.Unmarshal(msg.Data, &request) != nil {
			return
		}
		if request.Account == "" {
			_ = msg.Respond(list)
			return
		}
		if request.Account == given.mute {
			return
		}
		held = append(held, func() { _ = msg.Respond(graphs[request.Account]) })
		if len(held) < given.hold {
			return
		}
		for _, answer := range held {
			answer()
		}
		held = nil
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	return Read(testwait.Context(t), dial("census"), Options{Servers: []string{"n-1"}, Accounts: []string{"SYS", "ALPHA", "BETA"}, Wait: 250 * time.Millisecond})
}

// A page that ends below its total, a page that lists fewer connections than it counts and the graph
// of another account than the one asked each refuse the census as partial, naming what is wrong. None
// is a silent server's refusal, which a caller that waits for slow servers asks again: not even where
// another account of the server got no answer. Of two wrong graphs, the first by account name is the
// refusal.
func TestAMalformedAnswerRefusesAsNoSilentServer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		given capturedAnswers
		names []string
	}{
		{"complete", capturedAnswers{connz: whole}, nil},
		{"page-below-its-total", capturedAnswers{}, []string{"n-1"}},
		{"page-lists-fewer-than-it-counts", capturedAnswers{connz: func(data map[string]any) { data["num_connections"], data["total"] = 4, 4 }}, []string{"n-1"}},
		{"another-accounts-graph", capturedAnswers{connz: whole, graphOf: map[string]string{"ALPHA": "BETA"}}, []string{"ALPHA", "BETA"}},
		{"two-other-accounts-graphs", capturedAnswers{connz: whole, graphOf: map[string]string{"ALPHA": "SYS", "BETA": "SYS"}}, []string{"ALPHA", "SYS"}},
		{"another-accounts-graph-beside-a-silence", capturedAnswers{connz: whole, graphOf: map[string]string{"BETA": "SYS"}, mute: "ALPHA"}, []string{"BETA", "SYS"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			census, err := readCaptured(t, row.given)
			if row.names == nil {
				require.NoError(t, err)
				require.Len(t, census.Connections, 3)
				require.Len(t, census.Accounts, 4)
				return
			}
			require.ErrorIs(t, err, ErrPartial)
			require.NotErrorIs(t, err, ErrServerSilent)
			for _, name := range row.names {
				require.ErrorContains(t, err, strconv.Quote(name))
			}
		})
	}
}

// One account that gets no answer, where every other account of the server gets one, refuses the
// census as a silent server's.
func TestAnAccountThatGetsNoAnswerRefusesAsSilent(t *testing.T) {
	t.Parallel()
	_, err := readCaptured(t, capturedAnswers{connz: whole, mute: "BETA"})
	require.ErrorIs(t, err, ErrPartial)
	require.ErrorIs(t, err, ErrServerSilent)
	require.ErrorContains(t, err, strconv.Quote("n-1"))
}

// A server that answers no account before all four are asked is read in full, so the accounts share
// one wait, and their graphs come back by account name.
func TestOneServersAccountsAreAskedAtTheSameTime(t *testing.T) {
	t.Parallel()
	census, err := readCaptured(t, capturedAnswers{connz: whole, hold: 4})
	require.NoError(t, err)
	var names []string
	for _, graph := range census.Accounts {
		names = append(names, graph.Account)
	}
	require.Equal(t, []string{globalAccount, "ALPHA", "BETA", "SYS"}, names)
}

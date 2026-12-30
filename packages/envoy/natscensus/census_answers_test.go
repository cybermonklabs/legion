package natscensus

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type capturedAnswers struct {
	connz   func(data map[string]any)
	graphOf map[string]string
	mute    string
	hold    int
	another string
	ended   func(alone bool)
}

const (
	capturedWait = 250 * time.Millisecond
	capturedID   = "NBFSQOKJUU43LIE3MATDWX4JL4TTXWP6UOC7AZMXWIZIURJLIZGYHHNM"
	anotherID    = "NDANOTHERSTART"
)

func (given capturedAnswers) owed() func(server, subject string, answers int) bool {
	due := int64(4)
	if given.mute != "" {
		due--
	}
	var answered atomic.Int64
	return func(server, subject string, answers int) bool {
		alone := server == "" || subject != natsgrant.HoldCensusAccountz
		if given.ended != nil {
			given.ended(alone)
		}
		if !alone && answers > 0 {
			answered.Add(1)
		}
		return answers == 0 && (alone || answered.Load() < due)
	}
}

func whole(data map[string]any) { data["total"] = 3 }

func readCaptured(t *testing.T, given capturedAnswers) (Census, error) {
	t.Helper()
	nc, options := given.serve(t)
	return Read(testwait.Context(t), nc, options)
}

func (given capturedAnswers) serve(t *testing.T) (*nats.Conn, Options) {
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
	if given.another != "" {
		graphs[given.another] = bytes.ReplaceAll(graphs[given.another], []byte(capturedID), []byte(anotherID))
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
		nc, err := nats.Connect(srv.ClientURL(), nats.Name(name), nats.NoReconnect(), nats.Timeout(10*time.Second))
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
	return dial("census"), Options{Servers: []string{"n-1"}, Accounts: []string{"SYS", "ALPHA", "BETA"}, Wait: capturedWait, seam: seam{Owed: given.owed()}}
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
// census as a silent server's. The hook waits for the others however slow the machine is, and for the
// silent one until they have answered.
func TestAnAccountThatGetsNoAnswerRefusesAsSilent(t *testing.T) {
	t.Parallel()
	_, err := readCaptured(t, capturedAnswers{connz: whole, mute: "BETA"})
	require.ErrorIs(t, err, ErrPartial)
	require.ErrorIs(t, err, ErrServerSilent)
	require.ErrorContains(t, err, strconv.Quote("n-1"))
}

// A server whose lists name one start, and which answers about one account between them from another, is
// read with that start after its answers, and without that account.
func TestLiveAccountsThatOneAnswerGivesFromAnotherStart(t *testing.T) {
	t.Parallel()
	nc, options := capturedAnswers{another: "BETA"}.serve(t)
	read, err := ReadAccounts(testwait.Context(t), nc, options)
	require.NoError(t, err)
	require.Len(t, read, 1)
	require.Equal(t, capturedID, read[0].Before.ID)
	require.Equal(t, anotherID, read[0].After.ID)
	require.NotContains(t, read[0].Accounts, "BETA")
	require.Len(t, read[0].Accounts, 3)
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

// The census listens for the whole of Options.Wait after each request, also once an answer has come.
// Each wait is measured from the end of the last request that went out alone, so a slow machine only
// lengthens the times.
func TestTheCensusListensForTheWholeWait(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var listened []time.Duration
	began := time.Now()
	_, err := readCaptured(t, capturedAnswers{connz: whole, ended: func(alone bool) {
		mu.Lock()
		defer mu.Unlock()
		listened = append(listened, time.Since(began))
		if alone {
			began = time.Now()
		}
	}})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(listened), 6)
	require.GreaterOrEqual(t, slices.Min(listened), capturedWait)
}

package natscensus

import (
	"bytes"
	"cmp"
	"context"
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type capturedAnswers struct {
	connz   func(data map[string]any)
	graphOf map[string]string
	mute    string
	hold    int
	another string
	ended   func(alone bool)
	replies func(request string, own []byte) [][]byte
}

const (
	capturedWait       = 250 * time.Millisecond
	capturedExtraWaits = 80
	capturedID         = "NBFSQOKJUU43LIE3MATDWX4JL4TTXWP6UOC7AZMXWIZIURJLIZGYHHNM"
	anotherID          = "NDANOTHERSTART"

	firstList, lastList = "the first list", "the last list"
	repliedSubject      = "example.replied"
)

func (given capturedAnswers) owed() func(server, subject string, answers int) bool {
	due := int64(4)
	if given.mute != "" {
		due--
	}
	var answered, extra atomic.Int64
	return func(server, subject string, answers int) bool {
		alone := server == "" || subject != natsgrant.HoldCensusAccountz
		if given.ended != nil {
			given.ended(alone)
		}
		if !alone && answers > 0 {
			answered.Add(1)
		}
		return answers == 0 && (alone || answered.Load() < due) && extra.Add(1) <= capturedExtraWaits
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
	reply := func(msg *nats.Msg, request string, own []byte) {
		replies := [][]byte{own}
		if given.replies != nil {
			replies = given.replies(request, own)
		}
		for _, one := range replies {
			_ = msg.Respond(one)
		}
		_ = responder.Publish(repliedSubject, nil)
	}
	lists := []string{firstList, lastList}
	var held []func()
	_, err = responder.Subscribe(natsgrant.HoldCensusAccountz, func(msg *nats.Msg) {
		var request accountzRequest
		if json.Unmarshal(msg.Data, &request) != nil {
			return
		}
		if request.Account == "" {
			reply(msg, lists[0], list)
			lists = lists[1:]
			return
		}
		if request.Account == given.mute {
			return
		}
		held = append(held, func() { reply(msg, request.Account, graphs[request.Account]) })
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
	require.ErrorContains(t, err, strconv.Quote("BETA"))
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

// The answers about the accounts come at one time and in any order, so the number that the server gave
// each one says which is the last. A server that started anew answers after its last start, whatever its
// numbers are.
func TestLiveAccountsComeWithTheAnswerThatTheServerGaveLast(t *testing.T) {
	t.Parallel()
	said := func(id, file string, seq int) func(own []byte) [][]byte {
		return func(own []byte) [][]byte {
			var a map[string]any
			require.NoError(t, json.Unmarshal(own, &a))
			server := a["server"].(map[string]any)
			server["id"], server["metadata"], server["seq"] = id, map[string]string{"file": file}, seq
			answer, err := json.Marshal(a)
			require.NoError(t, err)
			return [][]byte{answer}
		}
	}
	for name, replies := range map[string]map[string]func(own []byte) [][]byte{
		"the first account's":                  {"ALPHA": said(anotherID, "last", 9), "BETA": said(anotherID, "older", 8)},
		"the last account's":                   {"ALPHA": said(anotherID, "older", 8), "BETA": said(anotherID, "last", 9)},
		"the first account's from a new start": {"ALPHA": said(anotherID, "last", 1), "BETA": said(capturedID, "older", 9)},
		"the last account's from a new start":  {"ALPHA": said(capturedID, "older", 9), "BETA": said(anotherID, "last", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			nc, options := capturedAnswers{replies: func(request string, own []byte) [][]byte {
				if reply := replies[request]; reply != nil {
					return reply(own)
				}
				return [][]byte{own}
			}}.serve(t)
			read, err := ReadAccounts(testwait.Context(t), nc, options)
			require.NoError(t, err)
			require.Len(t, read, 1)
			require.Equal(t, anotherID, read[0].After.ID)
			require.Equal(t, map[string]string{"file": "last"}, read[0].After.Metadata)
		})
	}
}

// A read of accounts that is refused, or that the end of the caller's time cuts off, gives what the
// server said of itself last, and no accounts. Of a server that answers twice it gives nothing, since
// two servers of one name may stand behind it. Each request is listened to until one whole wait has
// begun after its last answer reached the client.
func TestLiveAccountsOfARefusedReadComeWithWhatTheServerNamed(t *testing.T) {
	t.Parallel()
	type answers = map[string]func(own []byte) [][]byte
	twice := func(own []byte) [][]byte { return [][]byte{own, own} }
	renewed := func(own []byte) [][]byte {
		return [][]byte{bytes.ReplaceAll(own, []byte(capturedID), []byte(anotherID))}
	}
	aboutEach := func(replies func(own []byte) [][]byte) answers {
		return answers{"SYS": replies, "ALPHA": replies, "BETA": replies, globalAccount: replies}
	}
	type cut struct {
		at    string
		after int
	}
	const inAccounts = "the accounts"
	failing := func(id string) func(own []byte) [][]byte {
		return func(own []byte) [][]byte {
			var a map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(bytes.ReplaceAll(own, []byte(capturedID), []byte(id)), &a))
			delete(a, "data")
			a["error"] = json.RawMessage(`{"code":500,"description":"example"}`)
			answer, err := json.Marshal(a)
			require.NoError(t, err)
			return [][]byte{answer}
		}
	}
	for _, row := range []struct {
		name       string
		replies    map[string]func(own []byte) [][]byte
		cut        cut
		says, last string
	}{
		{"beside a server that nobody declared", answers{firstList: func(own []byte) [][]byte {
			return [][]byte{own, bytes.ReplaceAll(own, []byte(`"n-1"`), []byte(`"n-9"`))}
		}}, cut{}, `"n-9" is no declared server`, capturedID},
		{"beside an answer that is no server's", answers{firstList: func(own []byte) [][]byte { return [][]byte{[]byte("{"), own} }}, cut{}, "no server's", capturedID},
		{"that answers twice", answers{firstList: twice}, cut{}, "answered twice", ""},
		{"that has an error for its list", answers{firstList: failing(capturedID)}, cut{}, "the error 500", capturedID},
		{"that the end of the time cuts off", nil, cut{firstList, 1}, context.Canceled.Error(), capturedID},
		{"that the end of the time cuts off after another start", aboutEach(renewed), cut{inAccounts, 1}, context.Canceled.Error(), anotherID},
		{"that the end of the time cuts off after two answers about an account", aboutEach(twice), cut{inAccounts, 2}, context.Canceled.Error(), ""},
		{"that gives another start after a malformed answer about an account", answers{"ALPHA": func(own []byte) [][]byte {
			return append([][]byte{[]byte("{")}, renewed(own)...)
		}}, cut{}, "no server's", anotherID},
		{"that has an error for one account and another start in a later one", answers{"ALPHA": failing(capturedID), "BETA": renewed}, cut{}, "the error 500", anotherID},
		{"that has an error for one account and answers twice about a later one", answers{"ALPHA": failing(capturedID), "BETA": twice}, cut{}, "the error 500", ""},
		{"that answers twice about an account", answers{"ALPHA": twice}, cut{}, "2 times", ""},
		{"that has an error at the end", answers{lastList: failing(anotherID)}, cut{}, "the error 500", anotherID},
		{"that answers twice at the end", answers{lastList: twice}, cut{}, "answered twice", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			given := capturedAnswers{replies: func(request string, own []byte) [][]byte {
				if replies := row.replies[request]; replies != nil {
					return replies(own)
				}
				return [][]byte{own}
			}}
			nc, options := given.serve(t)
			ctx, end := context.WithCancel(testwait.Context(t))
			defer end()
			var mu sync.Mutex
			var replied []time.Time
			_, err := nc.Subscribe(repliedSubject, func(*nats.Msg) {
				mu.Lock()
				defer mu.Unlock()
				replied = append(replied, time.Now())
			})
			require.NoError(t, err)
			lists := 0
			options.seam.Owed = func(server, _ string, given int) bool {
				mu.Lock()
				defer mu.Unlock()
				due, at := 5, inAccounts
				if server == "" {
					due, at = 1+5*lists, []string{firstList, lastList}[lists]
				}
				if len(replied) < due || time.Since(replied[due-1]) < options.Wait {
					return true
				}
				if row.cut.at == at && given >= row.cut.after {
					end()
				}
				return row.cut.at == at
			}
			options.seam.BeforeLastList = func() { lists++ }
			read, err := ReadAccounts(ctx, nc, options)
			require.ErrorContains(t, err, row.says)
			if row.last == "" {
				require.Empty(t, read)
				return
			}
			require.Len(t, read, 1)
			require.Equal(t, "n-1", read[0].Name)
			require.Equal(t, row.last, read[0].After.ID)
			require.Nil(t, read[0].Accounts)
		})
	}
}

// A server that answers no account before all four are asked is read in full, so the accounts share
// one wait, and their graphs come back by account name. A census that asks for them in turn gets no
// first answer, and the cap on the hook's extra waits ends its read long before the test's deadline.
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

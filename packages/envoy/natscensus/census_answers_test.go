package natscensus

import (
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

func capturedServer(t *testing.T, connz, graph func(data map[string]any)) *nats.Conn {
	t.Helper()
	list := captured(t, "accountz-list.json")
	page := captured(t, "connz-page.json")
	if connz != nil {
		page = rewritten(t, page, connz)
	}
	graphs := map[string][]byte{}
	for _, account := range []string{"SYS", "ALPHA", "BETA", globalAccount} {
		graphs[account] = rewritten(t, captured(t, "accountz-account.json"), func(data map[string]any) {
			detail := data["account_detail"].(map[string]any)
			detail["account_name"] = account
			if graph != nil && account == "ALPHA" {
				graph(detail)
			}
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
	_, err = responder.Subscribe(natsgrant.HoldCensusAccountz, func(msg *nats.Msg) {
		var request accountzRequest
		if json.Unmarshal(msg.Data, &request) != nil {
			return
		}
		answer := list
		if request.Account != "" {
			answer = graphs[request.Account]
		}
		_ = msg.Respond(answer)
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	return dial("census")
}

// A page that ends below its total, a page that lists fewer connections than it counts and the graph
// of another account than the one asked each refuse the census as partial, naming what is wrong. None
// is a silent server's refusal, which a caller that waits for slow servers asks again.
func TestAMalformedAnswerRefusesAsNoSilentServer(t *testing.T) {
	t.Parallel()
	whole := func(data map[string]any) { data["total"] = 3 }
	for _, row := range []struct {
		name         string
		connz, graph func(data map[string]any)
		names        []string
	}{
		{"complete", whole, nil, nil},
		{"page-below-its-total", nil, nil, []string{"n-1"}},
		{"page-lists-fewer-than-it-counts", func(data map[string]any) { data["num_connections"], data["total"] = 4, 4 }, nil, []string{"n-1"}},
		{"another-accounts-graph", whole, func(detail map[string]any) { detail["account_name"] = "BETA" }, []string{"ALPHA", "BETA"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			nc := capturedServer(t, row.connz, row.graph)
			census, err := Read(testwait.Context(t), nc, Options{Servers: []string{"n-1"}, Accounts: []string{"SYS", "ALPHA", "BETA"}, Wait: 250 * time.Millisecond})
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

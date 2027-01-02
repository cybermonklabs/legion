package legionagents_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryAgentBucketCallLostWithItsConnectionRecoversOnTheNextRequest(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"PutProject", "read", "claim create", "claim update", "putIndexKeys"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hold := testnats.StartReplyHold(t, uri)
			t.Cleanup(hold.Restore)
			client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			giveUp, _ := testwait.GiveUpAt(t)
			s, err := legionagents.Open(testwait.Context(t), client.Connection(), legionagents.WithReplicas(1), legionagents.WithReadWait(time.Until(giveUp)))
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			entry := agent("infra", "INFRA-8447", "tester", "ses_caller_loss", "2026-10-26T03:15:00Z")
			project := legionagents.Project{Answering: true, UpdatedAt: entry.StartedAt}
			put := func() error { _, err := s.PutAll(ctx, []legionagents.Entry{entry}); return err }
			prefix := "$KV." + bus.LegionAgentBucket + "."
			var call func() error
			switch name {
			case "PutProject":
				call = func() error { _, err := s.PutProject(ctx, "infra", project); return err }
				prefix += "project.infra"
			case "read", "claim update":
				if err := put(); err != nil {
					t.Fatal(err)
				}
				call = put
				if name == "read" {
					prefix = "$JS.API.DIRECT.GET.KV_" + bus.LegionAgentBucket + "." + prefix
				}
				prefix += "session." + entry.SessionID
			case "claim create":
				prefix += "session." + entry.SessionID
				call = put
			case "putIndexKeys":
				prefix += "role."
				call = put
			}
			held := hold.Hold(prefix)
			answered := make(chan error, 1)
			go func() { answered <- call() }()
			testwait.Until(t, "a reply withheld on "+prefix, func() (bool, bool) {
				select {
				case <-held.Withheld():
					return true, true
				case err := <-answered:
					t.Fatalf("call returned before its reply was held: %v", err)
				default:
				}
				return false, false
			})
			hold.Cut()
			if err := testwait.Receive(t, "the caller to answer while reconnects are refused", answered); !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("caller answered %v, want the connection loss", err)
			}
			hold.Restore()
			testwait.Until(t, "the agent client to reconnect", func() (string, bool) {
				return client.Connection().Status().String(), client.Connection().IsConnected()
			})
			if err := call(); err != nil {
				t.Fatalf("next write: %v", err)
			}
			want := []string{"issue.INFRA-8447.ses_caller_loss", "role.legion-infra-infra-8447-tester.ses_caller_loss", "session.ses_caller_loss"}
			if name == "PutProject" {
				want = []string{"project.infra"}
			}
			if got := openRegistryAt(t, uri).keys(t); !slices.Equal(got, want) {
				t.Fatalf("the bucket holds %v after the next write, want %v", got, want)
			}
		})
	}
}

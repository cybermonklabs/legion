package mergebotgithub_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestLandWritesPreserveUnknownForwardingForAStop fails if the merge or check writer calls an
// ambiguously forwarded request unsent, or if the stop takes that result for settlement.
func TestLandWritesPreserveUnknownForwardingForAStop(t *testing.T) {
	t.Parallel()
	operations := []struct {
		name string
		call func(context.Context, mergebotgithub.LandWrites) error
	}{
		{"squash", func(ctx context.Context, w mergebotgithub.LandWrites) error {
			_, err := w.SquashMerge(ctx, repo, 7, head, "", false)
			return err
		}},
		{"stack", func(ctx context.Context, w mergebotgithub.LandWrites) error {
			_, err := w.MergeStack(ctx, repo, 8, head, "", false)
			return err
		}},
		{"check", func(ctx context.Context, w mergebotgithub.LandWrites) error {
			_, err := w.PostCheck(ctx, repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Conclusion: "success"}, nil)
			return err
		}},
	}
	for _, outcome := range []struct {
		name, forwarding string
		status           int
		unanswered       bool
	}{
		{"grant expired while carrying the request", "unknown", http.StatusProxyAuthRequired, true},
		{"grant scope revoked while carrying the request", "unknown", http.StatusForbidden, true},
		{"the connection ended without an answer", "", 0, true},
		{"proxy answered 407 with no forwarding header", "", http.StatusProxyAuthRequired, true},
		{"proxy refused before forwarding", "false", http.StatusProxyAuthRequired, false},
	} {
		for _, operation := range operations {
			t.Run(operation.name+"/"+outcome.name, func(t *testing.T) {
				t.Parallel()
				pool := storetest.Open(t).Pool
				stops := mergebotstore.New(pool).WithProcess(processestest.RegisterProcess(t, pool, processes.MergeBotStopProtocol))
				client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
					if outcome.status == 0 {
						conn, _, err := http.NewResponseController(w).Hijack()
						if err != nil {
							t.Errorf("take the connection to close it without an answer: %v", err)
							http.Error(w, "test connection unavailable", http.StatusInternalServerError)
							return
						}
						_ = conn.Close()
						return
					}
					if outcome.forwarding != "" {
						w.Header().Set("Cipher-Proxy-Forwarded", outcome.forwarding)
					}
					w.WriteHeader(outcome.status)
					_, _ = fmt.Fprint(w, `{"message":"the broker grant ended"}`)
				})
				writer := mergebotgithub.NewLandWrites(client, pool, &brokerGrants{})
				ctx := testwait.Context(t)
				_, err := stops.SendUnlessStopped(ctx, repo, func(ctx context.Context) error { return operation.call(ctx, writer) })
				var unsentMerge *mergebot.MergeNotSent
				var unsentCheck *mergebot.CheckPostNotSent
				var refusal *mergebot.MergeRefusal
				if unsent := errors.As(err, &unsentMerge) || errors.As(err, &unsentCheck); unsent == outcome.unanswered {
					t.Errorf("writer returned %v (unsent=%t), forwarding was %q", err, unsent, outcome.forwarding)
				}
				if errors.Is(err, mergebot.ErrSendUnanswered) != outcome.unanswered || errors.As(err, &refusal) {
					t.Errorf("writer returned %v, forwarding was %q", err, outcome.forwarding)
				}
				_, _, err = stops.SetOperatorStop(ctx, repo, model.Actor{Kind: "user", ID: "octo"}, "test the stop", true)
				if outcome.unanswered {
					var failure *mergebotstore.OperatorStopsUnconfirmed
					if !errors.As(err, &failure) || failure.Unanswered != 1 || failure.Unread {
						t.Fatalf("the stop returned %v, want one unanswered send", err)
					}
				} else if err != nil {
					t.Fatalf("the stop returned %v after a refusal before forwarding", err)
				}
			})
		}
	}
}

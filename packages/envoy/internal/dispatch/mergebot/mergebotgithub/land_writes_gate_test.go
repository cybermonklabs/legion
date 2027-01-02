package mergebotgithub_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/sendgate"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type gatedTransport struct{ next http.RoundTripper }

func (g gatedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet && strings.Contains(r.URL.Path, "/repos/acme/widgets/") {
		if err := sendgate.Check(r.Context()); err != nil {
			if r.Body != nil {
				_ = r.Body.Close()
			}
			return nil, err
		}
	}
	return g.next.RoundTrip(r)
}

// TestLandWritesSendNothingThatTheirGateRefuses gives each merge and check write a context whose
// gate refuses its first check, which the writer makes right before the client call, or its second,
// which the transport makes as the broker proxy does, also where the caller's context ends as the
// transport's check refuses. No write reaches GitHub; the writer answers the refusal, which no
// caller reads as unanswered, as not sent, or as GitHub's refusal of the merge; and a check post
// gives back the reservation it took. The control allows both checks and the write reaches GitHub
// once.
//
// Fails where a writer sends without reading the gate, or where the client or the writer turns a
// refusal into an unanswered write, whose record would hold a stop until the stop's bound.
func TestLandWritesSendNothingThatTheirGateRefuses(t *testing.T) {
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
	for _, gate := range []struct {
		name     string
		refuseAt int32
		ends     bool
	}{
		{"the writer's check refuses", 1, false},
		{"the transport's check refuses", 2, false},
		{"the transport's check refuses as the caller's context ends", 2, true},
		{"control: the gate allows", 0, false},
	} {
		for _, operation := range operations {
			t.Run(operation.name+"/"+gate.name, func(t *testing.T) {
				t.Parallel()
				pool := storetest.Open(t).Pool
				var writes atomic.Int32
				client := landClientForApp(t, "merge-bot-tests", func(w http.ResponseWriter, r *http.Request) {
					writes.Add(1)
					switch {
					case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/check-runs":
						w.WriteHeader(http.StatusCreated)
						_, _ = fmt.Fprint(w, `{"id":9}`)
					case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widgets/pulls/7/merge":
						_, _ = fmt.Fprintf(w, `{"sha":%q,"merged":true}`, other)
					case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widgets/pulls/8/merge-async":
						w.WriteHeader(http.StatusAccepted)
						_, _ = fmt.Fprint(w, `{"status":"pending","uuid":"request-1"}`)
					default:
						t.Errorf("unexpected %s %s", r.Method, r.URL)
						w.WriteHeader(http.StatusNotFound)
					}
				}, githubapp.WithHTTPClient(&http.Client{Transport: gatedTransport{http.DefaultTransport}}))
				var checks atomic.Int32
				caller, end := context.WithCancel(testwait.Context(t))
				defer end()
				ctx := sendgate.With(caller, func(context.Context) error {
					if checks.Add(1) == gate.refuseAt {
						if gate.ends {
							end()
						}
						return errors.New("an operator stopped the merge bot's landings in acme/widgets")
					}
					return nil
				})
				err := operation.call(ctx, mergebotgithub.NewLandWrites(client, pool, &brokerGrants{}))
				if gate.refuseAt == 0 {
					if err != nil || writes.Load() != 1 || checks.Load() != 2 {
						t.Fatalf("with the gate allowing, the write answered %v after %d writes reached GitHub and %d checks; want nil, 1 and 2", err, writes.Load(), checks.Load())
					}
					return
				}
				var refused *sendgate.Refused
				if !errors.As(err, &refused) || writes.Load() != 0 || checks.Load() != gate.refuseAt {
					t.Fatalf("the write answered %v after %d writes reached GitHub and %d checks; want the refusal, 0 writes and %d checks", err, writes.Load(), checks.Load(), gate.refuseAt)
				}
				var unsentMerge *mergebot.MergeNotSent
				var unsentCheck *mergebot.CheckPostNotSent
				var refusal *mergebot.MergeRefusal
				if errors.Is(err, mergebot.ErrSendUnanswered) || errors.As(err, &unsentMerge) || errors.As(err, &unsentCheck) || errors.As(err, &refusal) {
					t.Fatalf("the write answered %v, which a caller reads as unanswered, not sent, or refused by GitHub", err)
				}
				var reserved int
				if err := pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts`).Scan(&reserved); err != nil || reserved != 0 {
					t.Fatalf("%d check write reservations remain (%v), want none after a refused write", reserved, err)
				}
			})
		}
	}
}

package mergebotgithub_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestLandWritesEndTheirRequestAtGitHubWhenTheSendEnds sends a squash merge, a stack merge and a
// merge-bot check post through the real writer to a test server in GitHub's place. The client's own
// bound of each call is the test's give-up, so before it only the send's context can end a request.
// Once the server holds the whole request, the test cancels the send's context. The server's
// request context ends, and the write answers the cancel (context.Canceled), in an error that does
// not say the request was never sent.
//
// Fails where a land write's request outlives the context of the send that made it, so that a send
// that returned, which a stop takes as proof, can still reach GitHub; or where a write cut after
// GitHub had its request is told as one that never reached GitHub, or without the cancel that lets
// SendUnlessStopped keep its record unanswered.
func TestLandWritesEndTheirRequestAtGitHubWhenTheSendEnds(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, row := range []struct {
		name, method, path string
		send               func(context.Context, mergebotgithub.LandWrites) error
	}{
		{"squash merge", http.MethodPut, "/repos/acme/widgets/pulls/7/merge", func(ctx context.Context, w mergebotgithub.LandWrites) error {
			_, err := w.SquashMerge(ctx, repo, 7, head, "", false)
			return err
		}},
		{"stack merge", http.MethodPut, "/repos/acme/widgets/pulls/8/merge-async", func(ctx context.Context, w mergebotgithub.LandWrites) error {
			_, err := w.MergeStack(ctx, repo, 8, head, "", false)
			return err
		}},
		{"check post", http.MethodPost, "/repos/acme/widgets/check-runs", func(ctx context.Context, w mergebotgithub.LandWrites) error {
			_, err := w.PostCheck(ctx, repo, githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Status: "completed", Conclusion: "success"}, nil)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, ended := make(chan struct{}, 1), make(chan error, 1)
			client := landClientForApp(t, "merge-bot-tests", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != row.method || r.URL.Path != row.path {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Errorf("read the body of %s %s: %v", r.Method, r.URL, err)
				}
				select {
				case held <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					select {
					case ended <- context.Cause(r.Context()):
					default:
					}
				case <-t.Context().Done():
				}
			}, githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- row.send(ctx, mergebotgithub.NewLandWrites(client, pool, &brokerGrants{})) }()
			testwait.Receive(t, "the test server to hold the whole request of the "+row.name, held)
			cancel()
			testwait.Receive(t, "the test server's request context to end once the send's context ended", ended)
			err := testwait.Receive(t, "the "+row.name+" to answer once its context ended", answered)
			var mergeNotSent *mergebot.MergeNotSent
			var checkNotSent *mergebot.CheckPostNotSent
			var refusal *mergebot.MergeRefusal
			if err == nil || !errors.Is(err, context.Canceled) || errors.As(err, &mergeNotSent) || errors.As(err, &checkNotSent) || errors.As(err, &refusal) {
				t.Fatalf("the %s whose request GitHub held when its context ended answered %v; want the cancel, in an error of unknown outcome", row.name, err)
			}
		})
	}
}

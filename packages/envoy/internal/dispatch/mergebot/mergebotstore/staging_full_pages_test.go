package mergebotstore_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func fullPagesOf(ctx context.Context, s *mergebotstore.Store, repo string) ([]mergebot.FullStagingPage, error) {
	var pages []mergebot.FullStagingPage
	err := s.PageFullStagings(ctx, repo, func(p mergebot.FullStagingPage) { pages = append(pages, p) })
	return pages, err
}

// A staging that ends full (EndFullStaging) owes one ERROR line, and PageFullStagings gives it once,
// with the staging, the push it ended at and its reason, and not again at the next call. A full end
// that the store refuses owes none, and so does an end of another cause.
func TestAFullEndOwesOnePageThatIsGivenOnce(t *testing.T) {
	t.Parallel()
	fullResult := func(t *testing.T, p *store.Pool, g mergebot.Staging) {
		t.Helper()
		appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: "none",
			ServiceFull: true, Reason: fullReason}, "1 minute")
	}
	for _, tc := range []struct {
		name  string
		write func(*testing.T, *store.Pool, mergebot.Staging)
		end   func(*testing.T, *mergebotstore.Store, mergebot.Staging) (bool, error)
		ended bool
		pages int
	}{
		{name: "a committed full end", write: fullResult, end: endFull, ended: true, pages: 1},
		{name: "a refused full end", end: endFull},
		{name: "control: a passing end", end: func(t *testing.T, s *mergebotstore.Store, g mergebot.Staging) (bool, error) {
			return s.EndStaging(t.Context(), g.Repo, g.ID, 1, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeStage)
		}, ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, p, g := sentBuildStaging(t)
			if tc.write != nil {
				tc.write(t, p, g)
			}
			if ended, err := tc.end(t, s, g); ended != tc.ended || err != nil {
				t.Fatalf("the end answered %t, %v; want %t", ended, err, tc.ended)
			}
			pages, err := fullPagesOf(t.Context(), s, g.Repo)
			if err != nil || len(pages) != tc.pages {
				t.Fatalf("the pages are %+v, %v; want %d", pages, err, tc.pages)
			}
			if tc.pages > 0 && (pages[0].Staging != g.ID || pages[0].Push != 1 || pages[0].Reason != fullReason) {
				t.Fatalf("the page is %+v; want staging %s, push 1 and the full result's reason %q", pages[0], g.ID, fullReason)
			}
			if again, err := fullPagesOf(t.Context(), s, g.Repo); err != nil || len(again) != 0 {
				t.Fatalf("the next call gave %+v, %v; want no page", again, err)
			}
		})
	}
}

// A page whose transaction does not commit stays owed: the next call, as of another process, gives
// it again. A call that runs while another call holds the page gives nothing, and after that call
// commits the page is given.
func TestAFullPageIsGivenAtLeastOnceAndByOneCallAtATime(t *testing.T) {
	t.Parallel()
	owed := func(t *testing.T) (*mergebotstore.Store, mergebot.Staging) {
		t.Helper()
		s, p, g := sentBuildStaging(t)
		appendAged(t, p, mergebot.BuildEvent{Repo: g.Repo, Staging: g.ID, Push: 1, Kind: mergebot.BuildResult, Result: "none",
			ServiceFull: true, Reason: fullReason}, "1 minute")
		if ended, err := endFull(t, s, g); !ended || err != nil {
			t.Fatalf("the full end answered %t, %v; want it ended", ended, err)
		}
		return s, g
	}
	t.Run("a transaction that does not commit", func(t *testing.T) {
		t.Parallel()
		s, g := owed(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var cancelled []mergebot.FullStagingPage
		err := s.PageFullStagings(ctx, g.Repo, func(p mergebot.FullStagingPage) {
			cancelled = append(cancelled, p)
			cancel()
		})
		if err == nil || len(cancelled) != 1 {
			t.Fatalf("the call whose context ended gave %+v and answered %v; want the page and an error", cancelled, err)
		}
		again, err := fullPagesOf(t.Context(), s, g.Repo)
		if err != nil || len(again) != 1 || again[0].Staging != g.ID {
			t.Fatalf("the next call gave %+v, %v; want the page again", again, err)
		}
		if after, err := fullPagesOf(t.Context(), s, g.Repo); err != nil || len(after) != 0 {
			t.Fatalf("control: a call after the commit gave %+v, %v; want none", after, err)
		}
	})
	t.Run("two calls at once", func(t *testing.T) {
		t.Parallel()
		s, g := owed(t)
		holding, release := make(chan struct{}), make(chan struct{})
		var first []mergebot.FullStagingPage
		done := make(chan error, 1)
		go func() {
			done <- s.PageFullStagings(t.Context(), g.Repo, func(p mergebot.FullStagingPage) {
				first = append(first, p)
				if len(first) == 1 {
					close(holding)
					<-release
				}
			})
		}()
		select {
		case <-holding:
		case err := <-done:
			t.Fatalf("the first call ended with %+v, %v before it gave a page", first, err)
		}
		second, err := fullPagesOf(t.Context(), s, g.Repo)
		close(release)
		if firstErr := <-done; firstErr != nil || len(first) != 1 {
			t.Fatalf("the first call gave %+v, %v; want the page", first, firstErr)
		}
		if err != nil || len(second) != 0 {
			t.Fatalf("the call beside it gave %+v, %v; want none", second, err)
		}
		if after, err := fullPagesOf(t.Context(), s, g.Repo); err != nil || len(after) != 0 {
			t.Fatalf("a call after both gave %+v, %v; want none", after, err)
		}
	})
}

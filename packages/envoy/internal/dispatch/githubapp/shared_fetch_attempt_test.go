package githubapp

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestASharedFetchHoldsOnlyTheAttemptThatStartedIt(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	for _, place := range []struct {
		name  string
		under func(context.Context) context.Context
	}{
		{"in the attempt", func(ctx context.Context) context.Context { return ctx }},
		{"beside the attempt", store.AsideFromRequest},
	} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				client, err := New(&auth.AppConfig{ClientID: "Iv1.heldfetch", PEM: pemText}, "https://github.test")
				if err != nil || client == nil {
					t.Fatalf("new client: %v", err)
				}
				finish := make(chan struct{})
				leave := func(caller string, attemptCtx context.Context) {
					t.Helper()
					ctx, cancel := context.WithTimeout(place.under(attemptCtx), time.Second)
					defer cancel()
					if _, err := client.repositories.get(ctx, "acme/web", installationLookupCalls, func(context.Context) (int64, error) {
						<-finish
						return 7, nil
					}); !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("the %s left the held fetch with %v, want its own deadline", caller, err)
					}
				}
				starterCtx, starter := store.WithAttempt(context.Background())
				joinerCtx, joiner := store.WithAttempt(context.Background())
				leave("starter", starterCtx)
				leave("joiner", joinerCtx)
				if held := starter.Durable(); len(held) != 1 {
					t.Errorf("the attempt whose fetch still runs may be followed by another: %q", held)
				}
				if held := joiner.Durable(); len(held) != 0 {
					t.Errorf("the attempt that joined another's fetch is held by %q", held)
				}
				close(finish)
				synctest.Wait()
				if held := starter.Durable(); len(held) != 0 {
					t.Errorf("the attempt whose fetch ended is still held by %q", held)
				}
			})
		})
	}
}

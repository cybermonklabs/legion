package githubapp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// stopsClient is a client of a fake GitHub that answer answers first, with meterToken registered
// as meterInstallation's and limits, where not nil, as its shared holds.
func stopsClient(t *testing.T, limits Limits, answer func(w http.ResponseWriter, r *http.Request, arrival int) bool) (*Client, *meterGitHub) {
	t.Helper()
	github := newMeterGitHub()
	github.answer = answer
	base := githubtest.Server(t, githubtest.Spec{Handle: github.handle})
	_, pemText := githubtest.Key(t)
	options := []Option{WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))}
	if limits != nil {
		options = append(options, WithLimits(limits))
	}
	client, err := New(&auth.AppConfig{ClientID: "Iv1.stops", PEM: pemText}, base, options...)
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	client.RegisterInstallationToken(meterToken, meterInstallation, time.Now().Add(time.Hour))
	return client, github
}

// writePrimaryLimit answers a primary rate limit of resource at status, with every header GitHub
// sends and body, cut off where cut is set.
func writePrimaryLimit(w http.ResponseWriter, status int, resource, body string, cut bool) {
	w.Header().Set("X-RateLimit-Limit", "5000")
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("X-RateLimit-Used", "5000")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10))
	w.Header().Set("X-RateLimit-Resource", resource)
	writeAnswer(w, status, body, cut)
}

func writeAnswer(w http.ResponseWriter, status int, body string, cut bool) {
	if cut {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)+100))
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

const cutSecondaryLimit = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again.","documentation_url":"https://docs.gi`

// requireRefusal fails t unless the register holds a refusal under want's key, with its reason
// and Sent, and its Wait where want names one.
func requireRefusal(t *testing.T, stops *githubreads.Stops, want githubreads.Refusal) {
	t.Helper()
	for _, r := range stops.Refusals() {
		if r.Key == want.Key && r.Reason == want.Reason && r.Sent == want.Sent && (want.Wait == 0 || r.Wait == want.Wait) {
			return
		}
	}
	t.Fatalf("the register's refusals are %+v; want one with key %d, reason %q, sent %t, wait %v",
		stops.Refusals(), want.Key, want.Reason, want.Sent, want.Wait)
}

// Each refusal of a request made with an installation's token reaches the pass's stop register
// with that installation's key where it is classified: a limit GitHub answered, at any status,
// cut off or whole, REST or GraphQL, and a hold read before sending, whatever its scope.
func TestEachRefusalReachesTheStopRegisterWithItsInstallation(t *testing.T) {
	limited := githubreads.Refusal{Key: meterInstallation, Reason: githubreads.ReasonRateLimited, Sent: true}
	held := githubreads.Refusal{Key: meterInstallation, Reason: githubreads.ReasonHeld}
	t.Run("raw check run read, 403 with no requests remaining", func(t *testing.T) {
		client, _ := stopsClient(t, nil, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			writePrimaryLimit(w, http.StatusForbidden, "core", `{"message":"API rate limit exceeded for installation ID 4242."}`, false)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		if _, _, err := client.CheckRunJSON(ctx, meterToken, "o", "r", 1); err == nil {
			t.Fatal("a rate-limited check run read answered no error")
		}
		requireRefusal(t, stops, limited)
	})
	t.Run("control: a 403 with no limit evidence is an answer", func(t *testing.T) {
		client, _ := stopsClient(t, nil, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			writeAnswer(w, http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, false)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		if _, status, err := client.CheckRunJSON(ctx, meterToken, "o", "r", 1); err != nil || status != http.StatusForbidden {
			t.Fatalf("a 403 with no limit evidence answered status %d, %v; want the 403 as data", status, err)
		}
		if refusals := stops.Refusals(); len(refusals) != 0 {
			t.Fatalf("a 403 with no limit evidence left refusals %+v, want none", refusals)
		}
	})
	t.Run("429 with Retry-After and its body cut off", func(t *testing.T) {
		limits := &holdingLimits{}
		client, _ := stopsClient(t, limits, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			w.Header().Set("Retry-After", "120")
			writeAnswer(w, http.StatusTooManyRequests, `{"message":"Too many`, true)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _ = client.CheckRunJSON(ctx, meterToken, "o", "r", 1)
		want := limited
		want.Wait = 120 * time.Second
		requireRefusal(t, stops, want)
		if wait, ok := limits.recordedWait(InstallationScope(meterInstallation)); !ok || wait != 120*time.Second {
			t.Fatalf("the cut-off 429 recorded hold %v (%t), want 120 s under the installation", wait, ok)
		}
	})
	t.Run("429 with no headers", func(t *testing.T) {
		client, _ := stopsClient(t, nil, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			writeAnswer(w, http.StatusTooManyRequests, "", false)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _ = client.CheckRunJSON(ctx, meterToken, "o", "r", 1)
		want := limited
		want.Wait = time.Minute
		requireRefusal(t, stops, want)
	})
	t.Run("REST hold read before sending", func(t *testing.T) {
		client, github := stopsClient(t, &holdingLimits{held: InstallationScope(meterInstallation)}, nil)
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _ = client.CheckRunJSON(ctx, meterToken, "o", "r", 1)
		requireRefusal(t, stops, held)
		if n := github.total(); n != 0 {
			t.Fatalf("a held read reached GitHub %d times", n)
		}
	})
	t.Run("GraphQL 403 with limit headers and its body cut off", func(t *testing.T) {
		limits := &holdingLimits{}
		client, _ := stopsClient(t, limits, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			writePrimaryLimit(w, http.StatusForbidden, "graphql", `{"message":"API rate limit exceeded`, true)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.GraphQL(ctx, meterToken, statusContextQuery, map[string]any{})
		requireRefusal(t, stops, limited)
		if len(limits.recordedScopes()) == 0 {
			t.Fatal("the cut-off GraphQL limit recorded no hold")
		}
	})
	t.Run("GraphQL 403 whose cut-off body alone names a secondary limit", func(t *testing.T) {
		limits := &holdingLimits{}
		client, _ := stopsClient(t, limits, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			writeAnswer(w, http.StatusForbidden, cutSecondaryLimit, true)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.GraphQL(ctx, meterToken, statusContextQuery, map[string]any{})
		requireRefusal(t, stops, limited)
		if len(limits.recordedScopes()) == 0 {
			t.Fatal("the body-only secondary limit recorded no hold")
		}
	})
	t.Run("GraphQL first preflight held on the App's GraphQL scope", func(t *testing.T) {
		client, github := stopsClient(t, &holdingLimits{held: GraphQLScope}, nil)
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.GraphQL(ctx, meterToken, statusContextQuery, map[string]any{})
		requireRefusal(t, stops, held)
		if n := github.total(); n != 0 {
			t.Fatalf("a held query reached GitHub %d times", n)
		}
	})
	t.Run("GraphQL send held on the installation's shared scope", func(t *testing.T) {
		client, github := stopsClient(t, &holdingLimits{held: InstallationScope(meterInstallation)}, nil)
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.GraphQL(ctx, meterToken, statusContextQuery, map[string]any{})
		requireRefusal(t, stops, held)
		if n := github.total(); n != 0 {
			t.Fatalf("a held query reached GitHub %d times", n)
		}
	})
	t.Run("GraphQL 403 with limit headers from a client with no shared holds", func(t *testing.T) {
		client, _ := stopsClient(t, nil, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			writePrimaryLimit(w, http.StatusForbidden, "graphql", `{"message":"API rate limit exceeded for installation ID 4242."}`, false)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.GraphQL(ctx, meterToken, statusContextQuery, map[string]any{})
		requireRefusal(t, stops, limited)
	})
}

// rememberingLimits is the shared ledger that holds each scope for the wait last recorded under
// it.
type rememberingLimits struct{ *holdingLimits }

func (l rememberingLimits) Wait(_ context.Context, scope string) (time.Duration, time.Time, error) {
	if wait, ok := l.recordedWait(scope); ok {
		return wait, time.Now(), nil
	}
	return 0, time.Time{}, nil
}

func (l rememberingLimits) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	return l.Wait(ctx, scope)
}

// A request that follows a refusal inside the wait it recorded reaches no GitHub, and is the
// installation's held refusal in the register: for a limit GitHub answered whole over REST, and
// for one only a GraphQL answer's cut-off body named.
func TestAFollowingRequestInsideARecordedWaitReachesNoGitHub(t *testing.T) {
	held := githubreads.Refusal{Key: meterInstallation, Reason: githubreads.ReasonHeld}
	t.Run("REST", func(t *testing.T) {
		client, github := stopsClient(t, rememberingLimits{&holdingLimits{}}, func(w http.ResponseWriter, r *http.Request, _ int) bool {
			writePrimaryLimit(w, http.StatusForbidden, "core", `{"message":"API rate limit exceeded for installation ID 4242."}`, false)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _ = client.CheckRunJSON(ctx, meterToken, "o", "r", 1)
		_, _, _ = client.CheckRunJSON(ctx, meterToken, "o", "r", 5)
		if n := github.count("/repos/o/r/check-runs/5"); n != 0 {
			t.Fatalf("the following read reached GitHub %d times inside the recorded wait", n)
		}
		requireRefusal(t, stops, held)
	})
	t.Run("GraphQL", func(t *testing.T) {
		client, github := stopsClient(t, rememberingLimits{&holdingLimits{}}, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
			writeAnswer(w, http.StatusForbidden, cutSecondaryLimit, true)
			return true
		})
		ctx, stops := githubreads.WithStops(t.Context())
		_, _, _, _ = client.GraphQL(ctx, meterToken, statusContextQuery, map[string]any{})
		_, _, _, _ = client.GraphQL(ctx, meterToken, statusContextQuery, map[string]any{})
		if n := github.count("/graphql"); n != 1 {
			t.Fatalf("two queries reached GitHub %d times; want the first alone, inside the wait it recorded", n)
		}
		requireRefusal(t, stops, held)
	})
}

// unrecordedLimits is the shared ledger that writes no hold.
type unrecordedLimits struct{ *holdingLimits }

func (unrecordedLimits) Record(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, errors.New("the holds table is unreachable")
}

func (unrecordedLimits) RecordRESTPrimary(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, errors.New("the holds table is unreachable")
}

// A limit GitHub answered that the shared holds did not take is counted under its installation
// in the register, for the pass log's hold_record_failed.
func TestALimitTheHoldsDidNotTakeIsCounted(t *testing.T) {
	client, _ := stopsClient(t, unrecordedLimits{&holdingLimits{}}, func(w http.ResponseWriter, _ *http.Request, _ int) bool {
		writePrimaryLimit(w, http.StatusForbidden, "core", `{"message":"API rate limit exceeded for installation ID 4242."}`, false)
		return true
	})
	ctx, stops := githubreads.WithStops(t.Context())
	_, _, _ = client.CheckRunJSON(ctx, meterToken, "o", "r", 1)
	if failed := stops.HoldRecordFailed(); failed[meterInstallation] != 1 {
		t.Fatalf("the register counts holds not written %v, want 1 under installation %d", failed, meterInstallation)
	}
}

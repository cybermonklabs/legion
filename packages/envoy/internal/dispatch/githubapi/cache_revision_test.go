package githubapi

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// Where only receipts that the listener stored before their copies hold a head (first receipts), the
// stored facts name the head's revision (HeldHeadFacts), and the proxy reads GitHub as main's does at
// main's receipt. Such a receipt can stay where the listener ended between its two receipts, so the
// proxy keeps GitHub's answer under the revision, past its fresh window, with no request, until a
// receipt or a copy changes the head and replaces the revision. An answer of the same commit that
// changed (stales) is read again under any revision.
// Controls: with no revision, a read past the fresh window asks GitHub again (the counter sees the
// request), as main's proxy does; within the window a read asks nothing.
// Mutants: readKept ignores the revision (a read per window; fails); an entry keeps the revision of
// an earlier read (the new revision's answer is not asked; fails); a stale entry is kept under its
// revision (fails).
func TestAHeldHeadsAnswerIsKeptWhileItsRevisionStands(t *testing.T) {
	t.Parallel()
	start := time.Now()
	at := start
	cache := newResponseCache()
	cache.clock = func() time.Time { return at }
	key := responseKey{path: "/repos/acme/web/commits/0123/check-runs"}
	asks := 0
	ask := func(step, revision, want string) {
		t.Helper()
		got, err := cache.readKept(t.Context(), key, revision, nil, func(context.Context, string) (proxyResponse, error) {
			asks++
			return proxyResponse{body: []byte(want), status: http.StatusOK}, nil
		})
		if err != nil || string(got.body) != want {
			t.Fatalf("%s: answered %q, %v; want %q", step, got.body, err, want)
		}
	}
	wantAsks := func(step string, want int) {
		t.Helper()
		if asks != want {
			t.Errorf("%s: the proxy asked GitHub %d times, want %d", step, asks, want)
		}
	}

	ask("the first read of the held head", "ci_head_evidence 3", "held")
	wantAsks("the first read of the held head", 1)
	for _, later := range []time.Duration{2 * proxyFreshWindow, time.Hour, 72 * time.Hour} {
		at = start.Add(later)
		ask("a later read under the same revision", "ci_head_evidence 3", "held")
	}
	wantAsks("reads under the same revision, past the fresh window", 1)

	at = start.Add(73 * time.Hour)
	ask("a read once a receipt or a copy changed the head", "ci_head_evidence 4", "changed")
	wantAsks("a read under a new revision", 2)
	at = at.Add(2 * proxyFreshWindow)
	ask("a later read under the new revision", "ci_head_evidence 4", "changed")
	wantAsks("a later read under the new revision", 2)

	at = at.Add(2 * proxyFreshWindow)
	ask("control: a read with no revision past the fresh window", "", "unheld")
	wantAsks("control: a read with no revision past the fresh window", 3)
	ask("control: a read with no revision within the fresh window", "", "unheld")
	wantAsks("control: a read with no revision within the fresh window", 3)
	at = at.Add(2 * proxyFreshWindow)
	ask("a read under the revision after a read with none validated the entry", "ci_head_evidence 4", "asked again")
	wantAsks("a read under the revision after a read with none validated the entry", 4)

	cache.mu.Lock()
	cache.entries[key].Value.(*cachedResponse).stale = true
	cache.mu.Unlock()
	at = at.Add(time.Second)
	ask("a read of a stale entry under its revision", "ci_head_evidence 4", "fresh")
	wantAsks("a read of a stale entry under its revision", 5)
}

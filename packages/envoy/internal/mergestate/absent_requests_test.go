package mergestate

import (
	"context"
	"fmt"
	"testing"
	"time"
)

const unknownThenAbsentMain = 6

// A subscribed pull request's merge state is UNKNOWN until its repository's installation is gone,
// and an event of the pull request comes every 30 seconds. After an installation lookup confirms
// the absence, the reader waits UnresolvedWait between lookups, as main's reader does: the
// events, and the UNKNOWN answers before the absence, do not shorten the wait. Main's reader sends
// 6 requests in that hour, all installation lookups.
func TestAnEventDoesNotShortenTheWaitAfterAConfirmedAbsence(t *testing.T) {
	t.Parallel()
	const gone, window = 40 * time.Minute, time.Hour
	r := newPacedRig(t, testPR)
	lookups := 0
	r.reader.Installation = func(ctx context.Context, owner, repo string) (int64, error) {
		lookups++
		if r.at() >= gone {
			return 0, fmt.Errorf("%w: 404", ErrNoInstalledRepository)
		}
		return byOwner(ctx, owner, repo)
	}
	r.answer = func(pulls []PullRequest) (Read, error) { return r.all(pulls, Unknown), nil }
	l := rigListener(r, staticSubscribers{testPR: {"s1"}})
	var queries, asked int
	for r.at() < gone+window {
		if r.at() == gone {
			queries, asked = len(r.queries), lookups
		}
		r.now = r.now.Add(PassInterval)
		r.reader.Pass(t.Context())
		if r.at()%ScanInterval != 0 {
			continue
		}
		if err := l.Scan(); err != nil {
			t.Fatal(err)
		}
		if r.at() > gone {
			if err := l.Observe(t.Context(), "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
				t.Fatal(err)
			}
		}
	}
	read, looked := len(r.queries)-queries, lookups-asked
	if asked == 0 || queries == 0 {
		t.Fatalf("control: before the absence the reader sent %d queries and %d lookups, want some of each", queries, asked)
	}
	if looked == 0 {
		t.Fatalf("control: after the absence the reader looked up the installation %d times, want the absence confirmed", looked)
	}
	t.Logf("requests path=%q from=%s until=%s queries=%d lookups=%d total=%d; before the absence queries=%d lookups=%d",
		"unknown-then-absent-1h", gone, r.at(), read, looked, read+looked, queries, asked)
	if read+looked > unknownThenAbsentMain {
		t.Errorf("after the absence the reader sent %d requests in %s, over main's %d", read+looked, window, unknownThenAbsentMain)
	}
}

package mergebot

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

type failingWatchedGroupReads struct {
	GitHubReads
	calls int
}

func (r *failingWatchedGroupReads) MergeGroupRuns(context.Context, string, string) ([]GroupRun, error) {
	r.calls++
	return nil, errors.New("controlled permanent group-runs read failure")
}

func TestWatchedGroupReadFailuresExpireAtOutcomeReach(t *testing.T) {
	for _, tc := range []struct {
		name            string
		age             time.Duration
		active, waiting bool
		keep            bool
	}{
		{name: "inside reach keeps retrying", age: OutcomeReach - time.Second, keep: true},
		{name: "at reach expires", age: OutcomeReach},
		{name: "past reach expires", age: OutcomeReach + time.Second},
		{name: "active group remains watched", age: OutcomeReach + time.Second, active: true, keep: true},
		{name: "pending head still needs group", age: OutcomeReach + time.Second, waiting: true, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
			state := &outcomeState{
				groups: map[string]watchedGroup{"watched": {seen: now.Add(-tc.age)}},
				budget: outcomeReadBudget{left: OutcomeReadsPerStep},
			}
			if tc.active {
				state.read.Groups = []QueueGroup{{GroupSHA: "watched"}}
			}
			if tc.waiting {
				state.ended = []endedHead{{group: "watched"}}
			}
			reads := &failingWatchedGroupReads{}
			var logs logtest.Buffer
			bot := &Bot{GitHub: reads, Log: slog.New(slog.NewTextHandler(&logs, nil))}
			bot.watchGroups(t.Context(), "acme/widgets", now, state, map[string]groupRunRead{})
			if _, held := state.groups["watched"]; held != tc.keep {
				t.Fatalf("permanent read error kept group=%t, want %t at age %s; logs=%s", held, tc.keep, tc.age, &logs)
			}
			expiredUnread := strings.Contains(logs.String(), "watched group expired unread")
			if expiredUnread == tc.keep {
				t.Fatalf("unread expiry log=%t, want %t; logs=%s", expiredUnread, !tc.keep, &logs)
			}
			if !tc.keep && (!strings.Contains(logs.String(), "repo=acme/widgets") || !strings.Contains(logs.String(), "group=watched")) {
				t.Fatalf("expiry log omitted its repository or group: %s", &logs)
			}
			// The next claim must not read a retired group again. A retained
			// group still gets exactly one read under the existing policy.
			state.budget = outcomeReadBudget{left: OutcomeReadsPerStep}
			bot.watchGroups(t.Context(), "acme/widgets", now, state, map[string]groupRunRead{})
			wantReads := 1
			if tc.keep {
				wantReads = 2
			}
			if reads.calls != wantReads {
				t.Fatalf("group-runs reads=%d, want %d", reads.calls, wantReads)
			}
		})
	}
}

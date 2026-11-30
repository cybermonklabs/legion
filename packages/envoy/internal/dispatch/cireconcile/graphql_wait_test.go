package cireconcile

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// The CI reconcile's wait at its own budget, through the one formula every GraphQL reader waits
// by (githubapp.GraphQLWait, whose own tests hold it to other budgets): at 30 seconds of every 60
// a query is followed by a wait of its own length, and no query is long enough to overflow it.
func TestGraphQLWaitDoesNotOverflow(t *testing.T) {
	t.Parallel()
	const maxDuration = time.Duration(1<<63 - 1)
	const firstOverflow = time.Duration(int64(maxDuration)/int64(time.Minute-GraphQLTimePerMinute) + 1)
	for _, took := range []time.Duration{150 * time.Millisecond, firstOverflow - 1, firstOverflow, time.Second, maxDuration} {
		t.Run(took.String(), func(t *testing.T) {
			if got, want := githubapp.GraphQLWait(took, GraphQLTimePerMinute), took; got != want {
				t.Errorf("GraphQLWait(%s, %s) = %s, want %s under the 30s-per-minute budget", took, GraphQLTimePerMinute, got, want)
			}
		})
	}
}

func TestGraphQLWaitMatchesItsBudgetAcrossAMinute(t *testing.T) {
	t.Parallel()
	const processing = int64(GraphQLTimePerMinute / time.Second)
	const waiting = int64((time.Minute - GraphQLTimePerMinute) / time.Second)
	mismatches := 0
	var firstTook, firstGot, firstWant time.Duration
	for took := time.Millisecond; took <= time.Minute; took += time.Millisecond {
		// Integer seconds make the independent multiplication safe throughout this sweep.
		want := time.Duration(int64(took) * waiting / processing)
		if got := githubapp.GraphQLWait(took, GraphQLTimePerMinute); got != want {
			if mismatches == 0 {
				firstTook, firstGot, firstWant = took, got, want
			}
			mismatches++
		}
	}
	if mismatches != 0 {
		t.Fatalf("%d of 60000 waits differ from the budget; first GraphQLWait(%s) = %s, want %s", mismatches, firstTook, firstGot, firstWant)
	}
}

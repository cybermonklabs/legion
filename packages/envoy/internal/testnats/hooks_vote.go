//go:build odatrace

package testnats

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// VoteRequest is a vote request one server's copy of a Raft group is about to judge
// (processVoteRequest), in that group's own goroutine and before it takes the group's lock.
// Event.Kind carries the group's name. A hold here keeps that copy from granting a vote, or
// judging any later request of the group, while the rest of the server goes on.
const VoteRequest Point = "vote.request"

// firstElectionHold is how long HoldFirstStreamElection holds a new stream's first election.
const firstElectionHold = 45 * time.Second

// HoldFirstStreamElection arms two holds at VoteRequest for the Raft group of a stream created
// after it, so that group elects no leader while they hold, and releases both firstElectionHold
// after the first is reached, on its own timer. It waits for nothing. The returned func logs, with
// what, the time since the holds were armed and since the first was reached.
func HoldFirstStreamElection(t testing.TB) func(what string) {
	t.Helper()
	hooks := Hook(t)
	newStream := Where("a vote request of a stream's Raft group", func(e Event) bool { return strings.HasPrefix(e.Kind, "S-") })
	votes := []*Hold{hooks.Hold(VoteRequest, newStream), hooks.Hold(VoteRequest, newStream)}
	armed := time.Now()
	var mu sync.Mutex
	var first time.Time
	var reached []string
	var release *time.Timer
	for _, vote := range votes {
		SetOnReached(vote, func() {
			mu.Lock()
			defer mu.Unlock()
			reached = append(reached, fmt.Sprintf("%s on %s at %s", vote.event.Kind, vote.event.Server, time.Since(armed).Round(time.Millisecond)))
			if !first.IsZero() {
				return
			}
			first = time.Now()
			release = time.AfterFunc(firstElectionHold, func() {
				for _, v := range votes {
					v.Release()
				}
				fmt.Printf("C-126: released the held votes %s after the first was reached, %s after they were armed\n",
					time.Since(first).Round(time.Millisecond), time.Since(armed).Round(time.Millisecond))
			})
		})
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if release != nil {
			release.Stop()
		}
	})
	return func(what string) {
		mu.Lock()
		defer mu.Unlock()
		since := "no vote reached yet"
		if !first.IsZero() {
			since = time.Since(first).Round(time.Millisecond).String() + " after the first vote was reached"
		}
		t.Logf("C-126: %s returned %s after the holds were armed, %s; votes held: %v", what, time.Since(armed).Round(time.Millisecond), since, reached)
	}
}

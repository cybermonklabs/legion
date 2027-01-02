//go:build natslive

package main

import (
	"testing"
	"time"
)

func TestKilled(t *testing.T) {
	t.Parallel()
	const ownTopic, oneMore = "notifications.dispatch.issue.ACME.>", "notifications.dispatch.issue.BETA.>"
	for name, wait := range map[string]time.Duration{"at once": 0, "after 20 s": 20 * time.Second} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := startEnvoy(t)
			first, second := newReceiver(t, "killed"), newReceiver(t, "killed")
			e.startsFollowing(t, first, ownTopic)
			first.awaits(t, "the gap of its first start", func() bool { return len(first.taken("gap")) > 0 })
			second.set(func(post) bool { return false }, nil)
			newer := e.startsFollowing(t, second, ownTopic, oneMore)
			second.awaits(t, "a gap that it refuses", func() bool { return len(second.gaps()) > 0 })
			newer.isKilled(t)
			time.Sleep(wait)
			t.Logf("RESULT %s: the list at the return: %q", name, e.listOf(t, programOf(t, first.account)))
			second.set(nil, nil)
			e.startsFollowing(t, second, ownTopic, oneMore)
			time.Sleep(20 * time.Second)
			t.Logf("RESULT %s: gaps taken by the new version after the return: %d", name, len(second.taken("gap")))
		})
	}
}

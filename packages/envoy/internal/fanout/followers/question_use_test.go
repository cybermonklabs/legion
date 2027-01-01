//go:build natslive

package followers

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestUseTheQuestion(t *testing.T) {
	r := newRig(t, newMemory(0, 1, 2, 3), newMemory(4, 5, 6, 7))
	for slice := range 8 {
		r.list(listOf(sessionOf(slice, "own"), owner, []string{"OPEN"}, []string{"notifications.dispatch.issue.>", topic}))
	}
	client, err := envoybus.ConnectDispatchFanout("use", []string{strings.Replace(r.uri, "nats://", "nats://asker:asker@", 1)}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ask := func(what, topic string) {
		began := time.Now()
		known, err := client.Followers(testwait.Context(t), topic)
		t.Logf("%s: %s\n  followers %v\n  incomplete %t\n  error %T %v", what, time.Since(began).Round(time.Millisecond), known.Followers, known.Incomplete, err, err)
	}
	ask("the first question, which waits for the connection", topic)
	state, words := client.ReplyState()
	t.Logf("replies %s %q, confirmed %t", state, words, client.WasConfirmed())
	ask("a wildcard topic", "notifications.dispatch.issue.*")
	ask("no topic", "")
	ask("a topic that nobody follows", "notifications.dispatch.issue.OPEN-3")
	r.servers[1].Close()
	r.servers = r.servers[:1]
	ask("one process stopped", topic)
	r.servers[0].Close()
	r.servers = nil
	ask("every process stopped", topic)
	client.Close()
	ask("a closed client", topic)
}

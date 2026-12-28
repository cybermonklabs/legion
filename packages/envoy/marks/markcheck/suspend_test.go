//go:build natslive

package markcheck_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/marks"
	"os"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestSuspend(t *testing.T) {
	w := startWorld(t)

	t.Run("1 an agent whose mail waits is frozen only by its second mark", func(t *testing.T) {
		c := w.begin(t)
		a := c.agent("a1", statement{topics: []string{"news"}})
		c.holdsRole("a1", "lead")
		a.set(func(a *agent) { a.leaves = true })
		w.publishes(topicPrefix+"news", "one")
		w.publishes(topicPrefix+"news", "two")
		c.sends("lead", "three")
		c.owns(a)
		c.owner.suspends("a1")
		testwait.Eventually(t, "the owner gives the suspend up", func() bool {
			e := c.owner.book.see("a1")
			return len(e.ids) == 1 && e.state == isRunning
		})
		require.False(t, a.frozen())
		testwait.Eventually(t, "the mark has ended", func() bool { standing, _ := w.standing(ownerA, "a1"); return standing == marks.Ended })
		a.set(func(a *agent) { a.leaves = false })
		testwait.Eventually(t, "the agent has its mail", func() bool { return a.has("one") && a.has("two") })
		c.takes("lead", "three")
		c.freezes("a1")
		require.Len(t, c.owner.book.see("a1").ids, 2)
	})
}

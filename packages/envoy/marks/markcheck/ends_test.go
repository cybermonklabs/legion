//go:build natslive

package markcheck_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

func (c *rigCase) sleepers(sessions ...string) {
	c.t.Helper()
	var agents []*agent
	for _, session := range sessions {
		agents = append(agents, c.agent(session, statement{}))
		c.holdsRole(session, roleOf(session))
	}
	c.owns(agents...)
	c.freezes(sessions...)
	c.keepsRoles(sessions...)
}

func (c *rigCase) startedBy(reason string, sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		require.Equal(c.t, reason, c.ended(session).Reason)
		testwait.Eventually(c.t, "the owner starts "+session, func() bool { return !c.agents[session].frozen() })
	}
}

func TestEnds(t *testing.T) {
	operatorsProgram(t)
	w := startWorld(t)

	t.Run("1 ends while fan-out runs", func(t *testing.T) {
		c := w.begin(t)
		c.sleepers("a1", "a2", "a3")
		c.owner.resumes("a1")
		c.operates("marks", "end", ownerA, "a2")
		require.Equal(t, native.MarkEndOperator, c.ended("a2").Reason)
		c.movesBack("a3")
		c.startedBy(native.MarkEndResumed, "a1")
		c.startedBy(native.MarkEndOperator, "a2")
		c.startedBy(native.MarkEndMoved, "a3")
		c.losesRoles("a1", "a2", "a3")
	})

	t.Run("1 ends while fan-out is stopped", func(t *testing.T) {
		c := w.begin(t)
		c.sleepers("a1", "a2", "a3")
		c.fanout.ends()
		c.movesBack("a3")
		c.owner.resumes("a1")
		c.operates("marks", "end", ownerA, "a2")
		c.startedBy(native.MarkEndResumed, "a1")
		c.startedBy(native.MarkEndOperator, "a2")
		c.losesRoles("a1", "a2")
		standing, _ := c.standing(ownerA, "a3")
		require.Equal(t, marks.Stands, standing)
		c.keepsRoles("a3")
		c.fanout = c.startFanout("fanout-2", 0, 1)
		c.startedBy(native.MarkEndMoved, "a3")
		c.losesRoles("a3")
	})

	t.Run("1 the operator ends a mark while both services are stopped", func(t *testing.T) {
		c := w.begin(t)
		c.sleepers("a1")
		c.fanout.ends()
		c.reads.isOff.Store(true)
		c.operates("marks", "end", ownerA, "a1")
		c.startedBy(native.MarkEndOperator, "a1")
		c.losesRoles("a1")
	})

	t.Run("2 a session's own end while fan-out is stopped", func(t *testing.T) {
		brief := *w
		brief.ages.log, brief.ages.renew = 4*time.Second, time.Second
		c := brief.begin(t)
		c.sleepers("a1", "b1")
		c.owner.ends()
		c.fanout.ends()
		c.agents["a1"].endsSession()
		c.agents["b1"].endsSession()
		ended := time.Now()
		standing, _ := c.standing(ownerA, "a1")
		require.Equal(t, marks.Stands, standing)
		c.keepsRoles("a1", "b1")
		c.fanout = c.startFanout("fanout-2", 0)
		require.Equal(t, native.MarkEndSession, c.ended("a1").Reason)
		c.losesRoles("a1")
		time.Sleep(time.Until(ended.Add(c.ages.log + time.Second)))
		late := c.startFanout("fanout-3", 1)
		testwait.Eventually(t, "the late slice has its state", func() bool { _, isKnown := late.slices[1].Newest("b1"); return isKnown })
		time.Sleep(4 * c.ages.pass)
		standing, _ = c.standing(ownerA, "b1")
		require.Equal(t, marks.Stands, standing, "nobody knows of the end any more")
		c.keepsRoles("b1")
		c.operates("marks", "end", ownerA, "b1")
		require.Equal(t, native.MarkEndOperator, c.ended("b1").Reason)
		c.losesRoles("b1")
	})

	t.Run("3 and 4 the end of an earlier agent of the session", func(t *testing.T) {
		c := w.begin(t)
		former := c.agent("a1", statement{})
		c.copied("a1")
		reached, release := c.hold("fanout-1 copies in slice 0")
		former.endsSession()
		reached()
		former.process.ends()
		next := c.agent("a1", statement{})
		c.holdsRole("a1", roleOf("a1"))
		c.owns(next)
		c.owner.suspends("a1")
		c.stands("a1")
		release()
		testwait.Eventually(t, "the new agent is frozen", next.frozen)
		former.endsSession()
		time.Sleep(3 * c.ages.pass)
		standing, mark := c.standing(ownerA, "a1")
		require.Equal(t, marks.Stands, standing)
		require.Equal(t, c.owner.book.see("a1").ids, []string{mark.ID})
		require.True(t, next.frozen())
		c.keepsRoles("a1")
	})

	t.Run("5 a held write of an owner's process after its successor's end", func(t *testing.T) {
		c := w.begin(t)
		c.sleepers("a1")
		former := c.owner
		reached, release := c.hold("owner-1 sets the mark of a1")
		c.spoils(markKey(ownerA, "a1"))
		reached()
		c.owner = c.startOwner("owner-2", ownerA, former.book)
		c.startedBy(native.MarkEndResumed, "a1")
		ended := c.revision("a1")
		release()
		testwait.Eventually(t, "the store refuses the held write", func() bool { return strings.Contains(former.process.String(), "wrong last sequence") })
		c.passes(2)
		require.Equal(t, ended, c.revision("a1"))
		c.losesRoles("a1")
	})

	t.Run("6 an end that a full store refuses once", func(t *testing.T) {
		small := *w
		small.marksLimit = 64 << 10
		c := small.begin(t)
		c.sleepers("a1")
		c.owner.ends()
		c.fanout.ends()
		filled := c.fills()
		c.agents["a1"].endsSession()
		c.fanout = c.startFanout("fanout-2", 0, 1)
		testwait.Eventually(t, "the store refuses the end", func() bool { return strings.Contains(c.fanout.failures(), "maximum bytes") })
		c.keepsRoles("a1")
		c.empties(filled)
		require.Equal(t, native.MarkEndSession, c.ended("a1").Reason)
		c.losesRoles("a1")
	})

	t.Run("7 an owner that stops between the start and the end", func(t *testing.T) {
		c := w.begin(t)
		c.sleepers("a1")
		reached, _ := c.hold("owner-1 has read the key of a1")
		c.owner.resumes("a1")
		reached()
		c.owner.ends()
		c.stands("a1")
		c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
		c.startedBy(native.MarkEndResumed, "a1")
		require.LessOrEqual(t, c.owner.passes.Load(), int64(2))
		c.losesRoles("a1")
	})

	t.Run("7 a held first write that lands after the successor has started", func(t *testing.T) {
		c := w.begin(t)
		a := c.agent("a1", statement{})
		c.holdsRole("a1", roleOf("a1"))
		c.owns(a)
		former := c.owner
		reached, release := c.hold("owner-1 sets the mark of a1")
		former.suspends("a1")
		reached()
		c.owner = c.startOwner("owner-2", ownerA, former.book)
		testwait.Eventually(t, "the successor gives the suspend up", func() bool { return c.owner.book.see("a1").state == isRunning })
		require.Zero(t, c.revision("a1"))
		release()
		testwait.Eventually(t, "the held write lands", func() bool { return c.revision("a1") > 0 })
		former.process.ends()
		before := c.owner.passes.Load()
		c.startedBy(native.MarkEndResumed, "a1")
		require.LessOrEqual(t, c.owner.passes.Load(), before+2)
		require.Zero(t, c.owner.book.see("a1").frozen)
		c.losesRoles("a1")
	})

	t.Run("8 an old process of the owner between its two reads", func(t *testing.T) {
		c := w.begin(t)
		c.sleepers("a1")
		former := c.owner
		reached, release := c.hold("owner-1 has read the key of a1")
		former.resumes("a1")
		reached()
		c.owner = c.startOwner("owner-2", ownerA, former.book)
		c.startedBy(native.MarkEndResumed, "a1")
		c.freezes("a1")
		standsAt := c.revision("a1")
		release()
		before := former.passes.Load()
		testwait.Eventually(t, "the old process goes on", func() bool { return former.passes.Load() >= before+2 })
		require.Equal(t, standsAt, c.revision("a1"))
		require.True(t, c.agents["a1"].frozen())
		c.keepsRoles("a1")
	})

	t.Run("9 a started agent whose presence is not stored yet", func(t *testing.T) {
		c := w.begin(t)
		c.sleepers("a1")
		reached, release := c.hold("the presence of a1")
		c.owner.resumes("a1")
		reached()
		require.False(t, c.agents["a1"].frozen())
		for began := time.Now(); time.Since(began) < c.ages.silence+c.ages.hold; time.Sleep(c.ages.pass) {
			standing, _ := c.standing(ownerA, "a1")
			require.Equal(t, marks.Stands, standing)
			c.keepsRoles("a1")
		}
		release()
		require.Equal(t, native.MarkEndResumed, c.ended("a1").Reason)
		c.losesRoles("a1")
	})
}

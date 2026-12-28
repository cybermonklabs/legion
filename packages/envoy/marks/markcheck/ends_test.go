package markcheck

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

func TestEnds1EndsWhileFanOutRuns(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1", "a2", "a3")
	c.owner.resumes("a1")
	c.operates("marks", "end", ownerA, "a2")
	require.Equal(t, native.MarkEndOperator, c.ended("a2").Reason)
	c.movesBack("a3")
	c.startedBy(native.MarkEndResumed, "a1")
	c.startedBy(native.MarkEndOperator, "a2")
	c.startedBy(native.MarkEndMoved, "a3")
	c.losesRoles("a1", "a2", "a3")
}

func TestEnds1EndsWhileFanOutIsStopped(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1", "a2", "a3")
	c.fanout.ends()
	c.agents["a2"].set(func(a *agent) { a.isAway = true })
	time.Sleep(c.ages.silence)
	c.operates("marks", "end", ownerA, "a2")
	c.keepsRoles("a2")
	c.movesBack("a3")
	c.owner.resumes("a1")
	c.startedBy(native.MarkEndResumed, "a1")
	c.startedBy(native.MarkEndOperator, "a2")
	c.losesRoles("a1", "a2")
	standing, _ := c.standing(ownerA, "a3")
	require.Equal(t, marks.Stands, standing)
	c.keepsRoles("a3")
	c.fanout = c.startFanout("fanout-2", 0, 1)
	c.startedBy(native.MarkEndMoved, "a3")
	c.losesRoles("a3")
}

func TestEnds1TheOperatorEndsAMarkWhileBothServicesAreStopped(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1")
	c.fanout.ends()
	c.reads.between(func() { c.reads.isOff.Store(true) })
	c.operates("marks", "end", ownerA, "a1")
	c.startedBy(native.MarkEndOperator, "a1")
	c.losesRoles("a1")
}

func TestEnds2ASessionsOwnEndWhileFanOutIsStopped(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t, func(w *world) { w.ages.log, w.ages.renew = 4*time.Second, time.Second })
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
}

func TestEnds3And4TheEndOfAnEarlierAgentOfTheSession(t *testing.T) {
	t.Parallel()
	c := begin(t)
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
	passed, goesOn := c.hold("fanout-1 has passed the list of a1 in slice 0")
	release()
	passed()
	time.Sleep(3 * c.ages.pass)
	goesOn()
	testwait.Eventually(t, "the new agent is frozen", next.frozen)
	former.endsSession()
	time.Sleep(3 * c.ages.pass)
	standing, mark := c.standing(ownerA, "a1")
	require.Equal(t, marks.Stands, standing, "the end of another sign-in ends no mark")
	require.Equal(t, c.owner.book.see("a1").ids, []string{mark.ID})
	require.True(t, next.frozen())
	c.keepsRoles("a1")
}

func TestEnds5AHeldWriteOfAnOwnersProcessAfterItsSuccessorsEnd(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1")
	former := c.owner
	reached, release := c.hold("owner-1 sets the mark of a1")
	c.spoils(markKey(ownerA, "a1"))
	reached()
	c.owner = c.startOwner("owner-2", ownerA, former.book)
	c.startedBy(native.MarkEndResumed, "a1")
	ended := c.revision("a1")
	release()
	before := former.passes.Load()
	testwait.Eventually(t, "the old process goes on", func() bool { return former.passes.Load() >= before+2 })
	require.Equal(t, ended, c.revision("a1"), "the store refuses the held write")
	c.losesRoles("a1")
}

func TestEnds6AnEndThatAFullStoreRefusesOnce(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.marksLimit = 64 << 10 })
	c.sleepers("a1")
	c.owner.ends()
	c.fanout.ends()
	filled := c.fills()
	c.agents["a1"].endsSession()
	c.fanout = c.startFanout("fanout-2", 0, 1)
	testwait.Eventually(t, "the store refuses the end", func() bool { return strings.Contains(c.fanout.failures(), "maximum bytes") })
	time.Sleep(5 * c.ages.pass)
	c.keepsRoles("a1")
	c.empties(filled)
	require.Equal(t, native.MarkEndSession, c.ended("a1").Reason)
	c.losesRoles("a1")
}

func TestEnds7AnOwnerThatStopsBetweenTheStartAndTheEnd(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1")
	reached, _ := c.holdEach("owner-1 ends a1")
	c.owner.resumes("a1")
	reached()
	c.owner.ends()
	c.stands("a1")
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	c.startedBy(native.MarkEndResumed, "a1")
	require.LessOrEqual(t, c.owner.passes.Load(), int64(2))
	c.losesRoles("a1")
}

func TestEnds7AHeldFirstWriteThatLandsAfterTheSuccessorHasStarted(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", statement{})
	c.holdsRole("a1", roleOf("a1"))
	c.owns(a)
	former := c.owner
	reached, release := c.hold("owner-1 sets the mark of a1")
	former.suspends("a1")
	reached()
	c.owner = c.startOwner("owner-2", ownerA, former.book, func(o *owner) { o.isOff.Store(true) })
	testwait.Eventually(t, "the successor gives the suspend up", func() bool { return c.owner.book.see("a1").State == marks.AgentRunning })
	require.Zero(t, c.revision("a1"))
	release()
	testwait.Eventually(t, "the held write lands", func() bool { return c.revision("a1") > 0 })
	former.ends()
	before := c.owner.passes.Load()
	c.startedBy(native.MarkEndGaveUp, "a1")
	require.LessOrEqual(t, c.owner.passes.Load(), before+2)
	require.Zero(t, c.owner.book.see("a1").frozen)
	c.losesRoles("a1")
}

func TestEnds8AnOldProcessOfTheOwnerBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	c := begin(t)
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
	require.Equal(t, standsAt, c.revision("a1"), "the old process ends no newer mark")
	require.True(t, c.agents["a1"].frozen())
	c.keepsRoles("a1")
}

func TestEnds9AStartedAgentWhosePresenceIsNotStoredYet(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1")
	reached, release := c.hold("the presence of a1")
	c.owner.resumes("a1")
	reached()
	require.False(t, c.agents["a1"].frozen())
	for began := time.Now(); time.Since(began) < c.ages.silence+c.ages.hold; time.Sleep(c.ages.pass) {
		standing, _ := c.standing(ownerA, "a1")
		require.Equal(t, marks.Stands, standing, "the mark stands until the agent's presence is stored")
		c.keepsRoles("a1")
	}
	release()
	require.Equal(t, native.MarkEndResumed, c.ended("a1").Reason)
	c.losesRoles("a1")
}

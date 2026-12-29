package markcheck

import (
	"math"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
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
	c.keepsRoles(errMarked, sessions...)
}

// startedBy asks that the owner starts the agent of each of sessions, and that the end of its mark has this reason. An
// operator's end, and that of a session, start it, so the owner's record names them, and the owner's own end takes the place
// of the operator's. Each other reason is the owner's own.
func (c *rigCase) startedBy(reason string, sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		testwait.Eventually(c.t, "the owner starts "+session, func() bool { return !c.agents[session].frozen() })
		switch reason {
		case native.MarkEndOperator, native.MarkEndSession, native.MarkEndMoved:
			require.Contains(c.t, c.owner.book.see(session).whys, "mark: ended: "+reason)
		default:
			require.Equal(c.t, reason, c.ended(session).Reason)
		}
	}
}

func TestEnds1EndsWhileFanOutRuns(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1", "a2", "a3")
	time.Sleep(c.ages.silence)
	c.movesBack("a3")
	require.Equal(t, native.MarkEndMoved, c.ended("a3").Reason)
	c.holdsRoles(c.endedAt, "a3")
	c.owner.resumes("a1")
	c.operatorEnds("a2")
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
	c.operatorEnds("a2")
	c.holdsRoles(c.endedAt, "a2")
	c.movesBack("a3")
	c.owner.resumes("a1")
	c.startedBy(native.MarkEndResumed, "a1")
	c.startedBy(native.MarkEndOperator, "a2")
	c.losesRoles("a1", "a2")
	standing, _ := c.standing(ownerA, "a3")
	require.Equal(t, marks.Stands, standing)
	c.keepsRoles(errMarked, "a3")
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
	c.operatorEnds("a1")
	c.startedBy(native.MarkEndOperator, "a1")
	c.losesRoles("a1")
}

func TestEnds1AnEndStaysUntilItsOwnerIsBack(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1", "a2")
	c.owner.ends()
	c.operatorEnds("a1")
	c.movesBack("a2")
	ends := map[string]native.Mark{"a1": c.ended("a1"), "a2": c.ended("a2")}
	for session, reason := range map[string]string{"a1": native.MarkEndOperator, "a2": native.MarkEndMoved} {
		require.Equal(t, reason, ends[session].Reason)
		require.Empty(t, c.lifetime(session), "no end by somebody else goes by its age")
	}
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	c.startedBy(native.MarkEndOperator, "a1")
	c.startedBy(native.MarkEndMoved, "a2")
	for session, end := range ends {
		c.isOver(session, math.MaxInt64)
		own := c.ended(session)
		require.Equal(t, end.ID, own.ID, "the owner has written its own end")
		require.NotEqual(t, native.MarkEndOperator, own.Reason, "no operator's end is left that no owner has answered")
		require.NotEmpty(t, c.lifetime(session))
	}
}

// lifetime is the Nats-TTL with which the mark of session was written, empty for none.
func (c *rigCase) lifetime(session string) string {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	store, err := c.js.Stream(ctx, marksStore)
	require.NoError(c.t, err)
	stored, err := store.GetLastMsgForSubject(ctx, markKey(ownerA, session).subject())
	require.NoError(c.t, err)
	return stored.Header.Get(jetstream.MsgTTLHeader)
}

// The servers have lost the mark of the present suspend, and the key shows the end of the one before.
func TestEnds1TheOperatorEndsASuspendWhoseMarkIsLost(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1")
	c.owner.resumes("a1")
	c.runs("a1")
	c.rests("a1")
	earlier := c.text(markKey(ownerA, "a1"))
	c.freezes("a1")
	c.owner.ends()
	c.puts(markKey(ownerA, "a1"), earlier)
	c.operatorEnds("a1")
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	c.startedBy(native.MarkEndOperator, "a1")
	c.rests("a1")
}

func TestEnds1TheOperatorEndsAMarkTwiceBeforeFanOutHasReadThat(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1")
	c.owner.ends()
	c.fanout.ends()
	c.operatorEnds("a1")
	c.operatorEnds("a1")
	c.startFanout("fanout-2", 0, 1)
	testwait.Eventually(t, "fan-out finds the end of the mark that its answer names", func() bool { return c.mail(ownerA, "a1") == nil })
}

// The owner has no record of the session, and puts its own end over the operator's before fan-out has read that one.
func TestEnds1TheOperatorEndsAMarkThatItsOwnerDoesNotKnow(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1")
	c.owner.ends()
	c.fanout.ends()
	c.owner.book.loses("a1")
	c.operatorEnds("a1")
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	testwait.Eventually(t, "the owner's own end takes the place of the operator's", func() bool { return c.ended("a1").Reason == native.MarkEndDeleted })
	c.startFanout("fanout-2", 0, 1)
	testwait.Eventually(t, "fan-out finds the end of the mark that its answer names", func() bool { return c.mail(ownerA, "a1") == nil })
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
	c.keepsRoles(errMarked, "a1", "b1")
	c.fanout = c.startFanout("fanout-2", 0)
	require.Equal(t, native.MarkEndSession, c.ended("a1").Reason)
	c.losesRoles("a1")
	time.Sleep(time.Until(ended.Add(c.ages.log + time.Second)))
	late := c.startFanout("fanout-3", 1)
	testwait.Eventually(t, "a mark without a list gets its answer", func() bool {
		answer := c.mail(ownerA, "b1")
		return late.slices[1] != nil && answer != nil && answer.State == native.AnswerStateWaits
	})
	standing, _ = c.standing(ownerA, "b1")
	require.Equal(t, marks.Stands, standing, "nobody knows of the end any more")
	c.keepsRoles(errMarked, "b1")
	c.operatorEnds("b1")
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
	passed, goesOn := c.hold("fanout-1 has passed the list of a1 in slice 0")
	release()
	passed()
	c.owner.suspends("a1")
	c.stands("a1")
	time.Sleep(3 * c.ages.pass)
	goesOn()
	testwait.Eventually(t, "the new agent is frozen", next.frozen)
	former.endsSession()
	c.copied("a1")
	c.passes(2)
	standing, mark := c.standing(ownerA, "a1")
	require.Equal(t, marks.Stands, standing, "the end of another sign-in ends no mark")
	require.Equal(t, c.owner.book.see("a1").ids, []string{mark.ID})
	require.True(t, next.frozen())
	c.keepsRoles(errMarked, "a1")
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
	c.keepsRoles(errMarked, "a1")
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
	c.isOver("a1", 2)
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
	c.isOver("a1", before+2)
	require.Zero(t, c.owner.book.see("a1").frozen)
	c.losesRoles("a1")
}

func TestEnds7AHeldFirstWriteStoresNothingOnceItsConnectionAndTheEndAreGone(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]func(*testing.T, *nats.Conn){
		"the connection is closed": func(_ *testing.T, conn *nats.Conn) { conn.Close() },
		"a keeper of credentials brings it back": func(t *testing.T, conn *nats.Conn) {
			require.NoError(t, conn.ForceReconnect())
			testwait.Eventually(t, "it is back", func() bool { return conn.Stats().Reconnects == 1 && conn.IsConnected() })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := begin(t)
			a := c.agent("a1", statement{})
			c.owns(a)
			former := c.owner
			reached, release := c.hold("owner-1 sets the mark of a1")
			former.suspends("a1")
			reached()
			c.owner = c.startOwner("owner-2", ownerA, former.book, func(o *owner) { o.isOff.Store(true) })
			require.Equal(t, native.MarkEndGaveUp, c.ended("a1").Reason)
			testwait.Eventually(t, "a1 is at rest", func() bool { return c.owner.book.see("a1").IsAtRest() })
			at := markKey(ownerA, "a1")
			c.losesKey(at)
			stored, err := c.connect(adminName).SubscribeSync(at.subject())
			require.NoError(t, err)
			loses(t, former.conn.Load())
			release()
			before := former.passes.Load()
			testwait.Eventually(t, "the former process goes on", func() bool { return former.passes.Load() > before+1 })
			require.ErrorIs(t, nextOf(stored), nats.ErrTimeout, "no mark is stored that no record expects")
		})
	}
}

func nextOf(sub *nats.Subscription) error {
	_, err := sub.NextMsg(time.Second)
	return err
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
	c.keepsRoles(errMarked, "a1")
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
		claimed := c.softClaim(roleOf("a1"), claimer)
		standing, _ := c.standing(ownerA, "a1")
		require.Equal(t, marks.Stands, standing, "the mark stands until the agent's presence is stored")
		require.ErrorIs(t, claimed, errMarked, "the role of a1 is kept")
	}
	release()
	require.Equal(t, native.MarkEndResumed, c.ended("a1").Reason)
	c.losesRoles("a1")
}

func TestEnds10AnAgentRestsOnceBothItsAnswersAreGone(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1")
	c.fanout.ends()
	c.owner.resumes("a1")
	c.runs("a1")
	c.isOver("a1", math.MaxInt64)
	c.passes(3)
	require.False(t, c.owner.book.see("a1").IsAtRest(), "fan-out has not seen the end")
	require.NotNil(t, c.mail(ownerA, "a1"))
	c.fanout = c.startFanout("fanout-2", 0, 1)
	c.rests("a1")
	require.Nil(t, c.mail(ownerA, "a1"))
	c.freezes("a1")
}

// The agent sleeps, and its owner does not run. Fan-out ends its mark as moved. An older end of the same mark, with the time at which
// it was decided, lands over that one, as after a loss on a number that the store gives again. The role is kept for its whole time
// from the end that was replaced, by a role service that runs all along and by one that starts after that.
func TestEnds11AnOlderEndFreesNoRoleEarly(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ isReplaced, restarts bool }{
		"moved stays": {},
		"moved stays, and the role service starts anew": {restarts: true},
		"it is replaced": {isReplaced: true},
		"it is replaced, and the role service starts anew": {isReplaced: true, restarts: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := begin(t)
			c.sleepers("a1")
			c.owner.ends()
			c.fanout.ends()
			_, mark := c.standing(ownerA, "a1")
			lands := func() {
				text, err := native.EncodeMark(mark)
				require.NoError(t, err)
				c.puts(markKey(ownerA, "a1"), string(text))
			}
			time.Sleep(c.ages.silence + c.ages.pass)
			moved := time.Now()
			mark.State, mark.At, mark.Reason = native.MarkStateEnded, moved, native.MarkEndMoved
			lands()
			if row.isReplaced {
				mark.At, mark.Reason = moved.Add(-c.ages.hold/3), native.MarkEndGaveUp
				lands()
			}
			if row.restarts {
				c.roles.ends()
				c.roles = c.startRoles("roles-2")
			}
			var err error
			took := time.Duration(0)
			for took == 0 {
				if err = c.softClaim(roleOf("a1"), claimer); err == nil {
					took = time.Since(moved)
				} else {
					require.Less(t, time.Since(moved), 4*c.ages.hold, "%v", err)
					time.Sleep(20 * time.Millisecond)
				}
			}
			require.GreaterOrEqual(t, took, c.ages.hold, "the role is kept for its whole time from the newer end")
		})
	}
}

// The end of the agent's mark is dated long before today, and the server does not say when the store took it. No service knows then how
// long that end has stood, so the role is kept until a server says it.
func TestEnds12AnEndOfUnknownAgeFreesNoRole(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1")
	c.owner.ends()
	c.fanout.ends()
	c.roles.ends()
	_, mark := c.standing(ownerA, "a1")
	mark.State, mark.At, mark.Reason = native.MarkStateEnded, time.Now().Add(-time.Hour), native.MarkEndMoved
	text, err := native.EncodeMark(mark)
	require.NoError(t, err)
	c.puts(markKey(ownerA, "a1"), string(text))
	url := testnats.StartRewritingAnswers(t, c.connect(adminName), func(_, answer []byte) []byte {
		return regexp.MustCompile(`,"time":"[^"]+"`).ReplaceAll(answer, nil)
	})
	c.roles = c.startRolesOn("roles-2", testnats.Connect(t, url, nats.ReconnectBufSize(-1)))
	time.Sleep(c.ages.silence + c.ages.hold + 2*c.ages.pass)
	c.keepsRoles(errMarked, "a1")
	c.roles.ends()
	c.roles = c.startRoles("roles-3")
	testwait.Eventually(t, "the role is free", func() bool { return c.softClaim(roleOf("a1"), claimer) == nil })
}

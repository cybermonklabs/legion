package markcheck

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func (c *rigCase) counts(standing int) {
	c.t.Helper()
	testwait.Eventually(c.t, fmt.Sprintf("fan-out has judged %d marks that stand", standing), func() bool {
		return strings.Contains(string(c.fanout.served.Text(standingSeries)), fmt.Sprintf("\n%s %d\n", standingSeries, standing))
	})
}

func TestSuspend1AnAgentWhoseMailWaitsIsFrozenOnlyByItsSecondMark(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", statement{topics: []string{"news"}})
	c.holdsRole("a1", "lead")
	a.set(func(a *agent) { a.leaves = true })
	c.publishes(topicPrefix+"news", "one")
	c.publishes(topicPrefix+"news", "two")
	c.sends("lead", "three")
	c.owns(a)
	c.givesUp("a1", ": waits since ")
	a.set(func(a *agent) { a.leaves = false })
	testwait.Eventually(t, "the agent has its mail", func() bool { return a.has("one") && a.has("two") })
	c.takes("lead", "three")
	c.freezes("a1")
	require.Greater(t, len(c.owner.book.see("a1").ids), 1, "the first mark froze nobody")
}

func TestSuspend2AMessageFromBeforeTheMarkComesBeforeTheFreeze(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", statement{topics: []string{"news"}})
	c.owns(a)
	c.copied("a1")
	reached, release := c.hold("fanout-1 copies in slice 0")
	c.publishes(topicPrefix+"news", "before")
	reached()
	c.owner.suspends("a1")
	c.stands("a1")
	c.counts(1)
	c.passes(3)
	require.Zero(t, c.owner.book.see("a1").frozen, "a message from before the mark is not copied yet")
	release()
	c.freezesAtLast("a1")
	require.Contains(t, a.atFreeze, "before")
}

func TestSuspend2AMessageAtEachStepUpToTheFreeze(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"owner-1 sets the mark of a1", "fanout-1 writes none", "roles-1 writes none", "owner-1 freezes a1", ""} {
		t.Run(cmp.Or(step, "right after the freeze"), func(t *testing.T) {
			c := begin(t)
			a := c.agent("a1", statement{topics: []string{"news"}})
			a.set(func(a *agent) { a.leaves = true })
			c.owns(a)
			if step == "" {
				c.freezes("a1")
				c.publishes(topicPrefix+"news", "now")
			} else {
				reached, release := c.hold(step)
				c.owner.suspends("a1")
				reached()
				c.publishes(topicPrefix+"news", "now")
				c.copied("a1")
				release()
			}
			testwait.Eventually(t, "the suspend has ended and the agent runs", func() bool {
				e := c.owner.book.see("a1")
				return len(e.ids) == 1 && e.State == marks.AgentRunning && !a.frozen()
			})
			a.set(func(a *agent) { a.leaves = false })
			testwait.Eventually(t, "the agent has the message", func() bool { return a.has("now") })
		})
	}
}

func TestSuspend3AFormerOwnersAnswerLandsBeforeTheNewOwners(t *testing.T) {
	t.Parallel()
	c := beginTakeover(t)
	c.formerAnswers()
	c.says("a1", native.AnswerStateNone)
	c.newAnswers()
	c.isRefused(c.fanout)
	c.agents["a1"].set(func(a *agent) { a.leaves = false })
	testwait.Eventually(t, "the new owner looks again, and a1 has its message", func() bool { return c.agents["a1"].has("now") })
	c.runs("a1")
}

// The owner ends the mark only after the refusal. Once it has, the new answer goes, and the store takes the old one.
func TestSuspend3AFormerOwnersAnswerIsRefusedAfterTheNewOwners(t *testing.T) {
	t.Parallel()
	c := beginTakeover(t)
	_, release := c.hold("owner-1 sets the mark of a1")
	c.newAnswers()
	c.says("a1", native.AnswerStateWaits)
	c.formerAnswers()
	c.isRefused(c.former)
	release()
	c.runs("a1")
	require.Zero(t, c.owner.book.see("a1").frozen)
}

type takeover struct {
	*rigCase
	former                    *fanout
	formerAnswers, newAnswers func()
}

func beginTakeover(t *testing.T) *takeover {
	t.Helper()
	c := begin(t)
	a := c.agent("a1", statement{topics: []string{"news"}})
	a.set(func(a *agent) { a.leaves = true })
	c.owns(a)
	c.copied("a1")
	formerIsAbout, formerAnswers := c.hold("fanout-1 writes none")
	formerCopies, releaseCopy := c.hold("fanout-1 copies in slice 0")
	t.Cleanup(releaseCopy)
	newIsAbout, newAnswers := c.hold("fanout-2 writes waits")
	c.owner.suspends("a1")
	formerIsAbout()
	c.publishes(topicPrefix+"news", "now")
	formerCopies()
	former := c.fanout
	c.fanout = c.startFanout("fanout-2", 0, 1)
	newIsAbout()
	return &takeover{rigCase: c, former: former, formerAnswers: formerAnswers, newAnswers: newAnswers}
}

func (c *takeover) says(session, state string) {
	c.t.Helper()
	testwait.Eventually(c.t, "the answer about the mail of "+session+" is "+state, func() bool {
		answer := c.mail(ownerA, session)
		return answer != nil && answer.State == state
	})
}

func (c *takeover) isRefused(f *fanout) {
	c.t.Helper()
	testwait.Eventually(c.t, "the store refuses the answer of "+f.name, func() bool {
		return slices.ContainsFunc(strings.Split(f.failures(), "\n"), func(line string) bool {
			return strings.Contains(line, "the store refuses "+native.MarkKindMail+".")
		})
	})
}

func TestSuspend4NoAgentIsFrozenWhileAPartDoesNotServe(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.withoutMarks, w.ages.giveUp = true, 3*time.Second })
	a := c.agent("a1", statement{})
	c.owns(a)
	c.givesUp("a1", "")
	c.fanout.ends()
	c.givesUp("a1", "")
	c.withoutMarks = false
	c.fanout = c.startFanout("fanout-2", 0, 1)
	c.publishes(directPrefix+"a1", "now")
	testwait.Eventually(t, "fan-out serves", func() bool { return a.has("now") })
	c.rests("a1")
	c.roles.between(func() { c.roles.isOff.Store(true) })
	c.givesUp("a1", "")
	require.Zero(t, c.owner.book.see("a1").frozen)
	c.roles.isOff.Store(false)
	c.freezesAtLast("a1")
}

func TestSuspend4AMarkUnderAnotherOwnerKeepsNoRole(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.owns()
	a := c.agent("a1", statement{})
	c.holdsRole("a1", "lead")
	foreign := c.startOwner("owner-b", ownerB, newBook(a))
	reached, release := c.holdEach("owner-b ends a1")
	foreign.suspends("a1")
	reached()
	require.Equal(t, native.AnswerStateRefused, c.mail(ownerB, "a1").State)
	a.set(func(a *agent) { a.isAway = true })
	c.eventuallyTakes("lead", "a2")
	standing, _ := c.standing(ownerB, "a1")
	require.Equal(t, marks.Stands, standing)
	release()
	require.Zero(t, foreign.book.see("a1").frozen)
}

func TestSuspend5ASuspendedAgentKeepsItsListAndHearsOfWhatWasLost(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.ages.log, w.ages.mail, w.ages.renew = 6*time.Second, 6*time.Second, time.Second })
	other := c.startFanout("fanout-2", 1)
	news := statement{topics: []string{"news"}}
	mail, place, stopped, nothing := c.agent("a1", news), c.agent("a2", news), c.agent("b1", news), c.agent("a3", statement{})
	c.holdsRole("a1", "lead")
	c.owns(mail, place, stopped, nothing)
	c.freezes("a1", "a2", "b1", "a3")
	began := time.Now()
	c.owner.ends()
	other.ends()
	c.spoilsPlace("a2")
	c.publishes(topicPrefix+"news", "early")
	time.Sleep(time.Until(began.Add(7 * time.Second)))
	c.publishes(topicPrefix+"news", "late")
	time.Sleep(time.Until(began.Add(12 * time.Second)))
	require.ErrorIs(t, c.softClaim("lead", "a9"), errMarked)
	for _, session := range []string{"a1", "a2", "b1", "a3"} {
		entry, err := lastList(testwait.Context(t), c.api, session)
		require.NoError(t, err)
		require.NotEmpty(t, entry.ListID, "the list of "+session+" still stands after twice its life")
		require.False(t, entry.Ended)
	}
	c.startFanout("fanout-3", 1)
	book := c.owner.book
	c.owner = c.startOwner("owner-2", ownerA, book)
	for _, a := range []*agent{mail, place, stopped} {
		testwait.Eventually(t, a.session+" hears that mail may be missing", func() bool { return a.heardOfGaps() > 0 })
	}
	c.publishes(topicPrefix+"news", "last")
	for _, a := range []*agent{mail, place, stopped} {
		testwait.Eventually(t, a.session+" still has its topic", func() bool { return a.has("last") })
		require.False(t, a.has("early"), "mail ends at its normal age")
	}
	require.True(t, nothing.frozen())
	require.Zero(t, nothing.heardOfGaps())
}

func TestSuspend5AListThatLeavesTheLogWakesItsAgent(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.ages.log, w.comparesEachMinute = 4*time.Second, true })
	a := c.agent("a1", statement{topics: []string{"news"}})
	c.owns(a)
	c.freezesAtLast("a1")
	testwait.Eventually(t, "the agent is started, since the next owner of its slice would know no list of it", func() bool { return a.begun() > 0 })
}

func TestSuspend6AFullStoreRefusesAMarkAndAnEndAndNoWake(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.marksLimit, w.ages.giveUp = 64<<10, 3*time.Second })
	news := statement{topics: []string{"news"}}
	asleep, awake, other := c.agent("a1", news), c.agent("a2", statement{}), c.agent("a3", news)
	c.owns(asleep, awake)
	c.freezesAtLast("a1")
	filled := c.fills()
	c.owner.suspends("a2")
	testwait.Eventually(t, "the store refuses the mark", func() bool { return strings.Contains(c.owner.failures(), "maximum bytes") })
	testwait.Eventually(t, "the owner gives the suspend up", func() bool { return c.owner.book.see("a2").State == marks.AgentRunning })
	c.startFanout("fanout-2", 0, 1)
	c.publishes(topicPrefix+"news", "now")
	testwait.Eventually(t, "the other mail and the wake go on", func() bool { return other.has("now") && asleep.has("now") })
	testwait.Eventually(t, "the store refuses the end", func() bool { return strings.Contains(c.owner.failures(), "end the mark of a1") })
	standing, _ := c.standing(ownerA, "a1")
	require.Equal(t, marks.Stands, standing, "the store has no room for the end")
	require.False(t, awake.frozen())
	c.empties(filled)
	c.ended("a1")
}

// The switch is off while the store has no room for an end, and then while no service is there to remove an answer. Until both
// are over, the owner stays among ENVOY_MARK_OWNERS, its readers stay, and no build without marks may run.
func TestSuspend7OffStartsEveryAgentAndSetsNoMark(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.marksLimit = 64 << 10 })
	c.owns(c.agent("a1", statement{}), c.agent("a2", statement{}))
	c.freezes("a1", "a2")
	records := c.owner.book
	filled := c.fills()
	c.owner.isOff.Store(true)
	testwait.Eventually(t, "both agents run and have reported back, and the store has refused both ends", func() bool {
		failures := c.owner.failures()
		return records.remains().unfinished == 0 && strings.Contains(failures, "end the mark of a1") && strings.Contains(failures, "end the mark of a2")
	})
	require.Equal(t, remains{owed: 2, draining: 2}, records.remains())
	require.False(t, records.allowsRemoval(), "both agents run, and the ends of their marks are owed")

	c.fanout.ends()
	c.roles.ends()
	c.empties(filled)
	testwait.Eventually(t, "the store has taken both ends", func() bool { return records.remains().owed == 0 })
	c.owner.suspends("a1")
	c.passes(3)
	require.Equal(t, remains{draining: 2}, records.remains())
	require.False(t, records.allowsRemoval(), "no end is owed, and both answers to each mark are left")

	c.fanout = c.startFanout("fanout-2", 0, 1)
	for _, session := range []string{"a1", "a2"} {
		testwait.Eventually(t, "fan-out has removed its answer about "+session, func() bool { return c.mail(ownerA, session) == nil })
	}
	c.passes(8)
	require.Equal(t, remains{draining: 2}, records.remains(), "the answers of the role service are left")

	c.roles = c.startRoles("roles-2")
	for _, session := range []string{"a1", "a2"} {
		c.rests(session)
	}
	require.True(t, records.allowsRemoval(), "nothing is left of either mark")
	c.passes(8)
	require.Len(t, records.see("a1").ids, 1, "an owner that is off sets no mark")
	for _, session := range []string{"a1", "a2"} {
		require.Equal(t, native.MarkEndResumed, c.ended(session).Reason)
		require.Equal(t, 1, c.agents[session].begun(), "an owner that is off starts each agent once")
	}
	require.True(t, records.allowsRemoval(), "nothing is left of either mark")
}

func TestSuspend8NoAgentIsFrozenWhileMailOfASessionThatItReplacedCanCome(t *testing.T) {
	t.Parallel()
	c := begin(t)
	former := c.agent("b1", statement{})
	former.set(func(a *agent) { a.leaves = true })
	c.publishes(directPrefix+"b1", "unread")
	c.copied("b1")
	former.set(func(a *agent) { a.isAway = true })
	next := c.agent("a1", statement{replaces: []string{"b1"}})
	next.set(func(a *agent) { a.leaves = true })
	c.owns(next)
	c.mailGoes("b1", "a1")
	c.givesUp("a1", "mail: waits since ")
	next.set(func(a *agent) { a.leaves = false })
	testwait.Eventually(t, "the successor has the copy", func() bool { return next.has("unread") })
	c.finished("a1")
	c.freezesAtLast("a1")
}

func TestSuspend8AHeldSliceAndAReplacedSessionThatWakes(t *testing.T) {
	t.Parallel()
	c := begin(t)
	former := c.agent("b1", statement{})
	reached, release := c.hold("fanout-1 copies in slice 1")
	c.publishes(directPrefix+"b1", "held")
	reached()
	former.set(func(a *agent) { a.isAway = true })
	next := c.agent("a1", statement{replaces: []string{"b1"}})
	c.owns(next)
	c.mailGoes("b1", "a1")
	c.givesUp("a1", "mail: waits since ")
	release()
	testwait.Eventually(t, "the successor has the copy", func() bool { return next.has("held") })
	c.finished("a1")

	reached, release = c.hold("fanout-1 copies in slice 1")
	next.follows()
	reached()
	c.givesUp("a1", "mail: waits since ")
	release()
	c.freezesAtLast("a1")

	former.set(func(a *agent) { a.isAway, a.leaves = false, true })
	c.mailGoes("b1", "b1")
	c.publishes(directPrefix+"b1", "later")
	c.copied("a1")
	c.copied("b1")
	passed, _ := c.hold("fanout-1 has passed the list of a1 in slice 0")
	c.hold("fanout-1 writes waits")
	former.set(func(a *agent) { a.isAway = true })
	c.mailGoes("b1", "a1")
	c.renews("a1")
	passed()
	c.fanout.ends()
	require.True(t, next.frozen())
	c.fanout = c.startFanout("fanout-2", 0, 1)
	testwait.Eventually(t, "the successor is started and has the later copy", func() bool { return next.has("later") })
}

func TestSuspend8NoAgentIsFrozenWhileASessionThatItReplacedIsBehind(t *testing.T) {
	t.Parallel()
	c := begin(t)
	former := c.agent("b1", statement{})
	c.fanout.lagging.Store("b1", true)
	c.publishes(directPrefix+"b1", "owed")
	former.set(func(a *agent) { a.isAway = true })
	next := c.agent("a1", statement{replaces: []string{"b1"}})
	c.owns(next)
	c.mailGoes("b1", "a1")
	c.copied("b1")
	c.copied("a1")
	c.givesUp("a1", "mail: waits since ")
	require.False(t, next.has("owed"))
	c.fanout.lagging.Delete("b1")
	testwait.Eventually(t, "the successor has the copy", func() bool { return next.has("owed") })
	c.finished("a1")
	c.freezesAtLast("a1")
}

func TestSuspend8AMarkOnASessionThatAnotherOneReplaced(t *testing.T) {
	t.Parallel()
	c := begin(t)
	listed, ended := c.agent("b1", statement{}), c.agent("b2", statement{})
	listed.set(func(a *agent) { a.isAway = true })
	ended.endsSession()
	c.agent("a1", statement{replaces: []string{"b1", "b2"}})
	c.owns(listed, ended)
	c.mailGoes("b1", "a1")
	c.mailGoes("b2", "a1")
	c.givesUp("b1", "mail: waits")
	require.Equal(t, native.MarkEndGaveUp, c.ended("b1").Reason, "a handover takes the list away, and ends nothing")
	c.owner.suspends("b2")
	require.Equal(t, native.MarkEndSession, c.ended("b2").Reason, "a handover repeats the session's own end")
}

func TestSuspend8AHandoverInAnotherSliceWakesTheSuccessor(t *testing.T) {
	t.Parallel()
	c := begin(t)
	former := c.agent("b1", statement{})
	former.set(func(a *agent) { a.isAway = true })
	next := c.agent("a1", statement{replaces: []string{"b1"}})
	c.owns(next)
	c.mailGoes("b1", "a1")
	c.finished("a1")
	c.freezes("a1")

	former.set(func(a *agent) { a.isAway, a.leaves = false, true })
	c.mailGoes("b1", "b1")
	c.publishes(directPrefix+"b1", "later")
	c.copied("b1")
	c.fanout.ends()
	c.fanout = c.startFanout("fanout-2", 0, 1)
	c.counts(1)
	c.passes(2)
	require.True(t, next.frozen(), "mail of a session that is open again wakes no other one")

	former.set(func(a *agent) { a.isAway = true })
	testwait.Eventually(t, "the handover wakes the successor, which has the copy", func() bool { return next.has("later") })
}

func TestSuspend9AnOwnerReadsNothingOfAnotherOwner(t *testing.T) {
	t.Parallel()
	c := begin(t)
	conn := c.connect(ownerA)
	for _, store := range []string{marksStore, fanoutStore, rolesStore} {
		kind := map[string]string{marksStore: native.MarkKindMark, fanoutStore: native.MarkKindMail, rolesStore: native.MarkKindRoles}[store]
		subject := key{store, kind + "." + ownerB + ".a1"}.subject()
		asked := []string{
			"$JS.API.STREAM.INFO." + store, "$JS.API.STREAM.MSG.GET." + store, "$JS.API.DIRECT.GET." + store,
			"$JS.API.CONSUMER.CREATE." + store, "$JS.API.CONSUMER.LIST." + store,
			"$JS.API.CONSUMER.MSG.NEXT." + store + "." + topology.OwnerReaderName(ownerB),
			"$JS.API.CONSUMER.RESET." + store + "." + topology.OwnerReaderName(ownerB),
			"$JS.API.CONSUMER.INFO." + store + "." + topology.OwnerReaderName(ownerB),
			"$JS.API.DIRECT.GET." + store + "." + subject, "$JS.API.CONSUMER.CREATE." + store + ".mine." + subject, subject,
		}
		if store != marksStore {
			asked = append(asked, "$JS.API.CONSUMER.RESET."+store+"."+topology.OwnerReaderName(ownerA))
		}
		_, err := conn.SubscribeSync(subject)
		require.NoError(t, err)
		c.refused(conn, "Subscription to \""+subject+"\"")
		c.asksInVain(conn, asked...)
	}
}

func TestSuspend10ASliceThatStartsWithoutTheStoreOfMarksWakes(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.marksCopies = 1 })
	a := c.agent("a1", statement{topics: []string{"news"}})
	c.owns(a)
	c.freezes("a1")
	c.fanout.ends()
	restart := c.stopsTheOnlyServerOfTheMarks()
	c.fanout = c.startFanout("fanout-2", 0, 1)
	c.publishes(topicPrefix+"news", "now")
	testwait.Eventually(t, "the answer turns", func() bool { return c.mail(ownerA, "a1").State == native.AnswerStateWaits })
	restart()
	testwait.Eventually(t, "the agent has the message", func() bool { return a.has("now") })
}

func TestSuspend11NoAgentIsFrozenWhileTheListenerServesItsSession(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", statement{})
	c.owns(a)
	c.moves("a1", "listener")
	c.givesUp("a1", "mail: waits since ")
	require.Zero(t, c.owner.book.see("a1").frozen)
	c.moves("a1", "mail")
	c.freezes("a1")
}

func TestSuspend12TwoProcessesOfAnOwnerReadSideBySide(t *testing.T) {
	t.Parallel()
	c := begin(t)
	first, second := c.agent("a1", statement{topics: []string{"news"}}), c.agent("a2", statement{})
	c.owns(first, second)
	c.freezes("a1", "a2")
	other := c.startOwner("owner-2", ownerA, c.owner.book)
	sleepsThroughGaps := func(starts map[string]int) {
		written := map[string][]string{}
		for session := range starts {
			written[session] = c.owner.book.see(session).ids
		}
		c.passes(5)
		isStarted := func() bool { return first.begun() != starts["a1"] || second.begun() != starts["a2"] }
		for before, rounds := other.gaps.Load(), 0; !isStarted() && other.gaps.Load() < before+3 && rounds < 10; rounds++ {
			reached, release := c.hold("owner-2 has started its reader anew")
			reached()
			heard, passes, others := c.owner.heard.Load(), c.owner.passes.Load(), other.passes.Load()
			testwait.Eventually(t, "owner-1 has taken the marks", func() bool { return c.owner.heard.Load() > heard })
			release()
			testwait.Eventually(t, "both have looked at each key", func() bool { return c.owner.passes.Load() > passes && other.passes.Load() > others })
		}
		for session, want := range starts {
			require.Equal(t, want, c.agents[session].begun(), "no agent is started for nothing")
			require.Equal(t, written[session], c.owner.book.see(session).ids, "no mark is written again")
		}
	}
	sleepsThroughGaps(map[string]int{"a1": 0, "a2": 0})
	c.owner.resumes("a2")
	c.runs("a2")
	c.freezes("a2")
	sleepsThroughGaps(map[string]int{"a1": 0, "a2": 1})
	c.publishes(topicPrefix+"news", "now")
	testwait.Eventually(t, "the agent has the message", func() bool { return first.has("now") })
	require.True(t, second.frozen())
	require.GreaterOrEqual(t, other.gaps.Load(), int64(3), "owner-2 looked at marks that its reader had not brought")
	require.Zero(t, c.owner.stalls.Load()+other.stalls.Load(), "no process takes the other one's reading for a standstill")
}

func TestWakeOneSlowSessionHoldsNoOtherBack(t *testing.T) {
	t.Parallel()
	c := begin(t)
	slow, other := c.agent("a1", statement{}), c.agent("a2", statement{})
	c.owns(slow, other)
	c.freezes("a2")
	reached, release := c.hold("fanout-1 writes none")
	c.owner.suspends("a1")
	reached()
	c.publishes(directPrefix+"a2", "now")
	testwait.Eventually(t, "the other agent has its message while the slow one is held", func() bool { return other.has("now") })
	release()
	c.freezesAtLast("a1")
}

// Owner-2 reads "suspending" in the record, and that the runtime has suspended the agent.
func TestSuspend13AnotherProcessFreezesTheAgentBetweenTheTwoReads(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", news)
	c.owns(a)
	isAsked, answers := c.hold("fanout-1 writes none")
	c.owner.suspends("a1")
	isAsked()
	hasRead, goesOn := c.hold("owner-2 has read the record of a1, suspending")
	other := c.startOwner("owner-2", ownerA, c.owner.book)
	hasRead()
	require.Equal(t, marks.AgentSuspending, c.owner.book.see("a1").State)
	answers()
	testwait.Eventually(t, "a1 is frozen", a.frozen)
	goesOn()
	before := other.passes.Load()
	testwait.Eventually(t, "owner-2 has passed", func() bool { return other.passes.Load() >= before+3 })
	require.Zero(t, a.begun(), "the agent sleeps on")
	require.True(t, a.frozen())
	c.publishes(topicPrefix+"news", "now")
	testwait.Eventually(t, "the agent has the message", func() bool { return a.has("now") })
}

func TestWakeNoMarkIsTriedWithoutAPauseWhileItsStoreIsGone(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.owns(c.agent("a1", statement{topics: []string{"news"}}))
	c.copied("a1")
	reached, release := c.hold("fanout-1 copies in slice 0")
	c.publishes(topicPrefix+"news", "from before the mark")
	reached()
	c.owner.suspends("a1")
	c.stands("a1")
	c.counts(1)
	require.NoError(t, c.js.DeleteStream(testwait.Context(t), marksStore))
	release()
	c.copied("a1")
	asked := c.fanout.asked.Load()
	time.Sleep(time.Second)
	rounds := c.fanout.asked.Load() - asked
	t.Logf("fan-out asked %d times for the answer to one mark in a second", rounds)
	require.Less(t, rounds, int64(10), "the mark is tried once a second")
	c.lose(marksStore)
	c.freezesAtLast("a1")
}

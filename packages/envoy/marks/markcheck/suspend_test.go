//go:build natslive

package markcheck_test

import (
	"os"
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
		c.givesUp("a1")
		a.set(func(a *agent) { a.leaves = false })
		testwait.Eventually(t, "the agent has its mail", func() bool { return a.has("one") && a.has("two") })
		c.takes("lead", "three")
		c.freezes("a1")
		require.Len(t, c.owner.book.see("a1").ids, 2)
	})

	t.Run("2 a message from before the mark comes before the freeze", func(t *testing.T) {
		c := w.begin(t)
		a := c.agent("a1", statement{topics: []string{"news"}})
		c.owns(a)
		c.copied("a1")
		reached, release := c.hold("fanout-1 copies in slice 0")
		c.publishes(topicPrefix+"news", "before")
		reached()
		c.owner.suspends("a1")
		c.stands("a1")
		c.passes(3)
		require.Zero(t, c.owner.book.see("a1").frozen, "a message from before the mark is not copied yet")
		release()
		c.freezesAtLast("a1")
		require.Contains(t, a.atFreeze, "before")
	})

	for _, step := range []string{"owner-1 sets the mark of a1", "fanout-1 writes none", "roles-1 writes none", "owner-1 freezes a1", ""} {
		name := "2 a message at the step: " + step
		if step == "" {
			name = "2 a message right after the freeze"
		}
		t.Run(name, func(t *testing.T) {
			c := w.begin(t)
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
				release()
			}
			testwait.Eventually(t, "the suspend has ended and the agent runs", func() bool {
				e := c.owner.book.see("a1")
				return len(e.ids) == 1 && e.state == isRunning && !a.frozen()
			})
			a.set(func(a *agent) { a.leaves = false })
			testwait.Eventually(t, "the agent has the message", func() bool { return a.has("now") })
		})
	}

	t.Run("3 the answer of a former owner of the slice is refused", func(t *testing.T) {
		c := w.begin(t)
		a := c.agent("a1", statement{topics: []string{"news"}})
		a.set(func(a *agent) { a.leaves = true })
		c.owns(a)
		c.copied("a1")
		formerAnswers, releaseAnswer := c.hold("fanout-1 writes none")
		formerCopies, releaseCopy := c.hold("fanout-1 copies in slice 0")
		answers, release := c.hold("fanout-2 writes waits")
		c.owner.suspends("a1")
		formerAnswers()
		c.publishes(topicPrefix+"news", "now")
		formerCopies()
		c.startFanout("fanout-2", 0, 1)
		answers()
		releaseAnswer()
		testwait.Eventually(t, "the store refuses the former owner's answer", func() bool {
			return strings.Contains(c.fanout.failures(), "wrong last sequence")
		})
		require.Nil(t, c.mail(ownerA, "a1"))
		release()
		releaseCopy()
		c.runs("a1")
		require.Zero(t, c.owner.book.see("a1").frozen)
	})

	t.Run("4 no agent is frozen while a part does not serve", func(t *testing.T) {
		old := *w
		old.withoutMarks = true
		old.ages.giveUp = time.Second
		c := old.begin(t)
		a := c.agent("a1", statement{})
		c.owns(a)
		c.givesUp("a1")
		c.fanout.ends()
		c.givesUp("a1")
		c.withoutMarks = false
		c.fanout = c.startFanout("fanout-2", 0, 1)
		c.roles.isOff.Store(true)
		c.givesUp("a1")
		require.Zero(t, c.owner.book.see("a1").frozen)
		c.roles.isOff.Store(false)
		c.freezes("a1")
	})

	t.Run("4 a mark under another owner keeps no role", func(t *testing.T) {
		c := w.begin(t)
		c.owns()
		a := c.agent("a1", statement{})
		c.holdsRole("a1", "lead")
		foreign := c.startOwner("owner-b", ownerB, newBook(a))
		reached, release := c.hold("owner-b has read the key of a1")
		foreign.suspends("a1")
		reached()
		require.Equal(t, native.AnswerStateRefused, c.mail(ownerB, "a1").State)
		a.set(func(a *agent) { a.isAway = true })
		c.eventuallyTakes("lead", "a2")
		standing, _ := c.standing(ownerB, "a1")
		require.Equal(t, marks.Stands, standing)
		release()
		require.Zero(t, foreign.book.see("a1").frozen)
	})

	t.Run("5 a suspended agent keeps its list and hears of what was lost", func(t *testing.T) {
		brief := *w
		brief.ages.log, brief.ages.mail, brief.ages.renew = 4*time.Second, 4*time.Second, time.Second
		c := brief.begin(t)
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
		time.Sleep(time.Until(began.Add(5 * time.Second)))
		c.publishes(topicPrefix+"news", "late")
		time.Sleep(time.Until(began.Add(8 * time.Second)))
		require.ErrorIs(t, c.softClaim("lead", "a9"), errHeld)
		c.publishes(topicPrefix+"news", "last")
		c.startFanout("fanout-3", 1)
		book := c.owner.book
		c.owner = c.startOwner("owner-2", ownerA, book)
		for _, a := range []*agent{mail, place, stopped} {
			testwait.Eventually(t, a.session+" has the last message and hears that mail may be missing", func() bool {
				return a.has("last") && a.heardOfGaps() > 0
			})
			require.False(t, a.has("early"), "mail ends at its normal age")
		}
		require.True(t, nothing.frozen())
		require.Zero(t, nothing.heardOfGaps())
	})

	t.Run("6 a full store refuses a mark and an end, and no wake", func(t *testing.T) {
		small := *w
		small.marksLimit = 64 << 10
		c := small.begin(t)
		news := statement{topics: []string{"news"}}
		asleep, awake, other := c.agent("a1", news), c.agent("a2", statement{}), c.agent("a3", news)
		c.owns(asleep, awake)
		c.freezes("a1")
		filled := c.fills()
		c.owner.suspends("a2")
		testwait.Eventually(t, "the store refuses the mark", func() bool { return c.owner.book.see("a2").refusals > 0 })
		require.Equal(t, isRunning, c.owner.book.see("a2").state)
		c.startFanout("fanout-2", 0, 1)
		c.publishes(topicPrefix+"news", "now")
		testwait.Eventually(t, "the other mail and the wake go on", func() bool { return other.has("now") && asleep.has("now") })
		c.passes(2)
		standing, _ := c.standing(ownerA, "a1")
		require.Equal(t, marks.Stands, standing, "the store has no room for the end")
		require.False(t, awake.frozen())
		c.empties(filled)
		c.ended("a1")
	})

	t.Run("7 off starts every agent and sets no mark", func(t *testing.T) {
		c := w.begin(t)
		first, second := c.agent("a1", statement{}), c.agent("a2", statement{})
		c.owns(first, second)
		c.freezes("a1", "a2")
		c.owner.isOff.Store(true)
		testwait.Eventually(t, "both agents run", func() bool { return !first.frozen() && !second.frozen() })
		c.ended("a1")
		c.ended("a2")
		c.owner.suspends("a1")
		c.passes(3)
		require.Len(t, c.owner.book.see("a1").ids, 1)
	})

	t.Run("8 no agent is frozen while mail of a session that it replaced can come", func(t *testing.T) {
		c := w.begin(t)
		c.ages.giveUp = time.Second
		former := c.agent("b1", statement{})
		former.set(func(a *agent) { a.leaves = true })
		c.publishes(directPrefix+"b1", "unread")
		c.copied("b1")
		former.set(func(a *agent) { a.isAway = true })
		next := c.agent("a1", statement{replaces: []string{"b1"}})
		next.set(func(a *agent) { a.leaves = true })
		c.owns(next)
		c.givesUp("a1")
		next.set(func(a *agent) { a.leaves = false })
		testwait.Eventually(t, "the successor has the copy", func() bool { return next.has("unread") })
		c.finished("a1")
		c.freezes("a1")
	})

	t.Run("8 a held slice and a replaced session that wakes", func(t *testing.T) {
		c := w.begin(t)
		c.ages.giveUp, c.ages.renew = time.Second, time.Second
		former := c.agent("b1", statement{})
		reached, release := c.hold("fanout-1 copies in slice 1")
		c.publishes(directPrefix+"b1", "held")
		reached()
		former.set(func(a *agent) { a.isAway = true })
		next := c.agent("a1", statement{replaces: []string{"b1"}})
		c.owns(next)
		c.givesUp("a1")
		release()
		testwait.Eventually(t, "the successor has the copy", func() bool { return next.has("held") })
		c.finished("a1")
		c.freezes("a1")

		c.withoutMinute = true
		c.publishes(directPrefix+"b1", "later")
		c.copied("b1")
		c.unfinished("a1")
		passed, _ := c.hold("fanout-1 has passed the list of a1")
		passed()
		c.fanout.ends()
		require.True(t, next.frozen())
		c.fanout = c.startFanout("fanout-2", 0, 1)
		testwait.Eventually(t, "the successor is started and has the later copy", func() bool { return next.has("later") })
	})

	t.Run("9 an owner reads nothing of another owner", func(t *testing.T) {
		c := w.begin(t)
		conn := c.connect(ownerA)
		for _, store := range []string{marksStore, fanoutStore, rolesStore} {
			kind := map[string]string{marksStore: native.MarkKindMark, fanoutStore: native.MarkKindMail, rolesStore: native.MarkKindRoles}[store]
			keys := []string{kind + "." + ownerB + ".a1"}
			if store == fanoutStore {
				keys = append(keys, native.MarkKindProjects+"."+ownerB+".a1", native.MarkKindProjects+"."+ownerA+".a1")
			}
			asked := []string{
				"$JS.API.STREAM.INFO." + store, "$JS.API.STREAM.MSG.GET." + store, "$JS.API.DIRECT.GET." + store,
				"$JS.API.CONSUMER.CREATE." + store, "$JS.API.CONSUMER.LIST." + store,
				"$JS.API.CONSUMER.MSG.NEXT." + store + "." + topology.OwnerReaderName(ownerB),
				"$JS.API.CONSUMER.RESET." + store + "." + topology.OwnerReaderName(ownerB),
				"$JS.API.CONSUMER.INFO." + store + "." + topology.OwnerReaderName(ownerB),
			}
			for _, name := range keys {
				subject := key{store, name}.subject()
				asked = append(asked, "$JS.API.DIRECT.GET."+store+"."+subject, "$JS.API.CONSUMER.CREATE."+store+".mine."+subject, subject)
				_, err := conn.SubscribeSync(subject)
				require.NoError(t, err)
				c.refused(conn, "Subscription to \""+subject+"\"")
			}
			for _, subject := range asked {
				require.NoError(t, conn.PublishRequest(subject, "_INBOX.markcheck", nil))
				c.refused(conn, "Publish to \""+subject+"\"")
			}
		}
	})

	t.Run("10 a slice that starts without the store of marks wakes", func(t *testing.T) {
		single := *w
		single.marksCopies = 1
		c := single.begin(t)
		a := c.agent("a1", statement{topics: []string{"news"}})
		c.owns(a)
		c.freezes("a1")
		restart := c.stopsLeader(marksStore)
		c.startFanout("fanout-2", 0, 1)
		c.publishes(topicPrefix+"news", "now")
		testwait.Eventually(t, "the answer turns", func() bool { return c.mail(ownerA, "a1").State == native.AnswerStateWaits })
		restart()
		testwait.Eventually(t, "the agent has the message", func() bool { return a.has("now") })
	})

	t.Run("11 no agent is frozen while the listener serves its session", func(t *testing.T) {
		c := w.begin(t)
		a := c.agent("a1", statement{})
		c.owns(a)
		c.moves("a1", "listener")
		c.givesUp("a1")
		require.Zero(t, c.owner.book.see("a1").frozen)
		c.moves("a1", "mail")
		c.freezes("a1")
	})

	t.Run("12 two processes of an owner read side by side", func(t *testing.T) {
		c := w.begin(t)
		first, second := c.agent("a1", statement{topics: []string{"news"}}), c.agent("a2", statement{})
		c.owns(first, second)
		c.freezes("a1", "a2")
		other := c.startOwner("owner-2", ownerA, c.owner.book)
		c.passes(15)
		require.Positive(t, c.owner.shared.Load()+other.shared.Load(), "no reading had a gap: the case showed nothing")
		for _, session := range []string{"a1", "a2"} {
			e := c.owner.book.see(session)
			require.Equal(t, isSuspended, e.state)
			require.Len(t, e.ids, 1, "no mark was written again")
		}
		c.publishes(topicPrefix+"news", "now")
		testwait.Eventually(t, "the agent has the message", func() bool { return first.has("now") })
		require.True(t, second.frozen())
		other.ends()
		c.passes(2)
		testwait.Eventually(t, "the passes are whole again", func() bool { return !c.owner.isShared.Load() })
		require.Equal(t, 0, second.starts)
	})
}

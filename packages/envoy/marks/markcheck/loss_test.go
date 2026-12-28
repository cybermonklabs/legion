//go:build natslive

package markcheck_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/topology"
)

var news = statement{topics: []string{"news"}}

// asleep freezes an agent for each session under the owner A, each with a role. A message then waits for the
// first one, and fan-out is stopped just before it says so, until tells.
func (c *rigCase) asleep(sessions ...string) (tells func()) {
	c.t.Helper()
	var agents []*agent
	for _, session := range sessions {
		agents = append(agents, c.agent(session, news))
		c.holdsRole(session, roleOf(session))
	}
	c.owns(agents...)
	c.freezes(sessions...)
	reached, tells := c.hold("fanout-1 writes waits")
	c.publishes(directPrefix+sessions[0], "waiting")
	reached()
	return tells
}

// started waits until o has started each agent and has it running, under no mark that stands.
func (c *rigCase) started(o *owner, sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		testwait.Eventually(c.t, session+" is started", func() bool {
			return o.book.see(session).state == isRunning && c.agents[session].begun() > 0
		})
		c.ended(session)
		require.Equal(c.t, 1, c.agents[session].begun(), session+" is started once")
	}
}

// markedAgain requires that each agent slept under one mark and was marked again under one new id.
func (c *rigCase) markedAgain(o *owner, sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		require.Len(c.t, o.book.see(session).ids, 2, session)
	}
}

func (a *agent) begun() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.starts
}

// hearsAll waits until each session has its topic again and has heard that mail may be missing.
func (c *rigCase) hearsAll(sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		testwait.Eventually(c.t, session+" hears that mail may be missing", func() bool { return c.agents[session].heardOfGaps() > 0 })
	}
	c.publishes(topicPrefix+"news", "after")
	for _, session := range sessions {
		testwait.Eventually(c.t, session+" has its topic again", func() bool { return c.agents[session].has("after") })
	}
}

// losesSilently empties store under the identity that it has. Fan-out finds that by the numbers of its
// messages and writes a new loss value, which the case writes in its place.
func (c *rigCase) losesSilently(store string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	summary, err := bus.ReadStreamSummary(ctx, c.api, store)
	require.NoError(c.t, err)
	c.remake(store, summary.ID)
	losses := map[string]string{}
	revision, err := read(ctx, c.api, lossKey, &losses)
	require.NoError(c.t, err)
	losses[store] = newID()
	_, err = write(ctx, c.admin, lossKey, losses, revision)
	require.NoError(c.t, err)
}

// copiesLog and putsBack are a backup of the log and its restore under a new identity.
func (c *rigCase) copiesLog() []*jetstream.RawStreamMsg {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	log, err := c.js.Stream(ctx, logStore)
	require.NoError(c.t, err)
	var held []*jetstream.RawStreamMsg
	for number := uint64(1); number <= log.CachedInfo().State.LastSeq; number++ {
		message, err := log.GetMsg(ctx, number)
		require.NoError(c.t, err)
		held = append(held, message)
	}
	return held
}

func (c *rigCase) putsBack(held []*jetstream.RawStreamMsg) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	c.remake(logStore, newID())
	for _, message := range held {
		ack, err := c.js.Publish(ctx, message.Subject, message.Data)
		require.NoError(c.t, err)
		require.Equal(c.t, message.Sequence, ack.Sequence)
	}
}

// losesKey takes the last value of one key away at the store, which tells nobody.
func (c *rigCase) losesKey(at key) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	stored, err := bus.LastValue(ctx, c.api, at.store, at.subject(), "markcheck")
	require.NoError(c.t, err)
	require.NotNil(c.t, stored.Data)
	store, err := c.js.Stream(ctx, at.store)
	require.NoError(c.t, err)
	require.NoError(c.t, store.DeleteMsg(ctx, stored.Seq))
}

// leads hands the lead of store, or of one of its readers, to member.
func (c *rigCase) leads(member int, store, reader string) {
	c.t.Helper()
	want := c.cluster.Name(member)
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": want}})
	require.NoError(c.t, err)
	what, stepDown := store, "$JS.API.STREAM.LEADER.STEPDOWN."+store
	if reader != "" {
		what, stepDown = store+"/"+reader, "$JS.API.CONSUMER.LEADER.STEPDOWN."+store+"."+reader
	}
	testwait.Eventually(c.t, want+" leads "+what, func() bool {
		leader := c.leader(store, reader)
		if leader != "" && leader != want {
			_, _ = c.admin.Request(stepDown, request, time.Second)
		}
		return leader == want
	})
}

func (c *rigCase) leader(store, reader string) string {
	ctx, cancel := c.context()
	defer cancel()
	stream, err := c.js.Stream(ctx, store)
	if err != nil {
		return ""
	}
	if reader == "" {
		return stream.CachedInfo().Cluster.Leader
	}
	consumer, err := stream.Consumer(ctx, reader)
	if err != nil || consumer.CachedInfo().Cluster == nil {
		return ""
	}
	return consumer.CachedInfo().Cluster.Leader
}

// rewrites stores the value of a key again, behind everything that the store holds.
func (c *rigCase) rewrites(at key) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	stored, err := bus.LastValue(ctx, c.api, at.store, at.subject(), "markcheck")
	require.NoError(c.t, err)
	require.NotNil(c.t, stored.Data)
	_, err = c.js.Publish(ctx, at.subject(), stored.Data)
	require.NoError(c.t, err)
}

// fillsFirstBlock writes to the store of marks until its first block is closed.
func (c *rigCase) fillsFirstBlock() (last uint64) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	for range 4 {
		ack, err := c.js.Publish(ctx, key{marksStore, "filler.1"}.subject(), []byte(strings.Repeat("x", 10_000)))
		require.NoError(c.t, err)
		last = ack.Sequence
	}
	return last
}

// cannotRead takes the first block of the store of marks from one server.
func (c *rigCase) cannotRead(member int, last uint64) {
	c.t.Helper()
	c.cluster.AwaitStreamStored(c.t, "$G", marksStore, 3, last)
	server := c.cluster.Servers[member]
	block := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", marksStore, "msgs", "1.blk")
	server.Stop(c.t)
	require.NoError(c.t, os.Chmod(block, 0))
	c.t.Cleanup(func() { _ = os.Chmod(block, 0o640) })
	server.Start(c.t)
	c.cluster.AwaitReady(c.t)
	c.cluster.AwaitStreamStored(c.t, "$G", marksStore, 3, last)
}

// unreadable is how many values that nobody can read fan-out has counted in the store of marks.
func (f *fanout) unreadable() int {
	count := 0
	for line := range strings.Lines(string(f.served.Text("envoy_unreadable_subject_total"))) {
		if rest, isIt := strings.CutPrefix(line, fmt.Sprintf("envoy_unreadable_subject_total{stream=%q", marksStore)); isIt {
			fields := strings.Fields(rest)
			n, _ := strconv.Atoi(fields[len(fields)-1])
			count += n
		}
	}
	return count
}

func (c *rigCase) reportsIncomplete(owner string, isIt bool) {
	c.t.Helper()
	line := fmt.Sprintf("envoy_marks_owner_incomplete{owner=%q} 0", owner)
	if isIt {
		line = strings.TrimSuffix(line, "0") + "1"
	}
	testwait.Eventually(c.t, "fan-out reports: "+line, func() bool {
		return strings.Contains(string(c.fanout.served.Text("envoy_marks_owner_incomplete")), line+"\n")
	})
}

func completeKey(owner string) key { return key{marksStore, native.MarkKindComplete + "." + owner} }

func mailKey(owner, session string) key {
	return key{fanoutStore, native.MarkKindMail + "." + owner + "." + session}
}

// fourAsleep has three agents of the owner A asleep and one of the owner B.
func fourAsleep(t *testing.T) (c *rigCase, other *owner, tells func()) {
	c = begin(t)
	foreign := c.agent("c1", statement{owner: ownerB, topics: []string{"news"}})
	c.holdsRole("c1", roleOf("c1"))
	other = c.startOwner("owner-b", ownerB, newBook(foreign))
	other.suspends("c1")
	testwait.Eventually(t, "the agent of the other owner is frozen", foreign.frozen)
	return c, other, c.asleep("a1", "a2", "a3")
}

func TestLoss1TheMarksAreLostWhileEveryPartRuns(t *testing.T) {
	t.Parallel()
	c, other, tells := fourAsleep(t)
	between, goesOn := c.hold("owner-1 sets the mark of a2")
	c.lose(marksStore)
	tells()
	between()
	c.keepsRoles("a1", "a2", "a3", "c1")
	done, ends := c.hold("owner-1 has written complete")
	goesOn()
	done()
	c.keepsRoles("a1", "a2", "a3", "c1")
	ends()
	c.started(c.owner, "a1", "a2", "a3")
	c.markedAgain(c.owner, "a1", "a2", "a3")
	c.started(other, "c1")
	c.markedAgain(other, "c1")
	testwait.Eventually(t, "a1 has its message", func() bool { return c.agents["a1"].has("waiting") })
}

func TestLoss2TheMarksAreLostWhileTheOwnerIsStopped(t *testing.T) {
	t.Parallel()
	c, other, tells := fourAsleep(t)
	crashed := c.agent("c2", statement{owner: ownerB})
	c.holdsRole("c2", roleOf("c2"))
	crashed.set(func(a *agent) { a.isAway = true })
	c.owner.ends()
	c.lose(marksStore)
	tells()
	c.eventuallyTakes(roleOf("c2"), claimer)
	c.keepsRoles("a1", "a2", "a3")
	c.started(other, "c1")
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	c.started(c.owner, "a1", "a2", "a3")
	c.markedAgain(c.owner, "a1", "a2", "a3")
}

func TestLoss3TheMarksAreLostAndTheOwnerNeverComesBack(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c, _, tells := fourAsleep(t)
	c.owner.ends()
	c.lose(marksStore)
	tells()
	c.reportsIncomplete(ownerA, true)
	c.reportsIncomplete(ownerB, false)
	time.Sleep(c.ages.silence + c.ages.hold)
	c.keepsRoles("a1", "a2", "a3")
	closed := time.Now()
	c.operates("marks", "complete", "--owner-is-gone", ownerA)
	c.keepsRoles("a1", "a2", "a3")
	for _, session := range []string{"a1", "a2", "a3"} {
		c.eventuallyTakes(roleOf(session), claimer)
		require.GreaterOrEqual(t, time.Since(closed), c.ages.hold)
	}
	c.reportsIncomplete(ownerA, false)
}

// losesAsleep loses stores while mail waits for a1, none for a2, and the place of a3 has ended.
func losesAsleep(t *testing.T, loses func(*rigCase)) {
	t.Parallel()
	c := begin(t)
	tells := c.asleep("a1", "a2", "a3")
	c.spoilsPlace("a3")
	loses(c)
	tells()
	c.started(c.owner, "a1", "a2", "a3")
	c.hearsAll("a1", "a2", "a3")
}

func TestLoss4TheMailboxWithFanOutsStore(t *testing.T) {
	losesAsleep(t, func(c *rigCase) { c.lose(mailboxStore, fanoutStore) })
}

func TestLoss4TheLog(t *testing.T) { losesAsleep(t, func(c *rigCase) { c.lose(logStore) }) }

func TestLoss4TheSessionRecords(t *testing.T) {
	losesAsleep(t, func(c *rigCase) { c.lose(recordsStore) })
}

func TestLoss4TheMailboxUnderItsOldIdentity(t *testing.T) {
	losesAsleep(t, func(c *rigCase) { c.losesSilently(mailboxStore) })
}

func TestLoss4TheLogUnderItsOldIdentity(t *testing.T) {
	losesAsleep(t, func(c *rigCase) { c.losesSilently(logStore) })
}

func TestLoss5EveryStore(t *testing.T) { losesAsleep(t, func(c *rigCase) { c.fresh() }) }

func TestLoss6TheLogComesBackWithTheEndOfAnEarlierAgent(t *testing.T) {
	t.Parallel()
	c := begin(t)
	former := c.agent("a1", news)
	former.endsSession()
	c.copied("a1")
	held := c.copiesLog()
	former.process.ends()
	next := c.agent("a1", news)
	c.owns(next)
	c.freezes("a1")
	c.putsBack(held)
	c.started(c.owner, "a1")
	require.Equal(t, native.MarkEndResumed, c.ended("a1").Reason)
	c.hearsAll("a1")
}

func TestLoss6TheLogComesBackWithoutATopic(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", news)
	c.copied("a1")
	held := c.copiesLog()
	a.follows("news", "more")
	c.copied("a1")
	a.set(func(a *agent) { a.isAway = true })
	c.putsBack(held)
	c.owns(a)
	c.givesUp("a1")
	require.Zero(t, c.owner.book.see("a1").frozen)
	a.set(func(a *agent) { a.isAway = false })
	c.hearsAll("a1")
	c.publishes(topicPrefix+"more", "of the topic")
	testwait.Eventually(t, "a1 has the topic again", func() bool { return a.has("of the topic") })
}

func TestLoss7TheOwnersReaderBreaksDuringAWake(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(*rigCase){
		"the owner's connection breaks during a wake": func(c *rigCase) { require.NoError(c.t, c.owner.conn.ForceReconnect()) },
		"the owner's reader gets another leader during a wake": func(c *rigCase) {
			reader := topology.OwnerReaderName(ownerA)
			c.leads((c.cluster.Member(c.leader(fanoutStore, reader))+1)%3, fanoutStore, reader)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := begin(t)
			tells := c.asleep("a1")
			breaks(c)
			tells()
			testwait.Eventually(t, "the wake is written", func() bool {
				return c.mail(ownerA, "a1") == nil || c.mail(ownerA, "a1").State == native.AnswerStateWaits
			})
			before := c.owner.passes.Load()
			testwait.Eventually(t, "a1 is started", func() bool { return c.agents["a1"].begun() == 1 })
			require.LessOrEqual(t, c.owner.passes.Load(), before+2)
			testwait.Eventually(t, "a1 has its message", func() bool { return c.agents["a1"].has("waiting") })
		})
	}
}

func TestLoss8AMarkThatTheStoresLeaderCannotRead(t *testing.T) { cannotReadAKey(t, false, false) }

func TestLoss8AMarkThatTheLeaderOfTheOwnersReaderCannotRead(t *testing.T) {
	cannotReadAKey(t, false, true)
}

func TestLoss8ACompleteThatTheStoresLeaderCannotRead(t *testing.T) { cannotReadAKey(t, true, false) }

func TestLoss8ACompleteThatTheLeaderOfTheOwnersReaderCannotRead(t *testing.T) {
	cannotReadAKey(t, true, true)
}

// cannotReadAKey has one server that cannot read the mark of a1, or the complete key where isComplete is
// true. That server leads the store of marks, or the owner's reader where isReaders is true.
func cannotReadAKey(t *testing.T, isComplete, isReaders bool) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	c := begin(t, func(w *world) { w.marksLimit = 100_000 })
	first, second := c.agent("a1", news), c.agent("a2", news)
	c.holdsRole("a1", roleOf("a1"))
	c.owns(first, second)
	c.freezes("a1")
	last := c.fillsFirstBlock()
	if isComplete {
		c.rewrites(markKey(ownerA, "a1"))
	} else {
		c.rewrites(completeKey(ownerA))
	}
	c.freezes("a2")
	ids := c.owner.book.see("a1").ids
	bad := (c.cluster.Member(c.leader(marksStore, "")) + 1) % 3
	c.cannotRead(bad, last)
	c.fanout.ends()
	reader := topology.OwnerReaderName(ownerA)
	leads := map[bool]int{true: bad, false: (bad + 1) % 3}
	c.leads(leads[!isReaders], marksStore, "")
	c.leads(leads[isReaders], marksStore, reader)
	c.fanout = c.startFanout("fanout-2", 0, 1)
	c.publishes(directPrefix+"a1", "now")
	testwait.Eventually(t, "a1 has its message", func() bool { return first.has("now") })
	c.keepsRoles("a1")
	frozen := c.owner.book.see("a2").frozen
	c.owner.suspends("a2")
	c.passes(3)
	require.Equal(t, frozen, c.owner.book.see("a2").frozen, "the owner freezes no agent while a key is unknown")
	require.Equal(t, ids, c.owner.book.see("a1").ids, "the owner writes no mark anew")
	require.LessOrEqual(t, first.begun(), 1)
	require.LessOrEqual(t, second.begun(), 1)
	if !isComplete || isReaders {
		require.Positive(t, c.fanout.unreadable()+int(c.owner.unread.Load()), "the value is counted")
	}
}

func TestLoss9TheServersLoseAMarkWhileNoMachineHasRoom(t *testing.T) {
	t.Parallel()
	c := begin(t)
	tells := c.asleep("a2", "a1")
	tells()
	c.started(c.owner, "a2")
	c.owner.hasNoRoom.Store(true)
	for _, state := range []state{isSuspended, isStarting} {
		require.Equal(t, state, c.owner.book.see("a1").state)
		before, passes := len(c.owner.book.see("a1").ids), c.owner.passes.Load()
		c.losesKey(markKey(ownerA, "a1"))
		testwait.Eventually(t, "the mark stands again", func() bool {
			standing, mark := c.standing(ownerA, "a1")
			ids := c.owner.book.see("a1").ids
			return standing == marks.Stands && len(ids) == before+1 && ids[before] == mark.ID
		})
		require.LessOrEqual(t, c.owner.passes.Load(), passes+2)
		c.keepsRoles("a1")
		require.True(t, c.agents["a1"].frozen())
	}
	c.owner.hasNoRoom.Store(false)
	c.started(c.owner, "a1")
}

func TestLoss9TheServersLoseAWakeWhileNoMachineHasRoom(t *testing.T) {
	t.Parallel()
	c := begin(t)
	tells := c.asleep("a1")
	c.owner.hasNoRoom.Store(true)
	tells()
	testwait.Eventually(t, "the wake is written", func() bool { return c.mail(ownerA, "a1").State == native.AnswerStateWaits })
	c.losesKey(mailKey(ownerA, "a1"))
	c.passes(2)
	c.stands("a1")
	require.True(t, c.agents["a1"].frozen())
	c.owner.hasNoRoom.Store(false)
	c.started(c.owner, "a1")
	testwait.Eventually(t, "a1 has its message", func() bool { return c.agents["a1"].has("waiting") })
}

func TestLoss10ASliceIsTakenOverRightAfterTheFreeze(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", news)
	c.owns(a)
	c.freezes("a1")
	c.leads((c.cluster.Member(c.leader(marksStore, ""))+1)%3, marksStore, "")
	c.startFanout("fanout-2", 0, 1)
	c.publishes(topicPrefix+"news", "now")
	testwait.Eventually(t, "a1 has its message", func() bool { return a.has("now") })
}

func TestLoss11AnAnswerOfTheServerLandsOnAKey(t *testing.T) {
	t.Parallel()
	for name, at := range map[string]key{
		"an answer of the server lands on a mark":     markKey(ownerA, "a1"),
		"an answer of the server lands on a complete": completeKey(ownerA),
		"an answer of the server lands on an answer":  mailKey(ownerA, "a1"),
	} {
		t.Run(name, func(t *testing.T) {
			c := begin(t)
			a := c.agent("a1", news)
			c.holdsRole("a1", roleOf("a1"))
			c.owns(a)
			c.freezes("a1")
			sets, goesOn := c.hold("owner-1 sets the mark of a1")
			c.spoils(at)
			if at.store == marksStore {
				sets()
				c.keepsRoles("a1")
				testwait.Eventually(t, "the value is counted", func() bool { return at != markKey(ownerA, "a1") || c.fanout.unreadable() > 0 })
				reached, ends := c.hold("owner-1 ends a1")
				goesOn()
				reached()
				standing, mark := c.standing(ownerA, "a1")
				require.Equal(t, marks.Stands, standing)
				require.Equal(t, mark.ID, c.owner.book.see("a1").ids[1])
				ends()
			}
			c.keepsRoles("a1")
			c.started(c.owner, "a1")
		})
	}
}

func TestLoss12TheRoleServicesStoreIsLostAlone(t *testing.T) {
	t.Parallel()
	c := begin(t)
	tells := c.asleep("a1", "a2")
	c.lose(rolesStore)
	c.started(c.owner, "a1", "a2")
	tells()
}

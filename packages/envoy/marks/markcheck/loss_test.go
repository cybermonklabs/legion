package markcheck

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	fanoutmarks "github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/topology"
)

var news = statement{topics: []string{"news"}}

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

func (c *rigCase) started(o *owner, sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		testwait.Eventually(c.t, session+" is started", func() bool {
			return o.book.see(session).State == marks.AgentRunning && c.agents[session].begun() > 0
		})
		testwait.Eventually(c.t, "no mark of "+session+" stands", func() bool {
			standing, _ := c.standing(o.owner, session)
			return !standing.Counts()
		})
		require.Equal(c.t, 1, c.agents[session].begun(), session+" is started once")
	}
}

func (c *rigCase) marksAgain(o *owner, sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		testwait.Eventually(c.t, "the mark of "+session+" stands again", func() bool {
			standing, mark := c.standing(o.owner, session)
			ids := o.book.see(session).ids
			return standing == marks.Stands && len(ids) == 2 && ids[1] == mark.ID
		})
		require.Zero(c.t, c.agents[session].begun())
	}
	o.hasNoRoom.Store(false)
	c.started(o, sessions...)
}

func (a *agent) begun() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.starts
}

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
	testwait.Eventually(c.t, "the log holds the messages of before alone", func() bool {
		c.remake(logStore, newID())
		for _, message := range held {
			_, err := c.js.Publish(ctx, message.Subject, message.Data, jetstream.WithExpectLastSequence(message.Sequence-1))
			if isConflict(err) {
				return false
			}
			require.NoError(c.t, err)
		}
		return true
	})
}

func (c *rigCase) losesKey(at key) {
	c.t.Helper()
	require.NotEmpty(c.t, c.text(at))
	c.removes(at)
}

func (c *rigCase) removes(at key) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	store, err := c.js.Stream(ctx, at.store)
	require.NoError(c.t, err)
	require.NoError(c.t, store.DeleteMsg(ctx, c.numberOf(at)))
}

func (c *rigCase) takesNext(store, reader string) (taken func() string) {
	c.t.Helper()
	other := c.connect(adminName)
	inbox := other.NewRespInbox()
	came, err := other.SubscribeSync(inbox)
	require.NoError(c.t, err)
	require.NoError(c.t, other.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+store+"."+reader, inbox, []byte(`{"batch":1,"expires":60000000000}`)))
	require.NoError(c.t, other.FlushTimeout(5*time.Second))
	time.Sleep(readerWait + c.ages.pass)
	return func() string {
		c.t.Helper()
		message, err := came.NextMsg(5 * time.Second)
		require.NoError(c.t, err, "another process has taken what the owner's reader brings next")
		return string(message.Data)
	}
}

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

func (c *rigCase) cannotRead(member int, at key) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	summary, err := bus.ReadStreamSummary(ctx, c.api, at.store)
	require.NoError(c.t, err)
	value := []byte(c.text(at))
	c.cluster.AwaitStreamStored(c.t, "$G", at.store, 3, summary.LastSeq)
	server := c.cluster.Servers[member]
	blocks := c.blocksOf(member, at.store)
	require.Len(c.t, blocks, 1)
	block := blocks[0]
	server.Stop(c.t)
	c.t.Cleanup(func() { server.Stop(c.t) })
	stored, err := os.ReadFile(block)
	require.NoError(c.t, err)
	require.Equal(c.t, 1, bytes.Count(stored, value))
	require.NoError(c.t, os.WriteFile(block, bytes.Replace(stored, value, bytes.Repeat([]byte("x"), len(value)), 1), 0o600))
	server.Start(c.t)
	c.cluster.AwaitReady(c.t)
	c.cluster.AwaitStreamStored(c.t, "$G", at.store, 3, summary.LastSeq)
}

func (c *rigCase) found(at key, canRead bool) (stored bus.StreamValue) {
	c.t.Helper()
	testwait.Eventually(c.t, fmt.Sprintf("a look at %s brings a value: %t", at.name, canRead), func() bool {
		ctx, cancel := c.context()
		defer cancel()
		answer, err := c.admin.RequestWithContext(ctx, "$JS.API.DIRECT.GET."+at.store+"."+at.subject(), nil)
		if err != nil {
			return false
		}
		stored = bus.StreamValue{}
		if answer.Header.Get("Status") == "" {
			stored.Seq, err = strconv.ParseUint(answer.Header.Get(jetstream.SequenceHeader), 10, 64)
			stored.Data = answer.Data
		}
		return err == nil && (stored.Seq != 0) == canRead
	})
	return stored
}

func (c *rigCase) misses(at key) {
	c.t.Helper()
	name, isOne := native.ParseMarkKey(at.name)
	require.True(c.t, isOne)
	missed := func() int64 {
		c.owner.mu.Lock()
		defer c.owner.mu.Unlock()
		return c.owner.missed[name]
	}
	before := missed()
	testwait.Eventually(c.t, "the owner finds nothing at "+at.name, func() bool { return missed() > before })
	c.passes(1)
}

func (f *fanout) unreadable(stream string) int { return unreadable(f.served, stream) }

func (r *roles) unreadable(stream string) int { return unreadable(r.served, stream) }

func unreadable(served *metrics.Registry, stream string) int {
	count := 0
	for line := range strings.Lines(string(served.Text("envoy_unreadable_subject_total"))) {
		if rest, isIt := strings.CutPrefix(line, fmt.Sprintf("envoy_unreadable_subject_total{stream=%q", stream)); isIt {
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

func rolesKey(owner, session string) key {
	return key{rolesStore, native.MarkKindRoles + "." + owner + "." + session}
}

func mailKey(owner, session string) key {
	return key{fanoutStore, native.MarkKindMail + "." + owner + "." + session}
}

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
	next := c.holdsInTurn("owner-1 sets the mark of a1", "owner-1 sets the mark of a2", "owner-1 sets the mark of a3")
	c.owner.hasNoRoom.Store(true)
	other.hasNoRoom.Store(true)
	c.lose(marksStore)
	tells()
	first, writes := next()
	writes()
	testwait.Eventually(t, first+" in the new store", func() bool {
		standing, _ := c.standing(ownerA, strings.TrimPrefix(first, "owner-1 sets the mark of "))
		return standing == marks.Stands
	})
	_, goesOn := next()
	require.Empty(t, c.text(completeKey(ownerA)), "the owner stands still between two of its writes")
	c.keepsRoles(errMarked, "a1", "a2", "a3", "c1")
	done, ends := c.hold("owner-1 has written complete")
	goesOn()
	_, goesOn = next()
	goesOn()
	done()
	c.keepsRoles(errMarked, "a1", "a2", "a3", "c1")
	ends()
	c.marksAgain(c.owner, "a1", "a2", "a3")
	c.marksAgain(other, "c1")
	testwait.Eventually(t, "a1 has its message", func() bool { return c.agents["a1"].has("waiting") })
}

func TestLoss2TheMarksAreLostWhileTheOwnerIsStopped(t *testing.T) {
	t.Parallel()
	c, other, tells := fourAsleep(t)
	crashed := c.agent("c2", statement{owner: ownerB})
	c.holdsRole("c2", roleOf("c2"))
	crashed.set(func(a *agent) { a.isAway = true })
	c.owner.ends()
	answered := c.mail(ownerA, "a2")
	require.Equal(t, native.AnswerStateNone, answered.State)
	c.lose(marksStore)
	tells()
	c.eventuallyTakes(roleOf("c2"), claimer)
	c.keepsRoles(errMarked, "a1", "a2", "a3")
	c.started(other, "c1")
	c.publishes(directPrefix+"a2", "while the marks are lost")
	testwait.Eventually(t, "fan-out says under the lost mark that mail waits", func() bool {
		answer := c.mail(ownerA, "a2")
		return answer != nil && answer.ID == answered.ID && answer.State == native.AnswerStateWaits
	})
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book, func(o *owner) { o.hasNoRoom.Store(true) })
	c.marksAgain(c.owner, "a1", "a2", "a3")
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
	c.keepsRoles(errMarked, "a1", "a2", "a3")
	c.roles.between(func() { c.roles.isOff.Store(true) })
	time.Sleep(c.ages.hold / 2)
	closed := time.Now()
	c.operates("marks", "complete", "--owner-is-gone", ownerA)
	c.roles.isOff.Store(false)
	c.holdsRoles(func(string) time.Time { return closed }, "a1", "a2", "a3")
	for _, session := range []string{"a1", "a2", "a3"} {
		c.eventuallyTakes(roleOf(session), claimer)
		require.GreaterOrEqual(t, time.Since(closed), c.ages.hold, "the role of "+session+" is kept for its time after its mark became absent")
	}
	c.reportsIncomplete(ownerA, false)
}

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
	require.Equal(t, native.MarkEndResumed, c.ended("a1").Reason, "the end from before the restore ends no mark")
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
	c.givesUp("a1", "mail: waits since ")
	require.Zero(t, c.owner.book.see("a1").frozen)
	a.set(func(a *agent) { a.isAway = false })
	c.hearsAll("a1")
	c.publishes(topicPrefix+"more", "of the topic")
	testwait.Eventually(t, "a1 has the topic again", func() bool { return a.has("of the topic") })
}

func TestLoss7TheOwnersReaderBreaksDuringAWake(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(*rigCase){
		"the owner's connection breaks during a wake": func(c *rigCase) { c.owner.conn.Load().Close() },
		"the owner's reader gets another leader during a wake": func(c *rigCase) {
			reader := topology.OwnerReaderName(ownerA)
			c.leads((c.cluster.Member(c.leader(fanoutStore, reader))+1)%3, fanoutStore, reader)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := begin(t)
			tells := c.asleep("a1")
			breaks(c)
			taken := c.takesNext(fanoutStore, topology.OwnerReaderName(ownerA))
			tells()
			require.Contains(t, taken(), `"state":"`+native.AnswerStateWaits+`"`)
			before := c.owner.passes.Load()
			testwait.Eventually(t, "a1 is started", func() bool { return c.agents["a1"].begun() == 1 })
			require.LessOrEqual(t, c.owner.book.see("a1").started, before+2)
			testwait.Eventually(t, "a1 has its message", func() bool { return c.agents["a1"].has("waiting") })
		})
	}
}

func TestLoss8AMarkThatTheStoresLeaderCannotRead(t *testing.T) {
	cannotReadAKey(t, markKey(ownerA, "a1"), false)
}

func TestLoss8AMarkThatTheServerOfTheOwnersReaderCannotRead(t *testing.T) {
	cannotReadAKey(t, markKey(ownerA, "a1"), true)
}

func TestLoss8ACompleteThatTheStoresLeaderCannotRead(t *testing.T) {
	cannotReadAKey(t, completeKey(ownerA), false)
}

func TestLoss8ACompleteThatTheServerOfTheOwnersReaderCannotRead(t *testing.T) {
	cannotReadAKey(t, completeKey(ownerA), true)
}

func cannotReadAKey(t *testing.T, at key, isOfReader bool) {
	t.Parallel()
	c := begin(t, func(w *world) { w.ages.giveUp = time.Hour })
	first, second, third := c.agent("a1", news), c.agent("a2", news), c.agent("a3", news)
	c.holdsRole("a1", roleOf("a1"))
	c.owns(first, second, third)
	c.freezes("a1")
	c.freezes("a2")
	c.owner.ends()
	c.fanout.ends()
	bad := (c.cluster.Member(c.leader(marksStore, "")) + 1) % 3
	good := (bad + 1) % 3
	c.cannotRead(bad, at)
	leader, reader := bad, good
	if isOfReader {
		leader, reader = good, bad
	}
	c.leads(leader, marksStore, "")
	c.leads(reader, marksStore, topology.OwnerReaderName(ownerA))
	before := c.found(at, true)
	require.NotNil(t, before.Data)
	c.found(at, false)
	isMark := at != completeKey(ownerA)
	reached, ends := func() {}, func() {}
	if isMark {
		reached, ends = c.hold("owner-2 ends a1")
	}
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book, func(o *owner) {
		o.hasNoRoom.Store(true)
		if name, _ := native.ParseMarkKey(at.name); isMark {
			o.missesAt.Store(&name)
		}
	})
	c.owner.suspends("a3")
	c.stands("a3")
	c.fanout = c.startFanout("fanout-2", 0, 1)
	canFreeze := isMark || isOfReader
	if canFreeze {
		testwait.Eventually(t, "a3, marked behind the value, is frozen", third.frozen)
	} else {
		c.staysAwakeBesideAnUnreadableComplete("a3")
	}
	c.keepsRoles(errMarked, "a1")
	c.owner.hasNoRoom.Store(false)
	if !isMark {
		c.misses(at)
	} else {
		testwait.Eventually(t, "the agent whose mark nobody can read is started", func() bool { return first.begun() == 1 })
		c.owner.missesAt.Store(nil)
		if !isOfReader {
			reached()
		}
	}
	require.Equal(t, before, c.found(at, true), "nothing is written over the value")
	started := second.begun()
	if !isMark {
		started += first.begun()
	}
	require.Zero(t, started, "no agent is started but by its message")
	ends()
	c.publishes(directPrefix+"a1", "now")
	c.publishes(directPrefix+"a2", "now")
	testwait.Eventually(t, "both agents have their message", func() bool { return first.has("now") && second.has("now") })
	c.passes(3)
	require.Equal(t, 1, first.begun())
	require.Equal(t, 1, second.begun())
	if isMark {
		stored, err := native.DecodeMark(before.Data)
		require.NoError(t, err)
		after, err := native.DecodeMark(c.found(at, true).Data)
		require.NoError(t, err)
		require.Equal(t, stored.ID, after.ID, "no new mark is written over the value")
		require.Positive(t, c.fanout.unreadable(marksStore)+int(c.owner.unread.Load()), "the value is counted")
	} else {
		require.Equal(t, before, c.found(at, true), "nothing is written over the value")
	}
	if !canFreeze {
		require.False(t, third.frozen(), "a3 is awake for as long as nobody can read the key")
		c.leads(good, marksStore, "")
		testwait.Eventually(t, "a3 is frozen once the key can be read", third.frozen)
	}
}

func (c *rigCase) staysAwakeBesideAnUnreadableComplete(session string) {
	c.t.Helper()
	c.counts(3)
	time.Sleep(3 * c.ages.pass)
	require.Positive(c.t, c.fanout.unreadable(marksStore), "fan-out counts the key that it cannot read")
	require.Nil(c.t, c.mail(ownerA, session), "fan-out says nothing yet")
	require.Empty(c.t, c.text(rolesKey(ownerA, session)), "the role service says nothing yet")
	require.False(c.t, c.agents[session].frozen())
}

// The end of a mark is still in the store. Fan-out has removed its answer, and the marker of that removal has gone by its age,
// so nothing tells fan-out of that mark any more. The server that leads the store next cannot read it, and a claim of the role
// is all that reads it there.
func TestLoss8AnEndThatOnlyTheRoleServiceReadsAndCannotRead(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.comparesEachMinute, w.readsAnew = true, true })
	c.owns(c.agent("a1", news))
	c.holdsRole("a1", roleOf("a1"))
	c.freezes("a1")
	c.owner.resumes("a1")
	c.runs("a1")
	c.rests("a1")
	c.owner.ends()
	c.roles.ends()
	require.Nil(t, c.mail(ownerA, "a1"), "fan-out has removed its answer")
	c.removes(mailKey(ownerA, "a1"))
	bad := (c.cluster.Member(c.leader(marksStore, "")) + 1) % 3
	c.cannotRead(bad, markKey(ownerA, "a1"))
	c.leads(bad, marksStore, "")
	before := c.roles.unreadable(marksStore)
	c.keepsRoles(errMarked, "a1")
	require.Greater(t, c.roles.unreadable(marksStore), before, "the claim that is refused counts the value")
	time.Sleep(2 * fanoutmarks.ReadAnewAfter * c.compareEvery())
	require.Zero(t, c.fanout.unreadable(marksStore), "fan-out has forgotten the mark, and reads it no more")
}

func TestLoss9TheServersLoseAMarkWhileNoMachineHasRoom(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]func(*rigCase, key){
		"a mark is gone": func(c *rigCase, at key) { c.losesKey(at) },
		"an older end is in the place of a mark": func(c *rigCase, at key) {
			older, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: newID(),
				At: time.Now().UTC().Truncate(time.Millisecond), Reason: native.MarkEndResumed})
			require.NoError(c.t, err)
			c.puts(at, string(older))
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := begin(t)
			tells := c.asleep("a2", "a1")
			tells()
			c.started(c.owner, "a2")
			c.owner.hasNoRoom.Store(true)
			for _, state := range []marks.AgentState{marks.AgentSuspended, marks.AgentStarting} {
				require.Equal(t, state, c.owner.book.see("a1").State)
				time.Sleep(c.ages.again)
				before, passes := len(c.owner.book.see("a1").ids), c.owner.passes.Load()
				loses(c, markKey(ownerA, "a1"))
				testwait.Eventually(t, "the mark stands again", func() bool {
					standing, mark := c.standing(ownerA, "a1")
					ids := c.owner.book.see("a1").ids
					return standing == marks.Stands && len(ids) == before+1 && ids[before] == mark.ID
				})
				require.LessOrEqual(t, c.owner.book.see("a1").marked, passes+2)
				c.keepsRoles(errMarked, "a1")
				require.True(t, c.agents["a1"].frozen())
			}
			c.owner.hasNoRoom.Store(false)
			c.started(c.owner, "a1")
		})
	}
}

func TestLoss9TheServersLoseAWakeWhileNoMachineHasRoom(t *testing.T) {
	t.Parallel()
	c := begin(t)
	tells := c.asleep("a1")
	c.owner.ends()
	tells()
	testwait.Eventually(t, "the wake is written", func() bool { return c.mail(ownerA, "a1").State == native.AnswerStateWaits })
	c.losesKey(mailKey(ownerA, "a1"))
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book, func(o *owner) { o.hasNoRoom.Store(true) })
	testwait.Eventually(t, "the owner starts the agent on the missing answer", func() bool { return c.owner.book.see("a1").State == marks.AgentStarting })
	c.stands("a1")
	require.True(t, c.agents["a1"].frozen())
	c.owner.hasNoRoom.Store(false)
	c.started(c.owner, "a1")
	testwait.Eventually(t, "a1 has its message", func() bool { return c.agents["a1"].has("waiting") })
}

func TestLoss10ASliceIsTakenOverRightAfterTheFreezeWithoutTheStoreOfMarks(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.marksCopies = 1 })
	a := c.agent("a1", news)
	c.owns(a)
	c.freezes("a1")
	written, goesOn := c.hold("fanout-1 writes waits")
	c.publishes(topicPrefix+"news", "copied by the former owner")
	written()
	c.copied("a1")
	restart := c.stopsTheOnlyServerOfTheMarks()
	c.startFanout("fanout-2", 0, 1)
	testwait.Eventually(t, "a1 has its message", func() bool { return a.has("copied by the former owner") })
	restart()
	goesOn()
	c.freezesAtLast("a1")
	c.publishes(topicPrefix+"news", "copied by the next owner")
	testwait.Eventually(t, "a1 has its next message", func() bool { return a.has("copied by the next owner") })
}

func TestLoss11AnAnswerOfTheServerLandsOnAMark(t *testing.T) {
	t.Parallel()
	c := twoAsleep(t)
	sets, goesOn := c.hold("owner-1 sets the mark of a1")
	c.spoils(markKey(ownerA, "a1"))
	sets()
	c.keepsRoles(errMarked, "a1")
	testwait.Eventually(t, "the value is counted", func() bool { return c.fanout.unreadable(marksStore) > 0 && c.owner.unread.Load() > 0 })
	reached, ends := c.hold("owner-1 ends a1")
	goesOn()
	reached()
	standing, mark := c.standing(ownerA, "a1")
	require.Equal(t, marks.Stands, standing)
	require.Equal(t, mark.ID, c.owner.book.see("a1").ids[1])
	c.keepsRoles(errMarked, "a1")
	ends()
	c.started(c.owner, "a1")
	require.Zero(t, c.agents["a2"].begun())
}

func TestLoss11AnAnswerOfTheServerLandsOnAComplete(t *testing.T) {
	t.Parallel()
	c := twoAsleep(t)
	right := c.text(completeKey(ownerA))
	writes, goesOn := c.hold("owner-1 writes complete")
	c.spoils(completeKey(ownerA))
	writes()
	c.keepsRoles(errMarked, "a1", "a2")
	goesOn()
	testwait.Eventually(t, "the complete key is right again", func() bool { return c.text(completeKey(ownerA)) == right })
	c.passes(3)
	c.keepsRoles(errMarked, "a1", "a2")
	require.Zero(t, c.agents["a1"].begun()+c.agents["a2"].begun())
}

func TestLoss11AnAnswerOfTheServerLandsOnAnAnswer(t *testing.T) {
	t.Parallel()
	c := twoAsleep(t)
	c.spoils(mailKey(ownerA, "a1"))
	c.keepsRoles(errMarked, "a1")
	c.started(c.owner, "a1")
	require.Zero(t, c.agents["a2"].begun())
}

func twoAsleep(t *testing.T) *rigCase {
	t.Helper()
	c := begin(t)
	first, second := c.agent("a1", news), c.agent("a2", news)
	c.holdsRole("a1", roleOf("a1"))
	c.holdsRole("a2", roleOf("a2"))
	c.owns(first, second)
	c.freezes("a1", "a2")
	return c
}

// The owner's database comes back while five agents sleep and mail waits for each:
//   - a1's row is from before its suspend.
//   - Those of a2 and a3 are from during it, under the same mark. For a3 there is no time left to wait for the answers.
//   - a4's is from before its suspend, and an operator has ended its mark meanwhile.
//   - a5 has no row, since the backup is from before it was made.
func TestLoss17TheOwnersRecordsComeBackFromABackup(t *testing.T) {
	t.Parallel()
	c := begin(t)
	sessions := []string{"a1", "a2", "a3", "a4", "a5"}
	c.sleepers(append(sessions, "a6")...)
	c.owner.ends()
	marked := func(session string) *marks.Agent {
		slept := c.owner.book.see(session)
		return &marks.Agent{State: marks.AgentSuspending, MarkID: slept.MarkID, MarkStore: slept.MarkStore, SuspendedAt: slept.SuspendedAt, MayHaveAnswers: true}
	}
	ended := c.owner.book.see("a4").MarkID
	for session, as := range map[string]*marks.Agent{"a1": {}, "a2": marked("a2"), "a3": marked("a3"), "a4": {}, "a5": nil, "a6": marked("a6")} {
		c.owner.book.comesBack(session, as)
	}
	for _, session := range []string{"a2", "a6"} {
		c.owner.book.becomes(session, func(now *entry) { now.since = time.Now().Add(time.Hour) })
	}
	c.owner.book.becomes("a3", func(now *entry) { now.since = time.Now().Add(-time.Hour) })
	text, err := native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: ended, At: time.Now(), Host: "host", Reason: native.MarkEndOperator})
	require.NoError(t, err)
	c.puts(markKey(ownerA, "a4"), string(text))
	for _, session := range sessions {
		c.publishes(directPrefix+session, "now")
	}

	c.owner = c.startOwner("owner-2", ownerA, c.owner.book, func(o *owner) { o.isBlind.Store(true) })
	c.passes(3)
	c.keepsRoles(errMarked, "a1", "a2", "a3", "a5")
	for _, session := range []string{"a1", "a4", "a5"} {
		require.Zero(t, c.agents[session].begun(), "the runtime does not say yet what %s does", session)
	}
	for _, session := range []string{"a1", "a2", "a3", "a5"} {
		standing, _ := c.standing(ownerA, session)
		require.Equal(t, marks.Stands, standing, session)
		require.Equal(t, native.AnswerStateWaits, c.mail(ownerA, session).State, "the hour alert counts its mail")
	}
	require.Equal(t, text, []byte(c.text(markKey(ownerA, "a4"))), "the owner writes no end while its agent sleeps")

	require.Equal(t, marks.AgentSuspending, c.owner.book.see("a6").State, "the answers of a suspend from before that freeze no agent now")

	c.owner.isBlind.Store(false)
	for _, session := range sessions {
		c.hasStarted(session, "now")
	}
	c.hasStarted("a6", "")
	require.False(t, c.owner.book.see("a4").OperatorEndedAt.IsZero(), "the record keeps the time of the operator's end")
	require.Equal(t, ended, c.ended("a4").ID, "no mark goes again over the end of an operator")
}

// The mark is lost along with the row, and so are both answers, so no look finds anything. The runtime gives no answer at
// first, and complete waits for it.
func TestLoss18ARecordFromBeforeTheSuspendBesideAnEmptyStore(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1", "a2")
	c.owner.ends()
	c.fanout.ends()
	c.owner.book.comesBack("a1", &marks.Agent{})
	c.owner.book.comesBack("a2", nil)
	c.lose(marksStore)
	for _, session := range []string{"a1", "a2"} {
		c.losesKey(mailKey(ownerA, session))
		c.losesKey(rolesKey(ownerA, session))
	}
	c.fanout = c.startFanout("fanout-2", 0, 1)
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book, func(o *owner) { o.isBlind.Store(true); o.hasNoRoom.Store(true) })
	c.passes(3)
	require.Empty(t, c.text(completeKey(ownerA)), "an agent can sleep against its record")
	c.owner.isBlind.Store(false)
	for _, session := range []string{"a1", "a2"} {
		c.stands(session)
		c.keepsRoles(errMarked, session)
		c.publishes(directPrefix+session, "now")
	}
	c.owner.hasNoRoom.Store(false)
	c.hasStarted("a1", "now")
	c.hasStarted("a2", "now")
}

// The record says that the agent is starting and that its start was sent, and the agent sleeps: that start had no effect, or
// the record is from before a later suspend.
func TestLoss18AStartThatHadNoEffectIsSentAgain(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1")
	c.owner.ends()
	slept := c.owner.book.see("a1")
	c.owner.book.comesBack("a1", &marks.Agent{State: marks.AgentStarting, MarkID: slept.MarkID, MarkStore: slept.MarkStore, SuspendedAt: slept.SuspendedAt, Mail: slept.Mail, Roles: slept.Roles, MayHaveAnswers: true, ReportID: "of an earlier start"})
	c.owner.book.becomes("a1", func(now *entry) { now.hasStarted = true })
	c.publishes(directPrefix+"a1", "now")
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	c.hasStarted("a1", "now")
}

// The record has come back as "suspending" and the agent sleeps. While a look compares the two, another process of the owner
// gives that suspend up. The save is refused then, and says nothing about the new record.
func TestLoss19ARefusedComparisonIsMadeAgain(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1")
	slept := c.owner.book.see("a1")
	c.owner.hasNoRoom.Store(true)
	c.passes(1)
	hasRead, goesOn := c.hold("owner-1 has read the record of a1, suspending")
	c.owner.book.comesBack("a1", &marks.Agent{State: marks.AgentSuspending, MarkID: slept.MarkID, MarkStore: slept.MarkStore, SuspendedAt: slept.SuspendedAt, MayHaveAnswers: true})
	looked := make(chan error, 1)
	go func() { looked <- c.owner.loop.Look(t.Context(), "a1") }()
	hasRead()
	c.owner.book.becomes("a1", func(now *entry) { now.becomes(now.Start(), 0) })
	goesOn()
	require.NoError(t, <-looked)
	require.True(t, c.agents["a1"].frozen())
	standing, _ := c.standing(ownerA, "a1")
	require.Equal(t, marks.Stands, standing, "the agent sleeps, and nothing has started it")
	c.owner.hasNoRoom.Store(false)
	c.hasStarted("a1", "")
}

// The record waits for a report since it has found a mark, and comes back from a backup so. The agent has answered a later
// question by then, or that one before it was suspended for maintenance. Neither is a report to the record that is there now.
func TestLoss19TheQuestionOfARestoredRecordIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, isHeld := range map[string]bool{"beside a later question": false, "after a suspend since": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := begin(t)
			c.sleepers("a1")
			c.owner.resumes("a1")
			c.runs("a1")
			c.rests("a1")
			a := c.agents["a1"]
			a.set(func(a *agent) { a.isAway = true })
			c.writes(ownerA, "a1", native.Mark{State: native.MarkStateStands, Title: "of a1"})
			testwait.Eventually(t, "the record waits for a report", func() bool { return c.owner.book.see("a1").ReportID != "" })
			c.passes(1)
			waits := c.owner.book.see("a1").Agent
			if !isHeld {
				c.owner.book.becomes("a1", func(now *entry) { now.becomes(now.Adopts(marks.Found{Data: []byte("damage"), Revision: 1}), 0) })
				c.passes(1)
			}
			testwait.Eventually(t, "the program has passed the question on", func() bool { return a.lastQuestion() == c.owner.book.see("a1").ReportID })
			c.owner.ends()
			asked := c.owner.book.see("a1").ReportID
			a.set(func(a *agent) { a.isAway = false })
			testwait.Eventually(t, "the agent has answered", func() bool { return a.lastReport() == asked })
			a.set(func(a *agent) { a.isAway = true })
			if isHeld {
				a.freezes()
			}
			c.owner.book.comesBack("a1", &waits)
			c.owner.book.becomes("a1", func(now *entry) { now.isHeld = isHeld })
			c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
			c.passes(3)
			standing, _ := c.standing(ownerA, "a1")
			require.Equal(t, marks.Stands, standing, "the agent has answered another question than this record's")
			if isHeld {
				c.owner.book.becomes("a1", func(now *entry) { now.isHeld = false })
				testwait.Eventually(t, "the agent runs once the maintenance is over", func() bool { return a.begun() == 2 && !a.frozen() })
				c.passes(3)
			}
			standing, _ = c.standing(ownerA, "a1")
			require.Equal(t, marks.Stands, standing, "the agent has not answered this record")
			a.set(func(a *agent) { a.isAway = false })
			c.ended("a1")
			c.rests("a1")
		})
	}
}

// An answer is left for a session that has no agent and no row. The owner's reader brings it once, and that process stops right
// before it ends the mark. The next process finds in the row what is owed, and the row goes once the answer has gone.
func TestLoss20AnAnswerWithoutARowOutlivesItsProcess(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1")
	reached, release := c.hold("owner-1 ends gone")
	left := newID()
	c.puts(mailKey(ownerA, "gone"), `{"id":"`+left+`","state":"waits","since":"2026-12-28T03:00:00Z"}`)
	reached()
	c.owner.ends()
	release()
	require.False(t, c.owner.book.see("gone").IsAtRest())
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	testwait.Eventually(t, "the mark of that answer has ended", func() bool {
		standing, mark := c.standing(ownerA, "gone")
		return standing == marks.Ended && mark.ID == left
	})
	testwait.Eventually(t, "fan-out has removed the answer", func() bool { return c.mail(ownerA, "gone") == nil })
	testwait.Eventually(t, "the row is gone", func() bool { return c.owner.book.see("gone").agent == nil })
	require.Zero(t, c.agents["a1"].begun())
}

// Each agent is suspended against its record: a1 by a call from before a restore, a2 for maintenance, and a3 while its
// owner deletes it.
func TestLoss19WhatExplainsASuspendedAgent(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1", "a2", "a3")
	for _, session := range []string{"a1", "a2"} {
		c.owner.resumes(session)
		c.runs(session)
		c.rests(session)
	}
	c.owner.book.becomes("a2", func(now *entry) { now.isHeld = true })
	c.owner.book.becomes("a3", func(now *entry) { now.becomes(now.Delete(), c.owner.passes.Load()) })
	c.agents["a1"].freezes()
	c.agents["a2"].freezes()
	testwait.Eventually(t, "a1 runs again", func() bool { return c.agents["a1"].begun() == 2 && !c.agents["a1"].frozen() })
	c.publishes(directPrefix+"a1", "now")
	testwait.Eventually(t, "a1 has its message", func() bool { return c.agents["a1"].has("now") })
	require.Equal(t, native.MarkEndDeleted, c.ended("a3").Reason)
	for _, session := range []string{"a1", "a2", "a3"} {
		c.rests(session)
	}
	c.writes(ownerA, "a2", native.Mark{State: native.MarkStateStands, Title: "of a2"})
	testwait.Eventually(t, "the record notes that mark", func() bool { return c.owner.book.see("a2").FoundID != "" })
	c.passes(3)
	require.True(t, c.agents["a2"].frozen(), "maintenance goes on")
	standing, _ := c.standing(ownerA, "a2")
	require.Equal(t, marks.Stands, standing, "a2 has not reported back since")
	require.True(t, c.agents["a3"].frozen(), "an agent that its owner deletes is not started")
	require.Zero(t, c.agents["a3"].begun())
	c.owner.book.becomes("a2", func(now *entry) { now.isHeld = false })
	testwait.Eventually(t, "a2 runs once the maintenance is over", func() bool { return c.agents["a2"].begun() == 2 && !c.agents["a2"].frozen() })
	c.ended("a2")
	c.rests("a2")
}

// Three agents sleep under their marks and a maintenance hold, and the owner's records come back. Those of a1 and a2 say
// "suspending": the time to wait for the answers is over for a1, and mail waits for a2. The suspend of a3 was given up, and its
// record owes the end of the mark. No agent reports before the test lets it.
func TestLoss19NoMarkEndsUnderAHold(t *testing.T) {
	t.Parallel()
	c := begin(t)
	sessions := []string{"a1", "a2", "a3"}
	c.sleepers(sessions...)
	c.owner.ends()
	for _, session := range sessions {
		slept := c.owner.book.see(session)
		record := marks.Agent{State: marks.AgentSuspending, MarkID: slept.MarkID, MarkStore: slept.MarkStore, SuspendedAt: slept.SuspendedAt, MayHaveAnswers: true}
		if session == "a3" {
			record = record.Start()
		}
		c.owner.book.comesBack(session, &record)
		c.owner.book.becomes(session, func(now *entry) { now.isHeld = true })
		c.agents[session].set(func(a *agent) { a.isAway = true })
	}
	c.owner.book.becomes("a1", func(now *entry) { now.since = time.Now().Add(-time.Hour) })
	c.publishes(directPrefix+"a2", "now")
	testwait.Eventually(t, "mail waits for a2", func() bool { return c.mail(ownerA, "a2").State == native.AnswerStateWaits })

	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	c.passes(5)
	for _, session := range sessions {
		standing, _ := c.standing(ownerA, session)
		require.Equal(t, marks.Stands, standing, "%s sleeps under its mark", session)
		require.True(t, c.agents[session].frozen(), "the hold on %s goes on", session)
		require.Zero(t, c.agents[session].begun(), "nothing starts %s under its hold", session)
	}
	c.keepsRoles(errMarked, sessions...)

	for _, session := range sessions {
		c.owner.book.becomes(session, func(now *entry) { now.isHeld = false })
	}
	for _, session := range sessions {
		testwait.Eventually(t, session+" is started once the hold is over", func() bool { return c.agents[session].begun() == 1 })
	}
	c.passes(3)
	for _, session := range sessions {
		standing, _ := c.standing(ownerA, session)
		require.Equal(t, marks.Stands, standing, "%s has not reported back since its start", session)
		c.agents[session].set(func(a *agent) { a.isAway = false })
	}
	c.hasStarted("a1", "")
	c.hasStarted("a2", "now")
	c.hasStarted("a3", "")
}

func (c *rigCase) hasStarted(session, text string) {
	c.t.Helper()
	c.started(c.owner, session)
	if text != "" {
		testwait.Eventually(c.t, session+" has its message", func() bool { return c.agents[session].has(text) })
	}
	c.rests(session)
}

// A later release, or damage, has written what nobody can decode over the answers of three agents: a1 has lost its mark, that
// of a2 stands, and that of a3 has ended.
func TestLoss11AnAnswerThatNobodyCanDecode(t *testing.T) {
	t.Parallel()
	c := begin(t)
	c.sleepers("a1", "a2", "a3")
	c.fanout.ends()
	c.owner.resumes("a3")
	c.runs("a3")
	c.isOver("a3", math.MaxInt64)
	c.owner.ends()
	named := `{"id":"` + c.owner.book.see("a1").MarkID + `","state":"later"}`
	c.puts(mailKey(ownerA, "a1"), named)
	c.losesKey(markKey(ownerA, "a1"))
	c.puts(mailKey(ownerA, "a2"), `{"state":"later"}`)
	c.puts(mailKey(ownerA, "a3"), `{"state":"later"}`)
	c.fanout = c.startFanout("fanout-2", 0, 1)
	waits := func(session string) bool {
		answer, err := native.DecodeAnswer([]byte(c.text(mailKey(ownerA, session))))
		return err == nil && answer.State == native.AnswerStateWaits && answer.ID == c.owner.book.see(session).MarkID
	}
	testwait.Eventually(t, "mail can have waited for the agent whose mark stands", func() bool { return waits("a2") })
	testwait.Eventually(t, "nothing is left of a mark that has ended", func() bool { return c.text(mailKey(ownerA, "a3")) == "" })
	testwait.Eventually(t, "each of the three is counted, also where the slice has written or removed it since", func() bool { return c.fanout.unreadable(fanoutStore) >= 3 })
	require.Zero(t, c.fanout.unreadable(marksStore), "each mark is one that it can read")
	c.publishes(directPrefix+"a1", "now")
	testwait.Eventually(t, "mail waits under that mark", func() bool { return waits("a1") })
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	c.started(c.owner, "a1", "a2")
	for _, session := range []string{"a1", "a2", "a3"} {
		c.rests(session)
	}
	c.freezes("a1", "a2", "a3")
	c.owner.isOff.Store(true)
	for _, session := range []string{"a1", "a2", "a3"} {
		c.rests(session)
	}
}

func TestLoss12TheRoleServicesStoreIsLostAlone(t *testing.T) {
	t.Parallel()
	const first = 1 << 30
	for name, next := range map[string]uint64{"it starts lower": first - 10_000, "it starts higher": first + 10_000} {
		t.Run(name, func(t *testing.T) {
			c := begin(t, func(w *world) { w.firstNumbers = map[string]uint64{rolesStore: first} })
			tells := c.asleep("a1", "a2")
			c.firstNumbers[rolesStore] = next
			c.lose(rolesStore)
			c.started(c.owner, "a1", "a2")
			tells()
		})
	}
}

// The role service answers again in its new store before the owner looks, a2 first. So a2's answer comes where the lease of
// a1 was in the lost store, and the answer of a1 where its old one was, with the same words. Only the number tells the two apart.
func TestLoss12TheNewStoreOfTheRoleServiceHoldsTheSameWordsAtTheSamePlace(t *testing.T) {
	t.Parallel()
	c := begin(t)
	first, second := c.agent("a1", news), c.agent("a2", news)
	c.holdsRole("a1", roleOf("a1"))
	c.owns(first, second)
	c.freezes("a1")
	c.freezes("a2")
	c.owner.ends()
	c.roles.ends()
	before, words := c.numberOf(leaseKey(roleOf("a1"))), c.text(rolesKey(ownerA, "a1"))
	require.Equal(t, before+1, c.numberOf(rolesKey(ownerA, "a1")))
	c.lose(rolesStore)
	for _, session := range []string{"a2", "a1"} {
		require.NoError(t, c.roles.judge(testwait.Context(t), ownerA, session))
	}
	require.Equal(t, c.numberOf(rolesKey(ownerA, "a2"))+1, c.numberOf(rolesKey(ownerA, "a1")))
	require.Equal(t, words, c.text(rolesKey(ownerA, "a1")))
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	c.started(c.owner, "a1", "a2")
}

func (c *rigCase) reachesBlock(block int) {
	c.t.Helper()
	for n := 0; len(c.blocksOf(0, marksStore)) < block; n++ {
		c.writes(ownerB, fmt.Sprintf("filler-%d-%d", block, n), native.Mark{State: native.MarkStateEnded, Reason: native.MarkEndSession, Title: strings.Repeat("t", native.MarkTitleMaxBytes)})
	}
}

func (c *rigCase) blocksOf(member int, store string) []string {
	c.t.Helper()
	blocks, err := filepath.Glob(filepath.Join(c.cluster.Servers[member].StoreDir(), "jetstream", "$G", "streams", store, "msgs", "*.blk"))
	require.NoError(c.t, err)
	slices.SortFunc(blocks, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b)) })
	return blocks
}

func (c *rigCase) cannotOpen(member, block int) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	summary, err := bus.ReadStreamSummary(ctx, c.api, marksStore)
	require.NoError(c.t, err)
	c.cluster.AwaitStreamStored(c.t, "$G", marksStore, 3, summary.LastSeq)
	server, file := c.cluster.Servers[member], c.blocksOf(member, marksStore)[block-1]
	server.Stop(c.t)
	require.NoError(c.t, os.Chmod(file, 0))
	c.t.Cleanup(func() { _ = os.Chmod(file, 0o640) })
	server.Start(c.t)
	c.cluster.AwaitReady(c.t)
	c.cluster.AwaitStreamStored(c.t, "$G", marksStore, 3, summary.LastSeq)
}

func (c *rigCase) writes(owner, session string, mark native.Mark) {
	c.t.Helper()
	mark.ID, mark.At, mark.Host = newID(), time.Now(), "host"
	text, err := native.EncodeMark(mark)
	require.NoError(c.t, err)
	c.puts(markKey(owner, session), string(text))
}

func TestLoss13AReaderOfTheOwnerThatStandsStillIsTold(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.marksLimit = 100_000 })
	c.sleepers("a1", "a2")
	for _, session := range []string{"a1", "a2"} {
		c.owner.resumes(session)
		c.ended(session)
		c.runs(session)
		c.rests(session)
	}
	c.owner.ends()
	c.reachesBlock(2)
	c.writes(ownerA, "a3", native.Mark{State: native.MarkStateEnded, Reason: native.MarkEndResumed})
	c.reachesBlock(3)
	reader := topology.OwnerReaderName(ownerA)
	bad := (c.cluster.Member(c.leader(marksStore, "")) + 1) % 3
	good := (bad + 1) % 3
	c.cannotOpen(bad, 2)
	c.leads(good, marksStore, "")
	c.leads(bad, marksStore, reader)
	c.writes(ownerA, "a2", native.Mark{State: native.MarkStateStands, Title: "an old process writes late"})
	testwait.Eventually(t, "both answer that mark", func() bool {
		return c.mail(ownerA, "a2") != nil && strings.Contains(c.valueOf(rolesStore, native.RolesKey, "a2"), native.AnswerStateNone)
	})
	stopped := c.opensOwner(c.cluster.URL(), ownerA)
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		testwait.Eventually(t, "a process that then stops takes the answers of "+kind, func() bool {
			came, err := stopped.Changes(testwait.Context(t), kind, c.ages.pass)
			return err == nil && came.IsThrough
		})
	}

	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	testwait.Eventually(t, "the owner tells of the reader that stands still", func() bool { return c.owner.stalled.Load() != nil })
	stalled := *c.owner.stalled.Load()
	require.Positive(t, stalled.Pending)
	require.Positive(t, stalled.Delivered, "the block before can be read")
	require.Equal(t, []string{ownerA, marksStore, reader}, []string{stalled.Owner, stalled.Stream, stalled.Reader})
	c.passes(3)
	require.NotNil(t, c.owner.stalled.Load(), "a pass that brings the block before again ends no report")
	standing, _ := c.standing(ownerA, "a2")
	require.Equal(t, marks.Stands, standing, "the reader hides the mark")
	require.Zero(t, c.fanout.unreadable(marksStore), "the server that leads the store can read each value")

	tool := c.connect(endTool)
	next, err := bus.NextValue(testwait.Context(t), bus.JetStreamAPI{Requests: tool}, marksStore, markKey(ownerA, "*").subject(), stalled.Delivered+1)
	require.NoError(t, err)
	require.Equal(t, markKey(ownerA, "a3").subject(), next.Subject, "the first mark that the reader did not bring")
	c.asksInVain(tool, "$JS.API.CONSUMER.LEADER.STEPDOWN."+marksStore+"."+reader,
		"$JS.API.STREAM.MSG.GET."+fanoutStore, "$JS.API.DIRECT.GET."+fanoutStore+"."+mailKey(ownerA, "a2").subject(),
		"$JS.API.STREAM.MSG.GET."+rolesStore, "$JS.API.DIRECT.GET."+rolesStore+"."+rolesKey(ownerA, "a2").subject())
	c.leads(good, marksStore, reader)
	require.Equal(t, native.MarkEndResumed, c.ended("a2").Reason, "the owner finds the mark once another server leads its reader")
	testwait.Eventually(t, "the report ends", func() bool { return c.owner.stalled.Load() == nil })
}

func TestLoss14NoAgentFreezesWhileItsOwnerCountsAsGone(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t, func(w *world) { w.comparesEachMinute = true })
	a := c.agent("a1", statement{topics: []string{"news"}})
	c.owns(a)
	c.passes(2)
	c.owner.isBehind.Store(true)
	c.operates("marks", "complete", "--owner-is-gone", ownerA)
	c.owner.suspends("a1")
	c.stands("a1")
	time.Sleep(3 * c.compareEvery())
	require.Nil(t, c.mail(ownerA, "a1"), "fan-out says nothing yet")
	require.False(t, a.frozen())
	c.owner.isBehind.Store(false)
	c.freezesAtLast("a1")
	c.owner.ends()
	c.losesKey(markKey(ownerA, "a1"))
	c.publishes(topicPrefix+"news", "now")
	testwait.Eventually(t, "fan-out says under the lost mark that mail waits", func() bool {
		answer := c.mail(ownerA, "a1")
		return answer != nil && answer.State == native.AnswerStateWaits
	})
}

func TestLoss15AnOwnerThatIsBackSaysSoBeforeItsMarksAreRight(t *testing.T) {
	t.Parallel()
	operatorsProgram(t)
	c := begin(t)
	c.sleepers("a1")
	c.owner.ends()
	c.lose(marksStore)
	c.operates("marks", "complete", "--owner-is-gone", ownerA)
	reached, release := c.hold("owner-2 sets the mark of a1")
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	reached()
	isGone := func() bool {
		ctx, cancel := c.context()
		defer cancel()
		reading, err := c.roles.store.Read(ctx, ownerA, "a1")
		require.NoError(t, err)
		require.True(t, reading.IsComplete())
		return reading.IsOwnerGone()
	}
	testwait.Eventually(t, "the owner takes away the word that it is gone", func() bool { return !isGone() })
	release()
	c.started(c.owner, "a1")
}

func TestLoss16ALateEndOfALostStoreEndsNoMarkOfTheNextOne(t *testing.T) {
	t.Parallel()
	const first = 1 << 30
	for name, next := range map[string]uint64{"it starts lower": first - 10_000, "it starts higher": first + 10_000, "it starts at a drawn number": 0} {
		t.Run(name, func(t *testing.T) {
			c := begin(t, func(w *world) { w.firstNumbers = map[string]uint64{marksStore: first} })
			c.agent("a1", statement{})
			ctx, cancel := c.context()
			defer cancel()
			read := func() markstore.Reading {
				reading, err := c.roles.store.Read(ctx, ownerA, "a1")
				require.NoError(t, err)
				return reading
			}
			standing := native.Mark{State: native.MarkStateStands, Title: "t"}
			c.writes(ownerA, "a1", standing)
			before := read()
			c.firstNumbers[marksStore] = next
			c.lose(marksStore)
			c.writes(ownerA, "a1", standing)
			present := read()
			for writes := range 2 {
				_, err := c.roles.store.End(ctx, before, native.MarkEndSession, time.Now())
				require.ErrorIs(t, err, markstore.ErrChanged, "an end that was decided in the lost store")
				for n := range 50 * (1 - writes) {
					c.writes(ownerB, fmt.Sprintf("another-%d", n), standing)
				}
			}
			require.Equal(t, present.Mark, read().Mark)
			_, err := c.roles.store.End(ctx, present, native.MarkEndSession, time.Now())
			require.NoError(t, err, "an end that was decided in this store")
			_, mark := c.standing(ownerA, "a1")
			require.Equal(t, native.MarkStateEnded, mark.State)
		})
	}
}

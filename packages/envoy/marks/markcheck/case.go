package markcheck

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

var news = statement{topics: []string{"news"}}

type rigCase struct {
	*world
	fanout *fanout
	reads  *reads
	roles  *roles
	owner  *owner
	agents map[string]*agent
}

func begin(t *testing.T, change ...func(*world)) *rigCase {
	t.Helper()
	w := startWorld(t)
	for _, changes := range change {
		changes(w)
	}
	c := &rigCase{world: w, agents: map[string]*agent{}}
	w.fresh()
	c.reads = c.startReads()
	c.fanout = c.startFanout("fanout-1", 0, 1)
	c.roles = c.startRoles("roles-1")
	t.Cleanup(c.describe)
	return c
}

func (c *rigCase) describe() {
	c.t.Logf("ages: %+v", c.ages)
	for name, p := range map[string]*process{"the read service": c.reads.process, "fan-out": c.fanout.process, "the role service": c.roles.process} {
		c.t.Logf("%s failed with:\n%s", name, p)
	}
	for i, run := range c.fanout.runs {
		c.t.Logf("fan-out's run %d failed with:\n%s", i, run)
	}
	c.t.Logf("fan-out: %s %s", c.fanout.slices[0], c.fanout.slices[1])
	if c.owner != nil {
		c.t.Logf("the owner failed with:\n%s", c.owner.failures())
		for _, session := range c.owner.book.sessions() {
			entry := c.owner.book.see(session)
			c.t.Logf("%s: %s under %s, wants %t, froze on %s and %s, started for %q; its mark %s, fan-out answered %s, the role service %s",
				session, entry.State, entry.MarkID, entry.wants, entry.Mail.Data, entry.Roles.Data, entry.whys, c.valueOf(marksStore, native.MarkKey, session),
				c.valueOf(fanoutStore, native.MailKey, session), c.valueOf(rolesStore, native.RolesKey, session))
		}
	}
}

func (c *rigCase) agent(session string, said statement) *agent {
	c.t.Helper()
	a := c.startAgent(c.reads, session, said)
	c.agents[session] = a
	return a
}

func (c *rigCase) owns(agents ...*agent) {
	c.t.Helper()
	c.owner = c.startOwner("owner-1", ownerA, newBook(agents...))
}

func (c *rigCase) holdsRole(session, role string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	require.NoError(c.t, c.roles.claims(ctx, role, c.agents[session].said.owner, session, false))
}

func (c *rigCase) sends(role, text string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	require.NoError(c.t, c.roles.sends(ctx, role, text))
}

func (c *rigCase) takes(role string, texts ...string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	got, err := c.roles.takes(ctx, role)
	require.NoError(c.t, err)
	require.Equal(c.t, texts, got)
}

func (c *rigCase) freezes(sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		c.owner.suspends(session)
	}
	for _, session := range sessions {
		testwait.Eventually(c.t, session+" is frozen", c.agents[session].frozen)
	}
}

func (c *rigCase) stands(session string) {
	c.t.Helper()
	testwait.Eventually(c.t, "the mark of "+session+" stands", func() bool {
		standing, _ := c.standing(ownerA, session)
		return standing == marks.Stands
	})
}

func (c *rigCase) ended(session string) (mark native.Mark) {
	c.t.Helper()
	testwait.Eventually(c.t, "the mark of "+session+" has ended", func() bool {
		var standing marks.Standing
		standing, mark = c.standing(c.agents[session].said.owner, session)
		return standing == marks.Ended
	})
	return mark
}

type remains struct{ unfinished, owed, draining int }

func (b *book) remains() (left remains) {
	for _, session := range b.sessions() {
		e := b.see(session)
		if e.State != marks.AgentRunning || e.ReportID != "" {
			left.unfinished++
		}
		if e.EndID() != "" && !e.IsMarkOver || len(e.OwedEnds) > 0 || e.FoundID != "" {
			left.owed++
		}
		if e.MayHaveAnswers {
			left.draining++
		}
	}
	return left
}

func (b *book) allowsRemoval() bool {
	for _, session := range b.sessions() {
		if !b.see(session).IsAtRest() {
			return false
		}
	}
	return b.remains() == remains{}
}

func (c *rigCase) runs(session string) {
	c.t.Helper()
	testwait.Eventually(c.t, session+" runs", func() bool {
		return c.owner.book.see(session).State == marks.AgentRunning && !c.agents[session].frozen()
	})
	c.ended(session)
}

func (c *rigCase) rests(session string) {
	c.t.Helper()
	testwait.Eventually(c.t, "nothing is left of the last suspend of "+session, func() bool { return c.owner.book.see(session).IsAtRest() })
}

func (c *rigCase) isOver(session string, pass int64) {
	c.t.Helper()
	testwait.Eventually(c.t, "the owner knows that the mark of "+session+" is over", func() bool {
		e := c.owner.book.see(session)
		return e.IsMarkOver || e.IsAtRest() && e.over >= e.started
	})
	require.LessOrEqual(c.t, c.owner.book.see(session).over, pass)
}

func (c *rigCase) givesUp(session, reason string) {
	c.t.Helper()
	before := c.owner.book.see(session)
	c.owner.suspends(session)
	testwait.Eventually(c.t, "the owner gives the suspend of "+session+" up", func() bool {
		e := c.owner.book.see(session)
		return len(e.ids) > len(before.ids) && e.State == marks.AgentRunning
	})
	after := c.owner.book.see(session)
	require.Equal(c.t, before.frozen, after.frozen, "a suspend that the owner gives up freezes no agent")
	if told := after.whys[len(before.whys):]; reason == "" {
		require.Empty(c.t, told, "nobody answered the mark of "+session)
	} else {
		require.NotEmpty(c.t, told, "an answer ended the suspend of "+session)
		require.Contains(c.t, told[len(told)-1], reason)
	}
	c.ended(session)
}

func (c *rigCase) freezesAtLast(session string) {
	c.t.Helper()
	testwait.Eventually(c.t, session+" is frozen at last", func() bool {
		if e := c.owner.book.see(session); e.State == marks.AgentRunning && !e.wants {
			c.owner.suspends(session)
		}
		return c.agents[session].frozen()
	})
}

func (c *rigCase) passes(n int64) {
	c.t.Helper()
	from := c.owner.passes.Load()
	testwait.Eventually(c.t, fmt.Sprintf("%d passes of the owner", n), func() bool { return c.owner.passes.Load() >= from+n })
}

func (c *rigCase) mail(owner, session string) *native.Answer {
	c.t.Helper()
	name, err := native.MailKey(owner, session)
	require.NoError(c.t, err)
	text := c.text(key{fanoutStore, name})
	if text == "" {
		return nil
	}
	answer, err := native.DecodeAnswer([]byte(text))
	require.NoError(c.t, err)
	return &answer
}

func (c *rigCase) valueOf(store string, keyOf func(owner, session string) (string, error), session string) string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	name, err := keyOf(c.owner.owner, session)
	if err != nil {
		return err.Error()
	}
	stored, err := bus.LastValue(ctx, c.api, store, key{store, name}.subject(), "markcheck")
	if err != nil {
		return err.Error()
	}
	return string(stored.Data)
}

func (c *rigCase) softClaim(role, session string) error {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	return c.roles.claims(ctx, role, ownerA, session, true)
}

func (c *rigCase) eventuallyTakes(role, session string) {
	c.t.Helper()
	testwait.Eventually(c.t, "the soft claim of "+session+" succeeds", func() bool { return c.softClaim(role, session) == nil })
}

func (c *rigCase) spoilsPlace(session string) {
	c.t.Helper()
	c.changesRecord(session, func(stored *record) { stored.Place, stored.Mailbox = 0, "" })
}

func (c *rigCase) changesRecord(session string, change func(*record)) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	c.reads.mu.Lock()
	defer c.reads.mu.Unlock()
	stored, revision, err := readRecord(ctx, c.api, session)
	require.NoError(c.t, err)
	change(&stored)
	_, err = write(ctx, c.admin, recordKey(session), stored, revision)
	require.NoError(c.t, err)
}

func (c *rigCase) renews(session string) {
	c.t.Helper()
	c.changesRecord(session, func(stored *record) { stored.Written = time.Now().Add(-c.ages.renew) })
	ctx, cancel := c.context()
	defer cancel()
	require.NoError(c.t, c.reads.keeps(ctx, session))
}

func (c *rigCase) moves(session, serves string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	var before string
	revision, err := read(ctx, c.api, movesKey(session), &before)
	require.NoError(c.t, err)
	_, err = write(ctx, c.admin, movesKey(session), serves, revision)
	require.NoError(c.t, err)
}

func (c *rigCase) copied(session string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	end, err := bus.ReadStreamSummary(ctx, c.api, logStore)
	require.NoError(c.t, err)
	testwait.Eventually(c.t, "fan-out has copied for "+session, func() bool {
		ctx, cancel := c.context()
		defer cancel()
		var at cursor
		_, err := read(ctx, c.api, (&slice{index: sliceOf(session)}).cursorKey(), &at)
		return err == nil && at.Number >= end.LastSeq
	})
}

func (c *rigCase) mailGoes(session, to string) {
	c.t.Helper()
	testwait.Eventually(c.t, "the mail of "+session+" goes to "+to, func() bool {
		ctx, cancel := c.context()
		defer cancel()
		end, _, err := chain(ctx, c.api, session)
		return err == nil && end == to
	})
}

func (c *rigCase) finished(session string) {
	c.t.Helper()
	testwait.Eventually(c.t, session+" has finished the mailbox of each session that it replaced", func() bool {
		ctx, cancel := c.context()
		defer cancel()
		stored, _, err := readRecord(ctx, c.api, session)
		if err != nil {
			return false
		}
		names, err := unfinished(ctx, c.api, session, stored)
		return err == nil && len(names) == 0
	})
}

func (c *rigCase) fills() []uint64 {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	var filled []uint64
	for _, size := range []int{4 << 10, 64} {
		for {
			subject := key{marksStore, fmt.Sprintf("filler.%d", len(filled))}.subject()
			ack, err := c.js.Publish(ctx, subject, slices.Repeat([]byte("x"), size))
			if err != nil {
				require.ErrorContains(c.t, err, "maximum bytes exceeded")
				break
			}
			filled = append(filled, ack.Sequence)
		}
	}
	return filled
}

func (c *rigCase) empties(filled []uint64) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	store, err := c.js.Stream(ctx, marksStore)
	require.NoError(c.t, err)
	for _, number := range filled {
		require.NoError(c.t, store.DeleteMsg(ctx, number))
	}
}

func (c *rigCase) refused(conn *nats.Conn, what string) {
	c.t.Helper()
	require.NoError(c.t, conn.FlushTimeout(5*time.Second))
	testwait.Eventually(c.t, "the server refuses the "+what, func() bool {
		err := conn.LastError()
		return err != nil && strings.Contains(err.Error(), what)
	})
}

func (c *rigCase) asksInVain(conn *nats.Conn, subjects ...string) {
	c.t.Helper()
	for _, subject := range subjects {
		require.NoError(c.t, conn.PublishRequest(subject, "_INBOX.markcheck", nil))
		c.refused(conn, "Publish to \""+subject+"\"")
	}
}

func (c *rigCase) stopsLeader(store string) (restart func()) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	stream, err := c.js.Stream(ctx, store)
	require.NoError(c.t, err)
	member := c.cluster.Member(stream.CachedInfo().Cluster.Leader)
	require.GreaterOrEqual(c.t, member, 0)
	c.cluster.Servers[member].Stop(c.t)
	return func() { c.cluster.Servers[member].Start(c.t) }
}

func (c *rigCase) stopsTheOnlyServerOfTheMarks() (restart func()) {
	c.t.Helper()
	restart = c.stopsLeader(marksStore)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := bus.ReadStreamSummary(ctx, c.api, marksStore)
	require.Error(c.t, err, "the store of marks still has a leader")
	return restart
}

func (c *rigCase) movesBack(session string) {
	c.t.Helper()
	c.moves(session, "listener")
	a := c.agents[session]
	a.set(func(a *agent) { a.hasMoved = true })
	ctx, cancel := c.context()
	defer cancel()
	require.NoError(c.t, c.reads.ends(ctx, session, a.listID, "mover"))
}

func roleOf(session string) string { return "role-of-" + session }

const claimer = "z9"

func (c *rigCase) keepsRoles(reason error, sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		require.ErrorIs(c.t, c.softClaim(roleOf(session), claimer), reason, "the role of "+session+" is kept")
	}
}

func (c *rigCase) holdsRoles(goneAt func(session string) time.Time, sessions ...string) {
	c.t.Helper()
	held := 0
	for _, session := range sessions {
		at := goneAt(session)
		if err := c.softClaim(roleOf(session), claimer); time.Since(at) < c.ages.hold {
			require.ErrorIs(c.t, err, errHoldTime, "the role of "+session+" is kept")
			held++
		}
	}
	require.Positive(c.t, held, "each claim came too late to show anything")
}

func (c *rigCase) endedAt(session string) time.Time {
	c.t.Helper()
	_, mark := c.standing(c.agents[session].said.owner, session)
	return mark.At
}

func (c *rigCase) losesRoles(sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		c.agents[session].set(func(a *agent) { a.isAway = true })
		c.ended(session)
	}
	c.holdsRoles(c.endedAt, sessions...)
	for _, session := range sessions {
		c.sends(roleOf(session), "for "+session)
	}
	for _, session := range sessions {
		c.eventuallyTakes(roleOf(session), claimer)
		_, mark := c.standing(ownerA, session)
		require.GreaterOrEqual(c.t, time.Since(mark.At), c.ages.hold, "the role of "+session+" is kept for its time after the end")
		c.takes(roleOf(session), "for "+session)
	}
}

func (c *rigCase) revision(session string) uint64 {
	c.t.Helper()
	return c.numberOf(markKey(ownerA, session))
}

func (c *rigCase) numberOf(at key) uint64 {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	stored, err := bus.LastValue(ctx, c.api, at.store, at.subject(), "markcheck")
	require.NoError(c.t, err)
	return stored.Seq
}

func (c *rigCase) spoils(at key) {
	c.t.Helper()
	c.puts(at, `{"stream":"ORDERS","seq":7}`)
}

func (c *rigCase) puts(at key, text string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	_, err := c.js.Publish(ctx, at.subject(), []byte(text))
	require.NoError(c.t, err)
}

func (c *rigCase) text(at key) string {
	c.t.Helper()
	var stored bus.StreamValue
	c.asks(func(ctx context.Context) (err error) {
		stored, err = bus.LastValue(ctx, c.api, at.store, at.subject(), "markcheck")
		return err
	})
	return string(stored.Data)
}

func markKey(owner, session string) key {
	return key{marksStore, native.MarkKindMark + "." + owner + "." + session}
}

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

func (a *agent) begun() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.starts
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

func fourAsleep(t *testing.T) (c *rigCase, other *owner, tells func()) {
	c = begin(t)
	foreign := c.agent("c1", statement{owner: ownerB, topics: []string{"news"}})
	c.holdsRole("c1", roleOf("c1"))
	other = c.startOwner("owner-b", ownerB, newBook(foreign))
	other.suspends("c1")
	testwait.Eventually(t, "the agent of the other owner is frozen", foreign.frozen)
	return c, other, c.asleep("a1", "a2", "a3")
}

func (c *rigCase) writes(owner, session string, mark native.Mark) {
	c.t.Helper()
	mark.ID, mark.At, mark.Host = newID(), time.Now(), "host"
	text, err := native.EncodeMark(mark)
	require.NoError(c.t, err)
	c.puts(markKey(owner, session), string(text))
}

package markcheck

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

// rigCase is one case of a check: fresh stores, one process of each part, and the owner A.
type rigCase struct {
	*world
	fanout *fanout
	reads  *reads
	roles  *roles
	owner  *owner
	agents map[string]*agent
}

// begin starts the servers of one case, with its stores and services. change changes the world before that.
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
	t.Cleanup(func() {
		if t.Failed() {
			c.describe()
		}
	})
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
		c.t.Logf("the owner failed with:\n%s", c.owner.process)
		for _, session := range c.owner.book.sessions() {
			entry := c.owner.book.see(session)
			standing, mark := c.standing(c.owner.owner, session)
			c.t.Logf("%s: %s under %s, wants %t, froze on %s and %s; its mark %v %+v, fan-out answered %s, the role service %s",
				session, entry.state, entry.id, entry.wants, entry.mail.Data, entry.roles.Data, standing, mark,
				c.answerIn(fanoutStore, native.MailKey, session), c.answerIn(rolesStore, native.RolesKey, session))
		}
	}
}

func (c *rigCase) agent(session string, said statement) *agent {
	c.t.Helper()
	a := c.startAgent(c.reads, session, said)
	c.agents[session] = a
	return a
}

// owns starts the owner A over agents.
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

// freezes has the owner suspend each session, and returns once each is frozen.
func (c *rigCase) freezes(sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		c.owner.suspends(session)
	}
	for _, session := range sessions {
		testwait.Eventually(c.t, session+" is frozen", c.agents[session].frozen)
	}
}

// stands waits until the mark on session stands.
func (c *rigCase) stands(session string) {
	c.t.Helper()
	testwait.Eventually(c.t, "the mark of "+session+" stands", func() bool {
		standing, _ := c.standing(ownerA, session)
		return standing == marks.Stands
	})
}

// ended waits until the mark on session has ended.
func (c *rigCase) ended(session string) native.Mark {
	c.t.Helper()
	return testwait.Until(c.t, "the mark of "+session+" has ended", func() (native.Mark, bool) {
		standing, mark := c.standing(c.agents[session].said.owner, session)
		return mark, standing == marks.Ended
	})
}

// runs waits until the owner has session's agent running, under no mark that stands.
func (c *rigCase) runs(session string) {
	c.t.Helper()
	testwait.Eventually(c.t, session+" runs", func() bool { return c.owner.book.see(session).state == isRunning && !c.agents[session].frozen() })
	c.ended(session)
}

// givesUp has the owner suspend session, and returns once it has given that up without a freeze.
func (c *rigCase) givesUp(session string) {
	c.t.Helper()
	before := c.owner.book.see(session)
	c.owner.suspends(session)
	testwait.Eventually(c.t, "the owner gives the suspend of "+session+" up", func() bool {
		e := c.owner.book.see(session)
		return len(e.ids) == len(before.ids)+1 && e.state == isRunning
	})
	require.Equal(c.t, before.frozen, c.owner.book.see(session).frozen)
	c.ended(session)
}

// freezesAtLast has the owner suspend session again each time that it has given that up, until the agent is
// frozen.
func (c *rigCase) freezesAtLast(session string) {
	c.t.Helper()
	testwait.Eventually(c.t, session+" is frozen at last", func() bool {
		if e := c.owner.book.see(session); e.state == isRunning && !e.wants {
			c.owner.suspends(session)
		}
		return c.agents[session].frozen()
	})
}

// passes waits for n more passes of the owner.
func (c *rigCase) passes(n int64) {
	c.t.Helper()
	from := c.owner.passes.Load()
	testwait.Eventually(c.t, fmt.Sprintf("%d passes of the owner", n), func() bool { return c.owner.passes.Load() >= from+n })
}

// mail is fan-out's answer to owner's mark on session, nil for none.
func (c *rigCase) mail(owner, session string) *native.Answer {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	name, err := native.MailKey(owner, session)
	require.NoError(c.t, err)
	stored, err := bus.LastValue(ctx, c.api, fanoutStore, key{fanoutStore, name}.subject(), "markcheck")
	require.NoError(c.t, err)
	if stored.Data == nil {
		return nil
	}
	answer, err := native.DecodeAnswer(stored.Data)
	require.NoError(c.t, err)
	return &answer
}

// answerIn is what store holds under the key of the owner's mark on session.
func (c *rigCase) answerIn(store string, keyOf func(owner, session string) (string, error), session string) string {
	ctx, cancel := c.context()
	defer cancel()
	name, err := keyOf(c.owner.owner, session)
	require.NoError(c.t, err)
	stored, err := bus.LastValue(ctx, c.api, store, key{store, name}.subject(), "markcheck")
	require.NoError(c.t, err)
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

// spoilsPlace takes the place of session away, as when it has ended.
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

// copied waits until fan-out has copied everything of the log for session.
func (c *rigCase) copied(session string) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	end, err := bus.ReadStreamSummary(ctx, c.api, logStore)
	require.NoError(c.t, err)
	testwait.Eventually(c.t, "fan-out has copied for "+session, func() bool {
		var at cursor
		_, err := read(ctx, c.api, (&slice{index: sliceOf(session)}).cursorKey(), &at)
		return err == nil && at.Number >= end.LastSeq
	})
}

func (c *rigCase) finished(session string) { c.t.Helper(); c.hasUnfinished(session, false) }

func (c *rigCase) unfinished(session string) { c.t.Helper(); c.hasUnfinished(session, true) }

func (c *rigCase) hasUnfinished(session string, want bool) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	testwait.Eventually(c.t, fmt.Sprintf("the record of %s names an unfinished session: %v", session, want), func() bool {
		stored, _, err := readRecord(ctx, c.api, session)
		return err == nil && (len(stored.Unfinished) > 0) == want
	})
}

// fills writes to the store of marks until it refuses, and returns what it wrote.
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

// refused waits until the server has refused what on conn.
func (c *rigCase) refused(conn *nats.Conn, what string) {
	c.t.Helper()
	require.NoError(c.t, conn.FlushTimeout(5*time.Second))
	testwait.Eventually(c.t, "the server refuses the "+what, func() bool {
		err := conn.LastError()
		return err != nil && strings.Contains(err.Error(), what)
	})
}

// stopsLeader stops the server that leads store, and returns what starts it again.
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

// movesBack has the listener serve session again, and ends its list for that.
func (c *rigCase) movesBack(session string) {
	c.t.Helper()
	c.moves(session, "listener")
	a := c.agents[session]
	a.set(func(a *agent) { a.hasMoved = true })
	ctx, cancel := c.context()
	defer cancel()
	require.NoError(c.t, c.reads.ends(ctx, session, a.listID, "mover"))
}

// operatorsProgram builds the operator's program. A test does that first, so that no step
// waits for it.
func operatorsProgram(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: "../../infra", Target: "./cmd/envoy-infra"})
}

// operates runs the operator's command on the marks of owner A.
func (c *rigCase) operates(args ...string) string {
	c.t.Helper()
	seed := filepath.Join(c.t.TempDir(), "seed")
	require.NoError(c.t, os.WriteFile(seed, []byte(c.seeds[adminName]), 0o600))
	at := 2
	args = slices.Concat([]string{"fanout"}, args[:at], []string{"--servers", c.cluster.URL(), "--seed-file", seed}, args[at:])
	printed, err := exec.Command(operatorsProgram(c.t), args...).CombinedOutput()
	require.NoError(c.t, err, string(printed))
	return string(printed)
}

func roleOf(session string) string { return "role-of-" + session }

// claimer takes the role of a session that has left it.
const claimer = "z9"

// keepsRoles has a third session try a soft claim of each session's role, in vain.
func (c *rigCase) keepsRoles(sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		require.ErrorIs(c.t, c.softClaim(roleOf(session), claimer), errHeld)
	}
}

// losesRoles keeps each session without a heartbeat once its mark has ended. The role stays with it for the
// role service's time and then goes, with the message that waits for it.
func (c *rigCase) losesRoles(sessions ...string) {
	c.t.Helper()
	for _, session := range sessions {
		c.agents[session].set(func(a *agent) { a.isAway = true })
		mark := c.ended(session)
		c.keepsRoles(session)
		c.sends(roleOf(session), "for "+session)
		require.Less(c.t, time.Since(mark.At), c.ages.hold, "the claim came too late to show anything")
	}
	for _, session := range sessions {
		c.eventuallyTakes(roleOf(session), claimer)
		_, mark := c.standing(ownerA, session)
		require.GreaterOrEqual(c.t, time.Since(mark.At), c.ages.hold)
		c.takes(roleOf(session), "for "+session)
	}
}

// revision is the number of the last write of the mark on session.
func (c *rigCase) revision(session string) uint64 {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	name, err := native.MarkKey(ownerA, session)
	require.NoError(c.t, err)
	stored, err := bus.LastValue(ctx, c.api, marksStore, key{marksStore, name}.subject(), "markcheck")
	require.NoError(c.t, err)
	return stored.Seq
}

// spoils has an answer of the server land on one key.
func (c *rigCase) spoils(at key) {
	c.t.Helper()
	ctx, cancel := c.context()
	defer cancel()
	_, err := c.js.Publish(ctx, at.subject(), []byte(`{"stream":"ORDERS","seq":7}`))
	require.NoError(c.t, err)
}

func markKey(owner, session string) key {
	return key{marksStore, native.MarkKindMark + "." + owner + "." + session}
}

// shown is what the overview has of a suspended session: its mark, and its projects where they are known.
func (c *rigCase) shown(owner, session string) (native.Mark, []string, bool) {
	c.t.Helper()
	standing, mark := c.standing(owner, session)
	if standing != marks.Stands {
		return mark, nil, false
	}
	ctx, cancel := c.context()
	defer cancel()
	name, err := native.ProjectsKey(owner, session)
	require.NoError(c.t, err)
	stored, err := bus.LastValue(ctx, c.api, fanoutStore, key{fanoutStore, name}.subject(), "markcheck")
	require.NoError(c.t, err)
	var known *native.Projects
	if stored.Data != nil {
		decoded, err := native.DecodeProjects(stored.Data)
		require.NoError(c.t, err)
		known = &decoded
	}
	projects, isKnown := marks.Viewers(mark, known)
	return mark, projects, isKnown
}

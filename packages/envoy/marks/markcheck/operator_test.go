package markcheck

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

func init() { around = cmdtest.Run }

func operatorsProgram(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: "../../infra", Target: "./cmd/envoy-infra"})
}

func (c *rigCase) operates(args ...string) string {
	c.t.Helper()
	seed := filepath.Join(c.t.TempDir(), "seed")
	require.NoError(c.t, os.WriteFile(seed, []byte(c.seeds[endTool]), 0o600))
	at := 2
	args = slices.Concat([]string{"fanout"}, args[:at], []string{"--servers", c.cluster.URL(), "--seed-file", seed, "--inbox-prefix", inboxOf(endTool)}, args[at:])
	printed, err := exec.CommandContext(testwait.Context(c.t), operatorsProgram(c.t), args...).CombinedOutput()
	require.NoError(c.t, err, string(printed))
	return string(printed)
}

func (c *rigCase) operatorEnds(session string) {
	c.t.Helper()
	printed := c.operates("marks", "end", "--look-again-after", "0s", ownerA, session)
	require.Regexp(c.t, "(?m)^the store holds: mark[.]"+ownerA+"[.]"+session+", ended at [^ ]+: "+native.MarkEndOperator+"$", printed)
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

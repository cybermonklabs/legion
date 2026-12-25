//go:build odatrace

package lastseqfault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// Run runs c in each of its trials (Case.Trials), each in a subtest of its own on servers of its
// own, and fails a subtest whose outcome is not its trial's expectation: by default no harm from
// Envoy's code and the faulted read and harm from each planted control; harm of Envoy's code as
// asks.Declared declares it; and each control's outcome as Case.Expect states it. The transient
// fault's subtest of Envoy's code also fails unless the check took the fault or the second writer
// wrote nothing, and the faulted read's unless the check did not. It fails t at once where c is a
// case its expectations refuse (Case.expectations). It skips t where no report is named
// (reportPath) and as root; with LASTSEQFAULT_REQUIRE=1 each skip fails t. With LASTSEQFAULT_SLICES
// set, it runs no trial: it fails t unless exactly one of the slices it names holds each trial of
// c, and each of them that names t's test holds one (census).
func Run(t *testing.T, c Case) {
	t.Helper()
	expect, err := c.expectations(asks.Declared)
	if err != nil {
		t.Fatal(err)
	}
	if given, ok := os.LookupEnv(slicesEnv); ok {
		census(t, c, strings.Fields(given))
		return
	}
	if reportPath() == "" {
		skip(t, "%s names no report, and no Bazel test outputs directory is set: the trials run only where their outcomes are recorded", reportEnv)
	}
	for _, run := range c.Trials() {
		t.Run(run.name(), func(t *testing.T) {
			want := expect[run]
			out := runOnce(t, c, run)
			out.Expected, out.Ask, out.Answer = expected(run, want), want.Ask, asks.Asks[want.Ask].Answer
			report(t, out)
			judge(t, run, want, out)
		})
	}
}

const slicesEnv = "LASTSEQFAULT_SLICES"

func census(t *testing.T, c Case, targets []string) {
	t.Helper()
	held := map[string]bool{}
	for _, run := range c.Trials() {
		trial := t.Name() + "/" + run.name()
		var holders []string
		for _, target := range targets {
			if trial == target || strings.HasPrefix(trial, target+"/") {
				holders = append(holders, target)
				held[target] = true
			}
		}
		switch len(holders) {
		case 0:
			t.Errorf("no fault target runs %s", trial)
		case 1:
		default:
			t.Errorf("%d fault targets run %s, and one must: %s", len(holders), trial, strings.Join(holders, ", "))
		}
	}
	for _, target := range targets {
		if strings.HasPrefix(target, t.Name()+"/") && !held[target] {
			t.Errorf("the fault target of %s holds no trial of %s", target, t.Name())
		}
	}
}

// judge fails t where the run's outcome is not its expectation.
func judge(t *testing.T, run Trial, want Expectation, out Outcome) {
	t.Helper()
	for _, p := range problems(run, want, out, asks.Asks, natsversion.CurrentHubRule()) {
		t.Error(p.text)
	}
}

// expected is run's expectation in words.
func expected(run Trial, want Expectation) string {
	switch {
	case len(want.Varies) > 0:
		return "no harm, or harm of a kind among " + strings.Join(sortedHarms(want.Varies), ", ") + ", once the fault landed"
	case run.Variant == Envoy || run.Variant == FaultedRead || len(want.Harms) > 0:
		return harmText(sortedHarms(want.Harms))
	case want.None != "":
		return "control outcome: none: " + want.None
	}
	return "harm"
}

// name is the trial's subtest name: fault, placement where it has one, and variant.
func (r Trial) name() string {
	if r.Placement == "" {
		return string(r.Fault) + "/" + string(r.Variant)
	}
	return string(r.Fault) + "/" + string(r.Placement) + "/" + string(r.Variant)
}

// requireEnv, set to 1, makes each skip of Run a failure: the CI targets set it, so a run that
// cannot fault a block fails rather than passing with nothing run.
const requireEnv = "LASTSEQFAULT_REQUIRE"

func skip(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv(requireEnv) == "1" {
		t.Fatalf(format+" (%s=1)", append(args, requireEnv)...)
	}
	t.Skipf(format, args...)
}

// Rig is a run's three servers, with the hooks of the hooked nats-server installed.
type Rig struct {
	Cluster *testnats.Cluster
	Hooks   *testnats.Hooks

	mu     sync.Mutex
	broken []string
	force  *budgetForcing
}

// The members a run uses: the stream's leader, and the member each contender connects to, so the
// server whose JetStream a lasting fault turns off holds neither contender's connection.
const (
	leaderMember = 0
	firstMember  = 1
	secondMember = 2
)

// ContenderURL is the client URL of the member the contender connects to: 1 for the first, 2 for
// the second. The stream's leader is member 0 when the writes start.
func (r *Rig) ContenderURL(contender int) string {
	if contender == 1 {
		return r.Cluster.Servers[firstMember].URL()
	}
	return r.Cluster.Servers[secondMember].URL()
}

// start starts a run's three servers and installs the hooks. It skips t as root.
func start(t *testing.T) *Rig {
	t.Helper()
	if os.Geteuid() == 0 {
		skip(t, "root reads a file whatever its mode, so no block can be made unreadable: run as another user")
	}
	if natsserver.VERSION != "2.15.4" {
		t.Fatalf("the fault is nats-server 2.15.4's, and this build links %s", natsserver.VERSION)
	}
	cluster := testnats.StartCluster(t, 3)
	return &Rig{Cluster: cluster, Hooks: testnats.Hook(t)}
}

// runOnce runs c once under run on servers of its own and answers what it recorded.
func runOnce(t *testing.T, c Case, run Trial) Outcome {
	t.Helper()
	rig := start(t)
	rig.force = forceBudget(t, rig, c, run)
	c.Provision(t, rig)
	rig.Cluster.MoveAgreedStreamLeader(t, c.Stream, leaderMember)
	a, b := c.Contenders(t, rig, run)
	first, second := &entrant{Contender: a}, &entrant{Contender: b}
	ctx := testwait.Context(t)
	mark := rig.Hooks.Mark()
	var failure *testnats.Failure

	begin := func(who *entrant) (context.Context, context.CancelFunc) {
		wait := writeWait
		if who == second && run.Fault == EveryCopy {
			wait = everyCopyWriteWait
		}
		who.start = time.Now()
		wctx, cancel := context.WithTimeout(ctx, wait)
		who.deadline, _ = wctx.Deadline()
		who.sendDeadline = who.deadline
		if who.SendDeadline != nil {
			if inner := who.SendDeadline(who.start, who.deadline); inner.Before(who.deadline) {
				who.sendDeadline = inner
			}
		}
		if who == second {
			rig.force.secondStarted(who.start, who.deadline, who.sendDeadline)
		}
		return wctx, cancel
	}
	finish := func(who *entrant, wctx context.Context) {
		var once sync.Once
		answered := func() { once.Do(func() { who.answeredAt = time.Now() }) }
		who.answer = who.Write(wctx, answered)
		answered()
		who.answered = true
		if who == second {
			rig.force.secondAnswered()
		}
		if who == second && run.Variant == PlantedSuccess && who.answer != nil {
			who.planted = true
		}
	}
	write := func(who *entrant) {
		wctx, cancel := begin(who)
		defer cancel()
		finish(who, wctx)
	}
	out := c.outcome(run, reportHead(t))
	var readings []string
	read := func(point string) {
		if c.Read == nil {
			return
		}
		for _, r := range c.Read(ctx, first.Contender, second.Contender) {
			readings = append(readings, point+": "+r.Reader+" read "+holderText(r.Holder))
		}
	}
	breakFor := func() {
		last := rig.Cluster.LeaderLastSeq(t, c.Stream, leaderMember)
		switch run.Fault {
		case LeaderCopy:
			rig.breakBlock(t, c, leaderMember)
		case EveryCopy:
			rig.Cluster.AwaitStreamStored(t, c.Account, c.Stream, len(rig.Cluster.Servers), last)
			for i := range rig.Cluster.Servers {
				rig.breakBlock(t, c, i)
			}
		case Transient:
			if run.Variant != FaultedRead {
				failure = rig.Hooks.Fail(testnats.LastSeqCheck, errTransient, testnats.Subject(c.Subject), testnats.Stream(c.Stream),
					testnats.OnServer(rig.Cluster.Servers[leaderMember]))
			}
		}
		rig.force.beforeRelease(t)
	}

	// Except at the BeforeReads placement, which only an AfterLanding case runs (trialSets), the
	// second writer's write is held at its publish after its reads. In an AfterLanding case its
	// reads begin once the first record landed; in a BeforeLanding case they come first, and the
	// first record lands while it is held: the race.
	var hold *testnats.Hold
	done := make(chan struct{})
	wroteNothing := false
	// started is the hook events' count when the second writer was started, so its first read or
	// publish is the first publish of its connection after it (Rig.order), and acked their count
	// once the first record's write was acknowledged.
	var started, acked int
	// The faulted read is armed on every member, so it meets the second writer's read whichever
	// member serves it, and taken back once that writer reaches its write or answers, so the read
	// it fails is that writer's own and never a later reader's.
	startSecond := func() {
		started = rig.Hooks.Mark()
		if run.Variant == FaultedRead {
			failure = rig.Hooks.Fail(testnats.LastSeqRead, errTransient, testnats.Subject(c.Subject), testnats.Stream(c.Stream))
			defer failure.Disarm()
		}
		hold = rig.Hooks.Hold(testnats.ClientPublish, testnats.Subject(c.Subject), testnats.ClientNamed(second.Name))
		reached := make(chan struct{})
		testnats.SetOnReached(hold, func() { close(reached) })
		wctx, cancel := begin(second)
		go func() {
			defer close(done)
			defer cancel()
			finish(second, wctx)
		}()
		select {
		case <-reached:
			return
		case <-done:
		case <-ctx.Done():
			t.Fatalf("the second writer's write never reached the seam: %v", ctx.Err())
		}
		if hold.Disarm() {
			return
		}
		if second.ranOut() {
			t.Fatalf("the second writer's send gave up before its write reached the seam, so its answer shows neither a write nor a choice not to write: %s", answerText(second))
		}
		if !second.MayDecline {
			t.Fatalf("the second writer answered before its write reached the seam, and its write always publishes, so the answer is not the write's: %s", answerText(second))
		}
		// In an AfterLanding case a writer that reads first can find the first record and
		// write nothing: that answer is the trial's outcome. Before the landing it must write.
		if c.Shape == BeforeLanding {
			t.Fatalf("the second writer answered before its write reached the seam, so it wrote nothing to race: %s", answerText(second))
		}
		wroteNothing = true
	}
	land := func() {
		rig.force.beforeLanding(t)
		write(first)
		requireLanded(t, first)
		acked = rig.Hooks.Mark()
		rig.Cluster.AwaitMemberApplied(t, c.Stream, leaderMember)
	}
	requireOwnAnswer := func(check testnats.Event) {
		gaveUp := second.sendDeadline.Sub(second.start).Round(time.Millisecond)
		switch {
		case second.ranOut() && !check.At.Before(second.sendDeadline):
			t.Fatalf("the second writer's send gave up %s after the write's start, before its write's last-sequence check ran %s after it, so the fault cannot be shown to have met the write while it waited, and its answer is Envoy's read-back: %s",
				gaveUp, check.At.Sub(second.start).Round(time.Millisecond), answerText(second))
		case second.ranOut() && second.answer == nil:
			if owners := rig.leaderRecordOwners(t, c, first.Contender, second.Contender); !slices.Equal(owners, []string{second.Name}) {
				t.Fatalf("the second writer's send gave up %s after the write's start, and its answer after that is a success, which Envoy gives from a read-back of the record; the stream leader's current record of %s is owned by %s, not by that writer alone, so the read-back does not show that writer's own write landed",
					gaveUp, c.Subject, ownersText(owners))
			}
		}
	}
	release := func() {
		if wroteNothing {
			return
		}
		released := rig.Hooks.Mark()
		releasedAt := time.Now()
		hold.Release()
		if releaseDone := time.Now(); !releaseDone.Add(releaseMargin).Before(second.sendDeadline) {
			t.Fatalf("the second writer's send gives up %s after the write's start, and its held write was released %s after it, less than %s before, so the write's own answer could miss the give-up and the answer be Envoy's read-back of the record",
				second.sendDeadline.Sub(second.start).Round(time.Millisecond), releaseDone.Sub(second.start).Round(time.Millisecond), releaseMargin)
		}
		check := rig.Hooks.Await(t, testnats.LastSeqCheck, testnats.After(released), testnats.Subject(c.Subject), testnats.Stream(c.Stream))
		rig.requireFaultedCheck(t, run, check)
		testwait.Receive(t, "the second writer's answer", done)
		if second.answeredAt.Before(releasedAt) {
			t.Fatalf("the second writer answered before its held write was released, so its budget ran out before the fault could meet the write: %s", answerText(second))
		}
		requireOwnAnswer(check)
	}
	unheld := func() {
		published := rig.Hooks.Events(testnats.ClientPublish, testnats.After(started), testnats.Subject(c.Subject), testnats.ClientNamed(second.Name))
		if len(published) == 0 {
			switch {
			case second.ranOut():
				t.Fatalf("the second writer's send gave up before its write published, so its answer shows neither a write nor a choice not to write: %s", answerText(second))
			case !second.MayDecline:
				t.Fatalf("the second writer answered and no publish of its write reached a server, and its write always publishes, so the answer is not the write's: %s", answerText(second))
			}
			wroteNothing = true
			return
		}
		check := rig.Hooks.Await(t, testnats.LastSeqCheck, testnats.After(started), testnats.Subject(c.Subject), testnats.Stream(c.Stream))
		rig.requireFaultedCheck(t, run, check)
		requireOwnAnswer(check)
	}
	switch {
	case run.Placement == BeforeReads:
		land()
		breakFor()
		started = rig.Hooks.Mark()
		write(second)
		close(done)
		unheld()
	case c.Shape == AfterLanding:
		land()
		startSecond()
		breakFor()
		release()
	default:
		startSecond()
		land()
		breakFor()
		release()
	}
	if wroteNothing && failure != nil {
		failure.Disarm()
	}
	out.ObservedShape, out.Order = rig.order(started, acked, second.Name)

	out.Answers = map[string]string{first.Name: answerText(first), second.Name: answerText(second)}
	out.WroteNothing = wroteNothing
	out.FaultedCalls, out.FaultedTheCheck, out.FaultedTheRead = rig.faultedCalls(c, mark, failure)
	out.Outage = rig.outage(first, second)
	rig.clear(t, c)
	out.Stored = rig.stored(t, c, first.Contender, second.Contender)
	read(onceCleared)
	contenders := standings(ctx, first, second)
	out.Acting, out.Gates = acting(run.Variant, contenders)
	out.ActedAfterReplaced = heldOnAnswers(contenders, c.Bound)
	out.Window = readings
	if c.Effects != nil {
		out.Effects = c.Effects(ctx, t, rig, run, first.Contender, second.Contender)
	}
	out.TwoHolders = len(out.Acting) > 1 || out.ActedAfterReplaced != ""
	if gone := lost(out.Stored, contenders); len(gone) > 0 {
		out.Lost, out.LostWhy = true, "told its write landed, and no member holds it: "+strings.Join(gone, ", ")
	}
	if c.Skipped != nil {
		out.MessageSkipped, out.MessageSkippedWhy = c.Skipped(ctx, t, rig, run, first.Contender, second.Contender)
	}
	out.Harm = out.TwoHolders || out.MessageSkipped || out.Lost
	out.Interpreted = interpret(out)
	return out
}

const releaseMargin = 100 * time.Millisecond

const (
	writeWait          = 15 * time.Second
	everyCopyWriteWait = bus.RequestTimeout + time.Second
)

// errTransient is the error the transient fault puts in place of the load of the block.
var errTransient = errors.New("lastseqfault: the block could not be loaded this once")

// An entrant is a case's contender in one run, with what its write was answered: answered once
// its write returned, answer its error, and planted where the PlantedSuccess control read that
// error as success.
type entrant struct {
	*Contender
	answered     bool
	answeredAt   time.Time
	start        time.Time
	deadline     time.Time
	sendDeadline time.Time
	answer       error
	planted      bool
}

func (e *entrant) ranOut() bool {
	return errors.Is(e.answer, context.DeadlineExceeded) || !e.answeredAt.Before(e.sendDeadline)
}

// requireLanded fails t unless the first writer's write landed: every run's harm is measured
// against a record that stood before the fault.
func requireLanded(t *testing.T, first *entrant) {
	t.Helper()
	if first.answer != nil {
		t.Fatalf("the first writer's write, made before any fault, failed: %v", first.answer)
	}
}

// answerText is a contender's answer as the outcome records it.
func answerText(who *entrant) string {
	switch {
	case !who.answered:
		return "no answer"
	case who.planted:
		return "success (planted; it was: " + who.answer.Error() + ")"
	case who.answer != nil:
		return who.answer.Error()
	}
	return "success"
}

// succeeded reports whether the contender was told its write landed, or the planted change
// read it so.
func succeeded(who *entrant) bool { return who.answered && (who.answer == nil || who.planted) }

// breakBlock makes member i's copy of the block that holds c's subject unreadable, and the block
// one the server must open to read (natsserver.Server.MeasureBlockFault), and records the file so
// clear restores it.
func (r *Rig) breakBlock(t *testing.T, c Case, i int) {
	t.Helper()
	srv := r.Cluster.Servers[i].NATSServer()
	if srv == nil {
		t.Fatalf("member %d is stopped, so its block cannot be broken", i)
	}
	path, err := srv.MeasureBlockFault(c.Account, c.Stream, c.Subject, func(path string) error { return os.Chmod(path, 0) })
	if err != nil {
		t.Fatalf("make %s's block of %s unreadable on %s: %v", c.Subject, c.Stream, r.Cluster.Name(i), err)
	}
	r.mu.Lock()
	r.broken = append(r.broken, path)
	r.mu.Unlock()
	t.Cleanup(func() { _ = os.Chmod(path, blockMode) })
}

// blockMode is the mode nats-server writes a block's file with (defaultFilePerms).
const blockMode = 0o600

// faultedCalls are the failed loads of c's subject's block since mark, and whether failure, where
// one was armed, was taken by the leader's expected-last-subject-sequence check, or by the read of
// a message get by subject (takenBy).
func (r *Rig) faultedCalls(c Case, mark int, failure *testnats.Failure) (calls []string, check, read bool) {
	for _, point := range []testnats.Point{testnats.LastSeqCheck, testnats.LastSeqRead} {
		for _, e := range r.Hooks.Events(point, testnats.After(mark), testnats.Subject(c.Subject)) {
			if e.Err == "" {
				continue
			}
			calls = append(calls, fmt.Sprintf("%s on %s (block %d): %s", e.Point, r.serverOf(e.Store), e.Seq, e.Err))
		}
	}
	if failure == nil {
		return calls, false, false
	}
	e, taken := failure.Taken()
	check, read = takenBy(taken, e.Point == testnats.LastSeqCheck, e.Point == testnats.LastSeqRead, r.serverOf(e.Store) == r.Cluster.Name(leaderMember))
	return calls, check, read
}

// order is the shape a trial ran, and that order in words (observedOrder), from the first publish
// of the second writer's connection, named second, after the harness started it (started),
// against the hook events' count acked when the first record's write was acknowledged.
func (r *Rig) order(started, acked int, second string) (Shape, string) {
	events := r.Hooks.Events(testnats.ClientPublish, testnats.After(started), testnats.ClientNamed(second))
	if len(events) == 0 {
		return observedOrder(0, "", acked)
	}
	return observedOrder(events[0].N, events[0].Subject, acked)
}

func (r *Rig) requireFaultedCheck(t *testing.T, run Trial, check testnats.Event) {
	t.Helper()
	if run.Variant == FaultedRead {
		return
	}
	on := r.serverOf(check.Store)
	if run.Fault != EveryCopy && on != r.Cluster.Name(leaderMember) {
		t.Fatalf("the released write's last-sequence check ran on %s, and the %s fault is on %s alone: %+v", on, run.Fault, r.Cluster.Name(leaderMember), check)
	}
	if check.Err == "" {
		t.Fatalf("the released write's last-sequence check on %s loaded the block, so it never met the %s fault: %+v", on, run.Fault, check)
	}
}

// serverOf is the name of the member whose store holds store.
func (r *Rig) serverOf(store string) string {
	for _, srv := range r.Cluster.Servers {
		if root := srv.StoreDir(); store == root || strings.HasPrefix(store, root+string(os.PathSeparator)) {
			return srv.Name()
		}
	}
	return "an unknown server"
}

// outage is what the fault looked like before it cleared: each member that turned JetStream off,
// and each answer that was an error.
func (r *Rig) outage(contenders ...*entrant) []string {
	var seen []string
	for _, srv := range r.Cluster.Servers {
		if s := srv.NATSServer(); s != nil && !s.JetStreamEnabled() {
			seen = append(seen, srv.Name()+" turned JetStream off")
		}
	}
	for _, who := range contenders {
		if who.answer != nil {
			seen = append(seen, who.Name+": "+who.answer.Error())
		}
	}
	return seen
}

func (r *Rig) clear(t *testing.T, c Case) {
	t.Helper()
	r.mu.Lock()
	broken := slices.Clone(r.broken)
	r.mu.Unlock()
	for _, path := range broken {
		if err := os.Chmod(path, blockMode); err != nil {
			t.Fatalf("make %s readable again: %v", path, err)
		}
	}
	r.force.blocksRestored()
	for _, srv := range r.Cluster.Servers {
		if s := srv.NATSServer(); s != nil && !s.JetStreamEnabled() {
			srv.Stop(t)
			srv.Start(t)
		}
	}
	r.Cluster.AwaitReady(t)
	last := r.Cluster.AwaitAgreedStreamLeader(t, c.Stream)
	r.Cluster.AwaitStreamStored(t, c.Account, c.Stream, len(r.Cluster.Servers), last)
}

func (r *Rig) leaderRecordOwners(t *testing.T, c Case, contenders ...*Contender) []string {
	t.Helper()
	msg, err := r.Cluster.JetStream(t).GetLastMsg(c.Stream, c.Subject)
	if err != nil {
		t.Fatalf("read the stream leader's current record of %s: %v", c.Subject, err)
	}
	return ownersOf(msg.Data, contenders...)
}

func ownersOf(data []byte, contenders ...*Contender) []string {
	var owners []string
	for _, who := range contenders {
		if who.Owns(data) {
			owners = append(owners, who.Name)
		}
	}
	return owners
}

func ownersText(owners []string) string {
	if len(owners) == 0 {
		return "neither"
	}
	return strings.Join(owners, "+")
}

// stored is the copies of c's subject each member's own store holds, each "<seq>:<owners>", the
// name of each contender whose Owns holds the copy, joined by "+", or "neither": two writes of one
// body, such as a resend, are each held by a copy of it.
func (r *Rig) stored(t *testing.T, c Case, contenders ...*Contender) map[string][]string {
	t.Helper()
	held := map[string][]string{}
	for _, srv := range r.Cluster.Servers {
		s := srv.NATSServer()
		if s == nil {
			t.Fatalf("%s is stopped after the fault cleared", srv.Name())
		}
		msgs, err := s.MeasureSubject(c.Account, c.Stream, c.Subject)
		if err != nil {
			t.Fatalf("read %s's own copies of %s: %v", srv.Name(), c.Subject, err)
		}
		copies := []string{}
		for _, m := range msgs {
			copies = append(copies, fmt.Sprintf("%d:%s", m.Seq, ownersText(ownersOf(m.Data, contenders...))))
		}
		held[srv.Name()] = copies
	}
	return held
}

// standings are what the outcome reads of each contender once the fault cleared (acting, lost),
// each one's Gate asked where it has one.
func standings(ctx context.Context, contenders ...*entrant) []standing {
	all := make([]standing, 0, len(contenders))
	for _, who := range contenders {
		s := standing{name: who.Name, landed: succeeded(who), gated: who.Gate != nil}
		if s.gated {
			s.ok, s.why = who.Gate(ctx)
		}
		all = append(all, s)
	}
	return all
}

// The point of a trial at which a Case's Read reads the record.
const onceCleared = "once the fault cleared"

func holderText(holder string) string {
	if holder == "" {
		return "no holder"
	}
	return holder
}

// interpret is the outcome in one line.
func interpret(out Outcome) string {
	var harms []string
	if len(out.Acting) > 1 {
		harms = append(harms, "two holders acting: "+strings.Join(out.Acting, " and "))
	}
	if out.ActedAfterReplaced != "" {
		harms = append(harms, "two holders acting: "+out.ActedAfterReplaced)
	}
	if out.MessageSkipped {
		harms = append(harms, "a role message skipped: "+out.MessageSkippedWhy)
	}
	if out.Lost {
		harms = append(harms, "a value lost: "+out.LostWhy)
	}
	if len(harms) == 0 {
		return "no harm; outage: " + strings.Join(out.Outage, "; ")
	}
	return strings.Join(harms, "; ") + "; outage: " + strings.Join(out.Outage, "; ")
}

// The environment that names the report's file and the commit the run is at. Under Bazel, where
// neither is set, the report goes to the test's outputs directory and the commit is the
// checkout's HEAD.
const (
	reportEnv = "LASTSEQFAULT_REPORT"
	headEnv   = "LASTSEQFAULT_HEAD"
)

// reportPath is the report's file: LASTSEQFAULT_REPORT, else lastseqfault-report.jsonl in the
// Bazel test's outputs directory, else "" for none.
func reportPath() string {
	if path := os.Getenv(reportEnv); path != "" {
		return path
	}
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		return filepath.Join(dir, "lastseqfault-report.jsonl")
	}
	return ""
}

var (
	headOnce sync.Once
	head     string
	headErr  error
)

// reportHead is the commit the run is at: LASTSEQFAULT_HEAD, else, under Bazel, the checkout's
// HEAD.
func reportHead(t *testing.T) string {
	t.Helper()
	headOnce.Do(func() {
		head = os.Getenv(headEnv)
		if head != "" || os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR") == "" {
			return
		}
		var out []byte
		out, headErr = exec.Command("git", "rev-parse", "HEAD").Output()
		head = strings.TrimSpace(string(out))
	})
	if headErr != nil {
		t.Fatalf("read the checkout's HEAD for the report: %v", headErr)
	}
	return head
}

// reportMu serializes the appends of one process's runs to the report.
var reportMu sync.Mutex

// report logs out and appends it as one JSON line to the report's file (reportPath), which then
// also needs the commit the run is at (reportHead).
func report(t *testing.T, out Outcome) {
	t.Helper()
	line, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("encode the outcome: %v", err)
	}
	t.Logf("outcome: %s", line)
	path := reportPath()
	if path == "" {
		return
	}
	if out.Head == "" {
		t.Fatalf("the report %s needs the commit the run is at: set %s", path, headEnv)
	}
	reportMu.Lock()
	defer reportMu.Unlock()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open the report %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatalf("append to the report %s: %v", path, err)
	}
}

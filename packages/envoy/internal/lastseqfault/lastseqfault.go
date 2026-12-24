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
// set, it runs no trial: it fails t unless exactly one of the slices it names, with the trials of
// the runfile LASTSEQFAULT_OUTSIDE names, holds each trial of c, and each of them that names t's
// test holds one (census).
func Run(t *testing.T, c Case) {
	t.Helper()
	expect, err := c.expectations(asks.Declared)
	if err != nil {
		t.Fatal(err)
	}
	if given, ok := os.LookupEnv(slicesEnv); ok {
		targets := strings.Fields(given)
		if list := os.Getenv(outsideEnv); list != "" {
			outside, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), "_main", list))
			if err != nil {
				t.Fatal(err)
			}
			targets = append(targets, strings.Fields(string(outside))...)
		}
		census(t, c, targets)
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

const (
	slicesEnv  = "LASTSEQFAULT_SLICES"
	outsideEnv = "LASTSEQFAULT_OUTSIDE"
)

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

func (r Trial) name() string {
	if r.Placement == "" {
		return string(r.Fault) + "/" + string(r.Variant)
	}
	return string(r.Fault) + "/" + string(r.Placement) + "/" + string(r.Variant)
}

const requireEnv = "LASTSEQFAULT_REQUIRE"

func skip(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv(requireEnv) == "1" {
		t.Fatalf(format+" (%s=1)", append(args, requireEnv)...)
	}
	t.Skipf(format, args...)
}

type Rig struct {
	Cluster *testnats.Cluster
	Hooks   *testnats.Hooks

	mu     sync.Mutex
	broken []string
}

const (
	leaderMember = 0
	firstMember  = 1
	secondMember = 2
)

func (r *Rig) ContenderURL(contender int) string {
	if contender == 1 {
		return r.Cluster.Servers[firstMember].URL()
	}
	return r.Cluster.Servers[secondMember].URL()
}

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

func runOnce(t *testing.T, c Case, run Trial) Outcome {
	t.Helper()
	rig := start(t)
	c.Provision(t, rig)
	rig.Cluster.MoveStreamLeader(t, c.Stream, leaderMember)
	a, b := c.Contenders(t, rig, run)
	first, second := &entrant{Contender: a}, &entrant{Contender: b}
	ctx := testwait.Context(t)
	mark := rig.Hooks.Mark()
	var failure *testnats.Failure

	write := func(who *entrant) {
		wctx, cancel := context.WithTimeout(ctx, writeWait)
		defer cancel()
		who.answer = who.Write(wctx)
		who.answered = true
		if who == second && run.Variant == PlantedSuccess && who.answer != nil {
			who.planted = true
		}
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
		rig.requireLeader(t, c.Stream)
		switch run.Fault {
		case LeaderCopy:
			rig.breakBlock(t, c, leaderMember)
		case EveryCopy:
			for i := range rig.Cluster.Servers {
				rig.breakBlock(t, c, i)
			}
		case Transient:
			if run.Variant != FaultedRead {
				failure = rig.Hooks.Fail(testnats.LastSeqCheck, errTransient, testnats.Subject(c.Subject), testnats.Stream(c.Stream),
					testnats.OnServer(rig.Cluster.Servers[leaderMember]))
			}
		}
	}

	var hold *testnats.Hold
	done := make(chan struct{})
	wroteNothing := false
	var started, acked int
	startSecond := func() {
		started = rig.Hooks.Mark()
		if run.Variant == FaultedRead {
			failure = rig.Hooks.Fail(testnats.LastSeqRead, errTransient, testnats.Subject(c.Subject), testnats.Stream(c.Stream))
			defer failure.Disarm()
		}
		hold = rig.Hooks.Hold(testnats.ClientPublish, testnats.Subject(c.Subject), testnats.ClientNamed(second.Name))
		reached := make(chan struct{})
		testnats.SetOnReached(hold, func() { close(reached) })
		go func() {
			defer close(done)
			write(second)
		}()
		select {
		case <-reached:
		case <-done:
			hold.Disarm()
			if c.Shape == BeforeLanding {
				t.Fatalf("the second writer answered before its write reached the seam, so it wrote nothing to race: %s", answerText(second))
			}
			wroteNothing = true
		case <-ctx.Done():
			t.Fatalf("the second writer's write never reached the seam: %v", ctx.Err())
		}
	}
	land := func() {
		write(first)
		requireLanded(t, first)
		acked = rig.Hooks.Mark()
	}
	switch {
	case run.Placement == BeforeReads:
		land()
		breakFor()
		started = rig.Hooks.Mark()
		write(second)
		close(done)
	case c.Shape == AfterLanding:
		land()
		startSecond()
		breakFor()
		hold.Release()
	default:
		startSecond()
		land()
		breakFor()
		hold.Release()
	}
	testwait.Receive(t, "the second writer's answer", done)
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

const writeWait = 15 * time.Second

var errTransient = errors.New("lastseqfault: the block could not be loaded this once")

type entrant struct {
	*Contender
	answered bool
	answer   error
	planted  bool
}

func requireLanded(t *testing.T, first *entrant) {
	t.Helper()
	if first.answer != nil {
		t.Fatalf("the first writer's write, made before any fault, failed: %v", first.answer)
	}
}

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

func succeeded(who *entrant) bool { return who.answered && (who.answer == nil || who.planted) }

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

const blockMode = 0o600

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

func (r *Rig) order(started, acked int, second string) (Shape, string) {
	events := r.Hooks.Events(testnats.ClientPublish, testnats.After(started), testnats.ClientNamed(second))
	if len(events) == 0 {
		return observedOrder(0, "", acked)
	}
	return observedOrder(events[0].N, events[0].Subject, acked)
}

func (r *Rig) requireLeader(t *testing.T, stream string) {
	t.Helper()
	info, err := r.Cluster.MemberJetStream(t, firstMember).StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s's leader: %v", stream, err)
	}
	if want := r.Cluster.Name(leaderMember); info.Cluster == nil || info.Cluster.Leader != want {
		t.Fatalf("%s's leader moved off %s before the fault landed: %+v", stream, want, info.Cluster)
	}
}

func (r *Rig) serverOf(store string) string {
	for _, srv := range r.Cluster.Servers {
		if root := srv.StoreDir(); store == root || strings.HasPrefix(store, root+string(os.PathSeparator)) {
			return srv.Name()
		}
	}
	return "an unknown server"
}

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
	for _, srv := range r.Cluster.Servers {
		if s := srv.NATSServer(); s != nil && !s.JetStreamEnabled() {
			srv.Stop(t)
			srv.Start(t)
		}
	}
	r.Cluster.AwaitReady(t)
	info := testnats.AwaitSettledStream(t, r.Cluster.JetStream(t), c.Stream)
	r.Cluster.AwaitStreamStored(t, c.Account, c.Stream, len(r.Cluster.Servers), info.State.LastSeq)
}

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
			var owners []string
			for _, who := range contenders {
				if who.Owns(m.Data) {
					owners = append(owners, who.Name)
				}
			}
			owner := "neither"
			if len(owners) > 0 {
				owner = strings.Join(owners, "+")
			}
			copies = append(copies, fmt.Sprintf("%d:%s", m.Seq, owner))
		}
		held[srv.Name()] = copies
	}
	return held
}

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

const onceCleared = "once the fault cleared"

func holderText(holder string) string {
	if holder == "" {
		return "no holder"
	}
	return holder
}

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

const (
	reportEnv = "LASTSEQFAULT_REPORT"
	headEnv   = "LASTSEQFAULT_HEAD"
)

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

var reportMu sync.Mutex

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

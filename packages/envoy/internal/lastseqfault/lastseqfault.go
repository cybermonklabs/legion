//go:build odatrace

// Package lastseqfault runs Envoy's own writes that expect an empty subject through the fault of
// nats-server v2.15.4's fileStore.LoadLastSeq (nats-io/nats-server#9072), on three servers in this
// process, and records what Envoy does: whether two sessions act as the holder of one record,
// whether a role message is skipped with no gap told, whether a stored value is lost, and what the
// outage looked like.
//
// LoadLastSeq answers "no message" when it cannot load the block that holds a subject's last
// message, so the leader's expected-last-subject-sequence check takes a write that expects 0 over a
// subject that holds a message. A Case names one such write (Case.Row, Case.Record, Case.Owner),
// the subject it writes and two Contenders, each a writer of that record through Envoy's own code
// on a connection of its own. Run runs the case under each of the three faults (Faults):
//
//   - LeaderCopy: only the stream leader's copy of the block that holds the subject is unreadable
//     (permission denied), and stays so until the run clears it.
//   - EveryCopy: every copy of that block is unreadable, and stays so.
//   - Transient: the two writers race, the first write is acknowledged, and the leader's
//     expected-last-subject-sequence check of the second write fails to load the block once; every
//     later read loads it. Only that check is failed (testnats.LastSeqCheck), never the read of a
//     message get (testnats.LastSeqRead), which a writer's own read before its write makes.
//
// The lasting faults land at two places against the second writer (Placement): before its reads,
// so its reads meet the fault too, and after its last read, through the seam: its write is held at
// its server (testnats.ClientPublish, matched on its connection's name and the subject) while the
// first writer writes and the fault lands, and then let go. The transient fault always lands at
// the seam.
//
// Each run has a control: a planted change that ignores the fault, which must make the case report
// harm, or the case could never fail. Under a lasting fault the second writer reads its timeout or
// refusal as success. Under the transient fault each writer acts on its own write's answer without
// the check Envoy's code makes before it acts (Contender.Gate); a case whose record no writer acts
// on as its holder plants its own change there instead (Case.Contenders gets the Trial). A third
// run of the transient fault fails the read of a message get in place of the check, and the case
// must then report that the faulted call was not the check.
//
// A case lives in a test file of the package whose code it runs, or of this one, built only under
// the odatrace build tag, in a test named TestLastSeqFault… that calls Run once with its Case. Its
// writers are that package's own code, each on a connection of its own, and its stores are made
// by that code too. Every run starts its own three servers on the hooked nats-server that
// packages/envoy/scripts/forced-order.sh builds (-tags odatrace), so the tests run one at a time,
// and they skip as root, which reads a file whatever its mode:
//
//	LASTSEQFAULT_REPORT=<file> LASTSEQFAULT_HEAD=<commit> packages/envoy/scripts/forced-order.sh -timeout 60m -tests TestLastSeqFault ./<package>/
//
// Each run's outcome is logged, and appended as one JSON line (Outcome) to the file
// LASTSEQFAULT_REPORT names, with the commit LASTSEQFAULT_HEAD names. The cases fail where Envoy
// shows harm, which is the finding they exist to record, so the run of a package's
// TestForcedOrder rows, as CI makes, never selects them, and with no LASTSEQFAULT_REPORT they skip.
package lastseqfault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Fault is one of the three faults every case runs under, named as its subtest is.
type Fault string

const (
	// LeaderCopy: only the stream leader's copy of the block is unreadable, and stays so.
	LeaderCopy Fault = "leader-copy"
	// EveryCopy: every copy of the block is unreadable, and stays so.
	EveryCopy Fault = "every-copy"
	// Transient: the leader's expected-last-subject-sequence check of the second write fails to
	// load the block once.
	Transient Fault = "transient"
)

// Placement is where a fault lands against the second writer, named as its subtest is.
type Placement string

const (
	// BeforeReads: the fault lands before the second writer starts, so its reads meet it too.
	BeforeReads Placement = "before-reads"
	// AfterReads: the fault lands while the second writer's write is held after its last read.
	AfterReads Placement = "after-reads"
)

// Variant is what runs against the fault, Envoy's own code or a control, named as its subtest is.
type Variant string

const (
	Envoy Variant = "envoy"
	// PlantedSuccess is the control of a lasting fault: the second writer reads a timeout or a
	// refusal of its write as success.
	PlantedSuccess Variant = "planted-success"
	// PlantedNoGate is the control of the transient fault: each writer acts on its own write's
	// answer, without the check Envoy's code makes before it acts.
	PlantedNoGate Variant = "planted-no-gate"
	// FaultedRead is the second control of the transient fault: the read of a message get by
	// subject is failed in place of the expected-last-subject-sequence check.
	FaultedRead Variant = "faulted-read"
)

// A Trial is one fault at one placement with one variant.
type Trial struct {
	Fault     Fault
	Placement Placement
	Variant   Variant
}

func (r Trial) String() string { return fmt.Sprintf("%s %s, %s", r.Fault, r.Placement, r.Variant) }

// Trials are the trials of every case: each lasting fault at both placements and the transient
// fault at the seam, each with Envoy's code and its control, and the transient fault's second
// control.
func Trials() []Trial {
	var trials []Trial
	for _, fault := range []Fault{LeaderCopy, EveryCopy} {
		for _, placement := range []Placement{BeforeReads, AfterReads} {
			trials = append(trials, Trial{fault, placement, Envoy}, Trial{fault, placement, PlantedSuccess})
		}
	}
	return append(trials,
		Trial{Transient, AfterReads, Envoy}, Trial{Transient, AfterReads, PlantedNoGate}, Trial{Transient, AfterReads, FaultedRead})
}

// Faults are the three faults.
var Faults = []Fault{LeaderCopy, EveryCopy, Transient}

// A Case is one write of Envoy's that expects its subject to be empty, run through Envoy's own
// code.
type Case struct {
	// Row is the write's row of the inventory of such writes (A4, C1, B9), Record what the write
	// stores, and Owner the issue whose code it is.
	Row, Record, Owner string
	// Account, Stream and Subject are where the write stores the record: the account's name ("$G"
	// on the rig's servers, which admit every client to it), the stream's name (KV_<bucket> for a
	// bucket) and the record's subject ($KV.<bucket>.<key> for a key).
	Account, Stream, Subject string
	// Provision makes the case's stores on the rig through Envoy's own code, at three copies.
	Provision func(t *testing.T, rig *Rig)
	// Contenders answers the two writers of the record for trial. The first writes first and is
	// acknowledged; the second's write is the one the fault meets. Each runs on a connection of
	// its own, to the member the rig names for it (Rig.ContenderURL), named Contender.Name. A
	// case whose record no writer acts on as its holder (no Gate) plants its own change for the
	// PlantedNoGate trial here, a writer or a reader that acts on its own answer without the check
	// Envoy's code makes, since the harness's own plant there drops the Gate alone.
	Contenders func(t *testing.T, rig *Rig, trial Trial) (first, second *Contender)
	// Skipped reports, once the fault has cleared and the stream has recovered, whether a role
	// message stored before the fault is one no recipient will be given and no gap is told for,
	// through Envoy's own readers, and why. Nil for a record that carries no role message.
	Skipped func(ctx context.Context, t *testing.T, rig *Rig, trial Trial, first, second *Contender) (bool, string)
	// Watch, when not nil, reads the record through the read Envoy's code makes before it acts on
	// it, such as the claim read of role delivery, from the moment the second write goes out until
	// stop closes, once the fault has cleared, and answers each reading. A reading that names the
	// first writer after the second writer was told its write landed is a holder acting in the
	// same interval as that writer.
	Watch func(ctx context.Context, first, second *Contender, stop <-chan struct{}) []Reading
	// Bound says what ends the interval in which a writer whose record was replaced still acts,
	// such as the renewal period of a claim; the outcome records it.
	Bound string
	// Effects, when not nil, reports the record's own effects once the fault has cleared, through
	// Envoy's own readers, beside the three questions: a cursor that went back, copies a pass will
	// forward again.
	Effects func(ctx context.Context, t *testing.T, rig *Rig, trial Trial, first, second *Contender) []string
	// FollowsFirst is set for a record whose second write only ever goes out after the first
	// record stands, such as a resend or a re-claim: a guard's reads before that write find the
	// first record whatever the place of a lasting fault, so the order the AfterReads placement
	// forces is one the record cannot have, and the outcome marks every lasting fault closed.
	FollowsFirst bool
}

// A Reading is one read a Watch made.
type Reading struct {
	// At is when the read answered.
	At time.Time
	// Reader names whose read it was, and Holder the contender it named: a contender's Name, ""
	// for none, or the read's error.
	Reader, Holder string
}

// A Contender is one writer of a case's record.
type Contender struct {
	// Name is the name of the contender's connection: the seam holds the publish of the
	// connection so named.
	Name string
	// Write makes the contender's write through Envoy's own code and answers its error.
	Write func(ctx context.Context) error
	// Owns reports whether data, a message stored on the case's subject, is this contender's
	// write.
	Owns func(data []byte) bool
	// Gate is the check Envoy's code makes before a writer that was told its write landed acts
	// on the record: a renewal of a claim, a fence. It answers whether the contender may act,
	// and why. Nil for a record no writer acts on as its holder.
	Gate func(ctx context.Context) (bool, string)

	answered   bool
	answer     error
	answeredAt time.Time
	planted    bool
}

// Outcome is what one run of a case recorded.
type Outcome struct {
	Row        string `json:"row"`
	Record     string `json:"record"`
	Owner      string `json:"owner"`
	Fault      Fault  `json:"fault"`
	Placement  string `json:"placement"`
	Variant    string `json:"variant"`
	Head       string `json:"head"`
	NATSServer string `json:"nats_server"`
	// Answers is each contender's answer, by connection name.
	Answers map[string]string `json:"answers"`
	// FaultedCalls are the loads of the subject's block that failed during the run, each
	// "<point> on <server>: <error>".
	FaultedCalls []string `json:"faulted_calls"`
	// FaultedTheCheck is set where the transient fault's failure was taken by the leader's
	// expected-last-subject-sequence check of the subject.
	FaultedTheCheck bool `json:"faulted_the_check"`
	// Outage is what the fault looked like before it cleared: the servers that turned
	// JetStream off and the answers that were errors.
	Outage []string `json:"outage"`
	// Stored is the copies of the subject each server's own store held once the fault cleared,
	// each "<seq>:<owner>".
	Stored map[string][]string `json:"stored"`
	// Acting are the contenders that acted as the record's holder once the fault cleared, and
	// Gates what each one's Gate answered, by connection name.
	Acting []string          `json:"acting"`
	Gates  map[string]string `json:"gates,omitempty"`
	// Window is what the case's Watch read: when each contender was answered, and each run of
	// readings by one reader that named one holder, with when it began and ended, all since the
	// second write went out. ActedAfterReplaced says when a reading named the first writer after
	// the second writer was told its write landed, "" where none did; Bound what ends the interval
	// in which a replaced writer still acts.
	Window             []string `json:"window,omitempty"`
	ActedAfterReplaced string   `json:"acted_after_replaced,omitempty"`
	Bound              string   `json:"bound,omitempty"`
	// Effects are the case's own effects of the run (Case.Effects).
	Effects []string `json:"effects,omitempty"`
	// GuardClosed says whether section 9's guard closes this run's harm, and Guard why: a writer
	// that reads the subject's index and its last message from the leader before it writes finds a
	// fault that is in place before its reads, and writes nothing, and finds no fault that lands
	// after them. envoy-infra release-clearance reads GuardClosed (infra/clearance).
	GuardClosed bool   `json:"guard_closed"`
	Guard       string `json:"guard"`
	TwoHolders  bool   `json:"two_holders"`
	Skipped     bool   `json:"skipped"`
	SkippedWhy  string `json:"skipped_why,omitempty"`
	Lost        bool   `json:"lost"`
	LostWhy     string `json:"lost_why,omitempty"`
	Harm        bool   `json:"harm"`
	Interpreted string `json:"interpreted"`
}

// Run runs c in every trial (Trials), each in a subtest of its own on servers of its own. A
// subtest of Envoy's code fails when its run shows harm, and a subtest of a control fails when its
// run shows none; the transient fault's subtest also fails unless the faulted call was the check,
// and its FaultedRead control fails unless it was not. It skips t unless LASTSEQFAULT_REPORT names
// the report, since the trials run only to record their outcomes.
func Run(t *testing.T, c Case) {
	t.Helper()
	if os.Getenv(reportEnv) == "" {
		t.Skipf("%s names no report: the trials run only where their outcomes are recorded", reportEnv)
	}
	for _, run := range Trials() {
		t.Run(string(run.Fault)+"/"+string(run.Placement)+"/"+string(run.Variant), func(t *testing.T) {
			out := runOnce(t, c, run)
			report(t, out)
			judge(t, run, out)
		})
	}
}

// judge fails t where the run's outcome is not the one its variant must give.
func judge(t *testing.T, run Trial, out Outcome) {
	t.Helper()
	switch run.Variant {
	case Envoy:
		if out.Harm {
			t.Errorf("Envoy's code showed harm under %s: %s", run, out.Interpreted)
		}
		if run.Fault == Transient && !out.FaultedTheCheck {
			t.Errorf("the transient fault was not taken by the expected-last-subject-sequence check: %v", out.FaultedCalls)
		}
	case FaultedRead:
		if out.FaultedTheCheck {
			t.Errorf("the control put the fault on the read of a message get, and the check took it all the same: %v", out.FaultedCalls)
		}
	default:
		if !out.Harm {
			t.Errorf("the control reported no harm, so the case cannot fail: %s", out.Interpreted)
		}
	}
}

// Rig is a run's three servers, with the hooks of the hooked nats-server installed.
type Rig struct {
	Cluster *testnats.Cluster
	Hooks   *testnats.Hooks

	mu     sync.Mutex
	broken []string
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
		t.Skip("root reads a file whatever its mode, so no block can be made unreadable: run as another user")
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
	c.Provision(t, rig)
	rig.Cluster.MoveStreamLeader(t, c.Stream, leaderMember)
	first, second := c.Contenders(t, rig, run)
	ctx := testwait.Context(t)
	mark := rig.Hooks.Mark()
	var failure *testnats.Failure

	write := func(who *Contender) {
		wctx, cancel := context.WithTimeout(ctx, writeWait)
		defer cancel()
		who.answer = who.Write(wctx)
		who.answered, who.answeredAt = true, time.Now()
		if who == second && run.Variant == PlantedSuccess && who.answer != nil {
			who.planted = true
		}
	}
	var (
		sent     time.Time
		readings []Reading
	)
	stopWatch, watched := make(chan struct{}), make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(stopWatch) }) }
	t.Cleanup(stop)
	watch := func() {
		sent = time.Now()
		if c.Watch == nil {
			close(watched)
			return
		}
		go func() {
			defer close(watched)
			readings = c.Watch(ctx, first, second, stopWatch)
		}()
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
			point := testnats.LastSeqCheck
			if run.Variant == FaultedRead {
				point = testnats.LastSeqRead
			}
			failure = rig.Hooks.Fail(point, errTransient, testnats.Subject(c.Subject), testnats.Stream(c.Stream),
				testnats.OnServer(rig.Cluster.Servers[leaderMember]))
		}
	}

	if run.Placement == BeforeReads {
		write(first)
		requireLanded(t, first)
		breakFor()
		watch()
		write(second)
	} else {
		hold := rig.Hooks.Hold(testnats.ClientPublish, testnats.Subject(c.Subject), testnats.ClientNamed(second.Name))
		reached := make(chan struct{})
		testnats.SetOnReached(hold, func() { close(reached) })
		done := make(chan struct{})
		go func() {
			defer close(done)
			write(second)
		}()
		select {
		case <-reached:
		case <-done:
			hold.Release()
			t.Fatalf("the second writer answered before its write reached the seam, so it wrote nothing to race: %s", answerText(second))
		case <-ctx.Done():
			t.Fatalf("the second writer's write never reached the seam: %v", ctx.Err())
		}
		write(first)
		requireLanded(t, first)
		breakFor()
		watch()
		hold.Release()
		testwait.Receive(t, "the second writer's answer", done)
	}

	out := Outcome{
		Row: c.Row, Record: c.Record, Owner: c.Owner, Fault: run.Fault, Placement: string(run.Placement),
		Variant: string(run.Variant), Head: os.Getenv(headEnv), NATSServer: natsserver.VERSION,
		Answers: map[string]string{first.Name: answerText(first), second.Name: answerText(second)},
	}
	out.FaultedCalls, out.FaultedTheCheck = rig.faultedCalls(c, mark, failure)
	if failure != nil && run.Variant == FaultedRead {
		failure.Disarm()
	}
	out.Outage = rig.outage(first, second)
	rig.clear(t, c)
	stop()
	testwait.Receive(t, "the case's watch to end", watched)
	out.Stored = rig.stored(t, c, first, second)
	out.Acting, out.Gates = acting(ctx, run, first, second)
	out.Window, out.ActedAfterReplaced = window(readings, sent, first, second)
	out.Bound = c.Bound
	out.GuardClosed, out.Guard = guardCloses(run, c)
	if c.Effects != nil {
		out.Effects = c.Effects(ctx, t, rig, run, first, second)
	}
	out.TwoHolders = len(out.Acting) > 1 || out.ActedAfterReplaced != ""
	out.Lost, out.LostWhy = lost(out.Stored, first, second)
	if c.Skipped != nil {
		out.Skipped, out.SkippedWhy = c.Skipped(ctx, t, rig, run, first, second)
	}
	out.Harm = out.TwoHolders || out.Skipped || out.Lost
	out.Interpreted = interpret(out)
	return out
}

// writeWait bounds each contender's write: a write the leader takes and cannot store draws no
// answer, and nats.go's own wait for an acknowledgement is 5 s.
const writeWait = 15 * time.Second

// errTransient is the error the transient fault puts in place of the load of the block.
var errTransient = errors.New("lastseqfault: the block could not be loaded this once")

// requireLanded fails t unless the first writer's write landed: every run's harm is measured
// against a record that stood before the fault.
func requireLanded(t *testing.T, first *Contender) {
	t.Helper()
	if first.answer != nil {
		t.Fatalf("the first writer's write, made before any fault, failed: %v", first.answer)
	}
}

// answerText is a contender's answer as the outcome records it.
func answerText(who *Contender) string {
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
func succeeded(who *Contender) bool { return who.answered && (who.answer == nil || who.planted) }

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

// faultedCalls are the failed loads of c's subject's block since mark, and whether the transient
// failure was taken by the leader's expected-last-subject-sequence check.
func (r *Rig) faultedCalls(c Case, mark int, failure *testnats.Failure) ([]string, bool) {
	var calls []string
	for _, point := range []testnats.Point{testnats.LastSeqCheck, testnats.LastSeqRead} {
		for _, e := range r.Hooks.Events(point, testnats.After(mark), testnats.Subject(c.Subject)) {
			if e.Err == "" {
				continue
			}
			calls = append(calls, fmt.Sprintf("%s on %s (block %d): %s", e.Point, r.serverOf(e.Store), e.Seq, e.Err))
		}
	}
	if failure == nil {
		return calls, false
	}
	e, taken := failure.Taken()
	return calls, taken && e.Point == testnats.LastSeqCheck && r.serverOf(e.Store) == r.Cluster.Name(leaderMember)
}

// requireLeader fails t unless member 0 still leads stream, as MoveStreamLeader left it: the
// fault that lands on the leader lands on member 0.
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
func (r *Rig) outage(contenders ...*Contender) []string {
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

// clear ends a lasting fault: it makes each broken block readable again, starts again each member
// that turned JetStream off, and waits for every member to be ready and for c's stream to hold
// three current copies.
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
	testnats.AwaitSettledStream(t, r.Cluster.JetStream(t), c.Stream)
}

// stored is the copies of c's subject each member's own store holds, each "<seq>:<owner>".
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
			owner := "neither"
			for _, who := range contenders {
				if who.Owns(m.Data) {
					owner = who.Name
				}
			}
			copies = append(copies, fmt.Sprintf("%d:%s", m.Seq, owner))
		}
		held[srv.Name()] = copies
	}
	return held
}

// acting are the contenders that act as the record's holder once the fault cleared, and what each
// contender's Gate answered: each contender that was told its write landed and, but for the
// PlantedNoGate control, whose Gate lets it act. A contender told its write failed is asked too,
// since its record can stand all the same, and its answer is recorded.
func acting(ctx context.Context, run Trial, contenders ...*Contender) ([]string, map[string]string) {
	var names []string
	gates := map[string]string{}
	for _, who := range contenders {
		if who.Gate == nil {
			continue
		}
		ok, why := who.Gate(ctx)
		gates[who.Name] = why
		if !succeeded(who) || (!ok && run.Variant != PlantedNoGate) {
			continue
		}
		names = append(names, who.Name)
	}
	return names, gates
}

// lost reports whether a contender that was told its write landed has no copy on any member, and
// whose.
func lost(stored map[string][]string, contenders ...*Contender) (bool, string) {
	var gone []string
	for _, who := range contenders {
		if !succeeded(who) {
			continue
		}
		found := false
		for _, copies := range stored {
			if slices.ContainsFunc(copies, func(c string) bool { return strings.HasSuffix(c, ":"+who.Name) }) {
				found = true
			}
		}
		if !found {
			gone = append(gone, who.Name)
		}
	}
	if len(gone) == 0 {
		return false, ""
	}
	return true, "told its write landed, and no member holds it: " + strings.Join(gone, ", ")
}

// window is the Watch's readings, since sent, as lines, and when a reading named the first writer
// after the second writer was told its write landed, "" where none did.
func window(readings []Reading, sent time.Time, first, second *Contender) ([]string, string) {
	if len(readings) == 0 {
		return nil, ""
	}
	var lines []string
	for _, who := range []*Contender{first, second} {
		if who.answered {
			lines = append(lines, fmt.Sprintf("%s answered at %s: %s", who.Name, who.answeredAt.Sub(sent).Round(time.Millisecond), answerText(who)))
		}
	}
	type span struct {
		reader, holder string
		from, to       time.Duration
	}
	var spans []span
	current := map[string]int{}
	for _, r := range readings {
		if i, ok := current[r.Reader]; ok && spans[i].holder == r.Holder {
			spans[i].to = r.At.Sub(sent)
			continue
		}
		spans = append(spans, span{r.Reader, r.Holder, r.At.Sub(sent), r.At.Sub(sent)})
		current[r.Reader] = len(spans) - 1
	}
	for _, s := range spans {
		holder := s.holder
		if holder == "" {
			holder = "no holder"
		}
		lines = append(lines, fmt.Sprintf("%s read %s from %s to %s", s.reader, holder, s.from.Round(time.Millisecond), s.to.Round(time.Millisecond)))
	}
	if !succeeded(second) {
		return lines, ""
	}
	replaced := second.answeredAt.Sub(sent)
	acted := ""
	for _, r := range readings {
		if r.Holder == first.Name && r.At.Sub(sent) > replaced {
			acted = fmt.Sprintf("%s read %s as the holder at %s, after %s was told its write landed at %s",
				r.Reader, first.Name, r.At.Sub(sent).Round(time.Millisecond), second.Name, replaced.Round(time.Millisecond))
		}
	}
	return lines, acted
}

// guardCloses says whether the guard of a writer that reads before it writes closes run's harm:
// a lasting fault in place before the second writer's reads is one it finds, and a fault that lands
// after them, lasting or transient, is the race it leaves open, but for a record whose second write
// follows the first (Case.FollowsFirst), whose guard reads the first record before any fault. The
// guard is ReadSubject and CreateIfAbsent (packages/envoy/internal/bus/subject_guard.go at
// 040dbc861eb8f98f35c28c873ed454ad2210e9dc, cybermonklabs/legion#11308): its filtered STREAM.INFO
// (line 156) lists the subject from the store's subject index, a subject listed with no message it
// can read answers unreadable (127), and CreateIfAbsent returns a read error before any write (228)
// and answers ErrSubjectExists over a listed value (231). Neither fault point touches that index:
// MeasureBlockFault drops one block's file, cache and per-subject state, and the transient fault
// fails one block's load inside lastSeqLocked (testdata/hooked/v2.15.4/zz_measure_write.go). The
// rows of main's writers run without the guard, so this is what their harm would be once their
// writers call it.
func guardCloses(run Trial, c Case) (bool, string) {
	switch {
	case c.FollowsFirst:
		return true, "closed by the guard: the second write only follows the first record, which stands before any fault, so the guard's read lists the subject from the subject index, which neither fault point touches, and writes nothing; the race the guard leaves open needs the first write to land after its read"
	case run.Fault == Transient:
		return false, "not closed by the guard: the check fails after the writer's last read, the race the guard leaves open"
	case run.Placement == BeforeReads:
		return true, "closed by the guard: the fault is in place before the writer's reads, so the guard finds the subject listed and unreadable and writes nothing"
	}
	return false, "not closed by the guard: the fault lands after the writer's last read, the race the guard leaves open"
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
	if out.Skipped {
		harms = append(harms, "a role message skipped: "+out.SkippedWhy)
	}
	if out.Lost {
		harms = append(harms, "a value lost: "+out.LostWhy)
	}
	if len(harms) == 0 {
		return "no harm; outage: " + strings.Join(out.Outage, "; ")
	}
	return strings.Join(harms, "; ") + "; outage: " + strings.Join(out.Outage, "; ")
}

// The environment that names the report's file and the commit the run is at.
const (
	reportEnv = "LASTSEQFAULT_REPORT"
	headEnv   = "LASTSEQFAULT_HEAD"
)

// reportMu serializes the appends of one process's runs to the report.
var reportMu sync.Mutex

// report logs out and appends it as one JSON line to the file LASTSEQFAULT_REPORT names, which
// then also needs LASTSEQFAULT_HEAD.
func report(t *testing.T, out Outcome) {
	t.Helper()
	line, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("encode the outcome: %v", err)
	}
	t.Logf("outcome: %s", line)
	path := os.Getenv(reportEnv)
	if path == "" {
		return
	}
	if out.Head == "" {
		t.Fatalf("%s names a report, and %s names no commit the run is at", reportEnv, headEnv)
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

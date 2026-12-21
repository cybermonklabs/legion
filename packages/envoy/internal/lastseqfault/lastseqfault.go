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
// fault lands, and then let go. The transient fault always lands at the seam. Each case has a
// shape (Case.Shape): its second writer's reads begin after the first record landed
// (AfterLanding), or come before it lands (BeforeLanding), the first writer then writing while the
// second is held. The shape fixes the case's trials (Case.Trials): a BeforeLanding case runs only
// at the seam, since no block holds the subject before the first record lands, so no fault can
// come before the second writer's reads without running the AfterLanding order. Each trial's hook
// events show the order it ran (Outcome.ObservedShape), and a trial that ran another shape than
// its case's fails.
//
// Each trial of Envoy's code has a control: a planted change that ignores the fault. Under a
// lasting fault the second writer reads its timeout or refusal as success. Under the transient
// fault each writer acts on its own write's answer without the check Envoy's code makes before it
// acts (Contender.Gate); a case whose record no writer acts on as its holder plants its own change
// there instead (Case.Contenders gets the Trial). Where the planted change can act, its control
// must show harm, so the trial can fail; where it cannot, as in a case whose writers make no read
// the fault answers, the case expects no harm of it and says why (Expectation.None), and that
// trial shows only that nothing acted. A third run of the transient fault fails the read of a
// message get in place of the check, and shows only that the check did not take the fault.
//
// Every fault lands at a point of the trial's sequence, never on a clock, so each run gives the
// same result. By default Envoy's code shows no harm and each control shows harm; each case states
// where a control's trial differs (Case.Expect). Harm that Envoy's code shows is declared only in
// package asks, which builds without the build tag, against the record of an answered ask on a
// patched server that names its kind (asks.Declared, asks.Asks). A trial whose outcome differs
// from its expectation fails, either way.
//
// A case lives in a test file of the package whose code it runs, or of this one, built only under
// the odatrace build tag, in a test named TestLastSeqFault… that calls Run once with its Case. Its
// writers are that package's own code, each on a connection of its own, and its stores are made
// by that code too. Every run starts its own three servers on the hooked nats-server that
// packages/envoy/scripts/forced-order.sh builds (-tags odatrace), so the tests run one at a time,
// as a user that is not root, since root reads a file whatever its mode:
//
//	LASTSEQFAULT_REPORT=<file> LASTSEQFAULT_HEAD=<commit> packages/envoy/scripts/forced-order.sh -norace -timeout 60m -tests TestLastSeqFault ./<package>/
//
// Each run's outcome is logged, and appended as one JSON line (Outcome) to the report's file with
// the commit the run is at (reportPath, reportHead). Where no report is named, or as root, the
// cases skip; the CI targets of each package, in packages/envoy/scripts/BUILD.bazel, set
// LASTSEQFAULT_REQUIRE=1, which makes a skip fail. A run of a package's TestForcedOrder rows never
// selects them.
package lastseqfault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// Placement is where a lasting fault lands against the second writer, named as its subtest is,
// and empty for the transient fault, which always meets the second write's check.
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
	// subject is failed once in place of the expected-last-subject-sequence check, from before the
	// second writer's reads until it reaches its write, so the read it fails is that writer's own.
	FaultedRead Variant = "faulted-read"
)

// A Trial is one fault at one placement with one variant.
type Trial struct {
	Fault     Fault
	Placement Placement
	Variant   Variant
}

func (r Trial) String() string {
	if r.Placement == "" {
		return fmt.Sprintf("%s, %s", r.Fault, r.Variant)
	}
	return fmt.Sprintf("%s %s, %s", r.Fault, r.Placement, r.Variant)
}

// name is the trial's subtest name: fault, placement where it has one, and variant.
func (r Trial) name() string {
	if r.Placement == "" {
		return string(r.Fault) + "/" + string(r.Variant)
	}
	return string(r.Fault) + "/" + string(r.Placement) + "/" + string(r.Variant)
}

// trialSets are the trials of a case, fixed by its shape, so that no case shrinks its own set:
//
//	shape           trials
//	after-landing   each lasting fault at both placements, and the transient fault, each with
//	                Envoy's code and its control, and the faulted read: 11
//	before-landing  each lasting fault after the reads, and the transient fault, each with Envoy's
//	                code and its control, and the faulted read: 7
//
// No block holds the subject until the first record lands, so a lasting fault before the second
// writer's reads would land only once the first record had, and the trial would run the
// after-landing order under the before-landing name.
func trialSets(shape Shape) []Trial {
	var trials []Trial
	placements := []Placement{BeforeReads, AfterReads}
	if shape == BeforeLanding {
		placements = []Placement{AfterReads}
	}
	for _, fault := range []Fault{LeaderCopy, EveryCopy} {
		for _, placement := range placements {
			trials = append(trials, Trial{fault, placement, Envoy}, Trial{fault, placement, PlantedSuccess})
		}
	}
	return append(trials,
		Trial{Transient, "", Envoy}, Trial{Transient, "", PlantedNoGate}, Trial{Transient, "", FaultedRead})
}

// NoReadBeforeLanding is the NoRead of a BeforeLanding case whose second writer reads: its reads
// come before the first record lands, when no block holds the subject, so the faulted read has no
// load of one to fail.
const NoReadBeforeLanding = "its reads come before the first record lands, when no block holds the subject, so the faulted read has no load of one to fail"

// Trials are the trials of c (trialSets).
func (c Case) Trials() []Trial { return trialSets(c.Shape) }

// Faults are the three faults.
var Faults = []Fault{LeaderCopy, EveryCopy, Transient}

// A Case is one write of Envoy's that expects its subject to be empty, run through Envoy's own
// code.
type Case struct {
	// Row is the write's row of the inventory of such writes (A4, C1, B9), Writer the program that
	// writes it there (asks.WriterListener, asks.WriterCatchUp, asks.WriterFanOut or
	// asks.WriterRoleService), Record what the write stores, and Owner the issue whose code it is.
	// A row is keyed by its label and its writer together, since two programs write rows of one
	// label: the listener's A4 and the role service's A4 are two rows.
	Row, Writer, Record, Owner string
	// NamedOutcome is the outcome the row's owner names for it, one of the three harms or the
	// row's own effect, and NamedOutcomeSource where the owner names it. Each trial's record
	// carries both, so a reader of the report knows what the case's planted controls must show.
	NamedOutcome, NamedOutcomeSource string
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
	// Read, when not nil, reads the record through the read Envoy's code makes before it acts on
	// it, such as the claim read of role delivery, and answers each reading. Run calls it at two
	// points of every trial's sequence, never on a clock: once the second writer is answered,
	// while the fault holds, and once the fault has cleared and the stream has recovered. A
	// reading that names the first writer after the second writer was told its write landed is a
	// holder acting in the same interval as that writer.
	Read func(ctx context.Context, first, second *Contender) []Reading
	// Bound says what ends the interval in which a writer whose record was replaced still acts,
	// such as the renewal period of a claim; the outcome records it.
	Bound string
	// Effects, when not nil, reports the record's own effects once the fault has cleared, through
	// Envoy's own readers, beside the three questions: a cursor that went back, copies a pass will
	// forward again.
	Effects func(ctx context.Context, t *testing.T, rig *Rig, trial Trial, first, second *Contender) []string
	// Shape is when the second writer's reads come against the first record's landing: after it
	// (AfterLanding), as a resend, a re-claim or a second session's claim made once the first
	// stands; or before it (BeforeLanding), as two writes in flight together. Every case names
	// one, and it fixes the case's trials (trialSets) and the report's guard prediction
	// (guardPrediction).
	Shape Shape
	// NoRead says why the case's second writer makes no read of a message get by subject before
	// its write, the read the faulted-read control fails; "" where it makes one, which that
	// control must then meet.
	NoRead string
	// Expect is what each planted control must show where it is not the default, harm. Harm of
	// Envoy's code is declared in asks.Declared alone, by row, owner and shape, which Run adds
	// here; by default Envoy's code and the faulted read show no harm. The judge fails a trial whose
	// outcome differs from its expectation, either way.
	Expect map[Trial]Expectation
}

// An Expectation is what one trial must show where it is not the default.
type Expectation struct {
	// Harms are the outcomes the trial shows, of "two_holders", "skipped" and "lost": all of them
	// and no other.
	Harms []string
	// Ask is, for harm Envoy's code shows, the link of the record of asks.Asks it rests on. Harm of
	// Envoy's code fails the trial unless that record holds the person's answer and each of its
	// kinds, so no change can declare a harm of its own and pass.
	Ask string
	// Writer is, for harm Envoy's code shows, the writer of the case's row (Case.Writer), which its
	// declaration names too: a patch or a minimum record holds a service only through a row a
	// service writes.
	Writer string
	// Varies is, for a trial of Envoy's code whose outcome varies inside nats-server, the kinds of
	// harm it may show (asks.Declaration.Varies): it passes on none of them or any, once its fault
	// landed (landed), and fails on any other kind.
	Varies []string
	// None is, for a planted control that shows no harm, why no planted change can act in that
	// trial.
	None string
	// NoRead is, for the faulted read, the case's NoRead.
	NoRead string
}

// expectations are c's expectations: its own, of its planted controls, and each harm of Envoy's
// code that declared (asks.Declared) declares for its row, by label and writer both, its owner and
// its shape. The judge takes the writer from c, so a declaration of another program's row of the
// same label never reaches c.
func (c Case) expectations(declared []asks.Declaration) (map[Trial]Expectation, error) {
	writers := []string{asks.WriterListener, asks.WriterCatchUp, asks.WriterFanOut, asks.WriterRoleService}
	if !slices.Contains(writers, c.Writer) {
		return nil, fmt.Errorf("row %s's case names the writer %q, which is none of the listener, catch-up, fan-out and the role service", c.Row, c.Writer)
	}
	expect := map[Trial]Expectation{}
	for trial, want := range c.Expect {
		if trial.Variant == Envoy || trial.Variant == FaultedRead {
			return nil, fmt.Errorf("row %s's Expect names %s: harm of Envoy's code is declared in asks.Declared, and the faulted read shows none", c.Row, trial)
		}
		expect[trial] = want
	}
	for _, d := range declared {
		if d.Row != c.Row || d.Owner != c.Owner || d.Shape != string(c.Shape) {
			continue
		}
		trial := Trial{Fault: Fault(d.Fault), Placement: Placement(d.Placement), Variant: Envoy}
		if !slices.Contains(writers, d.Writer) {
			return nil, fmt.Errorf("asks.Declared names %s for row %s's %s case with the writer %q, which is none of the listener, catch-up, fan-out and the role service", trial, c.Row, c.Shape, d.Writer)
		}
		if d.Writer != c.Writer {
			continue
		}
		if !slices.Contains(c.Trials(), trial) {
			return nil, fmt.Errorf("asks.Declared names %s for row %s/%s's %s case, which is no trial of it", trial, c.Row, c.Writer, c.Shape)
		}
		if len(d.Varies) > 0 && (len(d.Harms) > 0 || d.SeenIn == "") {
			return nil, fmt.Errorf("asks.Declared names %s for row %s/%s's %s case as varying with harms of its own or no file of recorded runs (asks.Declaration.SeenIn)", trial, c.Row, c.Writer, c.Shape)
		}
		if _, ok := expect[trial]; ok {
			return nil, fmt.Errorf("asks.Declared names %s for row %s/%s's %s case twice", trial, c.Row, c.Writer, c.Shape)
		}
		expect[trial] = Expectation{Harms: d.Harms, Varies: d.Varies, Ask: d.Ask, Writer: c.Writer}
	}
	if c.NoRead != "" {
		expect[Trial{Transient, "", FaultedRead}] = Expectation{NoRead: c.NoRead}
	}
	return expect, nil
}

// A Reading is one read a Case's Read made.
type Reading struct {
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
	Row    string `json:"row"`
	Writer string `json:"writer"`
	Record string `json:"record"`
	Owner  string `json:"owner"`
	// NamedOutcome and NamedOutcomeSource are the case's (Case.NamedOutcome).
	NamedOutcome       string `json:"named_outcome"`
	NamedOutcomeSource string `json:"named_outcome_source"`
	Fault              Fault  `json:"fault"`
	Placement          string `json:"placement"`
	Variant            string `json:"variant"`
	Head               string `json:"head"`
	NATSServer         string `json:"nats_server"`
	// NATSCommit is the commit of the nats-server the run linked, as runCommit reads it, "" where
	// none is readable.
	NATSCommit string `json:"nats_commit,omitempty"`
	// Answers is each contender's answer, by connection name.
	Answers map[string]string `json:"answers"`
	// WroteNothing is set where the second writer of an AfterLanding case read the first record
	// and wrote nothing, so no fault at the seam met its write.
	WroteNothing bool `json:"wrote_nothing,omitempty"`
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
	// Window is what the case's Read read at each point, and ActedAfterReplaced a reading that
	// named the first writer after the second writer was told its write landed, "" where none did;
	// Bound what ends the interval in which a replaced writer still acts.
	Window             []string `json:"window,omitempty"`
	ActedAfterReplaced string   `json:"acted_after_replaced,omitempty"`
	Bound              string   `json:"bound,omitempty"`
	// Effects are the case's own effects of the run (Case.Effects).
	Effects []string `json:"effects,omitempty"`
	// Shape is the case's (Case.Shape), which fixes its trials, and ObservedShape the shape the
	// trial ran, by its hook events (Rig.order), which Order gives in words; a trial whose observed
	// shape is not its case's fails. GuardPrediction is what the guard of a writer that reads
	// before it writes is predicted to do to this run's harm, from the shape alone
	// (guardPrediction): no run of a guarded writer stands behind it.
	Shape             Shape  `json:"shape"`
	ObservedShape     Shape  `json:"observed_shape"`
	Order             string `json:"order"`
	GuardPrediction   string `json:"guard_prediction"`
	TwoHolders        bool   `json:"two_holders"`
	MessageSkipped    bool   `json:"message_skipped"`
	MessageSkippedWhy string `json:"message_skipped_why,omitempty"`
	Lost              bool   `json:"lost"`
	LostWhy           string `json:"lost_why,omitempty"`
	Harm              bool   `json:"harm"`
	Interpreted       string `json:"interpreted"`
	// Expected is the trial's expectation, and Ask and Answer, for expected harm of Envoy's code,
	// the link of the record of asks.Asks it rests on and the answer that record holds.
	Expected string `json:"expected"`
	Ask      string `json:"ask,omitempty"`
	Answer   string `json:"answer,omitempty"`
}

// Run runs c in each of its trials (Case.Trials), each in a subtest of its own on servers of its
// own, and fails a subtest whose outcome is not its trial's expectation: by default no harm from
// Envoy's code and the faulted read and harm from each planted control; harm of Envoy's code as
// asks.Declared declares it; and each control's outcome as Case.Expect states it. The transient
// fault's subtest of Envoy's code also fails unless the check took the fault or the second writer
// wrote nothing, and the faulted read's unless the check did not. It skips t where no report is
// named (reportPath) and as root; with LASTSEQFAULT_REQUIRE=1 each skip fails t.
func Run(t *testing.T, c Case) {
	t.Helper()
	if c.Shape != AfterLanding && c.Shape != BeforeLanding {
		t.Fatalf("row %s's case names no shape: give AfterLanding or BeforeLanding", c.Row)
	}
	if c.NamedOutcome == "" || c.NamedOutcomeSource == "" {
		t.Fatalf("row %s's case names no outcome of its owner's or no source for it: give NamedOutcome and NamedOutcomeSource", c.Row)
	}
	expect, err := c.expectations(asks.Declared)
	if err != nil {
		t.Fatal(err)
	}
	trials := c.Trials()
	for trial, want := range expect {
		switch {
		case !slices.Contains(trials, trial):
			t.Fatalf("row %s's expectation names %s, which is no trial of its case", c.Row, trial)
		case slices.ContainsFunc(append(slices.Clone(want.Harms), want.Varies...), func(h string) bool { return !slices.Contains(harmNames, h) }):
			t.Fatalf("row %s's expectation of %s names a harm that is not %s", c.Row, trial, strings.Join(harmNames, ", "))
		case want.None != "" && len(want.Harms) > 0:
			t.Fatalf("row %s's expectation of %s gives None and harms: None is a planted control's that shows no harm", c.Row, trial)
		}
	}
	if reportPath() == "" {
		skip(t, "%s names no report, and no Bazel test outputs directory is set: the trials run only where their outcomes are recorded", reportEnv)
	}
	for _, run := range trials {
		t.Run(run.name(), func(t *testing.T) {
			want := expect[run]
			out := runOnce(t, c, run)
			out.Expected, out.Ask, out.Answer = expected(run, want), want.Ask, asks.Asks[want.Ask].Answer
			report(t, out)
			judge(t, run, want, out)
		})
	}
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

// harmNames are the outcomes that count as harm, as an Expectation names them.
var harmNames = []string{"two_holders", "skipped", "lost"}

// shown is the harms out shows, in harmNames' order.
func shown(out Outcome) []string {
	var harms []string
	for i, ok := range []bool{out.TwoHolders, out.MessageSkipped, out.Lost} {
		if ok {
			harms = append(harms, harmNames[i])
		}
	}
	return harms
}

// sortedHarms is harms in harmNames' order.
func sortedHarms(harms []string) []string {
	var sorted []string
	for _, h := range harmNames {
		if slices.Contains(harms, h) {
			sorted = append(sorted, h)
		}
	}
	return sorted
}

func harmText(harms []string) string {
	if len(harms) == 0 {
		return "no harm"
	}
	return "harm: " + strings.Join(harms, ", ")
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

// landed is whether the run's fault met the second writer's write: the transient fault taken by
// the expected-last-subject-sequence check, or a lasting fault that failed a load of the subject's
// block, where the second writer wrote at all.
func landed(run Trial, out Outcome) bool {
	if out.WroteNothing {
		return false
	}
	if run.Fault == Transient {
		return out.FaultedTheCheck
	}
	return len(out.FaultedCalls) > 0
}

// judge fails t where the run's outcome is not its expectation.
func judge(t *testing.T, run Trial, want Expectation, out Outcome) {
	t.Helper()
	for _, p := range problems(run, want, out, asks.Asks, natsversion.CurrentHubRule()) {
		t.Error(p)
	}
}

// problems are the ways the run's outcome is not its expectation, with the records of answers in
// records and the hub's rule, none where it is. Envoy's code shows exactly the harms declared, or,
// in a trial declared to vary, no harm or harm of the kinds it names once its fault landed (landed);
// either way the kinds are declared harms, and every rule below holds them. The record holds each
// kind. In a row a service writes, a harm declared against a patch stands only while rule holds
// that service on a listed patched build (natsversion.HubRule.Hold), and one against a minimum
// record only while rule's Minimum is set and passes the record's release, a patched build alone
// counting for nothing: until then that service's check keeps no hub without the fix from serving.
// A row only the listener writes holds no service, so it needs no rule while no minimum is set;
// once one is, its declaration against a minimum record fails too where the minimum does not pass
// the record's release, below it or refused. A rule no release may
// carry (natsversion.HubRule.Invalid) fails every trial of Envoy's code. And at a build with the
// fix, by the nats-server the run itself linked (Outcome.NATSServer and Outcome.NATSCommit) and
// never by a record's release, every declared harm fails: a patched build rule lists, a release
// at or above rule's Minimum, or, while it has none, at or above the release of a minimum record in
// records (fixedBuild). Every trial, a control's too, fails where its hook events show it ran
// another shape than its case's (Outcome.ObservedShape).
func problems(run Trial, want Expectation, out Outcome, records map[string]asks.Ask, rule natsversion.HubRule) []string {
	var found []string
	add := func(format string, args ...any) { found = append(found, fmt.Sprintf(format, args...)) }
	if out.ObservedShape != out.Shape {
		add("under %s the case's shape is %q, and the trial ran %q: %s", run, out.Shape, out.ObservedShape, out.Order)
	}
	got, wanted := shown(out), sortedHarms(want.Harms)
	service := want.Writer != asks.WriterListener
	switch run.Variant {
	case Envoy:
		if err := rule.Invalid(); err != nil {
			add("under %s the hub's rule is one no release may carry: %v", run, err)
		}
		if len(want.Varies) > 0 {
			wanted = sortedHarms(want.Varies)
			if !landed(run, out) {
				add("under %s the case declares Envoy's code varies, and the fault did not land: %v", run, out.FaultedCalls)
			}
			if extra := slices.DeleteFunc(slices.Clone(got), func(h string) bool { return slices.Contains(wanted, h) }); len(extra) > 0 {
				add("under %s Envoy's code shows %s, and the case declares it varies between no harm and %s: %s", run, harmText(got), harmText(wanted), out.Interpreted)
			}
		} else if !slices.Equal(got, wanted) {
			add("under %s Envoy's code shows %s, and the case expects %s: %s", run, harmText(got), harmText(wanted), out.Interpreted)
		}
		if fixed := fixedBuild(natsversion.HubBuild{Version: out.NATSServer, GitCommit: out.NATSCommit}, rule, records); len(wanted) > 0 && fixed != "" {
			linked := out.NATSServer
			if out.NATSCommit != "" {
				linked += " at commit " + out.NATSCommit
			}
			add("under %s the case declares %s from Envoy's code, and the run's nats-server %s is %s, a build with the fix, which has no harm to declare", run, harmText(wanted), linked, fixed)
		}
		if ask, recorded := records[want.Ask]; len(wanted) > 0 {
			ask.Answer = strings.ToLower(ask.Answer)
			switch {
			case !recorded:
				add("the case expects %s from Envoy's code under %s against the ask %q, which no record of an answered ask holds", harmText(wanted), run, want.Ask)
			case ask.Answer == asks.AnswerMinimum && want.Ask != asks.ReleasePage(ask.Build.Version):
				add("the case expects %s from Envoy's code under %s against the minimum record %q, which is not its release's page %q", harmText(wanted), run, want.Ask, asks.ReleasePage(ask.Build.Version))
			case service && ask.Answer == asks.AnswerPatch && (len(rule.Patched) == 0 || !slices.Contains(rule.Hold, natsversion.Service(want.Writer))):
				add("the case expects %s from Envoy's code under %s in a row %s writes against the ask %q, answered %q, while the hub's rule does not hold %s on a listed patched build", harmText(wanted), run, want.Writer, want.Ask, ask.Answer, want.Writer)
			case (service || rule.Minimum != "") && ask.Answer == asks.AnswerMinimum && !(natsversion.HubRule{Minimum: rule.Minimum, Refused: rule.Refused}).Passes(ask.Build):
				add("the case expects %s from Envoy's code under %s in a row %s writes against the minimum record %q, whose release %q the hub's rule's minimum %q does not pass", harmText(wanted), run, want.Writer, want.Ask, ask.Build.Version, rule.Minimum)
			case ask.Answer != asks.AnswerDecline && ask.Answer != asks.AnswerPatch && ask.Answer != asks.AnswerMinimum:
				add("the case expects %s from Envoy's code under %s against the ask %q, whose record holds no answer of the person's (%q)", harmText(wanted), run, want.Ask, ask.Answer)
			}
			for _, h := range wanted {
				if recorded && !slices.Contains(ask.Kinds, h) {
					add("the case expects harm of kind %s from Envoy's code under %s, and the record of its ask %q names the kinds %v, not that one", h, run, want.Ask, ask.Kinds)
				}
			}
		}
		if run.Fault == Transient && !out.FaultedTheCheck && !out.WroteNothing {
			add("the transient fault was not taken by the expected-last-subject-sequence check: %v", out.FaultedCalls)
		}
	case FaultedRead:
		read := slices.ContainsFunc(out.FaultedCalls, func(call string) bool {
			return strings.HasPrefix(call, string(testnats.LastSeqRead)+" ")
		})
		switch {
		case want.NoRead == "" && !read:
			add("the faulted read met no read of the second writer's, so the control tested nothing: %v", out.FaultedCalls)
		case want.NoRead != "" && read:
			add("the case says its second writer makes no read the faulted read can meet (%s), and one met it: %v", want.NoRead, out.FaultedCalls)
		}
		if out.FaultedTheCheck {
			add("the control put the fault on the read of a message get, and the check took it all the same: %v", out.FaultedCalls)
		}
		if !slices.Equal(got, wanted) {
			add("the faulted read shows %s, and the case expects %s: %s", harmText(got), harmText(wanted), out.Interpreted)
		}
	default:
		switch {
		case want.None != "" && out.Harm:
			add("the case expects no harm from the control under %s (%s), and it shows %s: %s", run, want.None, harmText(got), out.Interpreted)
		case want.None == "" && !out.Harm:
			add("the control shows no harm under %s, so the case cannot fail: %s", run, out.Interpreted)
		case len(wanted) > 0 && !slices.Equal(got, wanted):
			add("the control shows %s under %s, and the case expects %s: %s", harmText(got), run, harmText(wanted), out.Interpreted)
		}
	}
	return found
}

// fixedBuild names how build, the nats-server a run linked, carries the fix, "" where it does not:
// a patched build rule lists, by version and commit both; at or above rule's Minimum where it is
// set; and otherwise at or above the release of any minimum record in records, a shipped fix the
// rule has not taken as its minimum yet.
func fixedBuild(build natsversion.HubBuild, rule natsversion.HubRule, records map[string]asks.Ask) string {
	if build.GitCommit != "" && slices.Contains(rule.Patched, build) {
		return "the hub rule's listed patched build " + build.Version + " at " + build.GitCommit
	}
	release := natsversion.HubBuild{Version: build.Version}
	if rule.Minimum != "" {
		if (natsversion.HubRule{Minimum: rule.Minimum}).Passes(release) {
			return "at or above the hub rule's minimum " + rule.Minimum
		}
		return ""
	}
	for _, link := range slices.Sorted(maps.Keys(records)) {
		ask := records[link]
		if strings.EqualFold(ask.Answer, asks.AnswerMinimum) && (natsversion.HubRule{Minimum: ask.Build.Version}).Passes(release) {
			return fmt.Sprintf("at or above the shipped fix's release %s (%s)", ask.Build.Version, link)
		}
	}
	return ""
}

// natsVersionEnv names the nats-server version the run's build links, which forced-order.sh sets
// (ENVOY_FORCED_ORDER_NATS_VERSION): its test binary names the hooked copy's directory as
// nats-server's replacement, so no version of it is read from the binary itself.
const natsVersionEnv = "ENVOY_FORCED_ORDER_NATS_VERSION"

// pseudoRevision is the tail of a Go pseudo-version, its commit's time and its 12-hex commit:
// v2.15.4-0.20261220120000-0123456789ab, or v2.15.4-envoy.0.20261220120000-0123456789ab.
var pseudoRevision = regexp.MustCompile(`[.-][0-9]{14}-([0-9a-f]{12})$`)

// linkedCommit is the commit of a linked nats-server version, in the 7 hex digits a server's INFO
// gives as git_commit: a build of a fork's commit is a pseudo-version. A release tag, or no version
// at all, gives "": no commit is readable, so the build is listed nowhere.
func linkedCommit(version string) string {
	if m := pseudoRevision.FindStringSubmatch(version); m != nil {
		return m[1][:7]
	}
	return ""
}

// runCommit is the commit of the nats-server this run links, as natsVersionEnv names it.
func runCommit() string {
	return linkedCommit(os.Getenv(natsVersionEnv))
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
		out      Outcome
		readings []string
	)
	read := func(point string) {
		if c.Read == nil {
			return
		}
		for _, r := range c.Read(ctx, first, second) {
			readings = append(readings, point+": "+r.Reader+" read "+holderText(r.Holder))
			if r.Holder == first.Name && succeeded(second) && out.ActedAfterReplaced == "" {
				out.ActedAfterReplaced = fmt.Sprintf("%s read %s as the holder %s, after %s was told its write landed", r.Reader, first.Name, point, second.Name)
			}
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
	// The faulted read is armed on every member, since a message get may be answered by any
	// replica, and taken back once the second writer reaches its write or answers, so the read it
	// fails is that writer's own and never a later reader's.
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
			// In an AfterLanding case a writer that reads first can find the first record and
			// write nothing: that answer is the trial's outcome. Before the landing it must write.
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
	read(whileFaultHolds)
	out.ObservedShape, out.Order = rig.order(started, acked, second)

	out.Row, out.Writer, out.Record, out.Owner, out.Fault, out.Placement = c.Row, c.Writer, c.Record, c.Owner, run.Fault, string(run.Placement)
	out.NamedOutcome, out.NamedOutcomeSource = c.NamedOutcome, c.NamedOutcomeSource
	out.Variant, out.Head, out.NATSServer = string(run.Variant), reportHead(t), natsserver.VERSION
	out.NATSCommit = runCommit()
	out.Answers = map[string]string{first.Name: answerText(first), second.Name: answerText(second)}
	out.WroteNothing = wroteNothing
	out.FaultedCalls, out.FaultedTheCheck = rig.faultedCalls(c, mark, failure)
	out.Outage = rig.outage(first, second)
	rig.clear(t, c)
	out.Stored = rig.stored(t, c, first, second)
	read(onceCleared)
	out.Acting, out.Gates = acting(ctx, run, first, second)
	out.Window = readings
	out.Bound = c.Bound
	out.Shape, out.GuardPrediction = c.Shape, guardPrediction(c.Shape)
	if c.Effects != nil {
		out.Effects = c.Effects(ctx, t, rig, run, first, second)
	}
	out.TwoHolders = len(out.Acting) > 1 || out.ActedAfterReplaced != ""
	out.Lost, out.LostWhy = lost(out.Stored, first, second)
	if c.Skipped != nil {
		out.MessageSkipped, out.MessageSkippedWhy = c.Skipped(ctx, t, rig, run, first, second)
	}
	out.Harm = out.TwoHolders || out.MessageSkipped || out.Lost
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

// order is the shape a trial ran, and that order in words, from its hook events: the second
// writer's first read or publish, its connection's first publish after the harness started it
// (started), against the first record's acknowledgement, which the harness took when the hook
// events numbered acked. One before the acknowledgement is the before-landing order, one after it
// the after-landing order. A read is a publish too: a request to the server.
func (r *Rig) order(started, acked int, second *Contender) (Shape, string) {
	events := r.Hooks.Events(testnats.ClientPublish, testnats.After(started), testnats.ClientNamed(second.Name))
	if len(events) == 0 {
		return "", "the second writer neither read nor wrote"
	}
	e := events[0]
	if e.N <= acked {
		return BeforeLanding, fmt.Sprintf("the second writer's first read or publish (%s, event %d) came before the first record's acknowledgement (event %d)", e.Subject, e.N, acked)
	}
	return AfterLanding, fmt.Sprintf("the second writer's first read or publish (%s, event %d) came after the first record's acknowledgement (event %d)", e.Subject, e.N, acked)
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
			if slices.ContainsFunc(copies, func(c string) bool {
				_, owners, _ := strings.Cut(c, ":")
				return slices.Contains(strings.Split(owners, "+"), who.Name)
			}) {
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

// The two points of a trial at which a Case's Read reads the record.
const (
	whileFaultHolds = "once the second writer was answered, while the fault held"
	onceCleared     = "once the fault cleared"
)

func holderText(holder string) string {
	if holder == "" {
		return "no holder"
	}
	return holder
}

// Shape is when the second writer's reads come against the first record's landing.
type Shape string

const (
	// AfterLanding: the second writer's reads begin after the first record landed.
	AfterLanding Shape = "after-landing"
	// BeforeLanding: the second writer's reads come before the first record lands, as two writes
	// in flight together.
	BeforeLanding Shape = "before-landing"
)

// guardPrediction is what the guard of a writer that reads before it writes is predicted to do to
// the harm of a case of shape, from the shape alone and a read of the guard's code, never a run of
// it: the rows of main's writers run without the guard, so only a run of the guarded writers shows
// their harm. The guard is ReadSubject and CreateIfAbsent
// (packages/envoy/internal/bus/subject_guard.go at 040dbc861eb8f98f35c28c873ed454ad2210e9dc,
// cybermonklabs/legion#11308): its filtered STREAM.INFO (line 156) lists the subject from the
// store's subject index, a subject listed with no message it can read answers unreadable (127), and
// CreateIfAbsent returns a read error before any write (228) and answers ErrSubjectExists over a
// listed value (231). Neither fault point touches that index: MeasureBlockFault drops one block's
// file, cache and per-subject state, and the transient fault fails one block's load inside
// lastSeqLocked (testdata/hooked/v2.15.4/zz_measure_write.go). So a guard that reads after the
// first record landed is predicted to find it, readable or not, under every fault and placement,
// and write nothing; one that reads before it lands, to find the subject absent and write.
func guardPrediction(shape Shape) string {
	if shape == BeforeLanding {
		return "predicted from the shape, not run: not closed by the guard: the second writer reads before the first record lands, so its guard finds the subject absent and writes; only its expected-last-subject-sequence check stands between the two writes"
	}
	return "predicted from the shape, not run: closed by the guard: the second writer reads after the first record landed, so its guard lists the subject from the subject index, which neither fault point touches, and writes nothing, whether the record reads or not"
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

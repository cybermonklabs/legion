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
// from its expectation fails, either way. A case's vocabulary, its expectations, the judge and the
// reading of an outcome from the rig's facts build without the build tag too, so their tests run
// wherever the package's tests do; Rig and Run need the hooked nats-server.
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
// cases skip; the CI targets of each package (packages/envoy/scripts/lastseqfault.bzl), each a
// slice of one case's trials, set LASTSEQFAULT_REQUIRE=1, which makes a skip fail. A run of a
// package's TestForcedOrder rows never selects them.
package lastseqfault

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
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
	// it, such as the claim read of role delivery, and answers each reading. Run calls it once the
	// fault has cleared and every member's own store holds the stream's last write, so whichever
	// copy answers the read, it reads the same. The outcome records the readings.
	Read func(ctx context.Context, first, second *Contender) []Reading
	// Bound says what ends the interval in which a writer whose record was replaced still acts,
	// such as the renewal period of a claim. Where two contenders with a Gate were each told their
	// writes landed, both act as the holder on those answers within it, which the outcome records
	// as two holders (heldOnAnswers).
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
	// EveryCopyOnMemoryFilesystem uses a memory filesystem on Linux for this case's every-copy
	// trials before reads, and after reads in a BeforeLanding case, to remove disk-journal waits.
	// Those placements can turn every member's JetStream off while the second writer waits out
	// its write bound. The role claim's after-landing, after-reads pair instead reads the first
	// claim and refuses the second before it publishes, so that pair has no timed-out write or
	// JetStream restart. The stores remain files, so the fault makes their block files unreadable.
	EveryCopyOnMemoryFilesystem bool
	// NoRead says why the case's second writer makes no read of a message get by subject before
	// its write, the read the faulted-read control fails; "" where it makes one, which that
	// control must then meet.
	NoRead string
	// CheckTakes says the case's second writer writes under the transient fault, conditional on
	// what its reads found, so the expected-last-subject-sequence check must take that fault: the
	// transient trial of Envoy's code then fails where the second writer answered before its write
	// reached the seam (Outcome.WroteNothing), as a writer that fails before its write does too.
	// False where writing nothing is that trial's pass, as for a guarded create that finds the
	// first record.
	CheckTakes bool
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
	// CheckTakes is, for the transient fault's trial of Envoy's code, the case's CheckTakes.
	CheckTakes bool
}

// expectations are c's expectations: its own, of its planted controls, and each harm of Envoy's
// code that declared (asks.Declared) declares for its row, by label and writer both, its owner and
// its shape. The judge takes the writer from c, so a declaration of another program's row of the
// same label never reaches c. They refuse a case that names no shape, or no outcome of its owner's
// or no source for it, and an expectation of no trial of the case, of a harm that is none of
// harmNames, or of a control that shows none and harms both; each refusal is a *finding that names
// the rule it breaks.
func (c Case) expectations(declared []asks.Declaration) (map[Trial]Expectation, error) {
	refuse := func(id rule, format string, args ...any) (map[Trial]Expectation, error) {
		return nil, &finding{rule: id, text: fmt.Sprintf(format, args...)}
	}
	if c.Shape != AfterLanding && c.Shape != BeforeLanding {
		return refuse(ruleNoShape, "row %s's case names no shape: give AfterLanding or BeforeLanding", c.Row)
	}
	if c.NamedOutcome == "" || c.NamedOutcomeSource == "" {
		return refuse(ruleNoNamedOutcome, "row %s's case names no outcome of its owner's or no source for it: give NamedOutcome and NamedOutcomeSource", c.Row)
	}
	writers := []string{asks.WriterListener, asks.WriterCatchUp, asks.WriterFanOut, asks.WriterRoleService}
	if !slices.Contains(writers, c.Writer) {
		return refuse(ruleCaseWriter, "row %s's case names the writer %q, which is none of the listener, catch-up, fan-out and the role service", c.Row, c.Writer)
	}
	expect := map[Trial]Expectation{}
	for trial, want := range c.Expect {
		switch trial.Variant {
		case Envoy:
			return refuse(ruleOwnEnvoy, "row %s's Expect names %s: harm of Envoy's code is declared in asks.Declared", c.Row, trial)
		case FaultedRead:
			return refuse(ruleOwnFaultedRead, "row %s's Expect names %s: the faulted read shows no harm, and a case whose second writer makes no read says so in NoRead", c.Row, trial)
		}
		expect[trial] = want
	}
	for _, d := range declared {
		if d.Row != c.Row || d.Owner != c.Owner || d.Shape != string(c.Shape) {
			continue
		}
		trial := Trial{Fault: Fault(d.Fault), Placement: Placement(d.Placement), Variant: Envoy}
		if !slices.Contains(writers, d.Writer) {
			return refuse(ruleDeclaredWriter, "asks.Declared names %s for row %s's %s case with the writer %q, which is none of the listener, catch-up, fan-out and the role service", trial, c.Row, c.Shape, d.Writer)
		}
		if d.Writer != c.Writer {
			continue
		}
		if !slices.Contains(c.Trials(), trial) {
			return refuse(ruleDeclaredNoTrial, "asks.Declared names %s for row %s/%s's %s case, which is no trial of it", trial, c.Row, c.Writer, c.Shape)
		}
		if len(d.Varies) > 0 && (len(d.Harms) > 0 || d.SeenIn == "") {
			return refuse(ruleDeclaredVaries, "asks.Declared names %s for row %s/%s's %s case as varying with harms of its own or no file of recorded runs (asks.Declaration.SeenIn)", trial, c.Row, c.Writer, c.Shape)
		}
		if _, ok := expect[trial]; ok {
			return refuse(ruleDeclaredTwice, "asks.Declared names %s for row %s/%s's %s case twice", trial, c.Row, c.Writer, c.Shape)
		}
		expect[trial] = Expectation{Harms: d.Harms, Varies: d.Varies, Ask: d.Ask, Writer: c.Writer}
	}
	if c.NoRead != "" {
		expect[Trial{Transient, "", FaultedRead}] = Expectation{NoRead: c.NoRead}
	}
	if c.CheckTakes {
		trial := Trial{Transient, "", Envoy}
		want := expect[trial]
		want.CheckTakes = true
		expect[trial] = want
	}
	trials := c.Trials()
	for trial, want := range expect {
		switch {
		case !slices.Contains(trials, trial):
			return refuse(ruleExpectNoTrial, "row %s's expectation names %s, which is no trial of its case", c.Row, trial)
		case slices.ContainsFunc(append(slices.Clone(want.Harms), want.Varies...), func(h string) bool { return !slices.Contains(harmNames, h) }):
			return refuse(ruleExpectHarmName, "row %s's expectation of %s names a harm that is not %s", c.Row, trial, strings.Join(harmNames, ", "))
		case want.None != "" && len(want.Harms) > 0:
			return refuse(ruleExpectNoneHarms, "row %s's expectation of %s gives None and harms: None is a planted control's that shows no harm", c.Row, trial)
		}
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
	// Write makes the contender's write through Envoy's own code and answers its error. A second
	// writer whose write goes on after its send has its answer (a claim's handover, a walk past its
	// first cursor write) calls answered at that answer. The trial reads that moment for the second
	// writer alone, and takes Write's return where answered is not called.
	Write func(ctx context.Context, answered func()) error
	// Owns reports whether data, a message stored on the case's subject, is this contender's
	// write. Owns accepts no record that is not this writer's own: the trial counts a success that
	// came after the send gave up as the write's own only when the record the stream's leader then
	// answers is owned by this writer alone.
	Owns func(data []byte) bool
	// SendDeadline answers when the contender's send gives up and Envoy answers from a read-back
	// of the record in place of the write, given the write's start and its context's deadline, as
	// the code that arms that bound computes it from the write's start. The trial takes the
	// earlier of it and the context's deadline, and the context's deadline alone where it is nil.
	// A trial fails by name unless its release of a held send ends more than releaseMargin before
	// the moment it takes.
	SendDeadline func(start, deadline time.Time) time.Time
	// MayDecline reports that the contender's write reads first and may, by what it read, answer
	// without writing. A write that always publishes and answers before reaching the seam fails
	// its trial by name.
	MayDecline bool
	// Gate is the check Envoy's code makes before a writer that was told its write landed acts
	// on the record: a renewal of a claim, a fence. It answers whether the contender may act,
	// and why. Nil for a record no writer acts on as its holder.
	Gate func(ctx context.Context) (bool, string)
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
	// expected-last-subject-sequence check of the subject, and FaultedTheRead where the faulted
	// read's failure was taken by the read of a message get by subject.
	FaultedTheCheck bool `json:"faulted_the_check"`
	FaultedTheRead  bool `json:"faulted_the_read"`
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
	// Window is what the case's Read read once the fault cleared, ActedAfterReplaced why two
	// contenders acted as the holder on their writes' answers (heldOnAnswers), "" where they did
	// not, and Bound what ends the interval in which a replaced writer still acts.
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

// outcome is the record of c's run under run at head, before the run adds what it saw: the case's
// row and its owner's named outcome, the trial, and the nats-server the run linked, by its version
// and the commit runCommit reads, which the judge's rule of builds with the fix reads (fixedBuild).
func (c Case) outcome(run Trial, head string) Outcome {
	return Outcome{
		Row: c.Row, Writer: c.Writer, Record: c.Record, Owner: c.Owner,
		NamedOutcome: c.NamedOutcome, NamedOutcomeSource: c.NamedOutcomeSource,
		Fault: run.Fault, Placement: string(run.Placement), Variant: string(run.Variant),
		Head: head, NATSServer: natsserver.VERSION, NATSCommit: runCommit(),
		Bound: c.Bound, Shape: c.Shape, GuardPrediction: guardPrediction(c.Shape),
	}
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

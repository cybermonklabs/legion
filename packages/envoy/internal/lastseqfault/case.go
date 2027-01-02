// Package lastseqfault runs Envoy's own writes that expect an empty subject through the fault of
// nats-server v2.15.4's fileStore.LoadLastSeq (nats-io/nats-server#9072), on three servers in this
// process, and records what Envoy does: whether two sessions act as the holder of one record,
// whether a role message is skipped with no gap told, whether a stored value is lost, and what the
// outage looked like.
//
// LoadLastSeq answers "no message" when it cannot load the block that holds a subject's last
// message, so the leader's expected-last-subject-sequence check takes a write that expects 0 over a
// subject that holds a message. A Case names one such write (Case.Row, Case.Record, Case.Issue),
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
// there instead (Case.Contenders gets the Trial), and so does a case whose second writer the
// expected-empty guard (bus.CreateIfAbsent) keeps from writing at all: it plants the write without
// the guard. Where the planted change can act, its control states the kind of harm its plant
// produces (Expectation.Harms) and must show it, so the trial can fail, and the case's controls
// together must show the harm the case names (Case.ControlsShow);
// where it cannot, as in a case whose writers make no read the fault answers, the case expects no
// harm of it and says why (Expectation.None), and that trial shows only that nothing acted. A third
// run of the transient fault fails the read of a message get in place of the check, and shows only
// that the check did not take the fault.
//
// Every fault lands at a point of the trial's sequence, never on a clock, so each run gives the
// same result, and each trial of Envoy's code records the load of its writer's that the fault
// failed (Outcome.FaultedCalls), or that its writer made no call the fault could meet. By default
// Envoy's code and the faulted read show no harm. Harm that Envoy's code shows is declared only in
// package asks, which builds without the build tag, against the record of an answered ask on a
// patched server that names its kind (asks.Declared, asks.Asks). A trial whose outcome differs
// from its expectation fails, either way. On a build with the fix (fixedBuild), build (1) of the
// two-build window among them (package window), Envoy's code may show no harm whatever is
// declared, and a planted control is free but for one that the case marks to show no harm on every
// build (Expectation.EveryBuild). A case's vocabulary, its expectations, the judge and the reading
// of an outcome from the rig's facts build without the build tag too, so their tests run wherever
// the package's tests do; Rig and Run need the hooked nats-server.
//
// A case lives in a test file of the package whose code it runs, or of this one, built only under
// the odatrace build tag, in a test named TestLastSeqFault… that calls Run once with its Case. Its
// writers are that package's own code, each on a connection of its own, and its stores are made
// by that code too. Every run starts its own three servers on the hooked nats-server that
// packages/envoy/scripts/forced-order.sh builds (-tags odatrace), so the tests run one at a time,
// as a user that is not root, since root reads a file whatever its mode:
//
//	LASTSEQFAULT_REPORT=<file> LASTSEQFAULT_HEAD=<commit> packages/envoy/scripts/forced-order.sh -build linked -norace -timeout 60m -tests TestLastSeqFault ./<package>/
//
// Inside the two-build window (package window), that run is build (1)'s, and a second run with
// -build without-fix runs build (2).
//
// The CI targets of each package (packages/envoy/scripts/lastseqfault.bzl), one trial a target on
// build (1) and on build (2), set LASTSEQFAULT_REQUIRE=1, which makes a skip fail.
// Each build's census target runs no trial and fails unless its targets hold each trial of each
// case once and the kinds a case's planted controls state include the harm the case names
// (window.Census). It selects every test of the prefix TestLastSeqFault on both builds, so only a
// case and the head's own judgement (TestLastSeqFaultTheHead) carry it. A run of a package's
// TestForcedOrder rows never selects them.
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
	"github.com/sjawhar/envoy/internal/lastseqfault/window"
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
	Row, Writer, Record, Issue       string
	NamedOutcome, NamedOutcomeSource string
	ControlsShow                     string
	Account, Stream, Subject         string
	Reads                            []string
	Provision                        func(t *testing.T, rig *Rig)
	Contenders                       func(t *testing.T, rig *Rig, trial Trial) (first, second *Contender)
	Skipped                          func(ctx context.Context, t *testing.T, rig *Rig, trial Trial, first, second *Contender) (bool, string)
	Read                             func(ctx context.Context, first, second *Contender) []Reading
	Bound                            string
	Effects                          func(ctx context.Context, t *testing.T, rig *Rig, trial Trial, first, second *Contender) []string
	Shape                            Shape
	NoRead                           string
	Expect                           map[Trial]Expectation
}

// An Expectation is what one trial must show where it is not the default.
type Expectation struct {
	Harms      []string
	Ask        string
	Writer     string
	Varies     []string
	None       string
	EveryBuild bool
	NoRead     string
}

func (c Case) expectations(declared []asks.Declaration) (map[Trial]Expectation, error) {
	refuse := func(id rule, format string, args ...any) (map[Trial]Expectation, error) {
		return nil, &finding{rule: id, text: fmt.Sprintf(format, args...)}
	}
	if c.Shape != AfterLanding && c.Shape != BeforeLanding {
		return refuse(ruleNoShape, "row %s's case names no shape: give AfterLanding or BeforeLanding", c.Row)
	}
	if c.NamedOutcome == "" || c.NamedOutcomeSource == "" {
		return refuse(ruleNoNamedOutcome, "row %s's case names no outcome or no source for it: give NamedOutcome and NamedOutcomeSource", c.Row)
	}
	writers := []string{asks.WriterListener, asks.WriterCatchUp, asks.WriterFanOut, asks.WriterRoleService}
	if !slices.Contains(writers, c.Writer) {
		return refuse(ruleCaseWriter, "row %s's case names the writer %q, which is none of the listener, catch-up, fan-out and the role service", c.Row, c.Writer)
	}
	if !slices.Contains(c.Reads, c.Subject) {
		return refuse(ruleReadsNoSubject, "row %s's case does not give its record's subject %q among the subjects its second writer reads (Reads %v)", c.Row, c.Subject, c.Reads)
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
		if d.Row != c.Row || d.Issue != c.Issue || d.Shape != string(c.Shape) {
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
	trials := c.Trials()
	for trial, want := range expect {
		switch {
		case !slices.Contains(trials, trial):
			return refuse(ruleExpectNoTrial, "row %s's expectation names %s, which is no trial of its case", c.Row, trial)
		case slices.ContainsFunc(append(slices.Clone(want.Harms), want.Varies...), func(h string) bool { return !slices.Contains(harmNames, h) }):
			return refuse(ruleExpectHarmName, "row %s's expectation of %s names a harm that is not %s", c.Row, trial, strings.Join(harmNames, ", "))
		case want.None != "" && len(want.Harms) > 0:
			return refuse(ruleExpectNoneHarms, "row %s's expectation of %s gives None and harms: None is a planted control's that shows no harm", c.Row, trial)
		case want.EveryBuild && want.None == "":
			return refuse(ruleEveryBuildNoNone, "row %s's expectation of %s marks a control to show no harm on every build and gives no None, the reason none can show", c.Row, trial)
		}
	}
	needsControl := false
	for _, trial := range trials {
		if trial.Variant != PlantedSuccess && trial.Variant != PlantedNoGate {
			continue
		}
		want := expect[trial]
		if want.None == "" && len(want.Harms) == 0 {
			return refuse(ruleControlNoKind, "row %s's case states no kind of harm for its control %s: give the harms its plant produces, or None with why no planted change can act", c.Row, trial)
		}
		needsControl = needsControl || len(want.Harms) > 0
	}
	switch {
	case c.ControlsShow != "" && !slices.Contains(harmNames, c.ControlsShow):
		return refuse(ruleControlsShow, "row %s's case's planted controls must together show %q, which is not one of %s", c.Row, c.ControlsShow, strings.Join(harmNames, ", "))
	case needsControl && c.ControlsShow == "":
		return refuse(ruleControlsShow, "row %s's case names no harm its planted controls together show: give ControlsShow, its named outcome as a harm", c.Row)
	case !needsControl && c.ControlsShow != "":
		return refuse(ruleControlsShow, "row %s's case names %s for its planted controls to show together, every planted control of which shows no harm", c.Row, c.ControlsShow)
	}
	return expect, nil
}

// A Reading is one read a Case's Read made.
type Reading struct {
	Reader, Holder string
}

// A Contender is one writer of a case's record.
type Contender struct {
	Name         string
	Write        func(ctx context.Context, answered func()) error
	Owns         func(data []byte) bool
	SendDeadline func(start, deadline time.Time) time.Time
	MayDecline   bool
	Gate         func(ctx context.Context) (bool, string)
}

// Outcome is what one run of a case recorded.
type Outcome struct {
	Test               string                     `json:"test"`
	Row                string                     `json:"row"`
	Writer             string                     `json:"writer"`
	Record             string                     `json:"record"`
	Issue              string                     `json:"issue"`
	NamedOutcome       string                     `json:"named_outcome"`
	NamedOutcomeSource string                     `json:"named_outcome_source"`
	Fault              Fault                      `json:"fault"`
	Placement          string                     `json:"placement"`
	Variant            string                     `json:"variant"`
	Head               string                     `json:"head"`
	Subject            string                     `json:"subject"`
	Reads              []string                   `json:"reads"`
	NATSServer         string                     `json:"nats_server"`
	HeadRelease        string                     `json:"head_release"`
	NATSVersion        string                     `json:"nats_version,omitempty"`
	NATSCommit         string                     `json:"nats_commit,omitempty"`
	Build              string                     `json:"build,omitempty"`
	PatchSHA256        string                     `json:"patch_sha256,omitempty"`
	ModuleSum          string                     `json:"module_sum,omitempty"`
	Reverted           string                     `json:"reverted,omitempty"`
	SourceDigest       string                     `json:"source_digest,omitempty"`
	FirstContender     string                     `json:"first_contender"`
	SecondContender    string                     `json:"second_contender"`
	Answers            map[string]string          `json:"answers"`
	WroteNothing       bool                       `json:"wrote_nothing,omitempty"`
	FaultedCalls       []FaultedCall              `json:"faulted_calls"`
	FaultedTheCheck    bool                       `json:"faulted_the_check"`
	FaultedTheRead     bool                       `json:"faulted_the_read"`
	Outage             []string                   `json:"outage"`
	Stored             map[string][]string        `json:"stored"`
	Acting             []string                   `json:"acting"`
	Gates              map[string]string          `json:"gates,omitempty"`
	Window             []string                   `json:"window,omitempty"`
	ActedAfterReplaced string                     `json:"acted_after_replaced,omitempty"`
	Bound              string                     `json:"bound,omitempty"`
	Effects            []string                   `json:"effects,omitempty"`
	Shape              Shape                      `json:"shape"`
	ObservedShape      Shape                      `json:"observed_shape"`
	Order              string                     `json:"order"`
	GuardPrediction    string                     `json:"guard_prediction"`
	TwoHolders         bool                       `json:"two_holders"`
	MessageSkipped     bool                       `json:"message_skipped"`
	MessageSkippedWhy  string                     `json:"message_skipped_why,omitempty"`
	Lost               bool                       `json:"lost"`
	LostWhy            string                     `json:"lost_why,omitempty"`
	Harm               bool                       `json:"harm"`
	Interpreted        string                     `json:"interpreted"`
	Expected           string                     `json:"expected"`
	ControlExpects     *window.ControlExpectation `json:"control_expects,omitempty"`
	Ask                string                     `json:"ask,omitempty"`
	Answer             string                     `json:"answer,omitempty"`
}

// A FaultedCall is one load of a block's per-subject state that failed during a run: the hook
// point that reported it, the member it failed on, the block, the subject whose last message the
// load read, the name of the client whose call made the load, "" where the run cannot tell, and
// the load's error. The leader's check runs under no client's name, and is the second writer's
// where it reads the case's subject after that writer started, since no other writes the subject
// while the fault stands.
type FaultedCall struct {
	Point   string `json:"point"`
	Server  string `json:"server"`
	Block   uint64 `json:"block"`
	Subject string `json:"subject"`
	Client  string `json:"client,omitempty"`
	Error   string `json:"error"`
}

func (f FaultedCall) String() string {
	client := f.Client
	if client == "" {
		client = "an unknown client"
	}
	return fmt.Sprintf("%s on %s (block %d) of %s by %s: %s", f.Point, f.Server, f.Block, f.Subject, client, f.Error)
}

var pseudoRevision = regexp.MustCompile(`[.-][0-9]{14}-([0-9a-f]{12})$`)

func linkedCommit(version string) string {
	if m := pseudoRevision.FindStringSubmatch(version); m != nil {
		return m[1][:7]
	}
	return ""
}

func (c Case) outcome(test string, run Trial, head string, files window.Head) Outcome {
	version := os.Getenv(window.EnvNATSVersion)
	return Outcome{
		Test: test, Row: c.Row, Writer: c.Writer, Record: c.Record, Issue: c.Issue,
		NamedOutcome: c.NamedOutcome, NamedOutcomeSource: c.NamedOutcomeSource,
		Fault: run.Fault, Placement: string(run.Placement), Variant: string(run.Variant),
		Head: head, Subject: c.Subject, Reads: c.Reads,
		NATSServer: natsserver.VERSION, HeadRelease: files.Release,
		NATSVersion: version, NATSCommit: linkedCommit(version),
		Build: os.Getenv(window.EnvBuild), PatchSHA256: os.Getenv(window.EnvPatchSHA256),
		ModuleSum: os.Getenv(window.EnvModuleSum), Reverted: os.Getenv(window.EnvReverted),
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

func guardPrediction(shape Shape) string {
	if shape == BeforeLanding {
		return "predicted from the shape: not closed by the guard: the second writer reads before the first record lands, so its guard finds the subject absent and writes; only its expected-last-subject-sequence check stands between the two writes"
	}
	return "predicted from the shape: closed by the guard: the second writer reads after the first record landed, so its guard lists the subject from the subject index, which neither fault point touches, and writes nothing, whether the record reads or not"
}

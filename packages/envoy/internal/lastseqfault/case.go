package lastseqfault

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
)

type Fault string

const (
	LeaderCopy Fault = "leader-copy"
	EveryCopy  Fault = "every-copy"
	Transient  Fault = "transient"
)

type Placement string

const (
	BeforeReads Placement = "before-reads"
	AfterReads  Placement = "after-reads"
)

type Variant string

const (
	Envoy          Variant = "envoy"
	PlantedSuccess Variant = "planted-success"
	PlantedNoGate  Variant = "planted-no-gate"
	FaultedRead    Variant = "faulted-read"
)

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

const NoReadBeforeLanding = "its reads come before the first record lands, when no block holds the subject, so the faulted read has no load of one to fail"

func (c Case) Trials() []Trial { return trialSets(c.Shape) }

var Faults = []Fault{LeaderCopy, EveryCopy, Transient}

type Case struct {
	Row, Writer, Record, Owner       string
	NamedOutcome, NamedOutcomeSource string
	Account, Stream, Subject         string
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

type Expectation struct {
	Harms  []string
	Ask    string
	Writer string
	Varies []string
	None   string
	NoRead string
}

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

type Reading struct {
	Reader, Holder string
}

type Contender struct {
	Name  string
	Write func(ctx context.Context) error
	Owns  func(data []byte) bool
	Gate  func(ctx context.Context) (bool, string)
}

type Outcome struct {
	Row                string              `json:"row"`
	Writer             string              `json:"writer"`
	Record             string              `json:"record"`
	Owner              string              `json:"owner"`
	NamedOutcome       string              `json:"named_outcome"`
	NamedOutcomeSource string              `json:"named_outcome_source"`
	Fault              Fault               `json:"fault"`
	Placement          string              `json:"placement"`
	Variant            string              `json:"variant"`
	Head               string              `json:"head"`
	NATSServer         string              `json:"nats_server"`
	NATSCommit         string              `json:"nats_commit,omitempty"`
	Answers            map[string]string   `json:"answers"`
	WroteNothing       bool                `json:"wrote_nothing,omitempty"`
	FaultedCalls       []string            `json:"faulted_calls"`
	FaultedTheCheck    bool                `json:"faulted_the_check"`
	FaultedTheRead     bool                `json:"faulted_the_read"`
	Outage             []string            `json:"outage"`
	Stored             map[string][]string `json:"stored"`
	Acting             []string            `json:"acting"`
	Gates              map[string]string   `json:"gates,omitempty"`
	Window             []string            `json:"window,omitempty"`
	ActedAfterReplaced string              `json:"acted_after_replaced,omitempty"`
	Bound              string              `json:"bound,omitempty"`
	Effects            []string            `json:"effects,omitempty"`
	Shape              Shape               `json:"shape"`
	ObservedShape      Shape               `json:"observed_shape"`
	Order              string              `json:"order"`
	GuardPrediction    string              `json:"guard_prediction"`
	TwoHolders         bool                `json:"two_holders"`
	MessageSkipped     bool                `json:"message_skipped"`
	MessageSkippedWhy  string              `json:"message_skipped_why,omitempty"`
	Lost               bool                `json:"lost"`
	LostWhy            string              `json:"lost_why,omitempty"`
	Harm               bool                `json:"harm"`
	Interpreted        string              `json:"interpreted"`
	Expected           string              `json:"expected"`
	Ask                string              `json:"ask,omitempty"`
	Answer             string              `json:"answer,omitempty"`
}

const natsVersionEnv = "ENVOY_FORCED_ORDER_NATS_VERSION"

var pseudoRevision = regexp.MustCompile(`[.-][0-9]{14}-([0-9a-f]{12})$`)

func linkedCommit(version string) string {
	if m := pseudoRevision.FindStringSubmatch(version); m != nil {
		return m[1][:7]
	}
	return ""
}

func runCommit() string {
	return linkedCommit(os.Getenv(natsVersionEnv))
}

func (c Case) outcome(run Trial, head string) Outcome {
	return Outcome{
		Row: c.Row, Writer: c.Writer, Record: c.Record, Owner: c.Owner,
		NamedOutcome: c.NamedOutcome, NamedOutcomeSource: c.NamedOutcomeSource,
		Fault: run.Fault, Placement: string(run.Placement), Variant: string(run.Variant),
		Head: head, NATSServer: natsserver.VERSION, NATSCommit: runCommit(),
		Bound: c.Bound, Shape: c.Shape, GuardPrediction: guardPrediction(c.Shape),
	}
}

type Shape string

const (
	AfterLanding  Shape = "after-landing"
	BeforeLanding Shape = "before-landing"
)

func guardPrediction(shape Shape) string {
	if shape == BeforeLanding {
		return "predicted from the shape, not run: not closed by the guard: the second writer reads before the first record lands, so its guard finds the subject absent and writes; only its expected-last-subject-sequence check stands between the two writes"
	}
	return "predicted from the shape, not run: closed by the guard: the second writer reads after the first record landed, so its guard lists the subject from the subject index, which neither fault point touches, and writes nothing, whether the record reads or not"
}

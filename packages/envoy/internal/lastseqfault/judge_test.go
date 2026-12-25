package lastseqfault

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/natsversion"
)

// The judge passes a declared harm, a varying trial's kinds included, only where the record of its
// answered ask names its kind; in a row a service writes, a patch's only while the hub's rule holds
// that service on a listed patched build and a minimum record's only while the rule's own Minimum
// passes its release, which a row only the listener writes needs only once a minimum is set; and a
// minimum record's only under its release's page. It fails every trial under a rule no release may
// carry, a trial whose outcome differs from its declaration, either way, every declared harm once
// the run's own nats-server is a patched build the rule lists, by version and commit, or is at or
// above the rule's minimum or, with none set, a shipped fix's release, and a faulted read that met
// no read of a case whose second writer reads. Each planted row below breaks one of those, beside a
// control that keeps it; a judge that held a listener row to the rule while no minimum is set fails
// the listener rows, one that took a hold for every service fails the role service's row, one that
// took a hold with no patched build fails that row, one that read the record's release in place of
// the run's nats-server passes the row of a record below the minimum, one that let a varying trial
// vary there passes the varying row, and one that read the run's version alone fails the row at
// stock 2.15.4's commit while a cut of 2.15.4 is listed.
func TestLastSeqFaultTheJudge(t *testing.T) {
	envoy := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	control := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	faultedRead := Trial{Fault: Transient, Variant: FaultedRead}
	readMet := Outcome{FaultedCalls: []string{"lastseq.read on n1 (block 1): lastseqfault: the block could not be loaded this once"}, FaultedTheRead: true}
	lost := Outcome{Lost: true, Harm: true}
	landedNoHarm := Outcome{FaultedCalls: []string{"lastseq.check on n1"}}
	all := []string{"two_holders", "skipped", "lost"}
	const answered, twoKinds, open, patched, patchedBelow = "dispatch://EXAMPLE-1/ask/a", "dispatch://EXAMPLE-1/ask/b", "dispatch://EXAMPLE-1/ask/c", "dispatch://EXAMPLE-1/ask/d", "dispatch://EXAMPLE-1/ask/e"
	const misKeyed, labelled = "https://example.invalid/the-fix", "dispatch://EXAMPLE-1/ask/f"
	minimum, below := asks.ReleasePage("2.15.5"), asks.ReleasePage("2.15.4")
	release := natsversion.HubBuild{Version: "2.15.5", GitCommit: "abc1234"}
	patchedBuild := natsversion.HubBuild{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}
	records := map[string]asks.Ask{
		answered:     {Answer: asks.AnswerDecline, Kinds: all},
		twoKinds:     {Answer: asks.AnswerPatch, Kinds: []string{"two_holders", "skipped"}},
		open:         {Kinds: all},
		patched:      {Answer: asks.AnswerPatch, Kinds: all},
		patchedBelow: {Answer: asks.AnswerPatch, Kinds: all, Build: patchedBuild},
		minimum:      {Answer: asks.AnswerMinimum, Kinds: all, Build: release},
		below:        {Answer: asks.AnswerMinimum, Kinds: all, Build: natsversion.HubBuild{Version: "2.15.4", GitCommit: "def5678"}},
		misKeyed:     {Answer: asks.AnswerMinimum, Kinds: all, Build: release},
		labelled:     {Answer: "Patch", Kinds: all},
	}
	pair := []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}
	listed := []natsversion.HubBuild{patchedBuild}
	set, unset := natsversion.HubRule{Minimum: "2.15.5"}, natsversion.HubRule{}
	held := natsversion.HubRule{Hold: pair, Patched: listed}
	heldWithMinimum := natsversion.HubRule{Minimum: "2.15.5", Hold: pair, Patched: listed}
	roleServiceHeld := natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceRoleService}, Patched: listed}
	catchUpAlone := natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceCatchUp}, Patched: listed}
	fanOutAlone := natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceFanOut}, Patched: listed}
	noPatched := natsversion.HubRule{Hold: pair}
	patchedOnly := natsversion.HubRule{Patched: []natsversion.HubBuild{release}}
	refused := natsversion.HubRule{Minimum: "2.15.5", Refused: []string{"2.15.5"}}
	cutListed := natsversion.HubRule{Minimum: "2.15.5", Hold: pair, Patched: []natsversion.HubBuild{{Version: "2.15.4", GitCommit: "c0ffee1"}}}
	fanOut, catchUp, roleService, listener := asks.WriterFanOut, asks.WriterCatchUp, asks.WriterRoleService, asks.WriterListener
	for _, c := range []struct {
		name  string
		run   Trial
		want  Expectation
		out   Outcome
		rule  *natsversion.HubRule
		fails string
	}{
		{name: "a harm against an answered patch passes in a row fan-out writes while the rule holds fan-out on a listed patched build", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: fanOut}, out: lost, rule: &held},
		{name: "a harm against an answered patch fails in a row the role service writes, which the hold does not name", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: roleService}, out: lost, rule: &held,
			fails: "does not hold role-service on a listed patched build"},
		{name: "a harm against an answered patch fails in a row fan-out writes while the rule sets a minimum and holds nothing", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: fanOut}, out: lost, rule: &set,
			fails: "does not hold fan-out on a listed patched build"},
		{name: "in a row a service writes, a harm against an answered patch fails while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: fanOut}, out: lost, rule: &unset,
			fails: "does not hold fan-out on a listed patched build"},
		{name: "a record that copies Dispatch's label \"Patch\" is a patch: in a row a service writes it fails while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: labelled, Writer: fanOut}, out: lost, rule: &unset,
			fails: "does not hold fan-out on a listed patched build"},
		{name: "in a row only the listener writes, a harm against an answered patch passes while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: listener}, out: lost, rule: &unset},
		{name: "a harm against a declined patch passes while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered, Writer: fanOut}, out: lost, rule: &unset},
		{name: "a rule whose hold names catch-up without fan-out fails a declaration against a patch in a row catch-up writes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: catchUp}, out: lost, rule: &catchUpAlone,
			fails: "names one of catch-up and fan-out without the other"},
		{name: "a declaration against a patch in a row catch-up writes fails under a hold that names fan-out alone", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: catchUp}, out: lost, rule: &fanOutAlone,
			fails: "does not hold catch-up on a listed patched build"},
		{name: "a rule whose hold rests on no patched build fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: fanOut}, out: lost, rule: &noPatched,
			fails: "rests on no patched build"},
		{name: "a harm of a kind its answered ask's record names passes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered}, out: lost},
		{name: "a harm of the third kind against a record naming two fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: twoKinds}, out: lost,
			fails: "names the kinds [two_holders skipped], not that one"},
		{name: "a harm against an ask with no record fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: asks.AwaitingAnswer}, out: lost,
			fails: "which no record of an answered ask holds"},
		{name: "a harm against a record with no answer fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: open}, out: lost,
			fails: "whose record holds no answer"},
		{name: "a harm against a minimum record passes while the rule's minimum passes its release", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum, Writer: fanOut}, out: lost},
		{name: "in a row a service writes, a harm against a minimum record fails while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum, Writer: fanOut}, out: lost, rule: &unset,
			fails: "does not pass"},
		{name: "in a row only the listener writes, a harm against a minimum record passes while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum, Writer: listener}, out: lost, rule: &unset},
		{name: "with a minimum set, in a row only the listener writes, a harm against a minimum record below it fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: below, Writer: listener}, out: lost,
			fails: `whose release "2.15.4" the hub's rule's minimum "2.15.5" does not pass`},
		{name: "with a minimum set, in a row only the listener writes, a harm against a refused minimum record fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum, Writer: listener}, out: lost, rule: &refused,
			fails: `whose release "2.15.5" the hub's rule's minimum "2.15.5" does not pass`},
		{name: "with a minimum set, in a row only the listener writes, a harm against a minimum record it passes passes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum, Writer: listener}, out: lost},
		{name: "a harm against a minimum record fails while the rule lists a patched build alone", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum, Writer: fanOut}, out: lost, rule: &patchedOnly,
			fails: "does not pass"},
		{name: "a harm against a minimum record whose release is below the rule's minimum fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: below, Writer: fanOut}, out: lost,
			fails: "does not pass"},
		{name: "a harm against a minimum record whose release the rule refuses fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum, Writer: fanOut}, out: lost, rule: &refused,
			fails: "does not pass"},
		{name: "a harm against a minimum record under another link than its release's page fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: misKeyed}, out: lost,
			fails: "is not its release's page"},
		{name: "harm Envoy's code shows and the case does not declare fails", run: envoy, out: lost,
			fails: "shows harm: lost, and the case expects no harm"},
		{name: "a declared harm Envoy's code no longer shows fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered}, out: Outcome{},
			fails: "shows no harm, and the case expects harm: lost"},
		{name: "a varying trial whose fault landed passes with no harm", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: landedNoHarm},
		{name: "a varying trial whose fault landed passes with harm of a kind it names", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{Lost: true, Harm: true, FaultedCalls: []string{"lastseq.check on n1"}}},
		{name: "a varying trial fails with harm of a kind it does not name", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{MessageSkipped: true, Harm: true, FaultedCalls: []string{"lastseq.check on n1"}},
			fails: "declares it varies between no harm and harm: lost"},
		{name: "a varying trial fails where its fault did not land", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{},
			fails: "the fault did not land"},
		{name: "a varying trial whose second writer wrote nothing fails, since no fault met a write", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{WroteNothing: true, FaultedCalls: []string{"lastseq.read on n1"}},
			fails: "the fault did not land"},
		{name: "a varying trial's kinds still need its record", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: twoKinds, Writer: fanOut}, out: landedNoHarm, rule: &held,
			fails: "names the kinds [two_holders skipped], not that one"},
		{name: "a varying trial in a row a service writes fails where its kinds rest on an unanswered ask", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: asks.AwaitingAnswer, Writer: fanOut}, out: landedNoHarm, rule: &held,
			fails: "which no record of an answered ask holds"},
		{name: "a varying trial in a row fan-out writes fails against a patch while the hold does not name fan-out", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: patched, Writer: fanOut}, out: landedNoHarm, rule: &roleServiceHeld,
			fails: "does not hold fan-out on a listed patched build"},
		{name: "at the minimum by the run's nats-server, a harm against a patch whose build is below it fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patchedBelow, Writer: fanOut}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.5"}, rule: &heldWithMinimum,
			fails: "is at or above the hub rule's minimum 2.15.5"},
		{name: "below the minimum by the run's nats-server, the same harm passes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patchedBelow, Writer: fanOut}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.4"}, rule: &heldWithMinimum},
		{name: "at the minimum by the run's nats-server, a harm in a listener row against a declined patch fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.5"},
			fails: "is at or above the hub rule's minimum 2.15.5"},
		{name: "at the minimum's version, a harm declared against the minimum's own record fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum, Writer: fanOut}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.5"},
			fails: "is at or above the hub rule's minimum 2.15.5"},
		{name: "at the minimum by the run's nats-server, a varying trial showing a kind it names fails", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, FaultedCalls: []string{"lastseq.check on n1"}, NATSServer: "2.15.5"},
			fails: "is at or above the hub rule's minimum 2.15.5"},
		{name: "with no minimum set, at a shipped fix's release by the run's nats-server, a declared harm fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.5"}, rule: &unset,
			fails: "is at or above the shipped fix's release"},
		{name: "with no minimum set, below every shipped fix's release by the run's nats-server, the same harm passes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.3"}, rule: &unset},
		{name: "at a listed cut by the run's linked nats-server and commit, a declared harm fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.4", NATSCommit: "c0ffee1"}, rule: &cutListed,
			fails: "is the hub rule's listed patched build 2.15.4 at c0ffee1"},
		{name: "at a listed cut, a varying trial showing a kind it names fails", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, FaultedCalls: []string{"lastseq.check on n1"}, NATSServer: "2.15.4", NATSCommit: "c0ffee1"}, rule: &cutListed,
			fails: "is the hub rule's listed patched build 2.15.4 at c0ffee1"},
		{name: "at a listed cut, harm that no declaration names fails", run: envoy,
			out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.4", NATSCommit: "c0ffee1"}, rule: &cutListed,
			fails: "Envoy's code shows"},
		{name: "at stock 2.15.4's commit, while a cut of 2.15.4 is listed, a declared harm passes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.4", NATSCommit: "0045630"}, rule: &cutListed},
		{name: "with no commit readable, while a cut of 2.15.4 is listed, a declared harm passes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.4"}, rule: &cutListed},
		{name: "at release 2.15.3, while a cut of 2.15.4 is listed, a declared harm passes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, NATSServer: "2.15.3"}, rule: &cutListed},
		{name: "a trial whose hook events show the after-landing order in a before-landing case fails", run: envoy,
			out:   Outcome{Shape: BeforeLanding, ObservedShape: AfterLanding, Order: "the second writer's first read or publish came after the first record's acknowledgement"},
			fails: `the case's shape is "before-landing", and the trial ran "after-landing"`},
		{name: "a trial whose hook events show its case's shape passes", run: envoy,
			out: Outcome{Shape: BeforeLanding, ObservedShape: BeforeLanding}},
		{name: "a faulted read that met the second writer's read passes", run: faultedRead, out: readMet},
		{name: "a faulted read that met no read fails", run: faultedRead, out: Outcome{},
			fails: "the faulted read met no read of the second writer's"},
		{name: "a faulted read in a case whose second writer makes no read passes where none met it", run: faultedRead,
			want: Expectation{NoRead: "its write is its first request"}, out: Outcome{}},
		{name: "a faulted read in a case whose second writer makes no read fails where one met it", run: faultedRead,
			want: Expectation{NoRead: "its write is its first request"}, out: readMet,
			fails: "says its second writer makes no read"},
		{name: "a control that shows harm passes", run: control, out: lost},
		{name: "a control that shows no harm fails", run: control, out: Outcome{},
			fails: "so the case cannot fail"},
		{name: "a control declared to show no harm passes where it shows none", run: control,
			want: Expectation{None: "nothing to act on"}, out: Outcome{}},
		{name: "a control declared to show no harm fails where it shows harm", run: control,
			want: Expectation{None: "nothing to act on"}, out: lost,
			fails: "expects no harm from the control"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rule := set
			if c.rule != nil {
				rule = *c.rule
			}
			found := joined(problems(c.run, c.want, c.out, records, rule))
			switch {
			case c.fails == "" && found != "":
				t.Errorf("the judge fails it: %s", found)
			case c.fails != "" && !strings.Contains(found, c.fails):
				t.Errorf("the judge does not fail it for %q; it found: %q", c.fails, found)
			}
		})
	}
}

// A case's expectations take each harm of Envoy's code that the declared list names for its row, by
// label and writer both, its owner and its shape, beside its own controls' expectations, and give
// the faulted read the reason of a case whose second writer makes no read, so the judge passes
// that trial where no read met it, and give the transient trial of Envoy's code a case's
// CheckTakes, so the judge fails that trial where the second writer wrote nothing, and passes it
// for a case without it. They refuse a case that names no shape, no outcome of its
// owner's or no source for it, or no writer of the hub, a case whose own Expect names Envoy's code
// or no trial of the case, a declared trial the case does not run, a trial declared twice, a
// declared writer that is none of the four, a harm that is none of the three, and a varying
// declaration with harms of its own or no file of recorded runs.
func TestLastSeqFaultTheExpectationsOfACase(t *testing.T) {
	const ask = "dispatch://EXAMPLE-1/ask/a"
	const named, source = "a value lost", "dispatch://EXAMPLE-1/spec#b-a9"
	declare := func(row, shape string, fault Fault, placement Placement) asks.Declaration {
		return asks.Declaration{Row: row, Owner: "EXAMPLE-1", Writer: asks.WriterCatchUp, Shape: shape, Fault: string(fault), Placement: string(placement), Harms: []string{"lost"}, Ask: ask}
	}
	control := Trial{Fault: Transient, Variant: PlantedNoGate}
	c := Case{Row: "A9", Writer: asks.WriterCatchUp, Owner: "EXAMPLE-1", NamedOutcome: named, NamedOutcomeSource: source, Shape: AfterLanding, Expect: map[Trial]Expectation{control: {None: "nothing to act on"}}}
	lasting := declare("A9", "after-landing", LeaderCopy, BeforeReads)

	got, err := c.expectations([]asks.Declaration{
		lasting,
		declare("A9", "before-landing", Transient, ""),
		declare("A8", "after-landing", EveryCopy, BeforeReads),
	})
	want := map[Trial]Expectation{
		control: {None: "nothing to act on"},
		{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}: {Harms: []string{"lost"}, Ask: ask, Writer: asks.WriterCatchUp},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("expectations = %+v, %v; want %+v", got, err, want)
	}

	faultedRead := Trial{Fault: Transient, Variant: FaultedRead}
	noRead := c
	noRead.NoRead = "its write is its first request"
	for _, r := range []struct {
		name  string
		c     Case
		fails string
	}{
		{"a case whose second writer makes no read passes a faulted read that met none", noRead, ""},
		{"a case whose second writer reads fails a faulted read that met none", c, "the faulted read met no read of the second writer's"},
	} {
		got, err := r.c.expectations(nil)
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		found := joined(problems(faultedRead, got[faultedRead], Outcome{}, nil, natsversion.HubRule{}))
		if (r.fails == "") != (found == "") || !strings.Contains(found, r.fails) {
			t.Errorf("%s: the judge found %q, want %q", r.name, found, r.fails)
		}
	}

	transientEnvoy := Trial{Fault: Transient, Variant: Envoy}
	checkTakes := c
	checkTakes.CheckTakes = true
	for _, r := range []struct {
		name  string
		c     Case
		fails string
	}{
		{"a case whose check must take the transient fault fails a second writer that wrote nothing", checkTakes, "it answered before its write"},
		{"a case whose second writer may write nothing passes one that wrote nothing", c, ""},
	} {
		got, err := r.c.expectations(nil)
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		found := joined(problems(transientEnvoy, got[transientEnvoy], Outcome{WroteNothing: true}, nil, natsversion.HubRule{}))
		if (r.fails == "") != (found == "") || !strings.Contains(found, r.fails) {
			t.Errorf("%s: the judge found %q, want %q", r.name, found, r.fails)
		}
	}

	// Row A4 of the role service, declared against a patch, reaches the role service's case and
	// fails there under a rule that holds no service, and never reaches the listener's A4. A judge
	// keyed on the label alone would give the listener's case that declaration as a listener row,
	// which needs no rule, and pass it.
	trial := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	roleServiceA4 := asks.Declaration{Row: "A4", Owner: "EXAMPLE-1", Writer: asks.WriterRoleService, Shape: "after-landing", Fault: string(LeaderCopy), Placement: string(BeforeReads), Harms: []string{"lost"}, Ask: ask}
	records := map[string]asks.Ask{ask: {Answer: asks.AnswerPatch, Kinds: []string{"lost"}}}
	listenerCase := Case{Row: "A4", Writer: asks.WriterListener, Owner: "EXAMPLE-1", NamedOutcome: named, NamedOutcomeSource: source, Shape: AfterLanding}
	if got, err := listenerCase.expectations([]asks.Declaration{roleServiceA4}); err != nil {
		t.Errorf("the listener's A4: %v", err)
	} else if wantListener, ok := got[trial]; ok {
		t.Errorf("the listener's A4 took the role service's A4 declaration: %+v", wantListener)
	}
	roleServiceCase := Case{Row: "A4", Writer: asks.WriterRoleService, Owner: "EXAMPLE-1", NamedOutcome: named, NamedOutcomeSource: source, Shape: AfterLanding}
	if got, err := roleServiceCase.expectations([]asks.Declaration{roleServiceA4}); err != nil {
		t.Errorf("the role service's A4: %v", err)
	} else if found := joined(problems(trial, got[trial], Outcome{Lost: true, Harm: true}, records, natsversion.HubRule{})); !strings.Contains(found, "does not hold role-service on a listed patched build") {
		t.Errorf("the role service's A4 against a patch under no hold: the judge found %q", found)
	}

	ownEnvoy := Case{Row: "A9", Writer: asks.WriterCatchUp, Owner: "EXAMPLE-1", NamedOutcome: named, NamedOutcomeSource: source, Shape: AfterLanding, Expect: map[Trial]Expectation{
		{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}: {Harms: []string{"lost"}, Ask: ask},
	}}
	noWriter := Case{Row: "A9", Owner: "EXAMPLE-1", NamedOutcome: named, NamedOutcomeSource: source, Shape: AfterLanding}
	with := func(change func(*Case)) Case {
		changed := c
		change(&changed)
		return changed
	}
	for _, r := range []struct {
		name     string
		c        Case
		declared []asks.Declaration
		err      string
	}{
		{"a case that names no shape", with(func(c *Case) { c.Shape = "" }), nil, "names no shape"},
		{"a case that names no outcome of its owner's", with(func(c *Case) { c.NamedOutcome = "" }), nil, "names no outcome of its owner's"},
		{"a case that names no source for its owner's outcome", with(func(c *Case) { c.NamedOutcomeSource = "" }), nil, "no source for it"},
		{"a case that names no writer of the hub", noWriter, nil, "names the writer \"\""},
		{"a control's expectation of no trial of the case", with(func(c *Case) {
			c.Expect = map[Trial]Expectation{{Fault: Transient, Placement: AfterReads, Variant: PlantedNoGate}: {None: "nothing to act on"}}
		}), nil, "which is no trial of its case"},
		{"a control's expectation of a harm that is none of the three", with(func(c *Case) {
			c.Expect = map[Trial]Expectation{control: {Harms: []string{"late"}}}
		}), nil, "names a harm that is not two_holders, skipped, lost"},
		{"Envoy's code in the case's own Expect", ownEnvoy, nil, "harm of Envoy's code is declared in asks.Declared"},
		{"a declared trial the case does not run", c, []asks.Declaration{declare("A9", "after-landing", Transient, BeforeReads)}, "which is no trial of it"},
		{"a trial declared twice", c, []asks.Declaration{lasting, lasting}, "twice"},
		{"a writer that is none of the four", c, []asks.Declaration{{Row: "A9", Owner: "EXAMPLE-1", Writer: "dispatch", Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"lost"}, Ask: ask}}, "with the writer \"dispatch\""},
		{"a varying declaration with no file of recorded runs", c, []asks.Declaration{{Row: "A9", Owner: "EXAMPLE-1", Writer: asks.WriterCatchUp, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Varies: []string{"lost"}, Ask: ask}}, "no file of recorded runs"},
		{"a varying declaration with harms of its own", c, []asks.Declaration{{Row: "A9", Owner: "EXAMPLE-1", Writer: asks.WriterCatchUp, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"lost"}, Varies: []string{"lost"}, SeenIn: "a9.jsonl", Ask: ask}}, "as varying with harms of its own"},
	} {
		t.Run(r.name, func(t *testing.T) {
			if _, err := r.c.expectations(r.declared); err == nil || !strings.Contains(err.Error(), r.err) {
				t.Errorf("expectations answered %v, want an error naming %q", err, r.err)
			}
		})
	}
}

// A run's record names the nats-server it linked by its version and the commit read from the
// version forced-order.sh hands the run, so a run linked at a listed cut is judged as one: a harm
// it declares fails there, and passes in the same run at the stock release.
func TestLastSeqFaultRecordsTheLinkedBuild(t *testing.T) {
	const ask = "dispatch://EXAMPLE-1/ask/a"
	trial := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	c := Case{Row: "A9", Writer: asks.WriterListener, Owner: "EXAMPLE-1", Shape: AfterLanding}
	want := Expectation{Harms: []string{"lost"}, Ask: ask, Writer: asks.WriterListener}
	records := map[string]asks.Ask{ask: {Answer: asks.AnswerDecline, Kinds: []string{"lost"}}}
	rule := natsversion.HubRule{Patched: []natsversion.HubBuild{{Version: natsserver.VERSION, GitCommit: "0123456"}}}
	for _, r := range []struct {
		name, version, fails string
	}{
		{"at the listed cut's commit, a declared harm fails", "v2.15.4-0.20261220120000-0123456789ab", "a build with the fix"},
		{"at the stock release, the same harm passes", "v2.15.4", ""},
	} {
		t.Run(r.name, func(t *testing.T) {
			t.Setenv(natsVersionEnv, r.version)
			out := c.outcome(trial, "head")
			out.ObservedShape, out.Lost, out.Harm = AfterLanding, true, true
			found := joined(problems(trial, want, out, records, rule))
			if (r.fails == "") != (found == "") || !strings.Contains(found, r.fails) {
				t.Errorf("with %s=%q the judge found %q, want %q", natsVersionEnv, r.version, found, r.fails)
			}
		})
	}
}

// The commit a run's nats-server is linked at is read from the version forced-order.sh hands the
// run (natsVersionEnv): a pseudo-version gives its commit, in the 7 hex digits a server's INFO
// gives, and a release tag or no version gives none, so that build is listed nowhere.
func TestLastSeqFaultReadsTheLinkedCommit(t *testing.T) {
	for _, c := range []struct {
		name, version, want string
	}{
		{"a fork's commit after a release", "v2.15.5-0.20261220120000-c0ffee1a2b3c", "c0ffee1"},
		{"a fork's commit after a prerelease", "v2.15.4-envoy.0.20261220120000-0123456789ab", "0123456"},
		{"a release", "v2.15.4", ""},
		{"a tagged prerelease", "v2.15.4-envoy.1", ""},
		{"no version", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(natsVersionEnv, c.version)
			if got := runCommit(); got != c.want {
				t.Errorf("with %s=%q the run's commit is %q, want %q", natsVersionEnv, c.version, got, c.want)
			}
		})
	}
}

// joined is the words of found, one finding a line.
func joined(found []finding) string {
	texts := make([]string, len(found))
	for i, f := range found {
		texts[i] = f.text
	}
	return strings.Join(texts, "\n")
}

// Each rule of the judge and of a case's expectations holds a row: an input that breaks that rule
// and no other, beside inputs that change it so that it breaks no rule. A rule whose condition can
// no longer hold fails its row's breaking input, and one that holds where it should not fails a
// keeping input. A rule with no row, or with no name, fails as well, so no rule is added without
// its row.
func TestLastSeqFaultEveryRuleHasARow(t *testing.T) {
	rows := ruleRows()
	for id := range ruleCount {
		t.Run(fmt.Sprintf("%02d-%s", int(id), id), func(t *testing.T) {
			if id.String() == "" {
				t.Errorf("rule %d has no name", id)
			}
			row, ok := rows[id]
			if !ok {
				t.Fatalf("rule %d (%s) has no row", id, id)
			}
			if got := row.breaks(t); !slices.Equal(got, []rule{id}) {
				t.Errorf("its row's input breaks %v, want %v alone", got, id)
			}
			if len(row.keeps) == 0 {
				t.Errorf("its row has no input that keeps it")
			}
			for i, keep := range row.keeps {
				if got := keep(t); len(got) > 0 {
					t.Errorf("its row's keeping input %d breaks %v, want none", i, got)
				}
			}
		})
	}
}

// A ruleInput is one input of a rule's row, and answers the rules it breaks.
type ruleInput func(t *testing.T) []rule

// A ruleRow holds one rule: breaks is an input that breaks that rule and no other, and keeps are
// inputs beside it that break no rule.
type ruleRow struct {
	breaks ruleInput
	keeps  []ruleInput
}

// judged is the rules the judge finds out breaks under run, against want, records and the hub's
// rule hub.
func judged(run Trial, want Expectation, out Outcome, records map[string]asks.Ask, hub natsversion.HubRule) ruleInput {
	return func(*testing.T) []rule {
		var broken []rule
		for _, f := range problems(run, want, out, records, hub) {
			broken = append(broken, f.rule)
		}
		return broken
	}
}

// refused is the rule c's expectations refuse c by against declared, none where they take it.
func refused(c Case, declared ...asks.Declaration) ruleInput {
	return func(t *testing.T) []rule {
		_, err := c.expectations(declared)
		if err == nil {
			return nil
		}
		var f *finding
		if !errors.As(err, &f) {
			t.Fatalf("the expectations refuse the case with %v, which names no rule", err)
		}
		return []rule{f.rule}
	}
}

// ruleRows are the rows of the rules, keyed by rule, so that no rule has two.
func ruleRows() map[rule]ruleRow {
	const declined, twoKinds, open, patched, misKeyed = "dispatch://EXAMPLE-1/ask/declined", "dispatch://EXAMPLE-1/ask/two-kinds", "dispatch://EXAMPLE-1/ask/open", "dispatch://EXAMPLE-1/ask/patched", "https://example.invalid/the-fix"
	const noRead, none = "its write is its first request", "nothing to act on"
	release := natsversion.HubBuild{Version: "2.15.5", GitCommit: "abc1234"}
	minimum := asks.ReleasePage(release.Version)
	all := []string{"two_holders", "skipped", "lost"}
	records := map[string]asks.Ask{
		declined: {Answer: asks.AnswerDecline, Kinds: all},
		twoKinds: {Answer: asks.AnswerDecline, Kinds: []string{"two_holders", "skipped"}},
		open:     {Kinds: all},
		patched:  {Answer: asks.AnswerPatch, Kinds: all},
		minimum:  {Answer: asks.AnswerMinimum, Kinds: all, Build: release},
		misKeyed: {Answer: asks.AnswerMinimum, Kinds: all, Build: release},
	}
	pair := []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}
	unset, set := natsversion.HubRule{}, natsversion.HubRule{Minimum: release.Version}
	held := natsversion.HubRule{Hold: pair, Patched: []natsversion.HubBuild{{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}}}
	unpatched := natsversion.HubRule{Hold: pair}
	listener, fanOut := asks.WriterListener, asks.WriterFanOut

	lasting := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	transient := Trial{Fault: Transient, Variant: Envoy}
	faultedRead := Trial{Fault: Transient, Variant: FaultedRead}
	control := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	planted := Trial{Fault: Transient, Variant: PlantedNoGate}
	showsLost := Outcome{Lost: true, Harm: true}
	showsSkipped := Outcome{MessageSkipped: true, Harm: true}
	showsTwoHolders := Outcome{TwoHolders: true, Harm: true}
	calls := []string{"lastseq.check on n1 (block 1): lastseqfault: the block could not be loaded this once"}
	declared := func(ask, writer string) Expectation {
		return Expectation{Harms: []string{"lost"}, Ask: ask, Writer: writer}
	}
	varies := Expectation{Varies: []string{"lost"}, Ask: declined, Writer: listener}
	judging := func(run Trial, want Expectation, out Outcome, hub natsversion.HubRule) ruleInput {
		return judged(run, want, out, records, hub)
	}

	base := Case{Row: "A9", Writer: asks.WriterCatchUp, Owner: "EXAMPLE-1", NamedOutcome: "a value lost", NamedOutcomeSource: "dispatch://EXAMPLE-1/spec#b-a9", Shape: AfterLanding}
	with := func(change func(*Case)) Case {
		c := base
		change(&c)
		return c
	}
	expecting := func(trial Trial, want Expectation) Case {
		return with(func(c *Case) { c.Expect = map[Trial]Expectation{trial: want} })
	}
	declaration := func(change func(*asks.Declaration)) asks.Declaration {
		d := asks.Declaration{Row: "A9", Owner: "EXAMPLE-1", Writer: asks.WriterCatchUp, Shape: string(AfterLanding), Fault: string(LeaderCopy), Placement: string(BeforeReads), Harms: []string{"lost"}, Ask: declined}
		change(&d)
		return d
	}
	plain := declaration(func(*asks.Declaration) {})

	return map[rule]ruleRow{
		ruleShape: {
			breaks: judging(lasting, Expectation{}, Outcome{Shape: BeforeLanding, ObservedShape: AfterLanding}, unset),
			keeps:  []ruleInput{judging(lasting, Expectation{}, Outcome{Shape: BeforeLanding, ObservedShape: BeforeLanding}, unset)},
		},
		ruleHubRuleInvalid: {
			breaks: judging(lasting, Expectation{}, Outcome{}, unpatched),
			keeps:  []ruleInput{judging(lasting, Expectation{}, Outcome{}, held)},
		},
		ruleVariesNotLanded: {
			breaks: judging(lasting, varies, Outcome{}, unset),
			keeps: []ruleInput{
				judging(lasting, varies, Outcome{FaultedCalls: calls}, unset),
				judging(transient, varies, Outcome{FaultedTheCheck: true}, unset),
			},
		},
		ruleVariesOtherKind: {
			breaks: judging(lasting, varies, Outcome{MessageSkipped: true, Harm: true, FaultedCalls: calls}, unset),
			keeps:  []ruleInput{judging(lasting, varies, Outcome{Lost: true, Harm: true, FaultedCalls: calls}, unset)},
		},
		ruleEnvoyHarm: {
			breaks: judging(lasting, Expectation{}, showsLost, unset),
			keeps: []ruleInput{
				judging(lasting, declared(declined, listener), showsLost, unset),
				judging(lasting, Expectation{}, Outcome{}, unset),
			},
		},
		ruleFixedBuild: {
			breaks: judging(lasting, declared(declined, listener), Outcome{Lost: true, Harm: true, NATSServer: "2.15.5"}, set),
			keeps:  []ruleInput{judging(lasting, declared(declined, listener), Outcome{Lost: true, Harm: true, NATSServer: "2.15.4"}, set)},
		},
		ruleAskUnrecorded: {
			breaks: judging(lasting, declared(asks.AwaitingAnswer, listener), showsLost, unset),
			keeps:  []ruleInput{judging(lasting, declared(declined, listener), showsLost, unset)},
		},
		ruleMinimumPage: {
			breaks: judging(lasting, declared(misKeyed, listener), showsLost, set),
			keeps:  []ruleInput{judging(lasting, declared(minimum, listener), showsLost, set)},
		},
		rulePatchNotHeld: {
			breaks: judging(lasting, declared(patched, fanOut), showsLost, unset),
			keeps: []ruleInput{
				judging(lasting, declared(patched, fanOut), showsLost, held),
				judging(lasting, declared(patched, listener), showsLost, unset),
			},
		},
		ruleMinimumNotPassed: {
			breaks: judging(lasting, declared(minimum, fanOut), showsLost, unset),
			keeps: []ruleInput{
				judging(lasting, declared(minimum, fanOut), showsLost, set),
				judging(lasting, declared(minimum, listener), showsLost, unset),
			},
		},
		ruleAskUnanswered: {
			breaks: judging(lasting, declared(open, listener), showsLost, unset),
			keeps:  []ruleInput{judging(lasting, declared(declined, listener), showsLost, unset)},
		},
		ruleKindUnrecorded: {
			breaks: judging(lasting, declared(twoKinds, listener), showsLost, unset),
			keeps:  []ruleInput{judging(lasting, Expectation{Harms: []string{"skipped"}, Ask: twoKinds, Writer: listener}, showsSkipped, unset)},
		},
		ruleCheckNotTaken: {
			breaks: judging(transient, Expectation{}, Outcome{}, unset),
			keeps: []ruleInput{
				judging(transient, Expectation{}, Outcome{FaultedTheCheck: true}, unset),
				judging(transient, Expectation{}, Outcome{WroteNothing: true}, unset),
				judging(lasting, Expectation{}, Outcome{}, unset),
			},
		},
		ruleCheckWroteNothing: {
			breaks: judging(transient, Expectation{CheckTakes: true}, Outcome{WroteNothing: true}, unset),
			keeps: []ruleInput{
				judging(transient, Expectation{CheckTakes: true}, Outcome{FaultedTheCheck: true}, unset),
				judging(transient, Expectation{}, Outcome{WroteNothing: true}, unset),
				judging(lasting, Expectation{CheckTakes: true}, Outcome{WroteNothing: true}, unset),
			},
		},
		ruleReadNotMet: {
			breaks: judging(faultedRead, Expectation{}, Outcome{}, unset),
			keeps: []ruleInput{
				judging(faultedRead, Expectation{}, Outcome{FaultedTheRead: true}, unset),
				judging(faultedRead, Expectation{NoRead: noRead}, Outcome{}, unset),
			},
		},
		ruleReadMetNoRead: {
			breaks: judging(faultedRead, Expectation{NoRead: noRead}, Outcome{FaultedTheRead: true}, unset),
			keeps:  []ruleInput{judging(faultedRead, Expectation{NoRead: noRead}, Outcome{}, unset)},
		},
		ruleReadCheckTook: {
			breaks: judging(faultedRead, Expectation{}, Outcome{FaultedTheRead: true, FaultedTheCheck: true}, unset),
			keeps:  []ruleInput{judging(faultedRead, Expectation{}, Outcome{FaultedTheRead: true}, unset)},
		},
		ruleReadHarm: {
			breaks: judging(faultedRead, Expectation{}, Outcome{FaultedTheRead: true, Lost: true, Harm: true}, unset),
			keeps:  []ruleInput{judging(faultedRead, Expectation{}, Outcome{FaultedTheRead: true}, unset)},
		},
		ruleControlNoneHarmed: {
			breaks: judging(control, Expectation{None: none}, showsLost, unset),
			keeps:  []ruleInput{judging(control, Expectation{None: none}, Outcome{}, unset)},
		},
		ruleControlNoHarm: {
			breaks: judging(control, Expectation{}, Outcome{}, unset),
			keeps:  []ruleInput{judging(control, Expectation{}, showsLost, unset)},
		},
		ruleControlHarm: {
			breaks: judging(control, Expectation{Harms: []string{"lost"}}, showsTwoHolders, unset),
			keeps: []ruleInput{
				judging(control, Expectation{Harms: []string{"lost"}}, showsLost, unset),
				judging(control, Expectation{}, showsTwoHolders, unset),
			},
		},
		ruleNoShape: {
			breaks: refused(with(func(c *Case) { c.Shape = "" })),
			keeps:  []ruleInput{refused(base), refused(with(func(c *Case) { c.Shape = BeforeLanding }))},
		},
		ruleNoNamedOutcome: {
			breaks: refused(with(func(c *Case) { c.NamedOutcome = "" })),
			keeps:  []ruleInput{refused(base)},
		},
		ruleCaseWriter: {
			breaks: refused(with(func(c *Case) { c.Writer = "" })),
			keeps:  []ruleInput{refused(base), refused(with(func(c *Case) { c.Writer = listener }))},
		},
		ruleOwnEnvoy: {
			breaks: refused(expecting(lasting, declared(declined, ""))),
			keeps:  []ruleInput{refused(expecting(planted, Expectation{None: none}))},
		},
		ruleOwnFaultedRead: {
			breaks: refused(expecting(faultedRead, Expectation{Harms: []string{"lost"}})),
			keeps:  []ruleInput{refused(expecting(planted, Expectation{None: none}))},
		},
		ruleDeclaredWriter: {
			breaks: refused(base, declaration(func(d *asks.Declaration) { d.Writer = "dispatch" })),
			keeps: []ruleInput{
				refused(base, plain),
				refused(base, declaration(func(d *asks.Declaration) { d.Writer = fanOut })),
			},
		},
		ruleDeclaredNoTrial: {
			breaks: refused(base, declaration(func(d *asks.Declaration) { d.Fault = string(Transient) })),
			keeps:  []ruleInput{refused(base, declaration(func(d *asks.Declaration) { d.Fault, d.Placement = string(Transient), "" }))},
		},
		ruleDeclaredVaries: {
			breaks: refused(base, declaration(func(d *asks.Declaration) { d.Harms, d.Varies = nil, []string{"lost"} })),
			keeps:  []ruleInput{refused(base, declaration(func(d *asks.Declaration) { d.Harms, d.Varies, d.SeenIn = nil, []string{"lost"}, "a9.jsonl" }))},
		},
		ruleDeclaredTwice: {
			breaks: refused(base, plain, plain),
			keeps:  []ruleInput{refused(base, plain)},
		},
		ruleExpectNoTrial: {
			breaks: refused(expecting(Trial{Fault: Transient, Placement: AfterReads, Variant: PlantedNoGate}, Expectation{None: none})),
			keeps:  []ruleInput{refused(expecting(planted, Expectation{None: none}))},
		},
		ruleExpectHarmName: {
			breaks: refused(expecting(planted, Expectation{Harms: []string{"late"}})),
			keeps:  []ruleInput{refused(expecting(planted, Expectation{Harms: []string{"lost"}}))},
		},
		ruleExpectNoneHarms: {
			breaks: refused(expecting(planted, Expectation{None: none, Harms: []string{"lost"}})),
			keeps:  []ruleInput{refused(expecting(planted, Expectation{None: none}))},
		},
	}
}

// The order a trial ran is read from its hook events: the second writer's first read or publish
// at or before the first record's acknowledgement is the before-landing order, one after it the
// after-landing order, and none at all is no order.
func TestLastSeqFaultTheObservedOrder(t *testing.T) {
	for _, r := range []struct {
		name         string
		first, acked int
		want         Shape
	}{
		{"no read or publish of the second writer's is no order", 0, 5, ""},
		{"a first publish before the acknowledgement is the before-landing order", 3, 5, BeforeLanding},
		{"a first publish that is the last event before the acknowledgement is the before-landing order", 5, 5, BeforeLanding},
		{"a first publish after the acknowledgement is the after-landing order", 6, 5, AfterLanding},
	} {
		t.Run(r.name, func(t *testing.T) {
			if got, order := observedOrder(r.first, "$KV.roles.a", r.acked); got != r.want {
				t.Errorf("observedOrder(%d, acked at %d) = %q (%s), want %q", r.first, r.acked, got, order, r.want)
			}
		})
	}
}

// An armed failure is the check's only where the check took it on the stream leader's member, and
// the read's wherever the read took it; one no load took is neither.
func TestLastSeqFaultWhoTookTheFailure(t *testing.T) {
	for _, r := range []struct {
		name                             string
		taken, atCheck, atRead, onLeader bool
		check, read                      bool
	}{
		{"a failure no load took at the check's point is not the check's", false, true, false, true, false, false},
		{"a failure no load took at the read's point is not the read's", false, false, true, false, false, false},
		{"the check on the leader took it", true, true, false, true, true, false},
		{"the check on another member took it, which is no check of the leader's", true, true, false, false, false, false},
		{"the read on the leader took it", true, false, true, true, false, true},
		{"the read on another member took it", true, false, true, false, false, true},
	} {
		t.Run(r.name, func(t *testing.T) {
			if check, read := takenBy(r.taken, r.atCheck, r.atRead, r.onLeader); check != r.check || read != r.read {
				t.Errorf("takenBy = check %t, read %t; want check %t, read %t", check, read, r.check, r.read)
			}
		})
	}
}

// A contender told its write landed is lost where no copy on any member carries its name, alone or
// beside the other's; one told its write failed is never lost, and a name is matched whole.
func TestLastSeqFaultTheLostContenders(t *testing.T) {
	landedA, landedB, failedB := standing{name: "a", landed: true}, standing{name: "b", landed: true}, standing{name: "b"}
	for _, r := range []struct {
		name       string
		stored     map[string][]string
		contenders []standing
		want       []string
	}{
		{"a landed write one member holds is not lost", map[string][]string{"n0": {"1:a"}, "n1": {}, "n2": {}}, []standing{landedA}, nil},
		{"a landed write a copy holds beside the other's is not lost", map[string][]string{"n0": {"1:a+b"}}, []standing{landedA, landedB}, nil},
		{"a landed write no member holds is lost", map[string][]string{"n0": {"1:b"}, "n1": {"1:b"}}, []standing{landedA, landedB}, []string{"a"}},
		{"a copy of neither contender's holds no one", map[string][]string{"n0": {"1:neither"}}, []standing{landedA}, []string{"a"}},
		{"a write told it failed is not lost where no member holds it", map[string][]string{"n0": {"1:a"}}, []standing{landedA, failedB}, nil},
		{"a name is matched whole, never as part of another", map[string][]string{"n0": {"1:ab"}}, []standing{landedA}, []string{"a"}},
		{"two landed writes no member holds are both lost", map[string][]string{"n0": {}}, []standing{landedA, landedB}, []string{"a", "b"}},
	} {
		t.Run(r.name, func(t *testing.T) {
			if got := lost(r.stored, r.contenders); !slices.Equal(got, r.want) {
				t.Errorf("lost(%v) = %v, want %v", r.stored, got, r.want)
			}
		})
	}
}

// A contender acts as the record's holder where it was told its write landed and its Gate lets it
// act, or, under the PlantedNoGate control alone, whatever its Gate answers; one told its write
// failed never acts, and its Gate's answer is recorded all the same. A contender with no Gate
// neither acts nor has an answer recorded.
func TestLastSeqFaultTheActingContenders(t *testing.T) {
	lets := func(name string, landed bool) standing {
		return standing{name: name, landed: landed, gated: true, ok: true, why: name + " may act"}
	}
	bars := func(name string, landed bool) standing {
		return standing{name: name, landed: landed, gated: true, why: name + " may not act"}
	}
	for _, r := range []struct {
		name       string
		variant    Variant
		contenders []standing
		acting     []string
		gates      map[string]string
	}{
		{"a landed write whose Gate lets it act acts", Envoy, []standing{lets("a", true)}, []string{"a"}, map[string]string{"a": "a may act"}},
		{"a landed write whose Gate bars it does not act", Envoy, []standing{bars("a", true)}, nil, map[string]string{"a": "a may not act"}},
		{"a write told it failed does not act, and its Gate's answer is recorded", Envoy, []standing{lets("a", false)}, nil, map[string]string{"a": "a may act"}},
		{"under PlantedNoGate a landed write acts whatever its Gate answers", PlantedNoGate, []standing{bars("a", true)}, []string{"a"}, map[string]string{"a": "a may not act"}},
		{"under PlantedSuccess a landed write whose Gate bars it does not act", PlantedSuccess, []standing{bars("a", true)}, nil, map[string]string{"a": "a may not act"}},
		{"under PlantedNoGate a write told it failed does not act", PlantedNoGate, []standing{bars("a", false)}, nil, map[string]string{"a": "a may not act"}},
		{"a contender with no Gate neither acts nor is recorded, under PlantedNoGate too", PlantedNoGate, []standing{{name: "a", landed: true}}, nil, map[string]string{}},
		{"two landed writes whose Gates let them act both act", Envoy, []standing{lets("a", true), lets("b", true)}, []string{"a", "b"}, map[string]string{"a": "a may act", "b": "b may act"}},
	} {
		t.Run(r.name, func(t *testing.T) {
			names, gates := acting(r.variant, r.contenders)
			if !slices.Equal(names, r.acting) || !maps.Equal(gates, r.gates) {
				t.Errorf("acting = %v, %v; want %v, %v", names, gates, r.acting, r.gates)
			}
		})
	}
}

// Two contenders act as the holder on their answers where both have a Gate and both were told their
// writes landed, a planted reading of an error as success included; where either was told its
// write failed, or has no Gate, no answer holds two.
func TestLastSeqFaultTheHoldersOnTheirAnswers(t *testing.T) {
	const bound = "until the next renewal"
	gated := func(name string, landed bool) standing { return standing{name: name, landed: landed, gated: true} }
	for _, r := range []struct {
		name       string
		contenders []standing
		held       bool
	}{
		{"both landed and gated hold the role on their answers", []standing{gated("a", true), gated("b", true)}, true},
		{"the second told its write failed holds nothing", []standing{gated("a", true), gated("b", false)}, false},
		{"the first told its write failed holds nothing", []standing{gated("a", false), gated("b", true)}, false},
		{"a contender with no Gate holds nothing on its answer", []standing{gated("a", true), {name: "b", landed: true}}, false},
		{"two contenders with no Gate hold nothing", []standing{{name: "a", landed: true}, {name: "b", landed: true}}, false},
	} {
		t.Run(r.name, func(t *testing.T) {
			why := heldOnAnswers(r.contenders, bound)
			if (why != "") != r.held {
				t.Fatalf("heldOnAnswers = %q, want two holders %t", why, r.held)
			}
			if r.held && (!strings.Contains(why, "a and b") || !strings.Contains(why, bound)) {
				t.Errorf("heldOnAnswers = %q: it names neither both holders nor the bound", why)
			}
		})
	}
}

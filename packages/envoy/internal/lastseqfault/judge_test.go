package lastseqfault

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"golang.org/x/mod/module"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/window"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

// The judge passes a declared harm, a varying trial's kinds included, only where the record of its
// answered ask names its kind; in a row a service writes, a patch's only while the hub's rule holds
// that service on a listed patched build and a minimum record's only while the rule's own Minimum
// passes its release, which a row only the listener writes needs only once a minimum is set; and a
// minimum record's only under its release's page and on its own release line. It fails every trial under a rule no release may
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
func TestTheJudge(t *testing.T) {
	envoy := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	seam := Trial{Fault: LeaderCopy, Placement: AfterReads, Variant: Envoy}
	control := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	faultedRead := Trial{Fault: Transient, Variant: FaultedRead}
	readMet := Outcome{FaultedTheRead: true}
	lost := Outcome{Lost: true, Harm: true}
	landedNoHarm := Outcome{FaultedCalls: landedCalls}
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
		minimum:      {Answer: asks.AnswerMinimum, Kinds: all, Build: release, Line: "2.15", FirstFixed: "2.15.5"},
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
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{Lost: true, Harm: true, FaultedCalls: landedCalls}},
		{name: "a varying trial fails with harm of a kind it does not name", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{MessageSkipped: true, Harm: true, FaultedCalls: landedCalls},
			fails: "declares it varies between no harm and harm: lost"},
		{name: "a varying trial fails where its fault did not land", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{FaultedCalls: []FaultedCall{}},
			fails: "the fault did not land"},
		{name: "a varying trial whose second writer wrote nothing fails, since no fault met a write", run: seam,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{WroteNothing: true, FaultedCalls: []FaultedCall{plantedRead(plantedSubject, plantedSecond)}},
			fails: "the fault did not land"},
		{name: "a varying trial whose second writer wrote nothing passes where the fault, in place before its reads, met one", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{WroteNothing: true, FaultedCalls: []FaultedCall{plantedRead(plantedSubject, plantedSecond)}}},
		{name: "a varying trial whose second writer wrote nothing fails where the fault, in place before its reads, met none", run: envoy,
			want: Expectation{Varies: []string{"lost"}, Ask: answered}, out: Outcome{WroteNothing: true, FaultedCalls: []FaultedCall{}},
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
			want: Expectation{Varies: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, FaultedCalls: landedCalls, NATSServer: "2.15.5"},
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
			want: Expectation{Varies: []string{"lost"}, Ask: answered, Writer: listener}, out: Outcome{Lost: true, Harm: true, FaultedCalls: landedCalls, NATSServer: "2.15.4", NATSCommit: "c0ffee1"}, rule: &cutListed,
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
			found := joined(problems(c.run, c.want, asRecorded(c.out), records, rule))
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
// label and writer both, its issue and its shape, beside its own controls' expectations, and give
// the faulted read the reason of a case whose second writer makes no read, so the judge passes
// that trial where no read met it. They refuse a case that names no shape, no outcome or no source
// for it, or no writer of the hub, a case whose own Expect names Envoy's code or no trial of the
// case, a declared trial the case does not run, a trial declared twice, a
// declared writer that is none of the four, a harm that is none of the three, and a varying
// declaration with harms of its own or no file of recorded runs. They refuse a case whose reads
// leave out its record's subject, a planted control that states neither the kind of harm its
// plant produces nor None, a control marked to show no harm on every build that gives no None, and
// a harm for the controls to show together that is none of the three, missing while a control
// states a harm, or given while every control shows none.
func TestTheExpectationsOfACase(t *testing.T) {
	const ask = "dispatch://EXAMPLE-1/ask/a"
	const named, source = "a value lost", "dispatch://EXAMPLE-1/spec#b-a9"
	declare := func(row, shape string, fault Fault, placement Placement) asks.Declaration {
		return asks.Declaration{Row: row, Issue: "EXAMPLE-1", Writer: asks.WriterCatchUp, Shape: shape, Fault: string(fault), Placement: string(placement), Harms: []string{"lost"}, Ask: ask}
	}
	control := Trial{Fault: Transient, Variant: PlantedNoGate}
	planted := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	controls := statedControls(AfterLanding, "lost")
	controls[control] = Expectation{None: "nothing to act on"}
	c := Case{Row: "A9", Writer: asks.WriterCatchUp, Issue: "EXAMPLE-1", NamedOutcome: named, NamedOutcomeSource: source, ControlsShow: "lost",
		Subject: plantedSubject, Reads: []string{plantedSubject}, Shape: AfterLanding, Expect: controls}
	lasting := declare("A9", "after-landing", LeaderCopy, BeforeReads)
	with := func(change func(*Case)) Case {
		changed := c
		changed.Expect = maps.Clone(c.Expect)
		change(&changed)
		return changed
	}

	got, err := c.expectations([]asks.Declaration{
		lasting,
		declare("A9", "before-landing", Transient, ""),
		declare("A8", "after-landing", EveryCopy, BeforeReads),
	})
	want := maps.Clone(controls)
	want[Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}] = Expectation{Harms: []string{"lost"}, Ask: ask, Writer: asks.WriterCatchUp}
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
		found := joined(problems(faultedRead, got[faultedRead], asRecorded(Outcome{}), nil, natsversion.HubRule{}))
		if (r.fails == "") != (found == "") || !strings.Contains(found, r.fails) {
			t.Errorf("%s: the judge found %q, want %q", r.name, found, r.fails)
		}
	}

	// Row A4 of the role service, declared against a patch, reaches the role service's case and
	// fails there under a rule that holds no service, and never reaches the listener's A4. A judge
	// keyed on the label alone would give the listener's case that declaration as a listener row,
	// which needs no rule, and pass it.
	trial := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	roleServiceA4 := asks.Declaration{Row: "A4", Issue: "EXAMPLE-1", Writer: asks.WriterRoleService, Shape: "after-landing", Fault: string(LeaderCopy), Placement: string(BeforeReads), Harms: []string{"lost"}, Ask: ask}
	records := map[string]asks.Ask{ask: {Answer: asks.AnswerPatch, Kinds: []string{"lost"}}}
	listenerCase := with(func(c *Case) { c.Row, c.Writer = "A4", asks.WriterListener })
	if got, err := listenerCase.expectations([]asks.Declaration{roleServiceA4}); err != nil {
		t.Errorf("the listener's A4: %v", err)
	} else if wantListener, ok := got[trial]; ok {
		t.Errorf("the listener's A4 took the role service's A4 declaration: %+v", wantListener)
	}
	roleServiceCase := with(func(c *Case) { c.Row, c.Writer = "A4", asks.WriterRoleService })
	if got, err := roleServiceCase.expectations([]asks.Declaration{roleServiceA4}); err != nil {
		t.Errorf("the role service's A4: %v", err)
	} else if found := joined(problems(trial, got[trial], asRecorded(Outcome{Lost: true, Harm: true}), records, natsversion.HubRule{})); !strings.Contains(found, "does not hold role-service on a listed patched build") {
		t.Errorf("the role service's A4 against a patch under no hold: the judge found %q", found)
	}

	ownEnvoy := with(func(c *Case) {
		c.Expect = map[Trial]Expectation{{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}: {Harms: []string{"lost"}, Ask: ask}}
	})
	noWriter := with(func(c *Case) { c.Writer = "" })
	for _, r := range []struct {
		name     string
		c        Case
		declared []asks.Declaration
		err      string
	}{
		{"a case that names no shape", with(func(c *Case) { c.Shape = "" }), nil, "names no shape"},
		{"a case that names no outcome", with(func(c *Case) { c.NamedOutcome = "" }), nil, "names no outcome or no source for it"},
		{"a case that names no source for its outcome", with(func(c *Case) { c.NamedOutcomeSource = "" }), nil, "no source for it"},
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
		{"a writer that is none of the four", c, []asks.Declaration{{Row: "A9", Issue: "EXAMPLE-1", Writer: "dispatch", Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"lost"}, Ask: ask}}, "with the writer \"dispatch\""},
		{"a varying declaration with no file of recorded runs", c, []asks.Declaration{{Row: "A9", Issue: "EXAMPLE-1", Writer: asks.WriterCatchUp, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Varies: []string{"lost"}, Ask: ask}}, "no file of recorded runs"},
		{"a varying declaration with harms of its own", c, []asks.Declaration{{Row: "A9", Issue: "EXAMPLE-1", Writer: asks.WriterCatchUp, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"lost"}, Varies: []string{"lost"}, SeenIn: "a9.jsonl", Ask: ask}}, "as varying with harms of its own"},
		{"a case whose reads leave out its record's subject", with(func(c *Case) { c.Reads = []string{"$KV.example.other"} }), nil, "among the subjects its second writer reads"},
		{"a planted control that states no kind of harm", with(func(c *Case) { delete(c.Expect, planted) }), nil, "states no kind of harm"},
		{"a control marked to show no harm on every build that gives no None", with(func(c *Case) {
			c.Expect[planted] = Expectation{Harms: []string{"lost"}, EveryBuild: true}
		}), nil, "no harm on every build and gives no None"},
		{"a harm for the controls to show that is none of the three", with(func(c *Case) { c.ControlsShow = "late" }), nil, "which is not one of two_holders, skipped, lost"},
		{"no harm for the controls to show while a control states a harm", with(func(c *Case) { c.ControlsShow = "" }), nil, "names no harm its planted controls together show"},
		{"a harm for the controls to show while every control shows none", with(func(c *Case) {
			for trial := range c.Expect {
				c.Expect[trial] = Expectation{None: "nothing to act on"}
			}
		}), nil, "every planted control of which shows no harm"},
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
func TestRecordsTheLinkedBuild(t *testing.T) {
	const ask = "dispatch://EXAMPLE-1/ask/a"
	trial := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	c := Case{Row: "A9", Writer: asks.WriterListener, Issue: "EXAMPLE-1", Shape: AfterLanding, Subject: plantedSubject, Reads: []string{plantedSubject}}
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
			t.Setenv(window.EnvNATSVersion, r.version)
			t.Setenv(window.EnvBuild, "")
			out := c.outcome(t.Name(), trial, "head", window.Head{Release: natsserver.VERSION})
			out.ObservedShape, out.Lost, out.Harm = AfterLanding, true, true
			found := joined(problems(trial, want, asRecorded(out), records, rule))
			if (r.fails == "") != (found == "") || !strings.Contains(found, r.fails) {
				t.Errorf("with %s=%q the judge found %q, want %q", window.EnvNATSVersion, r.version, found, r.fails)
			}
		})
	}
}

// A target of build (2) judges the report that Run writes, so each field that window.CheckReport
// reads is an outcome's by the same name. The identity fills every field, as no one kind of build
// (2) does, and the trial is a planted control, so each name decides the check.
func TestTheSecondBuildsCheckReadsAnOutcomesLine(t *testing.T) {
	const test = "TestLastSeqFaultTheCase/transient/planted-no-gate"
	control := Trial{Fault: Transient, Variant: PlantedNoGate}
	build := window.Identity{
		NATSVersion: "v2.0.0-20261224093000-abc1234def56", NATSCommit: "abc1234", PatchSHA256: strings.Repeat("a", 64),
		ModuleSum: "h1:planted=", Reverted: strings.Repeat("b", 40), SourceDigest: strings.Repeat("c", 64),
	}
	t.Setenv(window.EnvBuild, window.BuildWithoutFix)
	t.Setenv(window.EnvNATSVersion, build.NATSVersion)
	t.Setenv(window.EnvPatchSHA256, build.PatchSHA256)
	t.Setenv(window.EnvModuleSum, build.ModuleSum)
	t.Setenv(window.EnvReverted, build.Reverted)
	out := Case{}.outcome(test, control, "", window.Head{})
	out.SourceDigest, out.Harm = build.SourceDigest, true
	out.ControlExpects = controlExpects(control, Expectation{Harms: []string{"lost"}}, "")
	line, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	found, err := window.CheckReport(line, []string{test}, build)
	if err != nil || len(found) > 0 {
		t.Errorf("the check reads the outcome %s as %q, %v; want no finding", line, found, err)
	}
}

func TestTheFixedReleaseIsOfTheRunsOwnLine(t *testing.T) {
	const declined = "dispatch://EXAMPLE-1/ask/declined"
	all := []string{"two_holders", "skipped", "lost"}
	records := map[string]asks.Ask{
		declined:                   {Answer: asks.AnswerDecline, Kinds: all},
		asks.ReleasePage("2.15.7"): {Answer: asks.AnswerMinimum, Kinds: all, Build: natsversion.HubBuild{Version: "2.15.7"}, Line: "2.15", FirstFixed: "2.15.5"},
	}
	unset := natsversion.HubRule{}
	general := natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{{Version: "2.15.4", GitCommit: "abc1234"}}}
	envoy := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	control := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	declaredLost := Expectation{Harms: []string{"lost"}, Ask: declined, Writer: asks.WriterListener}
	showsLost := func(release string) Outcome { return Outcome{NATSServer: release, Lost: true, Harm: true} }
	for _, c := range []struct {
		name  string
		run   Trial
		want  Expectation
		out   Outcome
		rule  natsversion.HubRule
		fails string
	}{
		{"on 2.16.0, with a shipped-fix record of line 2.15 alone, a planted control that shows no harm fails",
			control, Expectation{Harms: []string{"lost"}}, Outcome{NATSServer: "2.16.0"}, unset, "so the case cannot fail"},
		{"on 2.16.0, with a shipped-fix record of line 2.15 alone, a declared harm passes",
			envoy, declaredLost, showsLost("2.16.0"), unset, ""},
		{"on 2.15.6, above its line's FirstFixed 2.15.5 and below the record's Build 2.15.7, a declared harm fails once General is set",
			envoy, declaredLost, showsLost("2.15.6"), general, "is at or above the shipped fix's release 2.15.5"},
		{"on 2.15.5, its line's FirstFixed, a declared harm fails",
			envoy, declaredLost, showsLost("2.15.5"), general, "is at or above the shipped fix's release 2.15.5"},
		{"on 2.15.4, below its line's FirstFixed, a declared harm passes",
			envoy, declaredLost, showsLost("2.15.4"), general, ""},
		{"on head 2.15.7, above its record's FirstFixed 2.15.5, build (2)'s declared harm fails without the minimum",
			envoy, Expectation{Harms: []string{"lost"}, Ask: asks.ReleasePage("2.15.7"), Writer: asks.WriterFanOut},
			Outcome{Build: window.BuildWithoutFix, NATSVersion: "v2.15.4", NATSServer: "2.15.4", HeadRelease: "2.15.7", Lost: true, Harm: true},
			unset, "does not pass"},
		{"on head 2.15.7, above its record's FirstFixed 2.15.5, no declared harm passes with the minimum",
			envoy, Expectation{}, Outcome{NATSServer: "2.15.7"}, natsversion.HubRule{Minimum: "2.15.5"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			found := joined(problems(c.run, c.want, asRecorded(c.out), records, c.rule))
			switch {
			case c.fails == "" && found != "":
				t.Errorf("the judge fails it: %s", found)
			case c.fails != "" && !strings.Contains(found, c.fails):
				t.Errorf("the judge does not fail it for %q; it found: %q", c.fails, found)
			}
		})
	}
}

// A planted control's record says, in structure beside its words (Outcome.Expected), what its
// expectation has it show on the run's build: the harms it states, none, none on every build, or,
// on a build with the fix, harm or none, except a control marked to show none on every build;
// Envoy's code and the faulted read record no such expectation.
func TestRecordsWhatAControlExpects(t *testing.T) {
	success := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	noGate := Trial{Fault: Transient, Variant: PlantedNoGate}
	const fixed = "build (1) of the two-build window"
	both := []string{"lost", "two_holders"}
	for _, r := range []struct {
		name   string
		run    Trial
		want   Expectation
		fixed  string
		expect *window.ControlExpectation
	}{
		{"a control that states its harms", success, Expectation{Harms: both}, "",
			&window.ControlExpectation{Shows: window.ControlHarm, Harms: []string{"two_holders", "lost"}}},
		{"a control that states its plant shows none", noGate, Expectation{None: "nothing acts"}, "",
			&window.ControlExpectation{Shows: window.ControlNone}},
		{"a control that shows none on every build, on a build with the fix", noGate, Expectation{None: "nothing acts", EveryBuild: true}, fixed,
			&window.ControlExpectation{Shows: window.ControlNoneEveryBuild}},
		{"a control that states its harms, on a build with the fix", success, Expectation{Harms: both}, fixed,
			&window.ControlExpectation{Shows: window.ControlFree}},
		{"a control that states none, on a build with the fix", noGate, Expectation{None: "nothing acts"}, fixed,
			&window.ControlExpectation{Shows: window.ControlFree}},
		{"Envoy's code", Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}, Expectation{Harms: both}, "", nil},
		{"the faulted read", Trial{Fault: Transient, Variant: FaultedRead}, Expectation{NoRead: "no read"}, "", nil},
	} {
		if got := controlExpects(r.run, r.want, r.fixed); !reflect.DeepEqual(got, r.expect) {
			t.Errorf("%s: the record expects %+v, want %+v", r.name, got, r.expect)
		}
	}
}

// The commit a run's nats-server is linked at is read from the version forced-order.sh hands the
// run (window.EnvNATSVersion): a pseudo-version gives its commit, in the 7 hex digits a server's
// INFO gives, and a release tag or no version gives none, so that build is listed nowhere.
func TestReadsTheLinkedCommit(t *testing.T) {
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
			t.Setenv(window.EnvNATSVersion, c.version)
			if got := (Case{}).outcome("", Trial{}, "", window.Head{}).NATSCommit; got != c.want {
				t.Errorf("with %s=%q the run's commit is %q, want %q", window.EnvNATSVersion, c.version, got, c.want)
			}
		})
	}
}

// The judge reads the run's build value (window.EnvBuild). Build (1), window.BuildLinked, is a
// build with the fix whatever the list of patched builds says: no declaration applies there, so
// Envoy's code may show no harm, its second writer that wrote may not be answered success, and a
// planted control may show harm or not, but for one the case marks to show none on every build.
// Build (2), window.BuildWithoutFix, is the release it runs, unlisted, so the declarations apply
// there with no regression rule, and its planted controls must show the kind they state. On both,
// each trial's record holds both contenders' answers. Each row is a planted record, named by the
// plant it is and by the change of the judge, its control, that would pass a breaking row or fail a
// keeping one.
func TestTheTwoBuilds(t *testing.T) {
	const declined, patched = "dispatch://EXAMPLE-1/ask/declined", "dispatch://EXAMPLE-1/ask/patched"
	const nothing = "the second claim reads the first one and writes nothing"
	all := []string{"two_holders", "skipped", "lost"}
	records := map[string]asks.Ask{
		declined:                   {Answer: asks.AnswerDecline, Kinds: all},
		patched:                    {Answer: asks.AnswerPatch, Kinds: all},
		asks.ReleasePage("2.15.5"): {Answer: asks.AnswerMinimum, Kinds: all, Build: natsversion.HubBuild{Version: "2.15.5"}, Line: "2.15", FirstFixed: "2.15.5"},
	}
	unlisted := natsversion.HubRule{}
	listed := natsversion.HubRule{Patched: []natsversion.HubBuild{{Version: "2.15.4", GitCommit: "abc1234"}}}
	minimum := natsversion.HubRule{Minimum: "2.15.5"}
	linked, withoutFix := window.BuildLinked, window.BuildWithoutFix
	const cut = "v2.0.0-20261224093000-abc1234def56"

	envoy := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	plantedSuccess := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	afterReads := Trial{Fault: LeaderCopy, Placement: AfterReads, Variant: PlantedSuccess}
	noGate := Trial{Fault: Transient, Variant: PlantedNoGate}
	declaredLost := func(ask string) Expectation {
		return Expectation{Harms: []string{"lost"}, Ask: ask, Writer: asks.WriterListener}
	}
	everyBuild := Expectation{None: nothing, EveryBuild: true}
	for _, c := range []struct {
		name  string
		run   Trial
		want  Expectation
		out   Outcome
		rule  natsversion.HubRule
		fails string
	}{
		{name: "build (1) is a build with the fix before any listing: a declared harm on an unlisted fixed cut fails (control: a judge that waits for the listing)",
			run: envoy, want: declaredLost(declined), out: Outcome{Build: linked, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true}, rule: unlisted,
			fails: "on build (1)"},
		{name: "on build (1) a declared harm of the listed cut fails",
			run: envoy, want: declaredLost(declined), out: Outcome{Build: linked, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true}, rule: listed,
			fails: "on build (1)"},
		{name: "on build (1) no declaration applies, so a declared harm Envoy's code does not show passes (control: a judge that applies the declarations to build (1))",
			run: envoy, want: declaredLost(declined), out: Outcome{Build: linked, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4"}, rule: listed},
		{name: "on build (1) a harm no declaration names fails",
			run: envoy, out: Outcome{Build: linked, Lost: true, Harm: true}, rule: unlisted,
			fails: "on build (1)"},
		{name: "the listener row's build (2) run of the cut with the member reverted passes its declared harm against the answered patch (controls: a judge that fails a declared harm on every run in the window; a judge that judges build (2) as build (1))",
			run: envoy, want: declaredLost(patched), out: Outcome{Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true}, rule: unlisted},
		{name: "the listener row's build (2) run of the last release without the fix passes its declared harm against the answered patch",
			run: envoy, want: declaredLost(patched), out: Outcome{Build: withoutFix, NATSVersion: "v2.15.4", NATSServer: "2.15.4", Lost: true, Harm: true}, rule: unlisted},
		{name: "a regression run whose build (2) report still carries an earlier declaration passes on the listed cut's build (2) (control: a judge that drops earlier declarations on both runs)",
			run: envoy, want: declaredLost(declined), out: Outcome{Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true}, rule: listed},
		{name: "a reverted build (2) of a line's first fixed release runs its declared harm, the regression rule not applying to a without-fix run (control: a judge that applies the regression rule to a without-fix run)",
			run: envoy, want: declaredLost(declined), out: Outcome{Build: withoutFix, NATSVersion: "v2.15.5", NATSServer: "2.15.5", Reverted: "0a1b2c3", ModuleSum: "h1:planted=", Lost: true, Harm: true}, rule: unlisted},
		{name: "the listener row's harm fails on a run that links the fixed release with the minimum set, where one build runs and the regression rule applies",
			run: envoy, want: declaredLost(patched), out: Outcome{NATSVersion: "v2.15.5", NATSServer: "2.15.5", Lost: true, Harm: true}, rule: minimum,
			fails: "a build with the fix"},
		{name: "on build (2) a planted control that shows no harm fails (control: a judge that skips the planted-control rule on build (2))",
			run: plantedSuccess, want: Expectation{Harms: []string{"lost"}}, out: Outcome{Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4"}, rule: unlisted,
			fails: "so the case cannot fail"},
		{name: "a planted-success control that reports a lost value on build (1), with the writer's own trials showing none, passes (control: a judge that fails a planted control's harm on build (1))",
			run: plantedSuccess, want: Expectation{Harms: []string{"two_holders", "lost"}}, out: Outcome{Build: linked, Lost: true, Harm: true}, rule: unlisted},
		{name: "a planted control that shows no harm on build (1) passes (control: a judge that applies the planted-control rule on build (1))",
			run: plantedSuccess, want: Expectation{Harms: []string{"lost"}}, out: Outcome{Build: linked}, rule: unlisted},
		{name: "on a listed cut, where one build runs, a planted control may show no harm",
			run: plantedSuccess, want: Expectation{Harms: []string{"lost"}}, out: Outcome{NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4"}, rule: listed},
		{name: "A3's after-landing transient control with no gate showing a harm on build (1) fails (control: a judge that ignores every control on build (1))",
			run: noGate, want: everyBuild, out: Outcome{Row: "A3", Build: linked, MessageSkipped: true, Harm: true}, rule: unlisted,
			fails: "expects no harm from the control"},
		{name: "A4's after-landing transient control with no gate showing a harm on build (1) fails (control: a judge that reads only A3's exception)",
			run: noGate, want: everyBuild, out: Outcome{Row: "A4", Build: linked, TwoHolders: true, Harm: true}, rule: unlisted,
			fails: "expects no harm from the control"},
		{name: "a planted harm in a C2 after-reads planted-success control on build (1) fails",
			run: afterReads, want: everyBuild, out: Outcome{Row: "C2", Build: linked, Lost: true, Harm: true}, rule: unlisted,
			fails: "expects no harm from the control"},
		{name: "on build (2) a planted harm in A4's transient control with no gate fails",
			run: noGate, want: everyBuild, out: Outcome{Row: "A4", Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", TwoHolders: true, Harm: true}, rule: unlisted,
			fails: "expects no harm from the control"},
		{name: "a control that needs none and is not marked for every build, as A1's and A2's in-flight ones, may show harm on build (1)",
			run: plantedSuccess, want: Expectation{None: "no read answered not found"}, out: Outcome{Row: "A1", Build: linked, MessageSkipped: true, Harm: true}, rule: unlisted},
		{name: "on build (1) a second writer that wrote and was answered success fails",
			run: envoy, out: answeredBy(Outcome{Build: linked}, "success", "success"), rule: unlisted,
			fails: "answered success"},
		{name: "on a listed cut a second writer that wrote and was answered success fails",
			run: envoy, out: answeredBy(Outcome{NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4"}, "success", "success"), rule: listed,
			fails: "answered success"},
		{name: "on build (2) a second writer answered success passes",
			run: envoy, out: answeredBy(Outcome{Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4"}, "success", "success"), rule: unlisted},
		{name: "on build (1) a second writer that wrote nothing, answered by its read, passes",
			run: Trial{Fault: LeaderCopy, Placement: AfterReads, Variant: Envoy}, out: answeredBy(Outcome{Build: linked, WroteNothing: true}, "success", "role's claim is at revision 1, not the 0 this claim required"), rule: unlisted},
		{name: "on build (1) an A4 trial whose record lacks the second contender's answer fails",
			run: envoy, out: Outcome{Row: "A4", Build: linked, FirstContender: plantedFirst, SecondContender: plantedSecond, Answers: map[string]string{plantedFirst: "success"}}, rule: unlisted,
			fails: "lacks the answer of " + plantedSecond},
		{name: "on build (2) an A4 trial whose record lacks the first contender's answer fails",
			run: plantedSuccess, want: Expectation{Harms: []string{"lost"}},
			out: Outcome{Row: "A4", Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true, FirstContender: plantedFirst, SecondContender: plantedSecond, Answers: map[string]string{plantedSecond: "success"}}, rule: unlisted,
			fails: "lacks the answer of " + plantedFirst},
		{name: "a trial whose record gives a contender no answer fails",
			run: envoy, out: answeredBy(Outcome{}, "success", "no answer"), rule: unlisted,
			fails: "lacks the answer of " + plantedSecond},
		{name: "the gap plant: a late service's row that shows its harm on build (2) and declares it against the answered patch fails until the listing (control: a judge that accepts the window's declaration before General or the minimum)",
			run: envoy, want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: asks.WriterFanOut}, out: Outcome{Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true}, rule: unlisted,
			fails: "does not hold fan-out on a listed patched build"},
		{name: "once the cut is listed and the hold names it, the late service's build (2) declaration against the answered patch passes",
			run: envoy, want: Expectation{Harms: []string{"lost"}, Ask: patched, Writer: asks.WriterFanOut}, out: Outcome{Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true},
			rule: natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}, Patched: listed.Patched}},
		{name: "the late service's undeclared harm on build (2) fails",
			run: envoy, out: Outcome{Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true}, rule: unlisted,
			fails: "and the case expects no harm"},
		{name: "the decline plant: a late service's build (2) harm of a kind a fixture decline names, declared against that decline, passes with no hold and no wait (control: a judge that requires the hold or the minimum for a decline)",
			run: envoy, want: Expectation{Harms: []string{"lost"}, Ask: declined, Writer: asks.WriterFanOut}, out: Outcome{Build: withoutFix, NATSVersion: cut, NATSCommit: "abc1234", NATSServer: "2.15.4", Lost: true, Harm: true}, rule: unlisted},
		{name: "with a shipped-fix record naming the release go.mod names and no minimum set, a late service's build (2) harm declared against the minimum fails (control: a judge that accepts the window's declaration before General or the minimum)",
			run: envoy, want: Expectation{Harms: []string{"lost"}, Ask: asks.ReleasePage("2.15.5"), Writer: asks.WriterFanOut}, out: Outcome{Build: withoutFix, NATSVersion: "v2.15.4", NATSServer: "2.15.4", HeadRelease: "2.15.5", Lost: true, Harm: true}, rule: unlisted,
			fails: "does not pass"},
		{name: "with the minimum set, build (2) does not run, the declaration is gone, and the row's one build on the fixed release shows no harm and passes",
			run: envoy, out: Outcome{NATSVersion: "v2.15.6", NATSServer: "2.15.6"}, rule: minimum},
	} {
		t.Run(c.name, func(t *testing.T) {
			found := joined(problems(c.run, c.want, asRecorded(c.out), records, c.rule))
			switch {
			case c.fails == "" && found != "":
				t.Errorf("the judge fails it: %s", found)
			case c.fails != "" && !strings.Contains(found, c.fails):
				t.Errorf("the judge does not fail it for %q; it found: %q", c.fails, found)
			}
		})
	}
}

// Every trial of Envoy's code whose second writer made a call the fault could meet records the
// fault landing: a failed load of a subject that the case's writer reads (Case.Reads), by that
// writer's own client, which under the transient fault is the check's that took the fault. A fault
// in place before the writer's reads can meet each of them, so a writer that then wrote nothing, as
// A3's walk that reads its lane as empty, still records the load it failed. A trial whose fault
// lands at the seam and whose writer wrote nothing made no such call, and passes on that record;
// one that records neither fails. Each row is a planted record, named by the plant it is beside its
// control.
func TestTheLandedFault(t *testing.T) {
	const cursor, lane, other = "$KV.example.cursor", "$KV.example.lane", "$KV.example.other"
	lasting := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	seam := Trial{Fault: LeaderCopy, Placement: AfterReads, Variant: Envoy}
	transient := Trial{Fault: Transient, Variant: Envoy}
	a3 := func(calls ...FaultedCall) Outcome {
		return Outcome{Row: "A3", Subject: cursor, Reads: []string{cursor, lane}, FaultedCalls: append([]FaultedCall{}, calls...)}
	}
	a3Read := func(calls ...FaultedCall) Outcome {
		out := a3(calls...)
		out.WroteNothing = true
		return out
	}
	for _, c := range []struct {
		name  string
		run   Trial
		out   Outcome
		fails string
	}{
		{"A3's lane read, which meets the fault on a subject other than the case's own, records a landed fault with the lane's subject and passes (control: a judge that counts only the case's own subject)",
			lasting, a3Read(plantedRead(lane, plantedSecond)), ""},
		{"a trial whose only landed fault is on a subject outside its case's list fails (control: a judge that counts a failed load on any subject)",
			lasting, a3Read(plantedRead(other, plantedSecond)), "the fault did not land"},
		{"a trial whose only landed fault is on a listed subject but by another client fails (control: a judge that ignores the client)",
			lasting, a3Read(plantedRead(cursor, plantedFirst)), "the fault did not land"},
		{"a failed load whose client the run could not tell is not the writer's",
			lasting, a3Read(plantedRead(cursor, "")), "the fault did not land"},
		{"A4's after-landing transient trial, whose record shows that its writer made no such call, passes on that record",
			transient, Outcome{Row: "A4", WroteNothing: true, FaultedCalls: []FaultedCall{}}, ""},
		{"A4's after-landing trial of a lasting fault after the reads, whose claim read the first one and wrote nothing, passes on that record",
			seam, Outcome{Row: "A4", WroteNothing: true, FaultedCalls: []FaultedCall{}}, ""},
		{"a trial that records neither a landed fault nor that no such call was made fails (control: a judge that takes a writer that wrote nothing as one that made no call)",
			lasting, a3Read(), "the fault did not land"},
		{"a writer that wrote passes on a lane read of its own that met the fault",
			lasting, a3(plantedRead(lane, plantedSecond)), ""},
		{"a writer that wrote fails on a failed load of a subject outside its case's list",
			lasting, a3(plantedRead(other, plantedSecond)), "the fault did not land"},
		{"a writer that wrote fails on a failed load by another client",
			lasting, a3(plantedCall(cursor, plantedFirst)), "the fault did not land"},
		{"a writer that wrote fails on a failed load whose client the run could not tell",
			lasting, a3(plantedCall(cursor, "")), "the fault did not land"},
		{"a writer that wrote fails where its record holds no failed load",
			lasting, a3(), "the fault did not land"},
		{"under the transient fault, a failed load of the writer's that the check did not take fails",
			transient, a3(plantedCall(cursor, plantedSecond)), "the fault did not land"},
		{"under the transient fault, the check's taking it on the writer's write passes",
			transient, func() Outcome { out := a3(plantedCall(cursor, plantedSecond)); out.FaultedTheCheck = true; return out }(), ""},
		{"on build (1) the fault must land too",
			lasting, func() Outcome { out := a3(); out.Build = window.BuildLinked; return out }(), "the fault did not land"},
	} {
		t.Run(c.name, func(t *testing.T) {
			found := joined(problems(c.run, Expectation{}, asRecorded(c.out), nil, natsversion.HubRule{}))
			switch {
			case c.fails == "" && found != "":
				t.Errorf("the judge fails it: %s", found)
			case c.fails != "" && !strings.Contains(found, c.fails):
				t.Errorf("the judge does not fail it for %q; it found: %q", c.fails, found)
			}
		})
	}
}

// Each planted control states the kind of harm its plant produces, and on a build without the fix
// one that shows another kind, or none, fails; the case's controls together must show the harm the
// case names (Case.ControlsShow), each control showing its own kind, so an A4 control whose plant
// produces a lost value alone passes beside one that shows two holders, and an A4 case none of
// whose controls shows two holders fails. A case that needs no control, and a build with the fix,
// where a control is free, ask no harm of the case's controls. Each row is a planted record, named
// by the plant it is beside its control.
func TestTheControlsShowTheirKinds(t *testing.T) {
	successBefore := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	successAfter := Trial{Fault: EveryCopy, Placement: AfterReads, Variant: PlantedSuccess}
	noGate := Trial{Fault: Transient, Variant: PlantedNoGate}
	envoy := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	a4 := Case{Row: "A4", Writer: asks.WriterListener, Issue: "EXAMPLE-1", NamedOutcome: "two sessions acting as one role's holder", NamedOutcomeSource: "dispatch://EXAMPLE-1/spec",
		ControlsShow: "two_holders", Subject: plantedSubject, Reads: []string{plantedSubject}, Shape: AfterLanding, Expect: statedControls(AfterLanding, "two_holders", "lost")}
	trialOf := func(run Trial, out Outcome) Outcome {
		out.Fault, out.Placement, out.Variant = run.Fault, string(run.Placement), string(run.Variant)
		return out
	}
	lost := Outcome{Lost: true, Harm: true}
	both := Outcome{TwoHolders: true, Lost: true, Harm: true}
	onBuildTwo := func(out Outcome) Outcome {
		out.Build, out.NATSVersion, out.NATSServer = window.BuildWithoutFix, "v2.15.4", "2.15.4"
		return out
	}
	for _, c := range []struct {
		name   string
		c      Case
		expect map[Trial]Expectation
		outs   []Outcome
		fails  string
	}{
		{"a control whose plant shows another kind than it states fails (control: a target that checks only that some harm shows)", a4, nil,
			[]Outcome{trialOf(successBefore, both), trialOf(successAfter, lost)}, "the control shows harm: lost"},
		{"on build (2) a control whose plant shows another kind than it states fails (control: a judge that skips the control-kind rule on build (2))", a4, nil,
			[]Outcome{trialOf(successBefore, onBuildTwo(both)), trialOf(successAfter, onBuildTwo(lost))}, "the control shows harm: lost"},
		{"a control whose plant shows no harm fails", a4, nil,
			[]Outcome{trialOf(successBefore, both), trialOf(successAfter, Outcome{})}, "so the case cannot fail"},
		{"an A4 case whose controls state and show two holders in one and a lost value alone in another passes (control: a target that requires two holders of each of A4's controls)", a4,
			map[Trial]Expectation{successAfter: {Harms: []string{"lost"}}},
			[]Outcome{trialOf(successBefore, both), trialOf(successAfter, lost)}, ""},
		{"an A4 case whose controls each show the kind they state and none of which shows two holders fails (control: a target that checks each control's stated kind alone)", a4,
			map[Trial]Expectation{successBefore: {Harms: []string{"lost"}}, successAfter: {Harms: []string{"lost"}}},
			[]Outcome{trialOf(successBefore, lost), trialOf(successAfter, lost)}, "no planted control of row A4's case shows two_holders"},
		{"on build (2) an A4 case whose controls each show the kind they state and none of which shows two holders fails (control: a judge that asks no harm of a case's controls together on build (2))", a4,
			map[Trial]Expectation{successBefore: {Harms: []string{"lost"}}, successAfter: {Harms: []string{"lost"}}},
			[]Outcome{trialOf(successBefore, onBuildTwo(lost)), trialOf(successAfter, onBuildTwo(lost))}, "no planted control of row A4's case shows two_holders"},
		{"Envoy's code showing the named harm does not stand in for the case's controls", a4,
			map[Trial]Expectation{successBefore: {Harms: []string{"lost"}}, envoy: {Harms: []string{"two_holders"}, Ask: "dispatch://EXAMPLE-1/ask/declined", Writer: asks.WriterListener}},
			[]Outcome{trialOf(successBefore, lost), trialOf(envoy, Outcome{TwoHolders: true, Harm: true})}, "no planted control of row A4's case shows two_holders"},
		{"on build (1) the case's controls are free", a4, nil,
			[]Outcome{trialOf(successBefore, Outcome{Build: window.BuildLinked}), trialOf(noGate, Outcome{Build: window.BuildLinked})}, ""},
		{"a case that needs no control, as A1's and A2's in-flight ones, asks no harm of its controls", Case{Row: "A1", ControlsShow: ""},
			map[Trial]Expectation{successBefore: {None: "no read answered not found"}},
			[]Outcome{trialOf(successBefore, Outcome{})}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			expect := maps.Clone(c.c.Expect)
			if expect == nil {
				expect = map[Trial]Expectation{}
			}
			maps.Copy(expect, c.expect)
			records := map[string]asks.Ask{"dispatch://EXAMPLE-1/ask/declined": {Answer: asks.AnswerDecline, Kinds: []string{"two_holders", "skipped", "lost"}}}
			var found []finding
			recorded := make([]Outcome, len(c.outs))
			for i, out := range c.outs {
				recorded[i] = asRecorded(out)
				run := Trial{Fault: out.Fault, Placement: Placement(out.Placement), Variant: Variant(out.Variant)}
				found = append(found, problems(run, expect[run], recorded[i], records, natsversion.HubRule{})...)
			}
			found = append(found, controlsProblems(c.c, recorded, records, natsversion.HubRule{})...)
			switch text := joined(found); {
			case c.fails == "" && text != "":
				t.Errorf("the judge fails it: %s", text)
			case c.fails != "" && !strings.Contains(text, c.fails):
				t.Errorf("the judge does not fail it for %q; it found: %q", c.fails, text)
			}
		})
	}
}

// The first build's servers, on build (1) or on the one build outside the window, must announce the
// head's release, which the run reads from the head's files (window.ReadHead): the cut's VERSION
// where Envoy's go.mod names a replace, never the release its require names, so a raise that no
// file names fails, and a replace to a cut on a later base passes with the requires on v2.15.4.
// Build (2) announces the release it runs. Each row is a planted head, named by the plant it is
// beside its control.
func TestTheBackstop(t *testing.T) {
	const laterCut = "v2.0.0-20261224093000-abc1234def56"
	require := "require github.com/nats-io/nats-server/v2 v2.15.4"
	replace := "replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 " + laterCut
	envoy := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	for _, c := range []struct {
		name                    string
		envoyMod                []string
		cutVersion              string
		build, version, release string
		fails                   bool
	}{
		{"a head whose Envoy go.mod names an unversioned replace to a cut on a later base, whose first-build trials announce the cut's VERSION 2.15.6 while the requires stay v2.15.4, passes (control: a backstop that compares with the require)",
			[]string{require, replace}, "2.15.6", "", laterCut, "2.15.6", false},
		{"a trial of the first build that ran against a server announcing a release other than the head's release fails (control: a target that does not compare the first build's trials with the head's release)",
			[]string{require, replace}, "2.15.6", "", laterCut, "2.15.4", true},
		{"a head that adds to tools a dependency requiring a fixed release, with no nats-server line added to any go.mod, fails: its build announces 2.15.5 while the files link 2.15.4 (control: the first build without the announced-release check)",
			[]string{require}, "", "", "v2.15.5", "2.15.5", true},
		{"build (1) is the first build: its servers announce the head's release",
			[]string{require, replace}, "2.15.6", window.BuildLinked, laterCut, "2.15.5", true},
		{"build (2) of the last release without the fix announces that release, not the head's",
			[]string{require, replace}, "2.15.6", window.BuildWithoutFix, "v2.15.5", "2.15.5", false},
		{"build (2) announcing the head's release in place of the release it copies fails",
			[]string{require, replace}, "2.15.6", window.BuildWithoutFix, "v2.15.5", "2.15.6", true},
		{"build (2) of the cut whose member it reverses announces the cut's VERSION",
			[]string{require, replace}, "2.15.6", window.BuildWithoutFix, laterCut, "2.15.6", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{
				"go.work":               "go 1.27.3\n\nuse ./packages/envoy\n",
				"packages/envoy/go.mod": "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\n" + strings.Join(c.envoyMod, "\n\n") + "\n",
			}
			for path, text := range files {
				path = filepath.Join(root, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			head, err := window.ReadHead(root, func(module.Version) ([]byte, error) {
				return []byte("package server\n\nconst VERSION = \"" + c.cutVersion + "\"\n"), nil
			})
			if err != nil {
				t.Fatalf("read the planted head: %v", err)
			}
			t.Setenv(window.EnvBuild, c.build)
			t.Setenv(window.EnvNATSVersion, c.version)
			out := (Case{Subject: plantedSubject, Reads: []string{plantedSubject}}).outcome(t.Name(), envoy, "head", head)
			out.NATSServer = c.release
			broken := slices.ContainsFunc(problems(envoy, Expectation{}, asRecorded(out), nil, natsversion.HubRule{}), func(f finding) bool { return f.rule == ruleAnnouncedRelease })
			if broken != c.fails {
				t.Errorf("with the head's release %q, build %q of %s announcing %s, the backstop fails it: %t, want %t", out.HeadRelease, c.build, c.version, c.release, broken, c.fails)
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

const (
	plantedFirst   = "lastseqfault-first"
	plantedSecond  = "lastseqfault-second"
	plantedSubject = "$KV.example.key"
)

func plantedCall(subject, client string) FaultedCall {
	return FaultedCall{Point: "lastseq.check", Server: "n1", Block: 1, Subject: subject, Client: client, Error: "lastseqfault: the block could not be loaded this once"}
}

func plantedRead(subject, client string) FaultedCall {
	call := plantedCall(subject, client)
	call.Point = "lastseq.read"
	return call
}

var landedCalls = []FaultedCall{plantedCall(plantedSubject, plantedSecond)}

func asRecorded(out Outcome) Outcome {
	if out.Answers == nil {
		out.FirstContender, out.SecondContender = plantedFirst, plantedSecond
		out.Answers = map[string]string{plantedFirst: "success", plantedSecond: "nats: wrong last sequence: 1"}
	}
	if out.Reads == nil {
		out.Subject, out.Reads = plantedSubject, []string{plantedSubject}
	}
	if out.FaultedCalls == nil && !out.WroteNothing {
		out.FaultedCalls = landedCalls
	}
	if out.NATSServer == "" {
		out.NATSServer = "2.15.4"
	}
	if out.HeadRelease == "" {
		out.HeadRelease = out.NATSServer
	}
	if out.SourceDigest == "" {
		out.SourceDigest = strings.Repeat("c", 64)
	}
	return out
}

func statedControls(shape Shape, harms ...string) map[Trial]Expectation {
	controls := map[Trial]Expectation{}
	for _, trial := range trialSets(shape) {
		if trial.Variant == PlantedSuccess || trial.Variant == PlantedNoGate {
			controls[trial] = Expectation{Harms: harms}
		}
	}
	return controls
}

func answeredBy(out Outcome, first, second string) Outcome {
	out.FirstContender, out.SecondContender = plantedFirst, plantedSecond
	out.Answers = map[string]string{plantedFirst: first, plantedSecond: second}
	return out
}

// Each rule of the judge and of a case's expectations holds a row: an input that breaks that rule
// and no other, beside inputs that change it so that it breaks no rule. A rule whose condition can
// no longer hold fails its row's breaking input, and one that holds where it should not fails a
// keeping input. A rule with no row, or with no name, fails as well, so no rule is added without
// its row.
func TestEveryRuleHasARow(t *testing.T) {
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
		return brokenRules(problems(run, want, asRecorded(out), records, hub))
	}
}

func brokenRules(found []finding) []rule {
	var broken []rule
	for _, f := range found {
		broken = append(broken, f.rule)
	}
	return broken
}

func caseJudged(c Case, records map[string]asks.Ask, hub natsversion.HubRule, outs ...Outcome) ruleInput {
	return func(*testing.T) []rule {
		recorded := make([]Outcome, len(outs))
		for i, out := range outs {
			recorded[i] = asRecorded(out)
		}
		var broken []rule
		for _, f := range controlsProblems(c, recorded, records, hub) {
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
	minimum, nextLine := asks.ReleasePage(release.Version), asks.ReleasePage("2.16.2")
	all := []string{"two_holders", "skipped", "lost"}
	records := map[string]asks.Ask{
		declined: {Answer: asks.AnswerDecline, Kinds: all},
		twoKinds: {Answer: asks.AnswerDecline, Kinds: []string{"two_holders", "skipped"}},
		open:     {Kinds: all},
		patched:  {Answer: asks.AnswerPatch, Kinds: all},
		minimum:  {Answer: asks.AnswerMinimum, Kinds: all, Build: release, Line: "2.15", FirstFixed: release.Version},
		nextLine: {Answer: asks.AnswerMinimum, Kinds: all, Build: natsversion.HubBuild{Version: "2.16.2"}, Line: "2.16", FirstFixed: "2.16.2"},
		misKeyed: {Answer: asks.AnswerMinimum, Kinds: all, Build: release},
	}
	pair := []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}
	unset, set := natsversion.HubRule{}, natsversion.HubRule{Minimum: release.Version}
	held := natsversion.HubRule{Hold: pair, Patched: []natsversion.HubBuild{{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}}}
	unpatched := natsversion.HubRule{Hold: pair}
	listener, fanOut := asks.WriterListener, asks.WriterFanOut

	lasting := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	seam := Trial{Fault: LeaderCopy, Placement: AfterReads, Variant: Envoy}
	transient := Trial{Fault: Transient, Variant: Envoy}
	faultedRead := Trial{Fault: Transient, Variant: FaultedRead}
	control := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	planted := Trial{Fault: Transient, Variant: PlantedNoGate}
	showsLost := Outcome{Lost: true, Harm: true}
	showsSkipped := Outcome{MessageSkipped: true, Harm: true}
	showsTwoHolders := Outcome{TwoHolders: true, Harm: true}
	lane := "$KV.example.lane"
	declared := func(ask, writer string) Expectation {
		return Expectation{Harms: []string{"lost"}, Ask: ask, Writer: writer}
	}
	varies := Expectation{Varies: []string{"lost"}, Ask: declined, Writer: listener}
	judging := func(run Trial, want Expectation, out Outcome, hub natsversion.HubRule) ruleInput {
		return judged(run, want, out, records, hub)
	}

	base := Case{Row: "A9", Writer: asks.WriterCatchUp, Issue: "EXAMPLE-1", NamedOutcome: "a value lost", NamedOutcomeSource: "dispatch://EXAMPLE-1/spec#b-a9",
		ControlsShow: "lost", Subject: plantedSubject, Reads: []string{plantedSubject}, Shape: AfterLanding, Expect: statedControls(AfterLanding, "lost")}
	with := func(change func(*Case)) Case {
		c := base
		c.Expect = maps.Clone(base.Expect)
		change(&c)
		return c
	}
	expecting := func(trial Trial, want Expectation) Case {
		return with(func(c *Case) { c.Expect[trial] = want })
	}
	noControls := func(c *Case) {
		for trial := range c.Expect {
			c.Expect[trial] = Expectation{None: none}
		}
		c.ControlsShow = ""
	}
	linked, withoutFix := window.BuildLinked, window.BuildWithoutFix
	declaration := func(change func(*asks.Declaration)) asks.Declaration {
		d := asks.Declaration{Row: "A9", Issue: "EXAMPLE-1", Writer: asks.WriterCatchUp, Shape: string(AfterLanding), Fault: string(LeaderCopy), Placement: string(BeforeReads), Harms: []string{"lost"}, Ask: declined}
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
			breaks: judging(seam, varies, Outcome{WroteNothing: true}, unset),
			keeps: []ruleInput{
				judging(lasting, varies, Outcome{FaultedCalls: landedCalls}, unset),
				judging(lasting, varies, Outcome{WroteNothing: true, FaultedCalls: []FaultedCall{plantedRead(plantedSubject, plantedSecond)}}, unset),
				judging(transient, varies, Outcome{FaultedTheCheck: true}, unset),
			},
		},
		ruleVariesOtherKind: {
			breaks: judging(lasting, varies, Outcome{MessageSkipped: true, Harm: true, FaultedCalls: landedCalls}, unset),
			keeps:  []ruleInput{judging(lasting, varies, Outcome{Lost: true, Harm: true, FaultedCalls: landedCalls}, unset)},
		},
		ruleEnvoyHarm: {
			breaks: judging(lasting, Expectation{}, showsLost, unset),
			keeps: []ruleInput{
				judging(lasting, declared(declined, listener), showsLost, unset),
				judging(lasting, Expectation{}, Outcome{}, unset),
				judging(lasting, declared(declined, listener), Outcome{Build: linked}, unset),
			},
		},
		ruleFixedBuild: {
			breaks: judging(lasting, declared(declined, listener), Outcome{Lost: true, Harm: true, NATSServer: "2.15.5"}, set),
			keeps: []ruleInput{
				judging(lasting, declared(declined, listener), Outcome{Lost: true, Harm: true, NATSServer: "2.15.4"}, set),
				judging(lasting, declared(declined, listener), Outcome{Build: withoutFix, NATSVersion: "v2.15.5", NATSServer: "2.15.5", Lost: true, Harm: true}, unset),
			},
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
		ruleMinimumOtherLine: {
			breaks: judging(lasting, declared(minimum, listener), Outcome{Lost: true, Harm: true, NATSServer: "2.16.1"}, unset),
			keeps: []ruleInput{
				judging(lasting, declared(nextLine, listener), Outcome{Lost: true, Harm: true, NATSServer: "2.16.1"}, unset),
				judging(lasting, declared(minimum, listener), Outcome{Lost: true, Harm: true, NATSServer: "2.15.4"}, unset),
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
		ruleNotLanded: {
			breaks: judging(lasting, Expectation{}, Outcome{FaultedCalls: []FaultedCall{plantedCall(plantedSubject, plantedFirst)}}, unset),
			keeps: []ruleInput{
				judging(lasting, Expectation{}, Outcome{}, unset),
				judging(lasting, Expectation{}, Outcome{Subject: plantedSubject, Reads: []string{plantedSubject, lane}, FaultedCalls: []FaultedCall{plantedRead(lane, plantedSecond)}}, unset),
				judging(lasting, Expectation{}, Outcome{WroteNothing: true, FaultedCalls: []FaultedCall{plantedRead(plantedSubject, plantedSecond)}}, unset),
				judging(seam, Expectation{}, Outcome{WroteNothing: true}, unset),
				judging(transient, Expectation{}, Outcome{FaultedTheCheck: true}, unset),
				judging(transient, Expectation{}, Outcome{WroteNothing: true}, unset),
				judging(control, Expectation{Harms: []string{"lost"}}, Outcome{Lost: true, Harm: true, FaultedCalls: []FaultedCall{}}, unset),
			},
		},
		ruleSecondSucceeded: {
			breaks: judging(lasting, Expectation{}, answeredBy(Outcome{Build: linked}, "success", "success"), unset),
			keeps: []ruleInput{
				judging(lasting, Expectation{}, answeredBy(Outcome{Build: linked}, "success", "nats: wrong last sequence: 1"), unset),
				judging(lasting, Expectation{}, answeredBy(Outcome{Build: withoutFix, NATSVersion: "v2.15.4", NATSServer: "2.15.4"}, "success", "success"), unset),
				judging(lasting, Expectation{}, answeredBy(Outcome{}, "success", "success"), unset),
			},
		},
		ruleAnswerMissing: {
			breaks: judging(control, Expectation{Harms: []string{"lost"}}, Outcome{Lost: true, Harm: true, FirstContender: plantedFirst, SecondContender: plantedSecond, Answers: map[string]string{plantedFirst: "success"}}, unset),
			keeps:  []ruleInput{judging(control, Expectation{Harms: []string{"lost"}}, answeredBy(showsLost, "success", "nats: wrong last sequence: 1"), unset)},
		},
		ruleAnnouncedRelease: {
			breaks: judging(lasting, Expectation{}, Outcome{NATSServer: "2.15.3", HeadRelease: "2.15.4"}, unset),
			keeps: []ruleInput{
				judging(lasting, Expectation{}, Outcome{NATSServer: "2.15.4", HeadRelease: "2.15.4"}, unset),
				judging(lasting, Expectation{}, Outcome{Build: withoutFix, NATSVersion: "v2.15.3", NATSServer: "2.15.3", HeadRelease: "2.15.4"}, unset),
				judging(lasting, Expectation{}, Outcome{Build: withoutFix, NATSVersion: "v2.0.0-20261224093000-abc1234def56", NATSCommit: "abc1234", NATSServer: "2.15.4", HeadRelease: "2.15.4"}, unset),
			},
		},
		ruleSourceDigestMissing: {
			breaks: func(*testing.T) []rule {
				out := asRecorded(Outcome{})
				out.SourceDigest = ""
				return brokenRules(problems(lasting, Expectation{}, out, records, unset))
			},
			keeps: []ruleInput{judging(lasting, Expectation{}, Outcome{}, unset)},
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
			keeps: []ruleInput{
				judging(control, Expectation{None: none}, Outcome{}, unset),
				judging(control, Expectation{None: none}, Outcome{Build: linked, Lost: true, Harm: true}, unset),
			},
		},
		ruleControlNoHarm: {
			breaks: judging(control, Expectation{}, Outcome{}, unset),
			keeps: []ruleInput{
				judging(control, Expectation{}, showsLost, unset),
				judging(control, Expectation{Harms: []string{"lost"}}, Outcome{Build: linked}, unset),
			},
		},
		ruleControlHarm: {
			breaks: judging(control, Expectation{Harms: []string{"lost"}}, showsTwoHolders, unset),
			keeps: []ruleInput{
				judging(control, Expectation{Harms: []string{"lost"}}, showsLost, unset),
				judging(control, Expectation{}, showsTwoHolders, unset),
				judging(control, Expectation{Harms: []string{"lost"}}, Outcome{Build: linked, TwoHolders: true, Harm: true}, unset),
			},
		},
		ruleControlsNotShown: {
			breaks: caseJudged(with(func(c *Case) { c.ControlsShow = "two_holders" }), records, unset,
				Outcome{Variant: string(PlantedSuccess), Lost: true, Harm: true}, Outcome{Variant: string(PlantedNoGate), Lost: true, Harm: true}),
			keeps: []ruleInput{
				caseJudged(with(func(c *Case) { c.ControlsShow = "two_holders" }), records, unset,
					Outcome{Variant: string(PlantedSuccess), TwoHolders: true, Lost: true, Harm: true}, Outcome{Variant: string(PlantedNoGate), Lost: true, Harm: true}),
				caseJudged(with(func(c *Case) { c.ControlsShow = "two_holders" }), records, unset,
					Outcome{Variant: string(PlantedSuccess), Build: linked}, Outcome{Variant: string(PlantedNoGate), Build: linked}),
				caseJudged(with(noControls), records, unset, Outcome{Variant: string(PlantedSuccess)}, Outcome{Variant: string(PlantedNoGate)}),
			},
		},
		ruleNoShape: {
			breaks: refused(with(func(c *Case) { c.Shape = "" })),
			keeps:  []ruleInput{refused(base), refused(with(func(c *Case) { c.Shape, c.Expect = BeforeLanding, statedControls(BeforeLanding, "lost") }))},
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
		ruleEveryBuildNoNone: {
			breaks: refused(expecting(planted, Expectation{Harms: []string{"lost"}, EveryBuild: true})),
			keeps:  []ruleInput{refused(expecting(planted, Expectation{None: none, EveryBuild: true}))},
		},
		ruleControlNoKind: {
			breaks: refused(with(func(c *Case) { delete(c.Expect, control) })),
			keeps:  []ruleInput{refused(base), refused(expecting(control, Expectation{None: none}))},
		},
		ruleControlsShow: {
			breaks: refused(with(func(c *Case) { c.ControlsShow = "" })),
			keeps:  []ruleInput{refused(base), refused(with(noControls))},
		},
		ruleReadsNoSubject: {
			breaks: refused(with(func(c *Case) { c.Reads = []string{lane} })),
			keeps:  []ruleInput{refused(base), refused(with(func(c *Case) { c.Reads = []string{lane, plantedSubject} }))},
		},
	}
}

// The order a trial ran is read from its hook events: the second writer's first read or publish
// at or before the first record's acknowledgement is the before-landing order, one after it the
// after-landing order, and none at all is no order.
func TestTheObservedOrder(t *testing.T) {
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
// the read's only where a read of the second writer's own client took it, on any member; one no
// load took is neither.
func TestWhoTookTheFailure(t *testing.T) {
	for _, r := range []struct {
		name                                       string
		taken, atCheck, atRead, onLeader, bySecond bool
		check, read                                bool
	}{
		{"a failure no load took at the check's point is not the check's", false, true, false, true, false, false, false},
		{"a failure no load took at the read's point is not the read's", false, false, true, false, true, false, false},
		{"the check on the leader took it", true, true, false, true, false, true, false},
		{"the check on another member took it, which is no check of the leader's", true, true, false, false, false, false, false},
		{"the second writer's read on the leader took it", true, false, true, true, true, false, true},
		{"the second writer's read on another member took it", true, false, true, false, true, false, true},
		{"another client's read on the leader took it, which is no read of the second writer's", true, false, true, true, false, false, false},
		{"another client's read on another member took it, which is no read of the second writer's", true, false, true, false, false, false, false},
	} {
		t.Run(r.name, func(t *testing.T) {
			if check, read := takenBy(r.taken, r.atCheck, r.atRead, r.onLeader, r.bySecond); check != r.check || read != r.read {
				t.Errorf("takenBy = check %t, read %t; want check %t, read %t", check, read, r.check, r.read)
			}
		})
	}
}

// A contender told its write landed is lost where no copy on any member carries its name, alone or
// beside the other's; one told its write failed is never lost, and a name is matched whole.
func TestTheLostContenders(t *testing.T) {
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
func TestTheActingContenders(t *testing.T) {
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
func TestTheHoldersOnTheirAnswers(t *testing.T) {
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

//go:build odatrace

package lastseqfault

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/natsversion"
)

// The judge passes a declared harm only where the record of its answered ask names its kind, a
// patch's only while the hub's rule is set, and a minimum record's only under its release's page
// and while the rule's own Minimum passes its release; it fails a trial whose outcome differs from
// its declaration, either way. Each planted row below breaks one of those, beside a control that
// keeps it.
func TestLastSeqFaultTheJudge(t *testing.T) {
	envoy := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	control := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	lost := Outcome{Lost: true, Harm: true}
	all := []string{"two_holders", "skipped", "lost"}
	const answered, twoKinds, open, patched = "dispatch://EXAMPLE-1/ask/a", "dispatch://EXAMPLE-1/ask/b", "dispatch://EXAMPLE-1/ask/c", "dispatch://EXAMPLE-1/ask/d"
	const misKeyed = "https://example.invalid/the-fix"
	minimum, below := asks.ReleasePage("2.15.5"), asks.ReleasePage("2.15.4")
	release := natsversion.HubBuild{Version: "2.15.5", GitCommit: "abc1234"}
	records := map[string]asks.Ask{
		answered: {Answer: asks.AnswerDecline, Kinds: all},
		twoKinds: {Answer: asks.AnswerPatch, Kinds: []string{"two_holders", "skipped"}},
		open:     {Kinds: all},
		patched:  {Answer: asks.AnswerPatch, Kinds: all},
		minimum:  {Answer: asks.AnswerMinimum, Kinds: all, Build: release},
		below:    {Answer: asks.AnswerMinimum, Kinds: all, Build: natsversion.HubBuild{Version: "2.15.4", GitCommit: "def5678"}},
		misKeyed: {Answer: asks.AnswerMinimum, Kinds: all, Build: release},
	}
	set, unset, hold := natsversion.HubRule{Minimum: "2.15.5"}, natsversion.HubRule{}, natsversion.HubRule{Hold: true}
	patchedOnly := natsversion.HubRule{Patched: []natsversion.HubBuild{release}}
	refused := natsversion.HubRule{Minimum: "2.15.5", Refused: []string{"2.15.5"}}
	for _, c := range []struct {
		name  string
		run   Trial
		want  Expectation
		out   Outcome
		rule  *natsversion.HubRule
		fails string
	}{
		{name: "a harm against an answered patch passes while the hub's rule is set", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched}, out: lost},
		{name: "a harm against an answered patch passes under the release hold", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched}, out: lost, rule: &hold},
		{name: "a harm against an answered patch fails while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: patched}, out: lost, rule: &unset,
			fails: "while the hub's rule is unset"},
		{name: "a harm against a declined patch passes while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered}, out: lost, rule: &unset},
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
			want: Expectation{Harms: []string{"lost"}, Ask: minimum}, out: lost},
		{name: "a harm against a minimum record fails while the hub's rule is unset", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum}, out: lost, rule: &unset,
			fails: "does not pass"},
		{name: "a harm against a minimum record fails while the rule lists a patched build alone", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum}, out: lost, rule: &patchedOnly,
			fails: "does not pass"},
		{name: "a harm against a minimum record whose release is below the rule's minimum fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: below}, out: lost,
			fails: "does not pass"},
		{name: "a harm against a minimum record whose release the rule refuses fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: minimum}, out: lost, rule: &refused,
			fails: "does not pass"},
		{name: "a harm against a minimum record under another link than its release's page fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: misKeyed}, out: lost,
			fails: "is not its release's page"},
		{name: "harm Envoy's code shows and the case does not declare fails", run: envoy, out: lost,
			fails: "shows harm: lost, and the case expects no harm"},
		{name: "a declared harm Envoy's code no longer shows fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered}, out: Outcome{},
			fails: "shows no harm, and the case expects harm: lost"},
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
			found := strings.Join(problems(c.run, c.want, c.out, records, rule), "\n")
			switch {
			case c.fails == "" && found != "":
				t.Errorf("the judge fails it: %s", found)
			case c.fails != "" && !strings.Contains(found, c.fails):
				t.Errorf("the judge does not fail it for %q; it found: %q", c.fails, found)
			}
		})
	}
}

// A case's expectations take each harm of Envoy's code that the declared list names for its row,
// owner and shape, beside its own controls' expectations, and refuse a case whose own Expect names
// Envoy's code, a declared trial the case does not run, and a trial declared twice.
func TestLastSeqFaultTheExpectationsOfACase(t *testing.T) {
	const ask = "dispatch://EXAMPLE-1/ask/a"
	declare := func(row, shape string, fault Fault, placement Placement) asks.Declaration {
		return asks.Declaration{Row: row, Owner: "EXAMPLE-1", Shape: shape, Fault: string(fault), Placement: string(placement), Harms: []string{"lost"}, Ask: ask}
	}
	control := Trial{Fault: Transient, Placement: AfterReads, Variant: PlantedNoGate}
	c := Case{Row: "A9", Owner: "EXAMPLE-1", Shape: AfterLanding, Expect: map[Trial]Expectation{control: {None: "nothing to act on"}}}
	lasting := declare("A9", "after-landing", LeaderCopy, BeforeReads)

	got, err := c.expectations([]asks.Declaration{
		lasting,
		declare("A9", "before-landing", Transient, AfterReads),
		declare("A8", "after-landing", EveryCopy, BeforeReads),
	})
	want := map[Trial]Expectation{
		control: {None: "nothing to act on"},
		{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}: {Harms: []string{"lost"}, Ask: ask},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("expectations = %+v, %v; want %+v", got, err, want)
	}

	ownEnvoy := Case{Row: "A9", Owner: "EXAMPLE-1", Shape: AfterLanding, Expect: map[Trial]Expectation{
		{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}: {Harms: []string{"lost"}, Ask: ask},
	}}
	for _, r := range []struct {
		name     string
		c        Case
		declared []asks.Declaration
		err      string
	}{
		{"Envoy's code in the case's own Expect", ownEnvoy, nil, "harm of Envoy's code is declared in asks.Declared"},
		{"a declared trial the case does not run", c, []asks.Declaration{declare("A9", "after-landing", Transient, BeforeReads)}, "which is no trial of it"},
		{"a trial declared twice", c, []asks.Declaration{lasting, lasting}, "twice"},
	} {
		t.Run(r.name, func(t *testing.T) {
			if _, err := r.c.expectations(r.declared); err == nil || !strings.Contains(err.Error(), r.err) {
				t.Errorf("expectations answered %v, want an error naming %q", err, r.err)
			}
		})
	}
}

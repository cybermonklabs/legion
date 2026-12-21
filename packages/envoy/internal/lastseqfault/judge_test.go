//go:build odatrace

package lastseqfault

import (
	"strings"
	"testing"
)

// The judge passes a declared harm only where the record of its answered ask names its kind, and
// fails a trial whose outcome differs from its declaration, either way. Each planted row below
// breaks one of those, beside a control that keeps it.
func TestLastSeqFaultTheJudge(t *testing.T) {
	envoy := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: Envoy}
	control := Trial{Fault: LeaderCopy, Placement: BeforeReads, Variant: PlantedSuccess}
	lost := Outcome{Lost: true, Harm: true}
	const answered, twoKinds, open = "dispatch://EXAMPLE-1/ask/a", "dispatch://EXAMPLE-1/ask/b", "dispatch://EXAMPLE-1/ask/c"
	asks := map[string]Ask{
		answered: {Answer: AnswerDecline, Kinds: []string{"two_holders", "skipped", "lost"}},
		twoKinds: {Answer: AnswerPatch, Kinds: []string{"two_holders", "skipped"}},
		open:     {Kinds: []string{"two_holders", "skipped", "lost"}},
	}
	for _, c := range []struct {
		name  string
		run   Trial
		want  Expectation
		out   Outcome
		fails string
	}{
		{name: "a harm of a kind its answered ask's record names passes", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: answered}, out: lost},
		{name: "a harm of the third kind against a record naming two fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: twoKinds}, out: lost,
			fails: "names the kinds [two_holders skipped], not that one"},
		{name: "a harm against an ask with no record fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: AwaitingAnswer}, out: lost,
			fails: "which no record of an answered ask holds"},
		{name: "a harm against a record with no answer fails", run: envoy,
			want: Expectation{Harms: []string{"lost"}, Ask: open}, out: lost,
			fails: "whose record holds no answer"},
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
			found := strings.Join(problems(c.run, c.want, c.out, asks), "\n")
			switch {
			case c.fails == "" && found != "":
				t.Errorf("the judge fails it: %s", found)
			case c.fails != "" && !strings.Contains(found, c.fails):
				t.Errorf("the judge does not fail it for %q; it found: %q", c.fails, found)
			}
		})
	}
}

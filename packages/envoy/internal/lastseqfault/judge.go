package lastseqfault

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/natsversion"
)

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
		switch {
		case want.NoRead == "" && !out.FaultedTheRead:
			add("the faulted read met no read of the second writer's, so the control tested nothing: %v", out.FaultedCalls)
		case want.NoRead != "" && out.FaultedTheRead:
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

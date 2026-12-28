package lastseqfault

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/natsversion"
)

var harmNames = []string{"two_holders", "skipped", "lost"}

func shown(out Outcome) []string {
	var harms []string
	for i, ok := range []bool{out.TwoHolders, out.MessageSkipped, out.Lost} {
		if ok {
			harms = append(harms, harmNames[i])
		}
	}
	return harms
}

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

func landed(run Trial, out Outcome) bool {
	if out.WroteNothing {
		return false
	}
	if run.Fault == Transient {
		return out.FaultedTheCheck
	}
	return len(out.FaultedCalls) > 0
}

func observedOrder(first int, subject string, acked int) (Shape, string) {
	switch {
	case first == 0:
		return "", "the second writer neither read nor wrote"
	case first <= acked:
		return BeforeLanding, fmt.Sprintf("the second writer's first read or publish (%s, event %d) came before the first record's acknowledgement (event %d)", subject, first, acked)
	}
	return AfterLanding, fmt.Sprintf("the second writer's first read or publish (%s, event %d) came after the first record's acknowledgement (event %d)", subject, first, acked)
}

func takenBy(taken, atCheck, atRead, onLeader bool) (check, read bool) {
	if !taken {
		return false, false
	}
	return atCheck && onLeader, atRead
}

type standing struct {
	name   string
	landed bool
	gated  bool
	ok     bool
	why    string
}

func acting(variant Variant, contenders []standing) ([]string, map[string]string) {
	var names []string
	gates := map[string]string{}
	for _, who := range contenders {
		if !who.gated {
			continue
		}
		gates[who.name] = who.why
		if !who.landed || (!who.ok && variant != PlantedNoGate) {
			continue
		}
		names = append(names, who.name)
	}
	return names, gates
}

func heldOnAnswers(contenders []standing, bound string) string {
	var held []string
	for _, who := range contenders {
		if who.gated && who.landed {
			held = append(held, who.name)
		}
	}
	if len(held) < 2 {
		return ""
	}
	return fmt.Sprintf("%s were each told their writes landed, so each acts as the holder on that answer, by the bound: %s (both answers decide it, not an observed delivery)",
		strings.Join(held, " and "), bound)
}

func lost(stored map[string][]string, contenders []standing) []string {
	var gone []string
	for _, who := range contenders {
		if !who.landed {
			continue
		}
		found := false
		for _, copies := range stored {
			if slices.ContainsFunc(copies, func(c string) bool {
				_, owners, _ := strings.Cut(c, ":")
				return slices.Contains(strings.Split(owners, "+"), who.name)
			}) {
				found = true
			}
		}
		if !found {
			gone = append(gone, who.name)
		}
	}
	return gone
}

type rule int

const (
	// ruleShape: the trial's hook events show another shape than its case's.
	ruleShape rule = iota
	// ruleHubRuleInvalid: under Envoy's code, the hub's rule is one no release may carry.
	ruleHubRuleInvalid
	// ruleVariesNotLanded: Envoy's code is declared to vary, and the fault did not land.
	ruleVariesNotLanded
	// ruleVariesOtherKind: Envoy's code is declared to vary, and shows harm of a kind it does not
	// name.
	ruleVariesOtherKind
	// ruleEnvoyHarm: Envoy's code shows other harm than the case declares.
	ruleEnvoyHarm
	// ruleFixedBuild: harm of Envoy's code is declared, and the run's nats-server carries the fix.
	ruleFixedBuild
	// ruleAskUnrecorded: a declared harm's ask is one no record holds.
	ruleAskUnrecorded
	// ruleMinimumPage: a declared harm rests on a minimum record under another link than its
	// release's page.
	ruleMinimumPage
	// rulePatchNotHeld: in a row a service writes, a declared harm rests on a patch while the hub's
	// rule does not hold that service on a listed patched build.
	rulePatchNotHeld
	// ruleMinimumNotPassed: in a row a service writes, or once the hub's rule sets a minimum, a
	// declared harm rests on a minimum record whose release that minimum does not pass.
	ruleMinimumNotPassed
	// ruleAskUnanswered: a declared harm's record holds no answer of the person's.
	ruleAskUnanswered
	// ruleKindUnrecorded: a declared harm is of a kind its ask's record does not name.
	ruleKindUnrecorded
	// ruleCheckNotTaken: under the transient fault the second writer wrote, and the check did not
	// take the fault.
	ruleCheckNotTaken
	// ruleReadNotMet: the faulted read of a case whose second writer reads met no read.
	ruleReadNotMet
	// ruleReadMetNoRead: the faulted read of a case whose second writer makes no read met one.
	ruleReadMetNoRead
	// ruleReadCheckTook: the faulted read's failure was taken by the check.
	ruleReadCheckTook
	// ruleReadHarm: the faulted read shows other harm than its expectation.
	ruleReadHarm
	// ruleControlNoneHarmed: a control expected to show no harm shows harm.
	ruleControlNoneHarmed
	// ruleControlNoHarm: a control expected to show harm shows none.
	ruleControlNoHarm
	// ruleControlHarm: a control shows another kind of harm than it expects.
	ruleControlHarm
	// ruleNoShape: a case names no shape.
	ruleNoShape
	// ruleNoNamedOutcome: a case names no outcome of its owner's, or no source for it.
	ruleNoNamedOutcome
	// ruleCaseWriter: a case's writer is none of the four.
	ruleCaseWriter
	// ruleOwnEnvoy: a case's own Expect names Envoy's code.
	ruleOwnEnvoy
	// ruleOwnFaultedRead: a case's own Expect names the faulted read.
	ruleOwnFaultedRead
	// ruleDeclaredWriter: a declaration for the case's row names a writer that is none of the four.
	ruleDeclaredWriter
	// ruleDeclaredNoTrial: a declaration for the case names no trial of it.
	ruleDeclaredNoTrial
	// ruleDeclaredVaries: a declaration for the case varies with harms of its own or no file of
	// recorded runs.
	ruleDeclaredVaries
	// ruleDeclaredTwice: two declarations for the case name one trial.
	ruleDeclaredTwice
	// ruleExpectNoTrial: an expectation names no trial of the case.
	ruleExpectNoTrial
	// ruleExpectHarmName: an expectation names a harm that is none of harmNames.
	ruleExpectHarmName
	// ruleExpectNoneHarms: an expectation gives None and harms both.
	ruleExpectNoneHarms

	ruleCount
)

var ruleNames = [ruleCount]string{
	ruleShape:             "observed-shape",
	ruleHubRuleInvalid:    "hub-rule-invalid",
	ruleVariesNotLanded:   "varies-not-landed",
	ruleVariesOtherKind:   "varies-other-kind",
	ruleEnvoyHarm:         "envoy-harm",
	ruleFixedBuild:        "fixed-build",
	ruleAskUnrecorded:     "ask-unrecorded",
	ruleMinimumPage:       "minimum-page",
	rulePatchNotHeld:      "patch-not-held",
	ruleMinimumNotPassed:  "minimum-not-passed",
	ruleAskUnanswered:     "ask-unanswered",
	ruleKindUnrecorded:    "kind-unrecorded",
	ruleCheckNotTaken:     "check-not-taken",
	ruleReadNotMet:        "read-not-met",
	ruleReadMetNoRead:     "read-met-no-read",
	ruleReadCheckTook:     "read-check-took",
	ruleReadHarm:          "read-harm",
	ruleControlNoneHarmed: "control-none-harmed",
	ruleControlNoHarm:     "control-no-harm",
	ruleControlHarm:       "control-harm",
	ruleNoShape:           "no-shape",
	ruleNoNamedOutcome:    "no-named-outcome",
	ruleCaseWriter:        "case-writer",
	ruleOwnEnvoy:          "own-envoy",
	ruleOwnFaultedRead:    "own-faulted-read",
	ruleDeclaredWriter:    "declared-writer",
	ruleDeclaredNoTrial:   "declared-no-trial",
	ruleDeclaredVaries:    "declared-varies",
	ruleDeclaredTwice:     "declared-twice",
	ruleExpectNoTrial:     "expect-no-trial",
	ruleExpectHarmName:    "expect-harm-name",
	ruleExpectNoneHarms:   "expect-none-harms",
}

func (r rule) String() string { return ruleNames[r] }

type finding struct {
	rule rule
	text string
}

func (f *finding) Error() string { return f.text }

func problems(run Trial, want Expectation, out Outcome, records map[string]asks.Ask, hub natsversion.HubRule) []finding {
	var found []finding
	add := func(id rule, format string, args ...any) {
		found = append(found, finding{rule: id, text: fmt.Sprintf(format, args...)})
	}
	if out.ObservedShape != out.Shape {
		add(ruleShape, "under %s the case's shape is %q, and the trial ran %q: %s", run, out.Shape, out.ObservedShape, out.Order)
	}
	got, wanted := shown(out), sortedHarms(want.Harms)
	service := want.Writer != asks.WriterListener
	switch run.Variant {
	case Envoy:
		if err := hub.Invalid(); err != nil {
			add(ruleHubRuleInvalid, "under %s the hub's rule is one no release may carry: %v", run, err)
		}
		if len(want.Varies) > 0 {
			wanted = sortedHarms(want.Varies)
			if !landed(run, out) {
				add(ruleVariesNotLanded, "under %s the case declares Envoy's code varies, and the fault did not land: %v", run, out.FaultedCalls)
			}
			if extra := slices.DeleteFunc(slices.Clone(got), func(h string) bool { return slices.Contains(wanted, h) }); len(extra) > 0 {
				add(ruleVariesOtherKind, "under %s Envoy's code shows %s, and the case declares it varies between no harm and %s: %s", run, harmText(got), harmText(wanted), out.Interpreted)
			}
		} else if !slices.Equal(got, wanted) {
			add(ruleEnvoyHarm, "under %s Envoy's code shows %s, and the case expects %s: %s", run, harmText(got), harmText(wanted), out.Interpreted)
		}
		if fixed := fixedBuild(natsversion.HubBuild{Version: out.NATSServer, GitCommit: out.NATSCommit}, hub, records); len(wanted) > 0 && fixed != "" {
			linked := out.NATSServer
			if out.NATSCommit != "" {
				linked += " at commit " + out.NATSCommit
			}
			add(ruleFixedBuild, "under %s the case declares %s from Envoy's code, and the run's nats-server %s is %s, a build with the fix, which has no harm to declare", run, harmText(wanted), linked, fixed)
		}
		if ask, recorded := records[want.Ask]; len(wanted) > 0 {
			ask.Answer = strings.ToLower(ask.Answer)
			switch {
			case !recorded:
				add(ruleAskUnrecorded, "the case expects %s from Envoy's code under %s against the ask %q, which no record of an answered ask holds", harmText(wanted), run, want.Ask)
			case ask.Answer == asks.AnswerMinimum && want.Ask != asks.ReleasePage(ask.Build.Version):
				add(ruleMinimumPage, "the case expects %s from Envoy's code under %s against the minimum record %q, which is not its release's page %q", harmText(wanted), run, want.Ask, asks.ReleasePage(ask.Build.Version))
			case service && ask.Answer == asks.AnswerPatch && (len(hub.Patched) == 0 || !slices.Contains(hub.Hold, natsversion.Service(want.Writer))):
				add(rulePatchNotHeld, "the case expects %s from Envoy's code under %s in a row %s writes against the ask %q, answered %q, while the hub's rule does not hold %s on a listed patched build", harmText(wanted), run, want.Writer, want.Ask, ask.Answer, want.Writer)
			case (service || hub.Minimum != "") && ask.Answer == asks.AnswerMinimum && !(natsversion.HubRule{Minimum: hub.Minimum, Refused: hub.Refused}).Passes(ask.Build):
				add(ruleMinimumNotPassed, "the case expects %s from Envoy's code under %s in a row %s writes against the minimum record %q, whose release %q the hub's rule's minimum %q does not pass", harmText(wanted), run, want.Writer, want.Ask, ask.Build.Version, hub.Minimum)
			case ask.Answer != asks.AnswerDecline && ask.Answer != asks.AnswerPatch && ask.Answer != asks.AnswerMinimum:
				add(ruleAskUnanswered, "the case expects %s from Envoy's code under %s against the ask %q, whose record holds no answer of the person's (%q)", harmText(wanted), run, want.Ask, ask.Answer)
			}
			for _, h := range wanted {
				if recorded && !slices.Contains(ask.Kinds, h) {
					add(ruleKindUnrecorded, "the case expects harm of kind %s from Envoy's code under %s, and the record of its ask %q names the kinds %v, not that one", h, run, want.Ask, ask.Kinds)
				}
			}
		}
		if run.Fault == Transient && !out.FaultedTheCheck && !out.WroteNothing {
			add(ruleCheckNotTaken, "the transient fault was not taken by the expected-last-subject-sequence check: %v", out.FaultedCalls)
		}
	case FaultedRead:
		switch {
		case want.NoRead == "" && !out.FaultedTheRead:
			add(ruleReadNotMet, "the faulted read met no read of the second writer's, so the control tested nothing: %v", out.FaultedCalls)
		case want.NoRead != "" && out.FaultedTheRead:
			add(ruleReadMetNoRead, "the case says its second writer makes no read the faulted read can meet (%s), and one met it: %v", want.NoRead, out.FaultedCalls)
		}
		if out.FaultedTheCheck {
			add(ruleReadCheckTook, "the control put the fault on the read of a message get, and the check took it all the same: %v", out.FaultedCalls)
		}
		if !slices.Equal(got, wanted) {
			add(ruleReadHarm, "the faulted read shows %s, and the case expects %s: %s", harmText(got), harmText(wanted), out.Interpreted)
		}
	default:
		switch {
		case want.None != "" && out.Harm:
			add(ruleControlNoneHarmed, "the case expects no harm from the control under %s (%s), and it shows %s: %s", run, want.None, harmText(got), out.Interpreted)
		case want.None == "" && !out.Harm:
			add(ruleControlNoHarm, "the control shows no harm under %s, so the case cannot fail: %s", run, out.Interpreted)
		case len(wanted) > 0 && !slices.Equal(got, wanted):
			add(ruleControlHarm, "the control shows %s under %s, and the case expects %s: %s", harmText(got), run, harmText(wanted), out.Interpreted)
		}
	}
	return found
}

func fixedBuild(build natsversion.HubBuild, hub natsversion.HubRule, records map[string]asks.Ask) string {
	if build.GitCommit != "" && slices.Contains(hub.Patched, build) {
		return "the hub rule's listed patched build " + build.Version + " at " + build.GitCommit
	}
	release := natsversion.HubBuild{Version: build.Version}
	if hub.Minimum != "" {
		if (natsversion.HubRule{Minimum: hub.Minimum}).Passes(release) {
			return "at or above the hub rule's minimum " + hub.Minimum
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

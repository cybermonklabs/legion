package lastseqfault

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/lastseqfault/window"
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

// observedOrder is the shape a trial ran, and that order in words, from its hook events: first is
// the number of the second writer's first read or publish after the harness started it, 0 where it
// made none, since the hook events count from 1, and subject is that publish's subject; acked is
// the events' count when the first record's write was acknowledged. One at or before the
// acknowledgement is the before-landing order, one after it the after-landing order. A read is a
// publish too: a request to the server.
func observedOrder(first int, subject string, acked int) (Shape, string) {
	switch {
	case first == 0:
		return "", "the second writer neither read nor wrote"
	case first <= acked:
		return BeforeLanding, fmt.Sprintf("the second writer's first read or publish (%s, event %d) came before the first record's acknowledgement (event %d)", subject, first, acked)
	}
	return AfterLanding, fmt.Sprintf("the second writer's first read or publish (%s, event %d) came after the first record's acknowledgement (event %d)", subject, first, acked)
}

// takenBy is who took a failure the run armed: check where the expected-last-subject-sequence
// check took it on the stream leader's member, read where the read of a message get by subject
// took it on any member. taken is whether any load took it, and atCheck, atRead and onLeader where
// that load was: the check's point, the read's point, and the leader's member.
func takenBy(taken, atCheck, atRead, onLeader bool) (check, read bool) {
	if !taken {
		return false, false
	}
	return atCheck && onLeader, atRead
}

// A standing is what a run's outcome reads of one contender once the fault cleared: its name,
// whether it was told its write landed or the planted change read it so (landed), whether it has a
// Gate (gated), and what that Gate answered (ok, why).
type standing struct {
	name   string
	landed bool
	gated  bool
	ok     bool
	why    string
}

// acting are the contenders that act as the record's holder once the fault cleared, and what each
// contender's Gate answered: each contender with a Gate that was told its write landed and, but
// for the PlantedNoGate control, whose Gate lets it act. A contender told its write failed is asked
// too, since its record can stand all the same, and its answer is recorded. A contender with no
// Gate writes a record no writer acts on as its holder, so it neither acts nor has an answer.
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

// heldOnAnswers is why two contenders acted as the record's holder in one interval on their writes'
// answers, "" where fewer than two did: each contender with a Gate that was told its write landed
// acts as the holder on that answer for as long as the case's bound says (Case.Bound). The two
// answers decide it, not a delivery the run observed, since a read of the record is answered by
// whichever copy the read reaches. A contender with no Gate writes a record no writer acts on as
// its holder, so its write's answer holds nothing.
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

// lost is the contenders told their write landed whose name no copy on any member carries, stored
// being each member's copies as Outcome.Stored records them.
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

// A rule is one refusal of the judge (problems) or of a case's expectations (Case.expectations),
// which names it, so that a test holds each one by its id.
type rule int

const (
	// ruleShape: the trial's hook events show another shape than its case's.
	ruleShape rule = iota
	// ruleHubRuleInvalid: under Envoy's code, the hub's rule is one no release may carry.
	ruleHubRuleInvalid
	// ruleVariesNotLanded: Envoy's code is declared to vary, and its second writer wrote nothing,
	// so no fault met a write.
	ruleVariesNotLanded
	// ruleVariesOtherKind: Envoy's code is declared to vary, and shows harm of a kind it does not
	// name.
	ruleVariesOtherKind
	// ruleEnvoyHarm: Envoy's code shows other harm than the case declares, or, on build (1), any
	// harm.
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
	// ruleNotLanded: Envoy's second writer made a call, and no load of its call on a subject it
	// reads failed; under the transient fault the check did not take the fault.
	ruleNotLanded
	// ruleSecondSucceeded: on a build with the fix, Envoy's second writer wrote and was answered
	// success.
	ruleSecondSucceeded
	// ruleAnswerMissing: the trial's record lacks a contender's answer.
	ruleAnswerMissing
	// ruleAnnouncedRelease: the trial's servers announce another release than its build runs: the
	// head's release on the first build, build (2)'s on build (2).
	ruleAnnouncedRelease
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
	// ruleControlsNotShown: on a build without the fix, no planted control of the case shows the
	// harm the case names (Case.ControlsShow).
	ruleControlsNotShown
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
	// ruleEveryBuildNoNone: an expectation marks a control to show no harm on every build and
	// gives no None.
	ruleEveryBuildNoNone
	// ruleControlNoKind: a planted control of the case states neither the kind of harm its plant
	// produces nor None.
	ruleControlNoKind
	// ruleControlsShow: a case's ControlsShow is none of harmNames, or is missing while a control
	// states a harm, or is given while every control shows none.
	ruleControlsShow
	// ruleReadsNoSubject: a case's Reads do not hold its record's subject.
	ruleReadsNoSubject

	ruleCount
)

// ruleNames name each rule, as a test of it does.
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
	ruleNotLanded:         "fault-not-landed",
	ruleSecondSucceeded:   "second-succeeded-on-a-fixed-build",
	ruleAnswerMissing:     "answer-missing",
	ruleAnnouncedRelease:  "announced-release",
	ruleReadNotMet:        "read-not-met",
	ruleReadMetNoRead:     "read-met-no-read",
	ruleReadCheckTook:     "read-check-took",
	ruleReadHarm:          "read-harm",
	ruleControlNoneHarmed: "control-none-harmed",
	ruleControlNoHarm:     "control-no-harm",
	ruleControlHarm:       "control-harm",
	ruleControlsNotShown:  "controls-not-shown",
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
	ruleEveryBuildNoNone:  "every-build-no-none",
	ruleControlNoKind:     "control-no-kind",
	ruleControlsShow:      "controls-show",
	ruleReadsNoSubject:    "reads-no-subject",
}

func (r rule) String() string { return ruleNames[r] }

// A finding is one rule a run's outcome (problems) or a case (Case.expectations) breaks, and the
// words that say how.
type finding struct {
	rule rule
	text string
}

func (f *finding) Error() string { return f.text }

// problems are the ways the run's outcome is not its expectation, with the records of answers in
// records and the hub's rule hub, none where it is, each finding naming the rule it breaks.
// Envoy's code shows exactly the harms declared, or, in a trial declared to vary, no harm or harm
// of the kinds it names once its fault landed (landed); either way the kinds are declared harms,
// and every rule below holds them. The record holds each kind. In a row a service writes, a harm
// declared against a patch stands only while hub holds that service on a listed patched build
// (natsversion.HubRule.Hold), and one against a minimum record only while hub's Minimum is set and
// passes the record's release, a patched build alone counting for nothing: until then that
// service's check keeps no hub without the fix from serving. A row only the listener writes holds
// no service, so it needs no rule while no minimum is set; once one is, its declaration against a
// minimum record fails too where the minimum does not pass the record's release, below it or
// refused. A rule no release may carry (natsversion.HubRule.Invalid) fails every trial of Envoy's
// code. And at a build with the fix, by the nats-server the run itself linked (Outcome.NATSServer
// and Outcome.NATSCommit) and never by a record's release, every declared harm fails: a patched
// build hub lists, a release at or above hub's Minimum, or, while it has none, at or above the
// release of a minimum record in records (fixedBuild). On build (1) of the two-build window
// (window.BuildLinked) no declaration applies (onBuild), so any harm of Envoy's code fails there;
// build (2) (window.BuildWithoutFix) is never a build with the fix, so the declarations apply
// there with no regression rule. On every build with the fix, Envoy's second writer that wrote may
// not be answered success, and a planted control may show harm or not, but for one marked to show
// none on every build (Expectation.EveryBuild); on any other build each control shows the kind it
// states, or none where it gives None. Every trial of Envoy's code whose second writer made a call
// shows the fault landing on that call (landed). Every trial, a control's too, fails where its
// hook events show it ran another shape than its case's (Outcome.ObservedShape), where its record
// lacks a contender's answer, and where its servers announce another release than its build runs
// (announcedRelease).
func problems(run Trial, want Expectation, out Outcome, records map[string]asks.Ask, hub natsversion.HubRule) []finding {
	var found []finding
	add := func(id rule, format string, args ...any) {
		found = append(found, finding{rule: id, text: fmt.Sprintf(format, args...)})
	}
	if out.ObservedShape != out.Shape {
		add(ruleShape, "under %s the case's shape is %q, and the trial ran %q: %s", run, out.Shape, out.ObservedShape, out.Order)
	}
	for _, name := range []string{out.FirstContender, out.SecondContender} {
		if answer := out.Answers[name]; answer == "" || answer == noAnswer {
			add(ruleAnswerMissing, "under %s the trial's record lacks the answer of %s, and each trial's record holds both contenders' answers: %v", run, name, out.Answers)
		}
	}
	if release, whose := announcedRelease(out); out.NATSServer != release {
		add(ruleAnnouncedRelease, "under %s the trial's servers announce %q, and %s", run, out.NATSServer, whose)
	}
	fixed := fixedBuild(out, hub, records)
	want = onBuild(run, want, out.Build)
	got, wanted := shown(out), sortedHarms(want.Harms)
	service := want.Writer != asks.WriterListener
	switch run.Variant {
	case Envoy:
		if err := hub.Invalid(); err != nil {
			add(ruleHubRuleInvalid, "under %s the hub's rule is one no release may carry: %v", run, err)
		}
		if len(want.Varies) > 0 {
			wanted = sortedHarms(want.Varies)
			if out.WroteNothing {
				add(ruleVariesNotLanded, "under %s the case declares Envoy's code varies, and the fault did not land: its second writer wrote nothing, so no fault met a write", run)
			}
			if extra := slices.DeleteFunc(slices.Clone(got), func(h string) bool { return slices.Contains(wanted, h) }); len(extra) > 0 {
				add(ruleVariesOtherKind, "under %s Envoy's code shows %s, and the case declares it varies between no harm and %s: %s", run, harmText(got), harmText(wanted), out.Interpreted)
			}
		} else if !slices.Equal(got, wanted) && out.Build == window.BuildLinked {
			add(ruleEnvoyHarm, "under %s Envoy's code shows %s on build (1), %s, where no declaration applies: %s", run, harmText(got), fixed, out.Interpreted)
		} else if !slices.Equal(got, wanted) {
			add(ruleEnvoyHarm, "under %s Envoy's code shows %s, and the case expects %s: %s", run, harmText(got), harmText(wanted), out.Interpreted)
		}
		if len(wanted) > 0 && fixed != "" {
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
		if !out.WroteNothing && !landed(run, out) {
			add(ruleNotLanded, "under %s the fault did not land on a call of Envoy's second writer %s, which made one: no failed load of a subject it reads (%v) by its own client, and under the transient fault the check must take it (taken: %t); the record's failed loads: %v",
				run, out.SecondContender, out.Reads, out.FaultedTheCheck, out.FaultedCalls)
		}
		if fixed != "" && !out.WroteNothing && out.Answers[out.SecondContender] == "success" {
			add(ruleSecondSucceeded, "under %s Envoy's second writer %s wrote and was answered success, and the run's nats-server is %s, which refuses a write whose check met the fault: no guarded writer may answer success there", run, out.SecondContender, fixed)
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
		case want.None != "" && out.Harm && (fixed == "" || want.EveryBuild):
			on := ""
			if fixed != "" {
				on = ", where the run's nats-server is " + fixed + ", on every build"
			}
			add(ruleControlNoneHarmed, "the case expects no harm from the control under %s%s (%s), and it shows %s: %s", run, on, want.None, harmText(got), out.Interpreted)
		case fixed != "":
		case want.None == "" && !out.Harm:
			add(ruleControlNoHarm, "the control shows no harm under %s, so the case cannot fail: %s", run, out.Interpreted)
		case len(wanted) > 0 && !slices.Equal(got, wanted):
			add(ruleControlHarm, "the control shows %s under %s, and the case expects %s: %s", harmText(got), run, harmText(wanted), out.Interpreted)
		}
	}
	return found
}

// noAnswer is a contender's answer, as the outcome records it, where its write never returned.
const noAnswer = "no answer"

// onBuild is want as it applies on build, the run's build value: on build (1) every declaration
// applies to build (2) only, so Envoy's code expects no harm there, whatever asks.Declared says.
func onBuild(run Trial, want Expectation, build string) Expectation {
	if run.Variant == Envoy && build == window.BuildLinked {
		return Expectation{Writer: want.Writer}
	}
	return want
}

// landed is whether the run's fault landed on a call of the second writer's: a failed load of a
// subject the case's writer reads (Outcome.Reads) by that writer's own client, which under the
// transient fault is the expected-last-subject-sequence check's that took the fault on the leader.
// A writer that wrote nothing made no such call, so no fault landed on one.
func landed(run Trial, out Outcome) bool {
	if out.WroteNothing || run.Fault == Transient && !out.FaultedTheCheck {
		return false
	}
	return slices.ContainsFunc(out.FaultedCalls, func(call FaultedCall) bool {
		return call.Client != "" && call.Client == out.SecondContender && slices.Contains(out.Reads, call.Subject)
	})
}

// announcedRelease is the release out's servers must announce, and whose it is in words. Build (2)
// announces the release it runs: the module version forced-order.sh names, or, where that names the
// cut whose member build (2) reverses, the cut's VERSION, the head's release. The first build,
// build (1) or the one build outside the window, announces the head's release (Outcome.HeadRelease),
// which catches a raise that no file names; the release alone is compared, since a hooked build
// announces no git_commit.
func announcedRelease(out Outcome) (string, string) {
	switch {
	case out.Build == window.BuildWithoutFix && out.NATSCommit == "":
		return strings.TrimPrefix(out.NATSVersion, "v"), "build (2) runs " + out.NATSVersion
	case out.Build == window.BuildWithoutFix:
		return out.HeadRelease, "build (2) reverses the fix's member in the cut " + out.NATSCommit + ", whose VERSION is the head's release " + out.HeadRelease
	}
	return out.HeadRelease, "the head's release, which the first build's servers announce, is " + out.HeadRelease
}

// fixedBuild names how out's build carries the fix, "" where it does not. Build (1) of the
// two-build window carries it by its build value, whatever hub lists, and build (2) never does: it
// is the release it runs, unlisted. Otherwise the nats-server the run linked (Outcome.NATSServer
// and Outcome.NATSCommit) carries it as a patched build hub lists, by version and commit both; at
// or above hub's Minimum where it is set; and otherwise at or above the release of any minimum
// record in records, a shipped fix the hub's rule has not taken as its minimum yet.
func fixedBuild(out Outcome, hub natsversion.HubRule, records map[string]asks.Ask) string {
	switch out.Build {
	case window.BuildLinked:
		return "build (1) of the two-build window (" + window.EnvBuild + "=" + window.BuildLinked + "), a build with the fix whatever the list of patched builds says"
	case window.BuildWithoutFix:
		return ""
	}
	build := natsversion.HubBuild{Version: out.NATSServer, GitCommit: out.NATSCommit}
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

// controlsProblems are the ways c's trials, by their outcomes outs, do not show together the harm
// c names for its planted controls (Case.ControlsShow): on a build without the fix, where each
// control must show the kind its plant produces, no planted control shows that harm. Each control
// states its own kind, and only together must they show c's. A case that needs no control, and the
// trials of a build with the fix (fixedBuild), where a control is free, have none.
func controlsProblems(c Case, outs []Outcome, records map[string]asks.Ask, hub natsversion.HubRule) []finding {
	if c.ControlsShow == "" {
		return nil
	}
	var seen []string
	for _, out := range outs {
		run := Trial{Fault: out.Fault, Placement: Placement(out.Placement), Variant: Variant(out.Variant)}
		if (run.Variant != PlantedSuccess && run.Variant != PlantedNoGate) || fixedBuild(out, hub, records) != "" {
			continue
		}
		harms := shown(out)
		if slices.Contains(harms, c.ControlsShow) {
			return nil
		}
		seen = append(seen, run.String()+": "+harmText(harms))
	}
	if len(seen) == 0 {
		return nil
	}
	return []finding{{rule: ruleControlsNotShown, text: fmt.Sprintf("no planted control of row %s's case shows %s, the harm its controls must show together on a build without the fix: %s",
		c.Row, c.ControlsShow, strings.Join(seen, "; "))}}
}

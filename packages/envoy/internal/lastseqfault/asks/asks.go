// Package asks holds, as plain data that builds without the fault build's tag, the person's answers
// on a patched server for harm Envoy's code shows under nats-server 2.15.4's LoadLastSeq fault, and
// the harm each fault case declares against them: what a service's check reads at release time,
// and what package lastseqfault judges each trial of Envoy's code against.
package asks

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/natsversion"
)

// An Ask is the record of the person's answer to a question on a patched server for harm Envoy's
// code shows: the answer, AnswerDecline or AnswerPatch, and the kinds of harm the question names,
// of "two_holders", "skipped" and "lost". A NATS release that carries the fix stands where an
// answered patch does once the services' check takes it as its minimum: its record, the shipped-fix
// record of its release line, holds AnswerMinimum, all three kinds, Build, that release as its INFO
// names it, Line and FirstFixed, and a line has one such record at most (Invalid). It answers for
// harm on a nats-server of its own line alone. A patch or a
// minimum record holds a service only through a row a service writes (Declaration.Writer): in such
// a row a patch declares nothing while the hub's rule does not check that service
// (natsversion.CurrentHubRule, HubRule.SetFor), and a minimum record nothing unless the rule's
// Minimum is set and passes Build, since until then that service's check keeps no hub without the
// fix from serving. A row only the listener writes holds no service, and needs no rule while no
// minimum is set; once one is, its declaration against a minimum record fails too unless the
// Minimum passes Build.
type Ask struct {
	Answer string
	Kinds  []string
	Build  natsversion.HubBuild
	// Services are the services whose declarations on build (2), the hooked build without the fix
	// that the merge group runs beside the linked release in the two-build window, an answered ask
	// covers: the pull request that first lists a cut carrying the fix writes them, and each later
	// pull request that declares a service's harm there adds that service.
	Services []natsversion.Service
	// Line is a shipped-fix record's release line, its major and minor version, such as "2.15",
	// and FirstFixed the version of the first published release of that line that carries the fix,
	// never a pre-release. A record of another answer names neither.
	Line, FirstFixed string
}

// The answers a record of Asks holds, matched without regard to case, since Dispatch's option
// labels are capitalized ("Patch", "Decline a patch"). AwaitingAnswer is the link a harm declares
// while its ask is not answered: Asks records no such ask, so the trial that shows the harm fails.
const (
	AnswerDecline  = "decline a patch"
	AnswerPatch    = "patch"
	AnswerMinimum  = "the check's minimum"
	AwaitingAnswer = "awaiting the person's answer"
)

// patchAsk is the ask on a patched server for the harm of rows A2 and A4.
const patchAsk = "dispatch://INFRA-6722/ask/05d70186-8237-4721-aa49-87d434640ece"

// Asks are the records a declared harm rests on, by link: an answered ask by its Dispatch link
// (dispatch://INFRA-6722/ask/<id>), and a minimum record by its release's page (ReleasePage). The
// pull request that first declares a harm against a record copies it from Dispatch, whichever issue
// owns the harm, since the fault cases cannot read Dispatch. A row whose harm is of a kind a record
// names declares that harm against its link.
var Asks = map[string]Ask{
	patchAsk: {Answer: AnswerPatch, Kinds: []string{"two_holders", "skipped", "lost"}},
}

// ReleasePage is the link of the minimum record whose release is version: its NATS release's page.
func ReleasePage(version string) string {
	return "https://github.com/nats-io/nats-server/releases/tag/v" + version
}

// Invalid is why records do not keep the form of Asks, or nil. A shipped-fix record, the record of
// AnswerMinimum, names its release line as a major and minor version (Line) and, as FirstFixed, a
// published release of that line, never a pre-release such as an -RC build, and a line has one
// shipped-fix record at most, since a release is judged by its own line's record alone. A record
// of another answer names no line and no first fixed release, and the services a record names are
// each one of the hub's.
func Invalid(records map[string]Ask) error {
	shippedFix := map[string]string{}
	for _, link := range slices.Sorted(maps.Keys(records)) {
		ask := records[link]
		if i := slices.IndexFunc(ask.Services, func(s natsversion.Service) bool { return !s.Known() }); i >= 0 {
			return fmt.Errorf("the record %q names %q among its services, which is none of the hub's services", link, ask.Services[i])
		}
		if !strings.EqualFold(ask.Answer, AnswerMinimum) {
			if ask.Line != "" || ask.FirstFixed != "" {
				return fmt.Errorf("the record %q, answered %q, names the release line %q and the first fixed release %q, which only a shipped-fix record names", link, ask.Answer, ask.Line, ask.FirstFixed)
			}
			continue
		}
		if major, minor, _, prerelease, ok := natsversion.Parse(ask.Line + ".0"); !ok || prerelease || fmt.Sprintf("%d.%d", major, minor) != ask.Line {
			return fmt.Errorf("the shipped-fix record %q names no release line, a major and minor version such as \"2.15\" (Line %q)", link, ask.Line)
		}
		major, minor, _, prerelease, ok := natsversion.Parse(ask.FirstFixed)
		switch {
		case !ok:
			return fmt.Errorf("the shipped-fix record %q names %q as its first fixed release, which is no release version", link, ask.FirstFixed)
		case prerelease:
			return fmt.Errorf("the shipped-fix record %q names the pre-release %q as its first fixed release, which only a published release can be", link, ask.FirstFixed)
		case fmt.Sprintf("%d.%d", major, minor) != ask.Line:
			return fmt.Errorf("the shipped-fix record %q names %q as its first fixed release, which is not on its line %s", link, ask.FirstFixed, ask.Line)
		}
		if other, ok := shippedFix[ask.Line]; ok {
			return fmt.Errorf("the records %q and %q are two shipped-fix records of line %s, which has one at most", other, link, ask.Line)
		}
		shippedFix[ask.Line] = link
	}
	return nil
}

// A Declaration is harm of Envoy's code that a fault case declares: the case's row, owner and the
// writer of the row (WriterListener, WriterCatchUp, WriterFanOut or WriterRoleService), its shape,
// the trial's fault and placement (empty for the transient fault), the harms, and the link of the
// record of Asks it rests on.
//
// A trial whose outcome varies inside nats-server from run to run declares Varies in place of
// Harms: the kinds of harm it may show, any of which, or none, passes once its fault landed. Its
// kinds are declared harms under every rule a Harms entry meets. SeenIn names the file, under this
// package's testdata/seen, that holds the fault report's lines of two recorded runs of the trial
// at one head, one with harm of a kind Varies names and one with none; a test of this package
// fails a declaration whose file does not.
type Declaration struct {
	Row, Owner, Writer, Shape, Fault, Placement string
	Harms                                       []string
	Varies                                      []string
	SeenIn                                      string
	Ask                                         string
}

// The writers of a row: Envoy's listener, which writes A1 to A4 today, and the three services that
// serve only behind the hub check (bus.HubGate), each by the name the hub's rule holds it under.
const (
	WriterListener    = "listener"
	WriterCatchUp     = string(natsversion.ServiceCatchUp)
	WriterFanOut      = string(natsversion.ServiceFanOut)
	WriterRoleService = string(natsversion.ServiceRoleService)
)

// Declared is every harm of Envoy's code that a fault case declares. A trial of Envoy's code that
// shows harm passes only as one of these, against an answered record that names each harm's kind.
var Declared = []Declaration{
	// Row A2, a claim's handover record (INFRA-7052), after landing: under every fault the
	// successor's handover record lands over the first, and no pass copies role messages 3 and 4.
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "leader-copy", Placement: "after-reads", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "every-copy", Placement: "before-reads", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "every-copy", Placement: "after-reads", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "transient", Placement: "", Harms: []string{"skipped"}, Ask: patchAsk},
	// Row A4, a role's claim (INFRA-7052): the second claim's write lands over the first. Under the
	// leader-copy fault, and before the landing under the transient fault, both sessions are told
	// their claims landed, so both act as the holder until the first session's renewal finds its
	// claim replaced.
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"two_holders", "lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "every-copy", Placement: "before-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "leader-copy", Placement: "after-reads", Harms: []string{"two_holders", "lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "every-copy", Placement: "after-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "transient", Placement: "", Harms: []string{"two_holders", "lost"}, Ask: patchAsk},
}

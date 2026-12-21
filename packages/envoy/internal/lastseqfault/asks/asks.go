// Package asks holds, as plain data that builds without the fault build's tag, the person's answers
// on a patched server for harm Envoy's code shows under nats-server 2.15.4's LoadLastSeq fault, and
// the harm each fault case declares against them: what a service's check reads at release time,
// and what package lastseqfault judges each trial of Envoy's code against.
package asks

import "github.com/sjawhar/envoy/natsversion"

// An Ask is the record of the person's answer to a question on a patched server for harm Envoy's
// code shows: the answer, AnswerDecline or AnswerPatch, and the kinds of harm the question names,
// of "two_holders", "skipped" and "lost". A NATS release that carries the fix stands where an
// answered patch does once the services' check takes it as its minimum: its record holds
// AnswerMinimum, all three kinds, and Build, that release as its INFO names it. A patch or a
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

// patchAsk is the ask on a patched server for the harm of rows A2 and A4, and of fan-out's rows.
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
	// Row A4, a role's claim (INFRA-7052): the second claim's write lands over the first.
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "every-copy", Placement: "before-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "leader-copy", Placement: "after-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "every-copy", Placement: "after-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "transient", Placement: "", Harms: []string{"lost"}, Ask: patchAsk},
	// Row C1, a partition's owner key (INFRA-8633), before landing: under a lasting fault the second
	// replica's batch, which read the key and the checkpoint absent, creates the key over the
	// first's record, which no member keeps.
	{Row: "C1", Owner: "INFRA-8633", Writer: WriterFanOut, Shape: "before-landing", Fault: "leader-copy", Placement: "after-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "C1", Owner: "INFRA-8633", Writer: WriterFanOut, Shape: "before-landing", Fault: "every-copy", Placement: "after-reads", Harms: []string{"lost"}, Ask: patchAsk},
}

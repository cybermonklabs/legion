package asks

import "github.com/sjawhar/envoy/natsversion"

type Ask struct {
	Answer string
	Kinds  []string
	Build  natsversion.HubBuild
}

const (
	AnswerDecline  = "decline a patch"
	AnswerPatch    = "patch"
	AnswerMinimum  = "the check's minimum"
	AwaitingAnswer = "awaiting the person's answer"
)

const patchAsk = "dispatch://INFRA-6722/ask/05d70186-8237-4721-aa49-87d434640ece"

var Asks = map[string]Ask{
	patchAsk: {Answer: AnswerPatch, Kinds: []string{"two_holders", "skipped", "lost"}},
}

func ReleasePage(version string) string {
	return "https://github.com/nats-io/nats-server/releases/tag/v" + version
}

type Declaration struct {
	Row, Owner, Writer, Shape, Fault, Placement string
	Harms                                       []string
	Varies                                      []string
	SeenIn                                      string
	Ask                                         string
}

const (
	WriterListener    = "listener"
	WriterCatchUp     = string(natsversion.ServiceCatchUp)
	WriterFanOut      = string(natsversion.ServiceFanOut)
	WriterRoleService = string(natsversion.ServiceRoleService)
)

var Declared = []Declaration{
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "leader-copy", Placement: "after-reads", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "every-copy", Placement: "before-reads", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "every-copy", Placement: "after-reads", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A2", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "transient", Placement: "", Harms: []string{"skipped"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "leader-copy", Placement: "before-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "after-landing", Fault: "every-copy", Placement: "before-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "leader-copy", Placement: "after-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "every-copy", Placement: "after-reads", Harms: []string{"lost"}, Ask: patchAsk},
	{Row: "A4", Owner: "INFRA-7052", Writer: WriterListener, Shape: "before-landing", Fault: "transient", Placement: "", Harms: []string{"two_holders", "lost"}, Ask: patchAsk},
}

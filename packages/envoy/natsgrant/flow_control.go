package natsgrant

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// flowControlForms are the two subjects on which a client could answer the flow control of a
// consumer of the context records' bucket (native.ContextRecordsBucket), each a deny every client
// identity takes once its publish allow overlaps it: the local form, and the form nats-server
// v2.15.4 writes with the domain token _ for a server that sets no JetStream domain, which no hub
// this repository renders sets (core.ChartJetStreamDomainRefusal). They both select the grants
// that take the deny and are the entries the deny writes; every other reader takes a copy
// (FlowControlDenyForms) or asks OverlapsFlowControlForm.
var flowControlForms = [...]string{
	jsFlow + kvStream + native.ContextRecordsBucket + ".>",
	jsFlow + "_.*." + kvStream + native.ContextRecordsBucket + ".>",
}

// FlowControlDenyForms is a fresh copy of the two flow-control forms every overlapping grant denies.
func FlowControlDenyForms() []string {
	return slices.Clone(flowControlForms[:])
}

// OverlapsFlowControlForm reports whether some subject matches both subject and a flow-control
// form (SubjectsOverlap), so a grant that allows subject could answer that flow control. A
// crossing row that spells the domain token as * is judged against the _ forms as any other
// subject is.
func OverlapsFlowControlForm(subject string) bool {
	return slices.ContainsFunc(flowControlForms[:], func(form string) bool { return SubjectsOverlap(subject, form) })
}

// WithFlowControlDeny is p with each flow-control form its publish deny lacks added after the
// entries it holds, when its publish allow overlaps either form or is empty, which allows every
// subject; otherwise it is p unchanged. It adds each form once and keeps every entry p holds, so a
// grant a derived builder sends through it again comes back as it was. Every grant this package
// builds goes through it but HeldAPI's, which keeps the denies of the grant it is given (built).
// It returns a deny list of its own, so p's is never changed.
func WithFlowControlDeny(p Permissions) Permissions {
	if len(p.Publish) > 0 && !slices.ContainsFunc(p.Publish, OverlapsFlowControlForm) {
		return p
	}
	deny := slices.Clone(p.PublishDeny)
	for _, form := range flowControlForms {
		if !slices.Contains(deny, form) {
			deny = append(deny, form)
		}
	}
	p.PublishDeny = deny
	return p
}

// SubjectsOverlap reports whether some subject matches both patterns a and b, by the token rules
// nats-server applies (bus.SubjectsOverlap): the one overlap rule of the grants, their census and
// the layout's checks, with no link to nats-server.
func SubjectsOverlap(a, b string) bool {
	return bus.SubjectsOverlap(a, b)
}

// SubjectsMeet is the one pattern whose subjects are exactly those both a and b match, and true,
// or "" and false when no subject matches both (bus.SubjectsMeet). A caller that needs only the
// answer calls SubjectsOverlap, which builds no pattern.
func SubjectsMeet(a, b string) (string, bool) {
	return bus.SubjectsMeet(a, b)
}

package natsgrant

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const contextRecordsBucket = "envoy_context_records"

var flowControlForms = [...]string{
	jsFlow + kvStream + contextRecordsBucket + ".>",
	jsFlow + "_.*." + kvStream + contextRecordsBucket + ".>",
}

// FlowControlDenyForms is a fresh copy of the two flow-control forms that every overlapping grant
// denies. They name a store that this build does not declare and a hub can still have. Each grant
// level's record (natslevel) holds both, and a build answers at a level only while its grants keep
// each deny of that record. So a form leaves this list only with a new level.
func FlowControlDenyForms() []string {
	return slices.Clone(flowControlForms[:])
}

// OverlapsFlowControlForm reports whether some subject matches both subject and a flow-control
// form (SubjectsOverlap), so a grant that allows subject could answer that flow control.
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

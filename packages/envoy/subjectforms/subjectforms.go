// Package subjectforms holds the readers of the message names the rename that put a project into
// them moves, for a caller outside this module: an issue event's name carries its key in either
// form, and a role lane's name its role in either form. It also holds what the daemon reads of
// Dispatch's snapshot request: its subject, its bounds and the error words of an answer; and the
// notification stream's message age, which bounds the daemon's count of its answers' bytes and how
// long it keeps the record of a controller notice it published.
//
// It exists because the Legion daemon (packages/daemon, module
// github.com/sjawhar/legion/daemon) is a Go module of its own, and Go's internal rule bars it
// from github.com/sjawhar/envoy/internal/contracts, where these readers and values are. This
// package is the one public door onto them, and re-exports them with no logic of its own but the
// one bound it derives from two of them (LegionStateSnapshotTransfer), so the daemon and the
// listener cannot read a name two ways, and the daemon and Dispatch cannot hold two values of one
// bound.
//
// No package of the envoy module imports this one: an envoy package that needs one of these
// readers reads internal/contracts directly.
package subjectforms

import "github.com/sjawhar/envoy/internal/contracts"

// IssueTopicPrefix begins every issue event's name in both forms, and RoleTopicPrefix every role
// lane's.
const (
	IssueTopicPrefix = contracts.DispatchIssueTopicPrefix
	RoleTopicPrefix  = contracts.RoleTopicPrefix
)

// IssueEventKey is contracts.IssueEventKey: the issue key an issue event's name carries, in the
// new form under the key's own project or in the old form alone (legacy true), and ok false for a
// name that carries its key in neither form.
func IssueEventKey(subject string) (key string, legacy, ok bool) {
	return contracts.IssueEventKey(subject)
}

// CanonicalRole is contracts.CanonicalRole: a role read in either form, its project first
// (INFRA.legion-infra-infra-12-architect) or its name alone (legacy true), which works for the
// project the name says.
func CanonicalRole(role string) (project, name string, legacy bool) {
	return contracts.CanonicalRole(role)
}

// LegionStateRequestedSubject is contracts.LegionStateRequestedSubject: the subject Dispatch asks
// the daemon of projectKey's project for a snapshot of its whole observed state on.
func LegionStateRequestedSubject(projectKey string) string {
	return contracts.LegionStateRequestedSubject(projectKey)
}

// The snapshot request's bounds and the error words of an answer (contracts.LegionStateSnapshotAccept,
// LegionStateRequestMaxAge, LegionStateSnapshotBusy and LegionStateSnapshotBudget): how long
// Dispatch waits for part 0 from its publish of a request, the age past which the daemon answers
// no request, and the errors `busy` and `budget`.
const (
	LegionStateSnapshotAccept = contracts.LegionStateSnapshotAccept
	LegionStateRequestMaxAge  = contracts.LegionStateRequestMaxAge
	LegionStateSnapshotBusy   = contracts.LegionStateSnapshotBusy
	LegionStateSnapshotBudget = contracts.LegionStateSnapshotBudget
)

// LegionStateSnapshotTransfer is Dispatch's transfer bound, how long it waits from part 0 for the
// last part of an answer: the request age less the accept bound, so the two waits of a read end
// together at the request age past which the daemon answers no request. Dispatch's own wait,
// legion.RequestTimeout, is held equal to it by Dispatch's tests.
const LegionStateSnapshotTransfer = contracts.LegionStateRequestMaxAge - contracts.LegionStateSnapshotAccept

// DeliveryDuplicateWindow is contracts.DeliveryDuplicateWindow: how long the notification stream
// keeps a message, its message age, which is also the window in which it takes a repeated dedupe
// key for a duplicate.
const DeliveryDuplicateWindow = contracts.DeliveryDuplicateWindow

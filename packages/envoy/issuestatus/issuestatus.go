// Package issuestatus is Dispatch's issue lifecycle in its order: triage, where every issue is
// created, then icebox, backlog, todo, in_progress, testing, needs_review, retro, and done. It is
// the order Dispatch lists issues in: a listing puts each status's issues together, in this order,
// and orders the issues of one status by their rank, then their creation time, then their key
// (internal/dispatch/api, issueListOrder).
//
// It exists because the Legion daemon (packages/daemon, module github.com/sjawhar/legion/daemon)
// is a Go module of its own, and Go's internal rule bars it from
// github.com/sjawhar/envoy/internal/dispatch/model, where Dispatch's own readers take the
// lifecycle from (model.IssueStatuses, which is this list). The daemon names a parent's open
// children in the order `dispatch issues --parent` lists them, and this package is the one public
// door onto that order, so the list the daemon sorts by is the list Dispatch sorts by, not a copy
// of its own that a status added to the lifecycle would leave behind.
//
// No package of the envoy module imports this one but internal/dispatch/model, which every other
// reader of the lifecycle reads it through.
package issuestatus

// Triage is the status every issue is created in, the first of Order.
const Triage = "triage"

// Order is each status of Dispatch's issue lifecycle once, in the order Dispatch lists issues in:
// the first is where an issue is created, and the last is where it ends. A caller reads it and
// changes none of it: the one slice is the list model.IssueStatuses holds, which every status
// check and every status-ordered statement of Dispatch reads.
var Order = []string{
	Triage,
	"icebox",
	"backlog",
	"todo",
	"in_progress",
	"testing",
	"needs_review",
	"retro",
	"done",
}

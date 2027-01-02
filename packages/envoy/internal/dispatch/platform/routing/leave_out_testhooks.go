//go:build testhooks

package routing

import "context"

// LeaveOut names members of the answer, as JSON Pointers, that the records at a past time cannot
// give: the answer omits each and lists it in Dispatch-As-Of-Absent. The operation's policy declares
// them (Policy.AbsentFields), and a handler calls it before it writes its status. An answer of the
// present gives every member.
func LeaveOut(ctx context.Context, members ...string) {
	if request, ok := RequestOf(ctx); ok && request.LeaveOut != nil {
		request.LeaveOut(members...)
	}
}

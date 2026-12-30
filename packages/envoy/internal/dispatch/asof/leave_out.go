package asof

import (
	"context"
	"strconv"
)

type leaverKey struct{}

// WithLeaver makes LeaveOut call leave in the request that ctx serves.
func WithLeaver(ctx context.Context, leave func(members []string)) context.Context {
	return context.WithValue(ctx, leaverKey{}, leave)
}

// LeaveOut names members of the answer, as JSON pointers, that no record gives at the time that the
// request reads. The answer leaves them out and says so. Outside a read at a past time it does
// nothing.
func LeaveOut(ctx context.Context, members ...string) {
	if leave, ok := ctx.Value(leaverKey{}).(func([]string)); ok {
		leave(members)
	}
}

// LeaveOutReach is LeaveOut for the fields of RouteReachFields at place, where there is a route.
func LeaveOutReach(ctx context.Context, route *string, place string) {
	if route == nil {
		return
	}
	fields := RouteReachFields(place)
	members := make([]string, len(fields))
	for index, field := range fields {
		members[index] = field.Pointer
	}
	LeaveOut(ctx, members...)
}

// ElementsOf returns the JSON pointer of each element of the list at prefix.
func ElementsOf(prefix string) func(index int) string {
	return func(index int) string { return prefix + "/" + strconv.Itoa(index) }
}

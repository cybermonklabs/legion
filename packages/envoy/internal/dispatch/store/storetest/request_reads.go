package storetest

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequireSameReadByIndex reads as the tables' owner and as viewer in the role of requests, and fails t where the two
// answers differ or a statement of the second loses an index. TestEveryRequestOwnerFunctionFindsItsRowsByIndex proves
// what a function that runs as its owner reads, so this check leaves that out.
func RequireSameReadByIndex[T any](t testing.TB, database *store.Store, viewer store.Viewer, read func(context.Context, *store.Pool) T) {
	t.Helper()
	want := read(t.Context(), database.Pool)
	judged, sent := WithOwnRequestStatements(store.WithViewer(t.Context(), viewer))
	if got := read(judged, Request(t, database).Pool); !reflect.DeepEqual(got, want) {
		t.Errorf("the role of requests reads %+v, want the owner's answer %+v", got, want)
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function == "" && fault.SQL != "begin" && fault.SQL != "commit" {
			t.Error(fault)
		}
	}
}

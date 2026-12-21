package inbox

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAKeptStatementIsTheStatementBuiltForItsRequest holds statementOf's kept templates to build:
// over requests that vary every field build reads, the statement statementOf answers each, from
// the template the first request of its shape left, is the statement built for that request
// alone, in text and in arguments.
func TestAKeptStatementIsTheStatementBuiltForItsRequest(t *testing.T) {
	ctx := context.Background()
	const reader, other = "alice@example.com", "bob@example.com"
	owners := []struct{ issue, artifact string }{{}, {"INFRA-1", ""}, {"", "6f0c6f3e-0f6e-4a43-9a0e-9b2e3c1d2a10"}}
	var requests []Request
	for _, counting := range []bool{false, true} {
		for _, state := range []string{StateInbox, StateUnread} {
			for _, trees := range []bool{false, true} {
				for _, waitingOn := range []string{"", WaitingOnMe, WaitingOnAnyone, other, reader} {
					for _, owner := range owners {
						for _, types := range [][]string{nil, {"question", "thread"}} {
							for _, who := range []string{reader, "dispatch-agent"} {
								requests = append(requests, Request{
									Reader: reader, Who: model.Actor{ID: who}, State: state, WaitingOn: waitingOn,
									Types: types, Issue: owner.issue, Artifact: owner.artifact, CountsOnly: counting,
									Trees: trees, RewriteBound: time.Duration(len(requests)+1) * time.Second,
								})
							}
						}
					}
				}
			}
		}
	}
	templates.Clear()
	for _, which := range []half{askHalf, threadHalf} {
		for _, r := range requests {
			kept, err := statementOf(ctx, r, which)
			if err != nil {
				t.Fatal(err)
			}
			built, err := build(ctx, r, which)
			if err != nil {
				t.Fatal(err)
			}
			want := built.bound(r)
			if kept.text != want.text || kept.counting != want.counting || kept.atCut != want.atCut {
				t.Fatalf("half %d of %+v: the kept statement is not the statement built for it:\nkept %.300q\nbuilt %.300q", which, r, kept.text, want.text)
			}
			if !reflect.DeepEqual(kept.args, want.args) {
				t.Fatalf("half %d of %+v: the kept statement's arguments %v are not the built statement's %v", which, r, kept.args, want.args)
			}
		}
	}
	shapes := 0
	templates.Range(func(any, any) bool { shapes++; return true })
	if shapes == 0 || shapes >= 2*len(requests) {
		t.Fatalf("%d requests of both halves left %d templates; want each shape's requests to share one", len(requests), shapes)
	}
}

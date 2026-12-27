package inbox

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Every row statement must derive project visibility once from the request credential, not
// take permission decisions from another statement's snapshot.
func TestEachRowStatementResolvesInboxAccess(t *testing.T) {
	for _, tc := range []struct {
		name        string
		which       half
		counts, cut bool
	}{
		{name: "ask list", which: askHalf},
		{name: "thread list", which: threadHalf},
		{name: "ask count", which: askHalf, counts: true},
		{name: "thread count", which: threadHalf, counts: true},
		{name: "historical ask list", which: askHalf, cut: true},
		{name: "historical ask count", which: askHalf, counts: true, cut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.cut {
				ctx = asof.WithCut(ctx, asof.CutAt(time.Unix(1700000000, 0)))
			}
			caller := model.BrowserActor("alice@example.com")
			credential, err := access.CredentialArgument(caller)
			if err != nil {
				t.Fatal(err)
			}
			r := Request{Reader: caller.ID, Who: caller, Credential: credential, CountsOnly: tc.counts}
			st, err := statementOf(ctx, r, tc.which)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(st.text, `request_visibility as materialized (`) != 1 ||
				strings.Count(st.text, `jsonb_to_record(`) != 1 ||
				!strings.Contains(st.text, `(select arg from request_visibility)`) ||
				!strings.Contains(st.text, `join public.projects`) {
				t.Fatal("row statement must resolve access once against present tables and use the result")
			}
			if !slices.ContainsFunc(st.args, func(arg any) bool {
				raw, ok := arg.([]byte)
				return ok && slices.Equal(raw, credential)
			}) {
				t.Fatal("row statement did not bind the request credential")
			}
			// Reject an absent credential even when this request shape has a cached template.
			r.Credential = nil
			if _, err := statementOf(ctx, r, tc.which); err == nil {
				t.Fatal("row statement accepted an absent request credential")
			}
		})
	}
}

// TestAKeptStatementIsTheStatementBuiltForItsRequest holds statementOf's kept templates to build:
// over requests that vary every field build reads, the statement statementOf answers each, from
// the template the first request of its shape left, is the statement built for that request
// alone, in text and in arguments.
func TestAKeptStatementIsTheStatementBuiltForItsRequest(t *testing.T) {
	ctx := context.Background()
	const reader, other = "alice@example.com", "bob@example.com"
	owner := reader
	credentials := map[string][]byte{}
	for _, who := range []model.Actor{
		model.BrowserActor(reader),
		{Kind: "session", ID: "dispatch-agent", Owner: &owner, Credential: &model.Credential{Projects: []string{"INFRA"}}},
	} {
		credential, err := access.CredentialArgument(who)
		if err != nil {
			t.Fatal(err)
		}
		credentials[who.ID] = credential
	}
	owners := []struct{ issue, artifact string }{{}, {"INFRA-1", ""}, {"", "6f0c6f3e-0f6e-4a43-9a0e-9b2e3c1d2a10"}}
	var requests []Request
	for _, counting := range []bool{false, true} {
		for _, state := range []string{StateInbox, StateUnread} {
			for _, trees := range []bool{false, true} {
				for _, waitingOn := range []string{"", WaitingOnMe, WaitingOnAnyone, other, reader} {
					for _, owner := range owners {
						for _, types := range [][]string{nil, {"question", "thread"}} {
							for _, who := range []string{reader, "dispatch-agent"} {
								for _, askIDs := range [][]string{nil, {}, {"6f0c6f3e-0f6e-4a43-9a0e-9b2e3c1d2a11"}} {
									for _, hidesRows := range []bool{false, true} {
										requests = append(requests, Request{
											Reader: reader, Who: model.Actor{ID: who}, State: state, WaitingOn: waitingOn,
											Credential: credentials[who],
											Types:      types, Issue: owner.issue, Artifact: owner.artifact, AskIDs: askIDs,
											CountsOnly: counting, HidesRows: hidesRows, Trees: trees,
											RewriteBound: time.Duration(len(requests)+1) * time.Second,
										})
									}
								}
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

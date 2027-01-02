//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestALimitedMembersPostForARoleNamesTheLoginsProjectAndTheHolderThatTheServiceReached(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	const limited = "alice@example.com"
	testserver.SeedMember(t, rig.database, *api.ServerDepsForTest(rig.server), limited, "restricted", "TEST")
	rig.reads.set(holds(roleHolder, "steer"))
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			post := rig.seed(t, kind)
			rig.exec(t, `update comments set author = jsonb_build_object('kind', 'user', 'id', $2::text) where id = $1`, post.ID, limited)
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge},
				rolesend.Answer{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: roleHolder})
			requireRelayed(t, rig.server, post.ID)
			requests := rig.sender.requests()
			if len(requests) != 2 {
				t.Fatalf("the relay made %d sends, want the whole copy and the small one: %+v", len(requests), requests)
			}
			for index, request := range requests {
				if !strings.Contains(request.Envelope.Payload, `"protected_projects":["login:TEST"]`) {
					t.Errorf("copy %d is %s, want it to name the post's project for the login", index+1, request.Envelope.Payload)
				}
			}
			want := recordedAttempt{state: model.DeliveryStateSent, session: roleHolder, envelope: "stored-first"}
			if got := attemptOfPost(t, rig.database, post, 1); got != want {
				t.Errorf("the attempt is %+v, want %+v: the role service judged the holder's login", got, want)
			}
		})
	}
}

func TestTheCommentOnAnUndeliveredDeliveryNamesThePeopleBehindTheDelivery(t *testing.T) {
	t.Parallel()
	rig := newPostRig(t)
	testserver.SeedMember(t, rig.database, *api.ServerDepsForTest(rig.server), "limited@example.com", "restricted", "")
	cause := func(t *testing.T, end rolesend.End) string {
		t.Helper()
		end.Role, end.Known = servedRole, rolesend.TellExpiry("", false)
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the end of the send: %v", err)
		}
		defer tx.Rollback(t.Context())
		commit, err := api.ServerQueueUndeliveredForTest(rig.server, t.Context(), tx, end)
		if err != nil || commit == nil {
			t.Fatalf("the end of the send queued a comment %t with error %v, want one", commit != nil, err)
		}
		if _, err := commit(t.Context(), func(context.Context, pgx.Tx) error { return nil }); err != nil {
			t.Fatalf("commit the comment: %v", err)
		}
		var causedBy string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select coalesce(caused_by::text, 'nobody') from events
			where type = 'comment.created' and actor ->> 'kind' = 'system' order by id desc limit 1
		`).Scan(&causedBy); err != nil {
			t.Fatalf("read the comment's event: %v", err)
		}
		return causedBy
	}
	appended := func(t *testing.T, actor model.Actor) int64 {
		t.Helper()
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the event: %v", err)
		}
		defer tx.Rollback(t.Context())
		event, err := api.ServerDepsForTest(rig.server).Events.Append(t.Context(), tx,
			core.OwnerEventForTest(core.IssueOwnerForTest(rig.issue), "issue.updated", actor, model.IssueEventPayload{}))
		if err != nil {
			t.Fatalf("append the event: %v", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("commit the event: %v", err)
		}
		return event.ID
	}

	comment := rig.Seed(t, listenerwire.DispatchPostComment)
	message := rig.Seed(t, listenerwire.DispatchPostMessage)
	rig.Exec(t, `update comment_deliveries set requested_by = '{"kind":"user","id":"bob"}' where comment_id = $1`, message.ID)
	dispatch := model.Actor{Kind: "system", ID: "dispatch-status"}
	for _, row := range []struct {
		name string
		end  rolesend.End
		want string
	}{
		{"a comment", rolesend.End{Post: comment, Attempts: []int{1}}, "{alice}"},
		{"a message that another person sent again", rolesend.End{Post: message, Attempts: []int{1}}, "{alice,bob}"},
		{"an event of a person", rolesend.End{EventID: appended(t, model.Actor{Kind: "user", ID: "alice"})}, "{alice}"},
		{"an event that a person caused", rolesend.End{EventID: appended(t, dispatch.After(model.Actor{Kind: "user", ID: "carol"}))}, "{carol}"},
		{"an event that nobody caused", rolesend.End{EventID: appended(t, dispatch)}, "nobody"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := cause(t, row.end); got != row.want {
				t.Errorf("the comment's event was caused by %s, want %s", got, row.want)
			}
		})
	}
}

func TestATaskNoticeNamesThePersonWhoseReportCausedIt(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("owed"))
	join := f.Take(t, "join", f.Team)
	joiner := f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	owed, reviewer := f.Take(t, "owed", f.Team), f.Worker(t, "session-reviewer")
	binding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	f.ConfirmAt(t, f.TakeLegacyCIFix(t, "join", join), joiner, apitest.TaskWorkflowHead)
	before := apitest.CountRows(t, f.Database, `select coalesce(max(id), 0) from events`)
	f.ReportReview(t, owed, binding, reviewer, "fail")
	var causes string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(distinct coalesce(caused_by::text, 'nobody'), ' '), 'no notice') from events where id > $1 and actor ->> 'id' = $2
	`, before, legionkit.TaskWorkflowActor.ID).Scan(&causes); err != nil {
		t.Fatalf("read the notices of the report: %v", err)
	}
	if want := "{" + apitest.BrokerTestPerson + "}"; causes != want {
		t.Errorf("the notices of the report were caused by %s, want %s", causes, want)
	}
}

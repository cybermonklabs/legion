package outbox

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLastRetryFailureSQLReadsAsLastRetryFailure(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, stored := range []*string{
		new(model.RoleVacancyRetryPrefix + rolesend.UnconfirmedCause),
		new(rolesend.UnconfirmedCause),
		new("envoy listener: " + model.RoleVacancyRetryPrefix + "no answer"),
		new(model.RoleVacancyRetryPrefix),
		new(""),
		nil,
	} {
		var read *string
		if err := database.Pool.QueryRow(t.Context(), `select `+model.LastRetryFailureSQL("$1::text"), stored).Scan(&read); err != nil {
			t.Fatalf("read %v through LastRetryFailureSQL: %v", stored, err)
		}
		want := model.DeliveryIntent{LastError: stored}.LastRetryFailure()
		switch {
		case stored == nil && read != nil:
			t.Errorf("LastRetryFailureSQL reads null as %q, want null", *read)
		case stored != nil && read == nil:
			t.Errorf("LastRetryFailureSQL reads %q as null, want %q", *stored, want)
		case stored != nil && *read != want:
			t.Errorf("LastRetryFailureSQL reads %q as %q, want %q", *stored, *read, want)
		}
	}
}

func TestAKeptCopysEndReadsTheCauseOfARoleThatWaitsWithoutItsMark(t *testing.T) {
	t.Parallel()
	rig := newRigSending(t, func(rig *servedRig) rolesend.Sender { return rig.told })
	for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
		rig.told.tell(rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored})
		post := write(t)
		rig.pass(t)
		rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
		rig.pass(t)
		marked, err := rig.database.Pool.Exec(t.Context(), `
			update delivery_intents set last_error = $2 || last_error where post_id = $1 and last_error = $3
		`, post.id, model.RoleVacancyRetryPrefix, rolesend.UnconfirmedCause)
		if err != nil || marked.RowsAffected() != 1 {
			t.Fatalf("UNKNOWN: put the mark before the cause of the %s's lost answer: %v, %v; want one intent marked", post.kind, marked, err)
		}
		copies := keptLane(t, rig.client, rig.mention)
		if len(copies) == 0 {
			t.Fatalf("Envoy keeps no copy of the %s after its second try", post.kind)
		}
		expire(t, rig.client, rig.mention, copies[len(copies)-1])
		rig.outbox.passKeptExpiries(t.Context(), unfenced{})
		rig.requirePostTold(t, post, mayBeThere, "(`expired`), but an earlier try may have arrived", lookFirst)

		read := `select coalesce(error, '') from comment_deliveries where comment_id = $1 and attempt = 1`
		if post.kind == "message" {
			read = `select coalesce(error, '') from message_deliveries where message_id = $1 and attempt = 1`
		}
		var failure string
		if err := rig.database.Pool.QueryRow(t.Context(), read, post.id).Scan(&failure); err != nil {
			t.Fatalf("read the %s's attempt: %v", post.kind, err)
		}
		if failure != rolesend.UnconfirmedCause {
			t.Errorf("the %s's attempt ends with %q, want %q", post.kind, failure, rolesend.UnconfirmedCause)
		}
		for _, comment := range undeliveredComments(t, rig.database) {
			if strings.Contains(comment.body, model.RoleVacancyRetryPrefix) {
				t.Errorf("the undelivered comment reads %q, want no %q in it", comment.body, model.RoleVacancyRetryPrefix)
			}
		}
	}
}

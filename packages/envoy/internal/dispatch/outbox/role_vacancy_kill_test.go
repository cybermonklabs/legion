//go:build testhooks

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	roleVacancyKillCopyEnv = "DISPATCH_TEST_ROLE_VACANCY_KILL_COPY"
	roleVacancyKilledIn    = "role vacancy kill copy: killed in the role service send of "
)

type roleVacancyKillMarker struct {
	Database string `json:"database"`
	Listener string `json:"listener"`
	Intent   string `json:"intent"`
}

type killInRoleSend struct {
	t      *testing.T
	intent string
}

func (k killInRoleSend) Send(context.Context, rolesend.Request) rolesend.Answer {
	if _, err := fmt.Fprintf(os.Stdout, "%s%s\n", roleVacancyKilledIn, k.intent); err != nil {
		k.t.Errorf("print the kill for the parent: %v", err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
		k.t.Errorf("send the copy SIGKILL: %v", err)
	}
	select {}
}

// TestAKillInARoleServiceSendKeepsTheVacancyBound: a process killed in the middle of its send of a
// role's post through the role service, where the post already waits for a holder of the role,
// leaves the intent its vacancy mark. The next relay then reads the post's own window rather than
// the day after its commit, and sends the post again (architect ruling R5 on legion PR #16278).
func TestAKillInARoleServiceSendKeepsTheVacancyBound(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(roleVacancyKillCopyEnv); encoded != "" {
		relayIntoRoleServiceUntilKilled(t, encoded)
		return
	}
	role := legionclaim.RoleToken("t", relayIssue, "planner")
	told := &toldRoles{}
	listener := newStandInListener(t, nil, nil)
	rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.RoleSender = told })
	rig.requireRelay(t)
	pass := func() {
		t.Helper()
		if _, failed, fenced, _ := holding(t, rig.deps(t)).relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
			t.Fatalf("the relay pass failed=%t fenced=%t", failed, fenced)
		}
	}

	message := createdID(t, "the message to the vacant role", dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+relayIssue+"/messages", map[string]any{
			"body": "Read this once you hold the role.", "target": "role:" + role, "delivery": "steer",
		}))
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	execOne(t, rig, "publish the message's event", `update events set published_at = now() where id = $1`, *intent.EventID)
	execOne(t, rig, "record the vacancy an earlier try met", `
		update delivery_intents set attempt_count = 1, first_tried_at = now(), last_error = $2 where id = $1
	`, intent.ID, model.RoleVacancyRetryPrefix+"no holder for role "+role)
	if seeded := intentByID(t, rig.database, intent.ID); !seeded.WaitingForRole(contracts.ControllerDeliveryDeliberate) {
		t.Fatalf("UNKNOWN: the seeded intent does not wait for a holder of the role: %+v", seeded)
	}

	told.tell(rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored})
	dueIntent(t, rig.database, intent.ID)
	pass()
	unconfirmed := model.RoleVacancyRetryPrefix + rolesend.UnconfirmedCause
	lost := intentByID(t, rig.database, intent.ID)
	if lost.State != model.IntentPending || lost.AttemptCount != 2 || lost.LastError == nil ||
		*lost.LastError != unconfirmed || len(told.requests()) != 1 {
		t.Fatalf("UNKNOWN: the role service's lost answer left %+v after %d requests, want a pending intent whose second try says %q",
			lost, len(told.requests()), unconfirmed)
	}

	ageIntent(t, rig.database, intent.ID, 25*time.Hour)
	execOne(t, rig, "move the attempt's creation along with the intent", `
		update message_deliveries set created_at = created_at - interval '25 hours'
		where message_id = $1 and attempt = 1
	`, message)
	if pastItsBound(t, rig, intent.ID, false) {
		t.Fatalf("UNKNOWN: the marked intent reads past its bound 25 hours after its commit, before any kill: %+v",
			intentByID(t, rig.database, intent.ID))
	}
	if !pastItsBound(t, rig, intent.ID, true) {
		t.Fatalf("UNKNOWN: the intent without its mark does not read past its bound 25 hours after its commit, so the bound check cannot fail: %+v",
			intentByID(t, rig.database, intent.ID))
	}

	encoded, err := json.Marshal(roleVacancyKillMarker{
		Database: rig.database.Pool.Config().ConnString(), Listener: listener.url, Intent: intent.ID,
	})
	if err != nil {
		t.Fatalf("encode the copy's marker: %v", err)
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], relayKillGuard,
		"^TestAKillInARoleServiceSendKeepsTheVacancyBound$", roleVacancyKillCopyEnv+"="+string(encoded))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !diedOfSIGKILL(exit) {
		t.Fatalf("the copy ended (%v) rather than being killed in its send:\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if killed, ok := markedLine(stdout, roleVacancyKilledIn); !ok || killed != intent.ID {
		t.Fatalf("the copy was killed in the send of %q, want %q:\nstdout:\n%s\nstderr:\n%s", killed, intent.ID, stdout, stderr)
	}

	if pastItsBound(t, rig, intent.ID, false) {
		t.Fatalf("the intent killed in its send reads past its bound 25 hours after its commit: the stamp of the try took "+
			"the vacancy mark off its cause, so the day after the commit ends a post that waits for a holder of the role: %+v",
			intentByID(t, rig.database, intent.ID))
	}
	killed := intentByID(t, rig.database, intent.ID)
	if killed.State != model.IntentPending || killed.AttemptCount != 2 || killed.LastError == nil ||
		*killed.LastError != unconfirmed || !killed.WaitingForRole(contracts.ControllerDeliveryDeliberate) {
		t.Fatalf("the intent killed in its send reads %+v, want it pending after 2 tries with the cause %q", killed, unconfirmed)
	}

	told.tell(rolesend.Answer{Outcome: rolesend.Unavailable})
	dueIntent(t, rig.database, intent.ID)
	pass()
	after := intentByID(t, rig.database, intent.ID)
	if asked := told.requests(); len(asked) != 1 || after.State != model.IntentPending || after.LastError == nil ||
		!strings.HasPrefix(*after.LastError, model.RoleVacancyRetryPrefix) {
		t.Fatalf("the relay after the kill sent the post %d times and left %+v, want one send and the intent pending, still waiting for a holder of the role",
			len(asked), after)
	}
}

func pastItsBound(t *testing.T, rig *relayRig, id string, unmarked bool) bool {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the read of the bound of the intent %s: %v", id, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if unmarked {
		if _, err := tx.Exec(t.Context(), `update delivery_intents set last_error = `+model.LastRetryFailureSQL("last_error")+` where id = $1`, id); err != nil {
			t.Fatalf("take the vacancy mark off the intent %s inside the read: %v", id, err)
		}
	}
	var past bool
	if err := tx.QueryRow(t.Context(), `select `+model.IntentPastBoundSQL("d")+` from delivery_intents d where d.id = $1`, id).Scan(&past); err != nil {
		t.Fatalf("read whether the intent %s is past its bound: %v", id, err)
	}
	return past
}

func relayIntoRoleServiceUntilKilled(t *testing.T, encoded string) {
	var marker roleVacancyKillMarker
	if err := json.Unmarshal([]byte(encoded), &marker); err != nil {
		t.Fatalf("decode the copy's marker %s: %v", roleVacancyKillCopyEnv, err)
	}
	database, err := store.Open(context.Background(), marker.Database)
	if err != nil {
		t.Fatalf("open the parent's database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	_, background := relayAPI(t, database, events.NewBroker(), marker.Listener, func(input *api.DepsInput) {
		input.RoleSender = killInRoleSend{t: t, intent: marker.Intent}
	})
	if background.RelayIntent == nil {
		t.Fatal("the API server's Background has no RelayIntent")
	}
	outcome, err := background.RelayIntent(t.Context(), intentByID(t, database, marker.Intent), nil, model.Fence{})
	t.Fatalf("the relay returned %+v (%v) without a send to the role service", outcome, err)
}

package outbox

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
)

const givenUpFiller = "notifications.team.given-up-filler"

// givenUpStretch is a stretch a listener's drain gave up on a role's kept lane, as the notice it
// stored names it, with the store times of the stretch's first and last messages, read back from
// the stream at their sequences.
type givenUpStretch struct {
	notice        bus.KeptLaneGivenUp
	from, through time.Time
}

// storeGivenUp stores three messages, then the notice that gives up the first two on role's lane
// of keepFor below a floor at the third, as a drain stores it (bus.Client.PublishKeptLaneGivenUp).
func storeGivenUp(t *testing.T, rig *roleRig, role, keepFor string) givenUpStretch {
	t.Helper()
	ctx := context.Background()
	var stored [3]bus.StoredMessage
	for i := range stored {
		ack, err := rig.client.JS().Publish(givenUpFiller, []byte("{}"))
		if err != nil {
			t.Fatalf("store a message of the stretch: %v", err)
		}
		if stored[i], err = rig.client.StoredMessageAt(ctx, ack.Sequence); err != nil {
			t.Fatalf("read back the message at %d: %v", ack.Sequence, err)
		}
		time.Sleep(1100 * time.Millisecond)
	}
	streamID, err := rig.client.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	notice := bus.KeptLaneGivenUp{
		Stream: streamID, Role: role, KeepFor: keepFor, Cursor: stored[0].Sequence - 1,
		From: stored[0].Sequence, Through: stored[1].Sequence,
		Floor: stored[2].Sequence, FloorAt: stored[2].Time.UnixMilli(), GivenUpAt: time.Now().UnixMilli(),
	}
	if err := rig.client.PublishKeptLaneGivenUp(ctx, notice); err != nil {
		t.Fatalf("store the given-up notice of role %s's stretch: %v", role, err)
	}
	return givenUpStretch{notice: notice, from: stored[0].Time, through: stored[1].Time}
}

// directSystemMessages is every message a system actor wrote to target outside any issue, in the
// order they were written.
func directSystemMessages(t *testing.T, database *store.Store, target string) []systemMessage {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id::text, body from messages
		where target = $1 and issue_key is null and author ->> 'kind' = 'system'
		order by created_at, id
	`, target)
	if err != nil {
		t.Fatalf("read the system messages to %s: %v", target, err)
	}
	defer rows.Close()
	var found []systemMessage
	for rows.Next() {
		var message systemMessage
		if err := rows.Scan(&message.id, &message.body); err != nil {
			t.Fatalf("scan a system message to %s: %v", target, err)
		}
		found = append(found, message)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the system messages to %s: %v", target, err)
	}
	return found
}

// TestAGivenUpStretchIsToldToTheRolesLiveHolder stores the given-up notices of two lanes of one
// role, then a notice stored on that role's subject that names another role, and runs the expiry
// pass while no session holds the role, then again once a session does. While nobody holds the
// role, nothing may be posted (the control: a pass that posts with no holder fails it). Once a
// live session holds it, that session must get one direct message from Dispatch that names the
// role, each lane's keep time and the store times of each stretch's ends, and says to read the
// event store rather than GitHub; the forged notice adds no line, and a later pass posts nothing
// more.
func TestAGivenUpStretchIsToldToTheRolesLiveHolder(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, holder = "given-up-told", "ses_given_up_holder"
	target := "session:" + holder
	lanes := []givenUpStretch{storeGivenUp(t, rig, role, ""), storeGivenUp(t, rig, role, (10 * time.Minute).String())}
	forged := lanes[0].notice
	forged.Role, forged.Cursor = "given-up-elsewhere", forged.Cursor+100
	data, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.client.JS().Publish(bus.KeptGivenUpSubject(role), data, natsgo.MsgId("forged: another role's stretch")); err != nil {
		t.Fatalf("store the notice that names another role: %v", err)
	}
	deps := rig.withIssueMessages(t, rig.deps())
	outbox := holding(t, deps)

	outbox.passKeptExpiries(ctx, unfenced{})
	if told := directSystemMessages(t, rig.database, target); len(told) != 0 {
		t.Fatalf("%s holds %d system messages while no session holds role %s, want none", target, len(told), role)
	}

	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	dueGivenUpNotes(t, rig, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	told := directSystemMessages(t, rig.database, target)
	if len(told) != 1 {
		t.Fatalf("%s holds %d system messages once it holds role %s, want one", target, len(told), role)
	}
	body := told[0].body
	t.Logf("the message to %s:\n%s", target, body)
	wants := []string{"role `" + role + "`", "10m0s", "`tq`", "GitHub"}
	for _, lane := range lanes {
		wants = append(wants, lane.from.UTC().Format(time.RFC3339), lane.through.UTC().Format(time.RFC3339))
	}
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("the message to %s does not say %q", target, want)
		}
	}
	if lines := strings.Count(body, "\n- "); lines != len(lanes) {
		t.Errorf("the message to %s lists %d stretches, want %d, one per notice of role %s", target, lines, len(lanes), role)
	}

	dueGivenUpNotes(t, rig, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	if again := directSystemMessages(t, rig.database, target); len(again) != 1 {
		t.Fatalf("%s holds %d system messages after a later pass, want still one", target, len(again))
	}
}

// dueGivenUpNotes makes every note of role that waits for a live holder due at once, as the wait
// for the next check of the role's holder would after its time.
func dueGivenUpNotes(t *testing.T, rig *roleRig, role string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update outbox_role_given_up_notes set next_attempt_at = null where role = $1 and posted_at is null
	`, role); err != nil && !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("make role %s's given-up notes due: %v", role, err)
	}
}

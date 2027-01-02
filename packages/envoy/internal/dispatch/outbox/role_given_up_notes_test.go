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
	"github.com/sjawhar/envoy/roleresolution"
)

const givenUpFiller = "notifications.team.given-up-filler"

type givenUpStretch struct {
	notice        bus.KeptLaneGivenUp
	from, through time.Time
}

func storeGivenUp(t *testing.T, rig *roleRig, role, keepFor, reason string) givenUpStretch {
	t.Helper()
	streamID, err := rig.client.StreamID(context.Background())
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	return storeGivenUpNaming(t, rig, role, keepFor, reason, streamID)
}

func storeGivenUpNaming(t *testing.T, rig *roleRig, role, keepFor, reason, streamID string) givenUpStretch {
	t.Helper()
	ctx := context.Background()
	var stored [3]bus.StoredMessage
	for i := range stored {
		ack, err := rig.client.JS().Publish(givenUpFiller, []byte("{}"))
		if err != nil {
			t.Fatalf("store a message of the stretch: %v", err)
		}
		if stored[i], err = rig.client.StoredMessageAtInTurn(ctx, ack.Sequence); err != nil {
			t.Fatalf("read back the message at %d: %v", ack.Sequence, err)
		}
		time.Sleep(1100 * time.Millisecond)
	}
	notice := bus.KeptLaneGivenUp{
		Stream: streamID, Role: role, KeepFor: keepFor, Cursor: stored[0].Sequence - 1,
		From: stored[0].Sequence, Through: stored[1].Sequence, Reason: reason, GivenUpAt: time.Now().UnixMilli(),
	}
	if reason == bus.KeptGivenUpBelowFloor {
		notice.Floor, notice.FloorAt = stored[2].Sequence, stored[2].Time.UnixMilli()
	}
	if err := rig.client.PublishKeptLaneGivenUp(ctx, notice); err != nil {
		t.Fatalf("store the given-up notice of role %s's stretch: %v", role, err)
	}
	return givenUpStretch{notice: notice, from: stored[0].Time, through: stored[1].Time}
}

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

// TestAGivenUpStretchIsToldToTheRolesLiveHolder stores three given-up notices of one role, one for
// each reason a drain gives a stretch up for (only a below_floor notice names a floor), then a
// notice stored on that role's subject that names another role, and runs the expiry pass while no
// session holds the role, then again once a session does. While nobody holds the role, nothing may
// be posted (the control: a pass that posts with no holder fails it). Once a live session holds it,
// that session must get one direct message from Dispatch that names the role, each lane's keep
// time and the store times of each stretch's ends, and says to read the event store rather than
// GitHub; the below_floor stretch must say it lay too far back to read, and the below_base and
// missing stretches that they may have held copies or none. The forged notice adds no line, and a
// later pass posts nothing more.
func TestAGivenUpStretchIsToldToTheRolesLiveHolder(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, holder = "given-up-told", "ses_given_up_holder"
	target := "session:" + holder
	lanes := []givenUpStretch{
		storeGivenUp(t, rig, role, "", bus.KeptGivenUpBelowFloor),
		storeGivenUp(t, rig, role, (10 * time.Minute).String(), bus.KeptGivenUpBelowBase),
		storeGivenUp(t, rig, role, "", bus.KeptGivenUpMissing),
	}
	forged := lanes[0].notice
	forged.Role, forged.Cursor = "given-up-elsewhere", forged.Cursor+100
	data, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.client.JS().Publish(bus.KeptNoticeGivenUpSubject(role), data, natsgo.MsgId("forged: another role's stretch")); err != nil {
		t.Fatalf("store the notice that names another role: %v", err)
	}
	deps := rig.withIssueMessages(t, rig.deps())
	outbox := holding(t, deps)

	outbox.passKeptExpiries(ctx, unfenced{})
	if told := directSystemMessages(t, rig.database, target); len(told) != 0 {
		t.Fatalf("%s holds %d system messages while no session holds role %s, want none", target, len(told), role)
	}

	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	dueGivenUpNotes(t, rig, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	told := directSystemMessages(t, rig.database, target)
	if len(told) != 1 {
		t.Fatalf("%s holds %d system messages once it holds role %s, want one", target, len(told), role)
	}
	body := told[0].body
	t.Logf("the message to %s:\n%s", target, body)
	wants := []string{"role `" + role + "`", "10m0s", "`tq sql`", "`events.github_deliveries_public`", "not from GitHub"}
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
	if far, unknown := strings.Count(body, "too far back"), strings.Count(body, "or none"); far != 1 || unknown != 2 {
		t.Errorf("the message to %s says %d stretches lay too far back and %d may have held copies or none, want 1 and 2", target, far, unknown)
	}

	dueGivenUpNotes(t, rig, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	if again := directSystemMessages(t, rig.database, target); len(again) != 1 {
		t.Fatalf("%s holds %d system messages after a later pass, want still one", target, len(again))
	}
}

// TestAGivenUpStretchOfAReplacedStreamIsStillToldToTheHolder stores one given-up notice of the
// stream that holds the role's kept lanes and one of a stream identity that no longer holds them,
// as a notice written before the stream was replaced. The role's live holder must be told of both:
// the replaced stream's line must say the copies went with the stream when it was replaced and name
// that stream, so the sequences it gives can be tied to the stream they belong to, and the live
// stream's line must read as it always does. A build that passes a notice of another stream
// identity over tells the holder of one stretch alone and fails.
func TestAGivenUpStretchOfAReplacedStreamIsStillToldToTheHolder(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, holder = "given-up-replaced", "ses_given_up_replaced"
	target := "session:" + holder
	live := storeGivenUp(t, rig, role, "", bus.KeptGivenUpBelowFloor)
	replaced := storeGivenUpNaming(t, rig, role, "", bus.KeptGivenUpMissing, "a-stream-that-was-replaced")
	if live.notice.Stream == replaced.notice.Stream {
		t.Fatalf("UNKNOWN: both notices name the stream %q, so no notice is of a replaced stream", live.notice.Stream)
	}
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.passKeptExpiries(ctx, unfenced{})
	dueGivenUpNotes(t, rig, role)
	outbox.passKeptExpiries(ctx, unfenced{})

	told := directSystemMessages(t, rig.database, target)
	if len(told) != 1 {
		t.Fatalf("%s holds %d system messages, want one naming both stretches of role %s", target, len(told), role)
	}
	body := told[0].body
	t.Logf("the message to %s:\n%s", target, body)
	if lines := strings.Count(body, "\n- "); lines != 2 {
		t.Fatalf("the message to %s lists %d stretches, want two, the live stream's and the replaced stream's", target, lines)
	}
	if want := "when it was replaced"; !strings.Contains(body, want) {
		t.Errorf("the message to %s does not say %q of the stretch of the replaced stream", target, want)
	}
	if want := "too far back"; !strings.Contains(body, want) {
		t.Errorf("the message to %s does not say %q of the stretch of the live stream", target, want)
	}
	if want := replaced.notice.Stream; !strings.Contains(body, want) {
		t.Errorf("the message to %s does not name %q, the stream the given-up sequences belong to", target, want)
	}
	if want := live.from.UTC().Format(time.RFC3339); !strings.Contains(body, want) {
		t.Errorf("the message to %s does not say %q, the store time of the live stretch's first message", target, want)
	}
}

func dueGivenUpNotes(t *testing.T, rig *roleRig, role string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update outbox_role_given_up_notes set next_attempt_at = null where role = $1 and posted_at is null
	`, role); err != nil {
		t.Fatalf("make role %s's given-up notes due: %v", role, err)
	}
}

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestOutboxHandoverDeliberateCopyPassesRoutineDebt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, earlierClass string
		claim, removed     bool
	}{
		{"refused routine forward", contracts.ControllerDeliveryRoutine, false, false},
		{"outstanding routine claim", contracts.ControllerDeliveryRoutine, true, false},
		{"outstanding deliberate claim", contracts.ControllerDeliveryDeliberate, true, false},
		{"outstanding unclassified claim", "", true, false},
		{"claim whose source was removed", contracts.ControllerDeliveryDeliberate, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const role, holder = "outbox-handover-order", "ses_outbox_handover_order"
			rig := newRoleRig(t)
			rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			deps := rig.deps()
			deps.ControllerDeliveryGate = true
			ctx := t.Context()
			kept, inbox := envoybustest.KeptRoleSubject(role), contracts.LegacyAgentSubject(holder)
			save := func(event, class string) (contracts.Envelope, uint64) {
				t.Helper()
				item := keptItem(role, event)
				item.ControllerDelivery, item.SourceEventID = class, event
				body, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				ack, err := rig.client.JS().Publish(kept, body, natsgo.Context(ctx))
				if err != nil || ack.Duplicate {
					t.Fatalf("store %s under %s: ack=%+v err=%v", item.EventID, kept, ack, err)
				}
				return item, ack.Sequence
			}
			handed := newKeptHandovers()
			forward := func(item contracts.Envelope) error {
				_, err := handOverKeptCopy(ctx, deps, rig.client.WindowUntil(nil), &roleForward{keptFor: role}, item, time.Now(), handed)
				return err
			}
			earlier, earlierSequence := save("41", row.earlierClass)
			var cursorSequence uint64
			if row.claim {
				body, err := json.Marshal(envoybustest.KeptRoleCursor{Claiming: earlierSequence})
				if err != nil {
					t.Fatal(err)
				}
				cursorSequence, err = rig.client.PublishCursorAt(ctx, envoybustest.KeptRoleCursorSubject(role), body, 0)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				err := forward(earlier)
				if !errors.Is(err, natsgo.ErrNoResponders) {
					t.Fatalf("routine source %d did not reach the missing broker authority: %v", earlierSequence, err)
				}
				t.Logf("refused routine handover source=%d key=%s inbox=%s refusal=%v", earlierSequence, earlier.DedupeKey, inbox, err)
			}
			later, laterSequence := save("42", contracts.ControllerDeliveryDeliberate)
			if row.removed {
				proof := bustest.StartStreamInfoReplies(t, rig.url)
				proof.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
					if detailed {
						return []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`), nil
					}
					return data, nil
				})
				reads := bustest.StartUnreadableReads(t, proof.URL())
				reads.Fail(bustest.SequenceRead, "", -1)
				deps.KeptLanes = bustest.Client(t, reads.URL())
				refusal := forward(later)
				if proof.Detailed() == 0 || refusal == nil {
					t.Fatalf("unreadable claim %d: final membership reads=%d refusal=%v", earlierSequence, proof.Detailed(), refusal)
				}
				if _, err := rig.client.LastStoredMessage(ctx, inbox); !errors.Is(err, natsgo.ErrMsgNotFound) {
					t.Fatalf("unreadable claim let source %d through: %v", laterSequence, err)
				}
				if _, err := rig.client.StoredMessageAt(ctx, kept, earlierSequence); err != nil {
					t.Fatalf("the claimed copy must still be present at %d: %v", earlierSequence, err)
				}
				t.Logf("the broker refused final membership for source %d before its confirmed deletion: %v", earlierSequence, refusal)
				deps.KeptLanes = rig.client
				if err := rig.client.JS().DeleteMsg(bus.Stream, earlierSequence, natsgo.Context(ctx)); err != nil {
					t.Fatal(err)
				}
				for _, debt := range []bus.KeptRoleCursor{
					{Claiming: earlierSequence, DeadLetter: bus.KeptExpiryMsgID(role, earlierSequence)},
					{Kept: earlierSequence, Gaps: []bus.KeptGap{{
						From: earlierSequence, Through: earlierSequence, Deferred: true,
						Unconfirmed: earlierSequence, DeadLetter: bus.KeptExpiryMsgID(role, earlierSequence),
					}}},
				} {
					body, err := json.Marshal(debt)
					if err != nil {
						t.Fatal(err)
					}
					cursorSequence, err = rig.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), body, cursorSequence)
					if err != nil {
						t.Fatal(err)
					}
					if err := forward(later); err != nil {
						t.Fatal(err)
					}
					if _, err := rig.client.LastStoredMessage(ctx, inbox); !errors.Is(err, natsgo.ErrMsgNotFound) {
						t.Fatalf("expiry still owed for removed source %d at cursor %d: inbox read %v", earlierSequence, cursorSequence, err)
					}
				}
				keptLanes{client: rig.client}.end(t, role, earlierSequence, cursorSequence)
			}
			if err := forward(later); err != nil {
				t.Fatalf("hand over deliberate source %d: %v", laterSequence, err)
			}
			stored, err := rig.client.LastStoredMessage(ctx, inbox)
			if row.claim && row.earlierClass != contracts.ControllerDeliveryRoutine && !row.removed {
				if !errors.Is(err, natsgo.ErrMsgNotFound) {
					t.Fatalf("the outstanding claim should hold the later copy: stored=%+v err=%v", stored, err)
				}
				keptLanes{client: rig.client}.end(t, role, earlierSequence, cursorSequence)
				if err := forward(later); err != nil {
					t.Fatalf("forward after settling the earlier deliberate claim: %v", err)
				}
				stored, err = rig.client.LastStoredMessage(ctx, inbox)
			}
			want := contracts.RoleForwardDedupeKey(later, holder)
			t.Logf("handover routine_or_deliberate_source=%d prior_class=%s cursor_claim=%d later_source=%d expected_key=%s inbox_seq=%d err=%v",
				earlierSequence, row.earlierClass, cursorSequence, laterSequence, want, stored.Sequence, err)
			if err != nil {
				t.Fatalf("read the later deliberate copy from %s: %v", inbox, err)
			}
			var delivered contracts.Envelope
			if err := json.Unmarshal(stored.Data, &delivered); err != nil || delivered.EventID != later.EventID || delivered.DedupeKey != want {
				t.Fatalf("inbox sequence %d holds %+v (%v), want event %s and key %s", stored.Sequence, delivered, err, later.EventID, want)
			}
			first, err := rig.client.NextStoredMessage(ctx, inbox, 1)
			if err != nil || first.Sequence != stored.Sequence {
				t.Fatalf("expected exactly one stored copy at %d, first=%d err=%v", stored.Sequence, first.Sequence, err)
			}
			if !row.claim {
				if err := forward(earlier); !errors.Is(err, natsgo.ErrNoResponders) {
					t.Fatalf("a successful deliberate handover must leave routine source %d eligible: %v", earlierSequence, err)
				}
			}
		})
	}
}

type unreadableHandoverPrefix struct {
	KeptLaneReader
	hidden uint64
}

func (r unreadableHandoverPrefix) NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	return r.KeptLaneReader.NextKeptMessage(ctx, subject, max(after, r.hidden), searched)
}

func TestOutboxHandoverKeepsAnUnreadableEarlierDeliberateCopyAhead(t *testing.T) {
	t.Parallel()
	const role = "outbox-handover-hidden"
	lanes := startKeptLanes(t)
	earlier := keptItem(role, "51")
	earlier.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	hidden := lanes.keepItem(t, role, earlier)
	routine := keptItem(role, "52")
	routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
	middle := lanes.keepItem(t, role, routine)
	later := keptItem(role, "53")
	later.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	last := lanes.keepItem(t, role, later)
	ctx := t.Context()
	holder := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}, session: "ses_kept_hidden"}
	reader := unreadableHandoverPrefix{KeptLaneReader: lanes.client, hidden: hidden}
	stored, _, err := reader.NextKeptMessage(ctx, bus.KeptRoleSubject(role), 0, bus.KeptSearch{})
	if err != nil || stored.Sequence != middle {
		t.Fatalf("the blind scan must reach routine source %d directly: %+v (%v)", middle, stored, err)
	}
	if _, err := lanes.client.StoredCopyAt(ctx, hidden); err != nil {
		t.Fatalf("the independent exact read must find deliberate source %d: %v", hidden, err)
	}
	deps := Deps{KeptLanes: reader, RoleClaims: holder, Sessions: holder}
	sender := &sentForwards{}
	handed := newKeptHandovers()
	if _, err := handOverKeptCopy(ctx, deps, sender, &roleForward{keptFor: role}, later, time.Now(), handed); err != nil || len(sender.sent) != 0 {
		t.Fatalf("a search that missed deliberate source %d must not send source %d: %v (%v)", hidden, last, sender.sent, err)
	}
	lanes.end(t, role, hidden, 0)
	if _, err := handOverKeptCopy(ctx, deps, sender, &roleForward{keptFor: role}, later, time.Now(), handed); err != nil || len(sender.sent) != 1 ||
		sender.sent[0] != contracts.LegacyAgentSubject(holder.session)+" "+later.EventID {
		t.Fatalf("after cursor settles source %d, source %d should pass routine source %d: %v (%v)", hidden, last, middle, sender.sent, err)
	}
}

func handoverBoundary(t *testing.T) (keptLanes, Deps, string, string, string) {
	t.Helper()
	const role, holder = "handover-boundary", "ses_handover_boundary"
	url := testnats.URL(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	lanes := keptLanes{client: bustest.Client(t, url)}
	current := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}, session: holder}
	return lanes, Deps{KeptLanes: lanes.client, RoleClaims: current, Sessions: current}, url, role, contracts.LegacyAgentSubject(holder)
}

func keepHandoverClaim(t *testing.T, lanes keptLanes, role string) (uint64, uint64) {
	t.Helper()
	item := keptItem(role, "61")
	item.ControllerDelivery = contracts.ControllerDeliveryRoutine
	source := lanes.keepItem(t, role, item)
	body, err := json.Marshal(bus.KeptRoleCursor{Claiming: source})
	require.NoError(t, err)
	cursor, err := lanes.client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(role), body, 0)
	require.NoError(t, err)
	return source, cursor
}

func TestOutboxHandoverRecoversAfterAnExactClaimReplyIsLost(t *testing.T) {
	t.Parallel()
	lanes, deps, url, role, inbox := handoverBoundary(t)
	source, cursor := keepHandoverClaim(t, lanes, role)
	later := keptItem(role, "62")
	later.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	last := lanes.keepItem(t, role, later)
	ctx := testwait.Context(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	read := bustest.Client(t, relay.URL(), bus.WithRequestWait(150*time.Millisecond))
	deps.KeptLanes = read
	sink := testnats.Connect(t, url)
	lost, err := sink.SubscribeSync("test.unanswered.handover")
	require.NoError(t, err)
	require.NoError(t, sink.FlushWithContext(ctx))
	relay.Misdirect(1, 1, lost.Subject)
	first, bounded := context.WithTimeout(ctx, 650*time.Millisecond)
	_, err = handOverKeptCopy(first, deps, lanes.client.WindowUntil(nil), &roleForward{keptFor: role}, later, time.Now(), newKeptHandovers())
	bounded()
	require.Error(t, err)
	request, err := lost.NextMsgWithContext(ctx)
	require.NoError(t, err)
	require.JSONEq(t, `{"seq":1}`, string(request.Data))
	require.Equal(t, uint64(1), source)
	_, err = lanes.client.LastStoredMessage(ctx, inbox)
	require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
	t.Logf("dropped exact GET source=%d cursor=%d candidate=%d requests=%d inbox=%s", source, cursor, last, relay.Sent(), inbox)
	relay.Arm(0)
	_, err = handOverKeptCopy(ctx, deps, lanes.client.WindowUntil(nil), &roleForward{keptFor: role}, later, time.Now(), newKeptHandovers())
	require.NoError(t, err)
	stored, err := lanes.client.LastStoredMessage(ctx, inbox)
	require.NoError(t, err)
	require.Contains(t, string(stored.Data), `"event_id":"62"`)
	t.Logf("same-reader recovery source=%d candidate=%d inbox_sequence=%d request_count=%d key=%s", source, last, stored.Sequence, relay.Sent(), stored.MsgID)
}

type recreatedHandoverStream struct {
	KeptLaneReader
	recreate func()
}

func (r *recreatedHandoverStream) ReadKeptClaim(ctx context.Context, cursor bus.StoredKeptRoleCursor) (bus.StoredMessage, error) {
	if r.recreate != nil {
		recreate := r.recreate
		r.recreate = nil
		recreate()
	}
	return r.KeptLaneReader.ReadKeptClaim(ctx, cursor)
}

func TestOutboxHandoverRechecksTheCursorAfterStreamRecreation(t *testing.T) {
	t.Parallel()
	lanes, deps, _, role, inbox := handoverBoundary(t)
	oldSource, oldCursor := keepHandoverClaim(t, lanes, role)
	ctx := testwait.Context(t)
	js := lanes.client.JS()
	info, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	require.NoError(t, err)
	later := keptItem(role, "63")
	later.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	var last uint64
	deps.KeptLanes = &recreatedHandoverStream{KeptLaneReader: lanes.client, recreate: func() {
		require.NoError(t, js.DeleteStream(bus.Stream, natsgo.Context(ctx)))
		cfg := info.Config
		cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: "new-handover-stream"}
		now, err := js.AddStream(&cfg, natsgo.Context(ctx))
		require.NoError(t, err)
		require.False(t, now.Created.Equal(info.Created))
		require.Equal(t, oldSource, lanes.keep(t, "other-role", "64"))
		require.Equal(t, oldCursor, lanes.keep(t, "other-role", "65"))
		last = lanes.keepItem(t, role, later)
		require.NoError(t, js.DeleteMsg(bus.Stream, oldSource, natsgo.Context(ctx)))
		t.Logf("recreated stream cursor=%d reused_then_deleted=%d new_candidate=%d old_created=%s new_created=%s", oldCursor, oldSource, last, info.Created, now.Created)
	}}
	_, err = handOverKeptCopy(ctx, deps, lanes.client.WindowUntil(nil), &roleForward{keptFor: role}, later, time.Now(), newKeptHandovers())
	require.NoError(t, err)
	_, err = lanes.client.LastStoredMessage(ctx, inbox)
	require.ErrorIs(t, err, natsgo.ErrMsgNotFound, "new stream membership cannot settle its predecessor's claim")
	_, err = handOverKeptCopy(ctx, deps, lanes.client.WindowUntil(nil), &roleForward{keptFor: role}, later, time.Now(), newKeptHandovers())
	require.NoError(t, err)
	stored, err := lanes.client.LastStoredMessage(ctx, inbox)
	require.NoError(t, err)
	require.Contains(t, string(stored.Data), `"event_id":"63"`)
	t.Logf("new cursor read admitted source=%d inbox_sequence=%d key=%s", last, stored.Sequence, stored.MsgID)
}

func TestOutboxHandoverUsesTheStoredDeliveryClass(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"noncanonical source", "duplicate old classless copy"} {
		t.Run(name, func(t *testing.T) {
			lanes, deps, _, role, inbox := handoverBoundary(t)
			ctx := testwait.Context(t)
			item := keptItem(role, "67")
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			key := bus.KeptMsgID(item.DedupeKey, role)
			subject := bus.KeptRoleSubject(role)
			keep := func(data []byte, id string) *natsgo.PubAck {
				t.Helper()
				ack, err := lanes.client.JS().Publish(subject, data, natsgo.MsgId(id), natsgo.Context(ctx))
				require.NoError(t, err)
				return ack
			}
			var before *natsgo.PubAck
			if name == "noncanonical source" {
				before = keep([]byte(`{"SOURCE":"dispatch","controller_delivery":"routine","dedupe_key":"dispatch-66"}`), "malformed")
				lanes.keepItem(t, role, item)
			} else {
				older, err := json.Marshal(keptItem(role, "67"))
				require.NoError(t, err)
				before = keep(older, key)
				data, err := json.Marshal(item.ForBroker())
				require.NoError(t, err)
				duplicate := keep(data, key)
				require.True(t, duplicate.Duplicate)
				require.Equal(t, before.Sequence, duplicate.Sequence)
			}
			stored, err := lanes.client.StoredCopyAt(ctx, before.Sequence)
			require.NoError(t, err)
			t.Logf("stored predecessor=%d key=%s bytes=%s", stored.Sequence, stored.MsgID, stored.Data)
			_, err = handOverKeptCopy(ctx, deps, lanes.client.WindowUntil(nil), &roleForward{keptFor: role}, item, time.Now(), newKeptHandovers())
			require.NoError(t, err)
			_, err = lanes.client.LastStoredMessage(ctx, inbox)
			require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
			lanes.end(t, role, before.Sequence, 0)
			if name == "duplicate old classless copy" {
				lanes.keepItem(t, role, item)
			}
			_, err = handOverKeptCopy(ctx, deps, lanes.client.WindowUntil(nil), &roleForward{keptFor: role}, item, time.Now(), newKeptHandovers())
			require.NoError(t, err)
			recovered, err := lanes.client.LastStoredMessage(ctx, inbox)
			require.NoError(t, err)
			require.Contains(t, string(recovered.Data), `"event_id":"67"`)
			t.Logf("healthy classified delivery inbox_sequence=%d key=%s", recovered.Sequence, recovered.MsgID)
		})
	}
}

func TestOutboxHandoverResumesASlicedSearchPastRoutineDebt(t *testing.T) {
	t.Parallel()
	lanes := startKeptLanes(t)
	const role, holder = "handover-sliced-debt", "ses_sliced_debt"
	lanes.end(t, role, lanes.keep(t, role, "71"), 0)
	lanes.endedOnOtherRoles(t, "before-routine", 1)
	routine := keptItem(role, "72")
	routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
	older := lanes.keepItem(t, role, routine)
	lanes.endedOnOtherRoles(t, "after-routine", 13)
	later := keptItem(role, "73")
	later.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	last := lanes.keepItem(t, role, later)
	ctx := testwait.Context(t)
	current := &movingHolder{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}, session: holder}
	walk := &slicedWalk{KeptLaneReader: lanes.client, reads: lanes.reads, crosses: 6}
	deps := Deps{KeptLanes: walk, RoleClaims: current, Sessions: current}
	sender := &sentForwards{}
	_, err := handOverKeptCopy(ctx, deps, sender, &roleForward{keptFor: role}, later, time.Now(), newKeptHandovers())
	t.Logf("routine=%d deliberate=%d slices=%d reads=%d sends=%v err=%v", older, last, walk.slices, len(lanes.reads.Reads()), sender.sent, err)
	require.GreaterOrEqual(t, walk.slices, 4)
	require.NoError(t, err)
	require.True(t, slices.Equal(sender.sent, []string{contracts.LegacyAgentSubject(holder) + " 73"}))
}

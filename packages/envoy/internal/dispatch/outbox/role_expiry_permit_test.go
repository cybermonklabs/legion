package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestAnExpirySendHeldAtBrokerCommitCannotReachANewController(t *testing.T) {
	for _, trial := range []struct {
		name       string
		clientCap  int64
		streamCap  int32
		beforeHold int
	}{
		{name: "original"},
		{name: "synchronous stand-in", clientCap: native.OriginHeaderRoomBytes + 2048},
		{name: "asynchronous stand-in", streamCap: 2048, beforeHold: 1},
	} {
		t.Run(trial.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newRoleRig(t)
			const role, holder, successor = "expiry-held-at-commit", "ses_expiry_commit_holder", "ses_expiry_commit_successor"
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			if trial.clientCap != 0 || trial.streamCap != 0 {
				if _, err := rig.database.Pool.Exec(ctx, `update events
					set payload = jsonb_set(payload, '{body}', to_jsonb($2::text)) where id = $1`,
					event.ID, strings.Repeat("large expiry body ", 256)); err != nil {
					t.Fatal(err)
				}
			}
			holding(t, rig.deps()).scan(ctx, unfenced{})
			expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
			js, err := jetstream.New(rig.conn)
			if err != nil {
				t.Fatal(err)
			}
			stream, err := js.Stream(ctx, bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			cfg := stream.CachedInfo().Config
			cfg.AllowAtomicPublish = false
			if trial.streamCap != 0 {
				cfg.MaxMsgSize = trial.streamCap
			}
			if _, err := js.UpdateStream(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			gate := store.NewControllerDeliveryGate(rig.database.Pool)
			if err := gate.Initialize(ctx, nil); err != nil {
				t.Fatal(err)
			}
			serveExpiryPermitAuthority(t, ctx, rig.client, gate)
			rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			relay := testnats.StartUnansweredRelayOn(t, rig.url, contracts.LegacyAgentSubject(holder))
			var options []bus.ConnectOption
			if trial.clientCap != 0 {
				options = append(options, bus.WithMaxPayloadCap(trial.clientCap))
			}
			client, err := bus.Connect([]string{relay.URL()}, options...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			deps := rig.publisherOn(client)
			deps.ControllerDeliveryGate = true
			outbox := holding(t, deps)
			unblock := make(chan struct{})
			release := sync.OnceFunc(func() { close(unblock) })
			defer release()
			relay.HoldNext(unblock)
			relay.PassThenDrop(trial.beforeHold, 0)
			finished := make(chan bool, 1)
			go func() {
				_, failed := outbox.passKeptExpiries(ctx, unfenced{})
				finished <- failed
			}()
			testwait.Eventually(t, "the expiry publication to reach the broker's held input", func() bool {
				return relay.Sent() == trial.beforeHold+1
			})
			change := listenerwire.ControllerClaimChange{
				ID: "expiry-holder-becomes-controller", Role: feedRole, Key: feedRole, NewHolder: holder,
				Value: []byte(`{"holder_session_id":"` + holder + `"}`),
			}
			permits, err := gate.BeginClaimChange(ctx, change)
			if err != nil {
				t.Fatal(err)
			}
			for _, reserved := range permits {
				got, err := rig.client.ResolveDeliveryPermit(ctx, reserved.Permit)
				if err != nil || got != bus.DeliveryPermitCanceled {
					t.Fatalf("expiry permit at the held commit = %q (%v), want canceled", got, err)
				}
				if err := gate.FinishReservation(ctx, reserved.Permit, got); err != nil {
					t.Fatal(err)
				}
			}
			rig.claim(t, feedRole, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			if err := gate.CompleteClaimChange(ctx, feedRole, change.ID, holder); err != nil {
				t.Fatal(err)
			}
			release()
			if failed := testwait.Receive(t, "the gated expiry pass to return", finished); failed {
				t.Fatal("the expiry pass failed")
			}
			if got := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); got != 0 {
				t.Errorf("the new controller's inbox stores %d expiry copies, want zero", got)
			}
			if len(permits) != 1 || permits[0].SessionID != holder {
				t.Errorf("held commit had reservations %+v, want one for %s", permits, holder)
			}
			rows := expiryRows(t, rig.database, event.ID, role)
			if len(rows) != 1 || rows[0].settled || rows[0].outcome != nil || rows[0].failures != 0 || rows[0].due == nil {
				t.Fatalf("after the refused commit, expiry rows = %+v, want one copy still owed to an eligible holder", rows)
			}
			rig.claim(t, role, successor, roleresolution.SessionEntry{SelfSubscribed: true})
			if _, err := rig.database.Pool.Exec(ctx, `update outbox_role_copy_expiries set next_attempt_at = now()
				where event_id = $1 and settled_at is null`, event.ID); err != nil {
				t.Fatal(err)
			}
			if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
				t.Fatal("the successor's expiry pass failed")
			}
			subject := contracts.LegacyAgentSubject(successor)
			got, err := rig.client.LastStoredMessage(ctx, subject)
			if err != nil {
				t.Fatal(err)
			}
			if count := storedCopies(t, rig.client, subject); count != 1 || envelopeOf(t, got).EventID != envelopeKey(event.ID) {
				t.Fatalf("the successor's inbox stores %d copies, newest payload %s, want only pending event %d", count, got.Data, event.ID)
			}
		})
	}
}

func (r *roleRig) guardedDeps(t *testing.T, holders map[string]string) Deps {
	t.Helper()
	r.serveDeliveryAuthority(t, holders)
	deps := r.deps()
	deps.ControllerDeliveryGate = true
	return deps
}

func (r *roleRig) serveDeliveryAuthority(t *testing.T, holders map[string]string) *store.ControllerDeliveryGate {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(r.conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := stream.CachedInfo().Config
	cfg.AllowAtomicPublish = false
	if _, err := js.UpdateStream(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	gate := store.NewControllerDeliveryGate(r.database.Pool)
	if err := gate.Initialize(ctx, holders); err != nil {
		t.Fatal(err)
	}
	serveExpiryPermitAuthority(t, ctx, r.client, gate)
	return gate
}

func (r *roleRig) claimWithDeliveryAuthority(ctx context.Context, gate *store.ControllerDeliveryGate, role, holder string, entry roleresolution.SessionEntry) error {
	change := listenerwire.ControllerClaimChange{
		ID: "fixture-controller-claim-" + role, Role: role, Key: role, NewHolder: holder,
		Value: []byte(`{"holder_session_id":"` + holder + `"}`),
	}
	permits, err := gate.BeginClaimChange(ctx, change)
	if err != nil {
		return err
	}
	if len(permits) != 0 {
		return fmt.Errorf("fixture controller claim for %s met %d active reservations", holder, len(permits))
	}
	if err := r.claimUnder(role, holder, entry); err != nil {
		return err
	}
	return gate.CompleteClaimChange(ctx, role, change.ID, holder)
}

func serveExpiryPermitAuthority(t *testing.T, ctx context.Context, client *bus.Client, gate *store.ControllerDeliveryGate) {
	t.Helper()
	sub, err := client.ServeControllerDelivery(ctx, func(ctx context.Context, operation string, body []byte) bus.ControllerDeliveryAnswer {
		var value any = struct{}{}
		var err error
		switch operation {
		case bus.ControllerDeliveryStateOperation:
			var request bus.ControllerDeliveryStateRequest
			if err = json.Unmarshal(body, &request); err == nil {
				value, err = gate.State(ctx, request.SessionID)
			}
		case bus.ControllerDeliveryReserveOperation:
			var request bus.ControllerDeliveryReserveRequest
			if err = json.Unmarshal(body, &request); err == nil {
				err = gate.Reserve(ctx, request.SessionID, request.Epoch, request.Permit)
			}
		case bus.ControllerDeliveryFinishOperation:
			var request bus.ControllerDeliveryFinishRequest
			if err = json.Unmarshal(body, &request); err == nil {
				err = gate.FinishReservation(ctx, request.Permit, request.Result)
			}
		case bus.ControllerDeliveryBatchReserveOperation:
			var request bus.ControllerDeliveryBatchReserveRequest
			if err = json.Unmarshal(body, &request); err == nil {
				value, err = gate.ReserveBatch(ctx, request.Reservations)
			}
		case bus.ControllerDeliveryBatchFinishOperation:
			var request bus.ControllerDeliveryBatchFinishRequest
			if err = json.Unmarshal(body, &request); err == nil {
				err = gate.FinishBatch(ctx, request.Results)
			}
		default:
			err = fmt.Errorf("unexpected delivery operation %s", operation)
		}
		if err != nil {
			code := "failed"
			if errors.Is(err, store.ErrControllerDeliveryMember) {
				code = "ineligible"
			}
			return bus.ControllerDeliveryAnswer{Code: code, Error: err.Error()}
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return bus.ControllerDeliveryAnswer{Code: "encode", Error: err.Error()}
		}
		return bus.ControllerDeliveryAnswer{Value: encoded}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Connection().FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
}

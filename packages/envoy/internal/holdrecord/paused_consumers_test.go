package holdrecord_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

var pausedPair = []signedrecord.PausedConsumer{
	{Stream: "ENVOY_NOTIFICATIONS", Consumer: "clickhouse-notifications"},
	{Stream: "ENVOY_CONTROL", Consumer: "dispatch"},
}

func passes(context.Context) error { return nil }

func (r rig) gated(t *testing.T, gate func(context.Context) error) *holdrecord.Client {
	t.Helper()
	cfg := r.Config()
	cfg.PausedConsumersGate = gate
	c, err := holdrecord.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r rig) prepared(t *testing.T, c *holdrecord.Client, holdID string) holdrecord.Row {
	t.Helper()
	prepared, err := c.MoveRow(t.Context(), row(t, c).Gen, natsgrant.OperatorPhasePrepare, holdID, "prepare")
	if err != nil {
		t.Fatalf("prepare %s: %v", holdID, err)
	}
	return prepared
}

// storedLists are the paused consumers of the hold row and of the log's latest entry as their
// columns hold them, "NULL" for a NULL.
func (r rig) storedLists(t *testing.T) (inRow, inLog string) {
	t.Helper()
	if err := r.Pool.QueryRow(t.Context(), `select
		(select coalesce(paused_consumers::text, 'NULL') from nats_hold),
		(select coalesce(paused_consumers::text, 'NULL') from nats_hold_log order by gen desc limit 1)`).Scan(&inRow, &inLog); err != nil {
		t.Fatal(err)
	}
	return inRow, inLog
}

func TestOnlyAGatedHeldRowListsPausedConsumers(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	prepared := r.prepared(t, r.client(t), "h-paused")
	behind := errors.New("a replica runs a build from before the list")
	for _, refusal := range []struct {
		name   string
		client *holdrecord.Client
		phase  natsgrant.OperatorPhase
		paused []signedrecord.PausedConsumer
	}{
		{"with no gate", r.client(t), natsgrant.OperatorPhaseHeld, pausedPair},
		{"with a gate that refuses", r.gated(t, func(context.Context) error { return behind }), natsgrant.OperatorPhaseHeld, pausedPair},
		{"on a released row", r.gated(t, passes), natsgrant.OperatorPhaseReleased, pausedPair},
		{"naming every consumer of a stream", r.gated(t, passes), natsgrant.OperatorPhaseHeld, []signedrecord.PausedConsumer{{Stream: "ENVOY_CONTROL", Consumer: "*"}}},
	} {
		moved, err := refusal.client.MoveRow(t.Context(), prepared.Gen, refusal.phase, "h-paused", "resume", refusal.paused...)
		if err == nil {
			t.Fatalf("%s: a row listing %v was written: %+v", refusal.name, refusal.paused, moved)
		}
		if refusal.name == "with a gate that refuses" && !errors.Is(err, behind) {
			t.Errorf("the gate's refusal is not in %v", err)
		}
		if now := row(t, r.client(t)); now.Gen != prepared.Gen || now.Phase != natsgrant.OperatorPhasePrepare {
			t.Fatalf("%s: the refused list moved the row to %+v", refusal.name, now)
		}
	}

	c := r.gated(t, passes)
	held, err := c.MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseHeld, "h-paused", "resume", pausedPair...)
	if err != nil || !signedrecord.SamePausedConsumers(held.PausedConsumers, pausedPair) {
		t.Fatalf("MoveRow to held listing %v = %+v, %v", pausedPair, held, err)
	}
	if read := row(t, r.client(t)); !signedrecord.SamePausedConsumers(read.PausedConsumers, pausedPair) {
		t.Errorf("another client reads the held row's list as %v, want %v", read.PausedConsumers, pausedPair)
	}
	if phase, known := r.HoldView(true).State(t.Context()); !known || phase != natsgrant.OperatorPhaseHeld {
		t.Errorf("the auth service reads the held row with a list as %q, known %v", phase, known)
	}
	if inRow, inLog := r.storedLists(t); inRow == "NULL" || inRow != inLog {
		t.Errorf("the held row stores the list %s and its log entry %s", inRow, inLog)
	}
	released, err := r.client(t).MoveRow(t.Context(), held.Gen, natsgrant.OperatorPhaseReleased, "h-paused", "released")
	if err != nil || len(released.PausedConsumers) != 0 {
		t.Fatalf("the release of a held row with a list, by a client with no gate = %+v, %v; want released with none", released, err)
	}
	if inRow, inLog := r.storedLists(t); inRow != "NULL" || inLog != "NULL" {
		t.Errorf("after the release the row stores the list %s and its log entry %s, want NULL", inRow, inLog)
	}
}

func TestTheGateIsAskedBeforeTheRowsSigningTime(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var passed time.Time
	c := r.gated(t, func(context.Context) error {
		for began := time.Now(); !passed.After(began.Add(time.Millisecond)); {
			passed = time.Now()
		}
		return nil
	})
	held, err := c.MoveRow(t.Context(), r.prepared(t, c, "h-gate-time").Gen, natsgrant.OperatorPhaseHeld, "h-gate-time", "resume", pausedPair...)
	if err != nil {
		t.Fatal(err)
	}
	if held.SignedAt.Before(passed.Truncate(time.Microsecond)) {
		t.Errorf("the row was signed at %s, before its gate passed at %s", held.SignedAt, passed)
	}
}

func TestARestoredHeldRowTakesItsListFromTheLog(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.gated(t, passes)
	const holdID = "h-lost-list"
	prepared := r.prepared(t, c, holdID)
	if err := c.StartJournal(t.Context(), holdID, holdrecord.WorkflowBucketsRestore, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseHeld, holdID, "resume", pausedPair...); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Pool.Exec(t.Context(), `delete from nats_hold`); err != nil {
		t.Fatal(err)
	}
	if restored, err := r.client(t).RestoreRow(t.Context(), 1, natsgrant.OperatorPhaseHeld, holdID, "no gate"); err == nil {
		t.Fatalf("a client with no gate restored a held row with a list: %+v", restored)
	}
	var refused *holdrecord.RouteError
	if _, err := r.client(t).Row(t.Context()); !errors.As(err, &refused) || refused.Code != "no_row" {
		t.Fatalf("after the ungated restore the row reads %v, want no_row", err)
	}
	restored, err := r.gated(t, passes).RestoreRow(t.Context(), 1, natsgrant.OperatorPhaseHeld, holdID, "the lost row")
	if err != nil || restored.Phase != natsgrant.OperatorPhaseHeld || !signedrecord.SamePausedConsumers(restored.PausedConsumers, pausedPair) {
		t.Fatalf("RestoreRow of the held row = %+v, %v; want held listing %v", restored, err, pausedPair)
	}
}

// A broker the client does not trust could answer a refused restore with another hold's signed
// row, whose consumers this hold was never set to resume.
func TestARestoreTakesNoOtherHoldsList(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.gated(t, passes)
	const lost, other = "h-lost", "h-other"
	otherHeld, err := c.MoveRow(t.Context(), r.prepared(t, c, other).Gen, natsgrant.OperatorPhaseHeld, other, "resume", pausedPair...)
	if err != nil {
		t.Fatal(err)
	}
	var otherEntry json.RawMessage
	if err := r.Pool.QueryRow(t.Context(), `select jsonb_build_object('gen', gen, 'phase', phase, 'hold_id', hold_id, 'sig', sig,
		'signed_at', to_char(signed_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), 'paused_consumers', paused_consumers)
		from nats_hold_log where gen = $1`, int64(otherHeld.Gen)).Scan(&otherEntry); err != nil {
		t.Fatal(err)
	}
	if _, err := c.MoveRow(t.Context(), otherHeld.Gen, natsgrant.OperatorPhaseReleased, other, "released"); err != nil {
		t.Fatal(err)
	}
	hold(t, c, lost, holdrecord.WorkflowBucketsRestore, nil)
	if _, err := r.Pool.Exec(t.Context(), `delete from nats_hold`); err != nil {
		t.Fatal(err)
	}
	restores := 0
	r.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != "/v1/nats-hold/restore" {
			return false
		}
		restores++
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "paused_mismatch", "message": "", "held_entry": otherEntry})
		return true
	})
	restored, err := r.gated(t, passes).RestoreRow(t.Context(), otherHeld.Gen+1, natsgrant.OperatorPhaseHeld, lost, "the lost row")
	if !errors.Is(err, holdrecord.ErrUnknown) || restores != 1 {
		t.Fatalf("RestoreRow answered another hold's entry = %+v, %v, after %d restores sent; want ErrUnknown after one", restored, err, restores)
	}
}

// olderBroker serves the hold row as a build from before the list does: it refuses a body with a
// field it does not know, and answers a row with no list.
func olderBroker(t *testing.T, r rig) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != "/v1/nats-hold" {
			return false
		}
		if req.Method == http.MethodPut {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Error(err)
				return false
			}
			var known struct {
				ExpectedGen int64  `json:"expected_gen"`
				Phase       string `json:"phase"`
				HoldID      string `json:"hold_id"`
				Reason      string `json:"reason"`
				SignedAt    string `json:"signed_at"`
				Sig         string `json:"sig"`
			}
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&known); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_request", "message": err.Error()})
				return true
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		answered := httptest.NewRecorder()
		r.Routes().ServeHTTP(answered, req)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(answered.Body.Bytes(), &fields); err != nil {
			t.Error(err)
			return false
		}
		delete(fields, "paused_consumers")
		w.WriteHeader(answered.Code)
		_ = json.NewEncoder(w).Encode(fields)
		return true
	}
}

func TestABrokerFromBeforeTheListServesEveryRowWithNone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.gated(t, passes)
	row(t, c)
	r.Intercept(olderBroker(t, r))
	prepared := r.prepared(t, c, "h-older")
	var refused *holdrecord.RouteError
	if moved, err := c.MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseHeld, "h-older", "resume", pausedPair...); !errors.As(err, &refused) || refused.Code != "bad_request" {
		t.Fatalf("an older broker answered a move that lists paused consumers %+v, %v; want its 400 bad_request", moved, err)
	}
	held, err := c.MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseHeld, "h-older", "held")
	if err != nil {
		t.Fatalf("an older broker refused a move that lists none: %v", err)
	}
	if _, err := c.MoveRow(t.Context(), held.Gen, natsgrant.OperatorPhaseReleased, "h-older", "released"); err != nil {
		t.Fatalf("an older broker refused the release: %v", err)
	}
	r.Intercept(nil)
	if _, err := c.MoveRow(t.Context(), r.prepared(t, c, "h-newer").Gen, natsgrant.OperatorPhaseHeld, "h-newer", "resume", pausedPair...); err != nil {
		t.Fatal(err)
	}
	r.Intercept(olderBroker(t, r))
	if read, err := r.client(t).Row(t.Context()); !errors.Is(err, holdrecord.ErrUnknown) {
		t.Fatalf("a row with a list, read through an older broker = %+v, %v; want ErrUnknown", read, err)
	}
}

func TestAnOlderBrokersMoveOfARowWithAListReadsUnknownUntilTheNextMove(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.gated(t, passes)
	held, err := c.MoveRow(t.Context(), r.prepared(t, c, "h-rolled-back").Gen, natsgrant.OperatorPhaseHeld, "h-rolled-back", "resume", pausedPair...)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	released := signedrecord.HoldRow(held.Gen+1, string(natsgrant.OperatorPhaseReleased), "h-rolled-back", at)
	sig, err := signedrecord.Sign(r.SigningKey, released)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Pool.Exec(t.Context(), `with moved as (
			update nats_hold set gen = gen + 1, phase = 'released', signed_at = $1, sig = $2 returning gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig
		) insert into nats_hold_log (gen, phase, hold_id, reason, written_at, written_by, signed_at, sig)
		select gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig from moved`, at, sig); err != nil {
		t.Fatal(err)
	}
	if read, err := r.client(t).Row(t.Context()); !errors.Is(err, holdrecord.ErrUnknown) {
		t.Fatalf("an older broker's move, which keeps the list = %+v, %v; want ErrUnknown", read, err)
	}
	if phase, known := r.HoldView(true).State(t.Context()); known {
		t.Fatalf("the auth service reads an older broker's move, which keeps the list, as %q", phase)
	}
	next, err := r.client(t).MoveRow(t.Context(), held.Gen+1, natsgrant.OperatorPhasePrepare, "h-after", "prepare")
	if err != nil || len(next.PausedConsumers) != 0 {
		t.Fatalf("this build's move after it = %+v, %v; want prepare with no list", next, err)
	}
	if read := row(t, r.client(t)); read.Phase != natsgrant.OperatorPhasePrepare {
		t.Errorf("after this build's move the row reads %+v", read)
	}
}

func TestAWriteAnsweredWithAnotherListIsUnknown(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.gated(t, passes)
	prepared := r.prepared(t, c, "h-answer")
	r.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPut || req.URL.Path != "/v1/nats-hold" {
			return false
		}
		var body struct {
			SignedAt time.Time `json:"signed_at"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
			return false
		}
		listed := pausedPair[:1]
		sig, err := signedrecord.Sign(r.SigningKey, signedrecord.HoldRow(prepared.Gen+1, "held", "h-answer", body.SignedAt, listed...))
		if err != nil {
			t.Error(err)
			return false
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"gen": prepared.Gen + 1, "phase": "held", "hold_id": "h-answer",
			"signed_at": body.SignedAt.Format(time.RFC3339Nano), "sig": sig, "paused_consumers": listed})
		return true
	})
	if moved, err := c.MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseHeld, "h-answer", "resume", slices.Clone(pausedPair)...); !errors.Is(err, holdrecord.ErrUnknown) {
		t.Fatalf("a write of %v answered with %v = %+v, %v; want ErrUnknown", pausedPair, pausedPair[:1], moved, err)
	}
}

package holdrecord_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

func prepareRow(t *testing.T, c *holdrecord.Client, holdID string) holdrecord.Row {
	t.Helper()
	prepared, err := c.MoveRow(t.Context(), row(t, c).Gen, natsgrant.OperatorPhasePrepare, holdID, "test hold")
	if err != nil {
		t.Fatalf("move the row to prepare: %v", err)
	}
	return prepared
}

func takeOver(t *testing.T, c *holdrecord.Client, holdID string) holdrecord.Row {
	t.Helper()
	taken, err := c.MoveRow(t.Context(), row(t, c).Gen, natsgrant.OperatorPhaseHeld, holdID, "the run's pod is gone")
	if err != nil {
		t.Fatalf("take hold %s over: %v", holdID, err)
	}
	return taken
}

func rowPut(req *http.Request) bool {
	return req.Method == http.MethodPut && req.URL.Path == "/v1/nats-hold"
}

func TestARunWritesNothingAfterAnotherRunTookItsHoldOver(t *testing.T) {
	t.Parallel()
	const holdID = "h-taken"
	const command = "buckets restore"
	for name, begin := range map[string]func(t *testing.T, r rig) *holdrecord.Client{
		"the run that set the hold": func(t *testing.T, r rig) *holdrecord.Client {
			c := r.client(t)
			hold(t, c, holdID, holdrecord.WorkflowBucketsRestore, nil)
			return c
		},
		"a command run in a hold that another process set": func(t *testing.T, r rig) *holdrecord.Client {
			hold(t, r.client(t), holdID, holdrecord.WorkflowBucketsRestore, nil)
			return r.client(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRig(t)
			old := begin(t, r)
			if _, err := old.Admit(ctx, holdID, cmd(command), nil); err != nil {
				t.Fatal(err)
			}
			replacement := r.client(t)
			_, before := journal(t, replacement, holdID)
			takeOver(t, replacement, holdID)

			for what, write := range map[string]func() error{
				"the done entry": func() error { return old.AppendDone(ctx, holdID, command, nil) },
				"the stop entry": func() error { return old.AppendStop(ctx, holdID, command, "stopped") },
				"a rerun":        func() error { _, err := old.Admit(ctx, holdID, cmd(command), nil); return err },
				"another record": func() error {
					_, err := old.PutRecord(ctx, holdID, "selection", "inputs", 0, json.RawMessage(`{"a":1}`))
					return err
				},
				"a cutover row": func() error { _, err := old.PutCutover(ctx, "session", "done", holdID); return err },
			} {
				if err := write(); !errors.Is(err, holdrecord.ErrTakenOver) {
					t.Errorf("%s after the takeover answered %v, want ErrTakenOver", what, err)
				}
			}
			if _, after := journal(t, replacement, holdID); after != before {
				t.Errorf("the old run moved the journal from gen %d to %d", before, after)
			}
			if records, err := replacement.Records(ctx, holdID, "selection"); err != nil || len(records) != 0 {
				t.Errorf("the old run's record is stored: %+v, %v", records, err)
			}
			if cutovers, err := replacement.Cutovers(ctx); err != nil || len(cutovers) != 0 {
				t.Errorf("the old run's cutover row is stored: %+v, %v", cutovers, err)
			}
			if err := replacement.AppendDone(ctx, holdID, command, nil); err != nil {
				t.Errorf("the replacement's done entry answered %v", err)
			}
		})
	}
}

func TestATakeoverBetweenARunsReadAndItsWriteRefusesTheWrite(t *testing.T) {
	t.Parallel()
	const holdID = "h-between-gens"
	r := newRig(t)
	old, replacement := r.client(t), r.client(t)
	hold(t, old, holdID, holdrecord.WorkflowBucketsRestore, nil)
	_, before := journal(t, old, holdID)
	writes := r.RecordWrites()
	r.once(recordPut, func(http.ResponseWriter, *http.Request) bool {
		takeOver(t, replacement, holdID)
		return false
	})
	_, err := old.Admit(t.Context(), holdID, cmd("buckets restore"), nil)
	var refusal *holdrecord.RouteError
	if !errors.Is(err, holdrecord.ErrTakenOver) || !errors.As(err, &refusal) || refusal.Code != "hold_gen_mismatch" {
		t.Errorf("the write answered %v, want ErrTakenOver from the broker's hold_gen_mismatch", err)
	}
	if n := r.RecordWrites() - writes; n != 1 {
		t.Errorf("the run sent %d record writes, want the refused one alone", n)
	}
	if _, after := journal(t, replacement, holdID); after != before {
		t.Errorf("the journal moved from gen %d to %d", before, after)
	}
}

func TestARerunThatReadItsRowBeforeATakeoverWritesNothing(t *testing.T) {
	t.Parallel()
	const holdID = "h-read-first"
	for name, end := range map[string]func(ctx context.Context, c *holdrecord.Client) error{
		"the done entry": func(ctx context.Context, c *holdrecord.Client) error {
			return c.AppendDone(ctx, holdID, holdrecord.CommandSet, nil)
		},
		"the stop entry": func(ctx context.Context, c *holdrecord.Client) error {
			return c.AppendStop(ctx, holdID, holdrecord.CommandSet, "stopped")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRig(t)
			killed, rerun, replacement := r.client(t), r.client(t), r.client(t)
			prepared := prepareRow(t, killed, holdID)
			if err := killed.StartJournal(ctx, holdID, holdrecord.WorkflowBucketsRestore, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := killed.Admit(ctx, holdID, cmd(holdrecord.CommandSet), nil); err != nil {
				t.Fatal(err)
			}
			if _, err := killed.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseHeld, holdID, "hold set"); err != nil {
				t.Fatal(err)
			}
			if _, err := rerun.HoldRow(ctx, holdID); err != nil {
				t.Fatal(err)
			}
			takeOver(t, replacement, holdID)
			_, before := journal(t, replacement, holdID)

			if err := end(ctx, rerun); !errors.Is(err, holdrecord.ErrTakenOver) {
				t.Errorf("%s after the takeover answered %v, want ErrTakenOver", name, err)
			}
			if _, after := journal(t, replacement, holdID); after != before {
				t.Errorf("the rerun moved the journal from gen %d to %d", before, after)
			}
			if err := replacement.AppendDone(ctx, holdID, holdrecord.CommandSet, nil); err != nil {
				t.Errorf("the replacement's done entry answered %v", err)
			}
		})
	}
}

func TestARefusedRestoreIsNoRowThatTheRunWrote(t *testing.T) {
	t.Parallel()
	const holdID = "h-restore-refused"
	r := newRig(t)
	hold(t, r.client(t), holdID, holdrecord.WorkflowBucketsRestore, nil)
	c := r.client(t)
	var refusal *holdrecord.RouteError
	if _, err := c.RestoreRow(t.Context(), 1, natsgrant.OperatorPhaseHeld, holdID, "the row is not lost"); !errors.As(err, &refusal) || refusal.Code != "row_exists" {
		t.Fatalf("the restore over a stored row answered %v, want row_exists", err)
	}
	if _, err := c.Admit(t.Context(), holdID, cmd("buckets restore"), nil); err != nil {
		t.Errorf("a command after the refused restore answered %v", err)
	}
}

func TestTheFirstJournalRecordIsRefusedOnceItsPrepareHasEnded(t *testing.T) {
	t.Parallel()
	const holdID = "h-late-start"
	r := newRig(t)
	c := r.client(t)
	prepared := prepareRow(t, c, holdID)
	if _, err := r.client(t).MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseReleased, holdID, "hold abort"); err != nil {
		t.Fatal(err)
	}
	if err := c.StartJournal(t.Context(), holdID, holdrecord.WorkflowStreamsUpdate, nil); !errors.Is(err, holdrecord.ErrTakenOver) {
		t.Errorf("the journal's start after the hold's abort answered %v, want ErrTakenOver", err)
	}
	if records, err := c.Records(t.Context(), holdID, holdrecord.JournalKind); err != nil || len(records) != 0 {
		t.Errorf("the ended hold has a journal: %+v, %v", records, err)
	}
}

func TestARunsNextWriteAfterALostAnswerIsItsOwn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("a journal entry", func(t *testing.T) {
		t.Parallel()
		const holdID = "h-lost-entry"
		r := newRig(t)
		c := r.client(t)
		hold(t, c, holdID, holdrecord.WorkflowBucketsRestore, nil)
		r.once(recordPut, lose(r.Routes()))
		if _, err := c.Admit(ctx, holdID, cmd("buckets restore"), nil); err == nil {
			t.Fatal("an admission whose answer was lost answered no error")
		}
		run(t, c, holdID, cmd("buckets restore"), nil, nil)
		if d, _ := journal(t, c, holdID); !d.Complete {
			t.Errorf("the journal is not complete after the rerun: %+v", d.Ops)
		}
	})

	t.Run("the row's move to held", func(t *testing.T) {
		t.Parallel()
		const holdID = "h-lost-move"
		r := newRig(t)
		c := r.client(t)
		prepared := prepareRow(t, c, holdID)
		if err := c.StartJournal(ctx, holdID, holdrecord.WorkflowBucketsRestore, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Admit(ctx, holdID, cmd(holdrecord.CommandSet), nil); err != nil {
			t.Fatal(err)
		}
		r.once(rowPut, lose(r.Routes()))
		if _, err := c.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseHeld, holdID, "hold set"); err == nil {
			t.Fatal("a move whose answer was lost answered no error")
		}
		if err := c.AppendStop(ctx, holdID, holdrecord.CommandSet, "the move's answer was lost"); err != nil {
			t.Fatalf("the run's stop after its own move answered %v", err)
		}
		if d, _ := journal(t, c, holdID); last(t, d).State != holdrecord.StateStop || last(t, d).Row.Gen != prepared.Gen+1 {
			t.Errorf("the journal ends %+v, want the stop under the row at gen %d", last(t, d), prepared.Gen+1)
		}
	})

	t.Run("the row's move to held, stored after the run's stop read the row", func(t *testing.T) {
		t.Parallel()
		const holdID = "h-late-move"
		r := newRig(t)
		c := r.client(t)
		prepared := prepareRow(t, c, holdID)
		if err := c.StartJournal(ctx, holdID, holdrecord.WorkflowBucketsRestore, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Admit(ctx, holdID, cmd(holdrecord.CommandSet), nil); err != nil {
			t.Fatal(err)
		}
		late, landed := make(chan *http.Request, 1), make(chan *httptest.ResponseRecorder, 1)
		r.once(rowPut, func(w http.ResponseWriter, req *http.Request) bool {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Errorf("read the move: %v", err)
			}
			move := req.Clone(context.WithoutCancel(req.Context()))
			move.Body = io.NopCloser(bytes.NewReader(body))
			late <- move
			return lose(nil)(w, req)
		})
		if _, err := c.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseHeld, holdID, "hold set"); err == nil {
			t.Fatal("a move whose answer was lost answered no error")
		}
		r.once(recordPut, func(http.ResponseWriter, *http.Request) bool {
			answer := httptest.NewRecorder()
			r.Routes().ServeHTTP(answer, <-late)
			landed <- answer
			return false
		})
		if err := c.AppendStop(ctx, holdID, holdrecord.CommandSet, "the move's answer was lost"); err != nil {
			t.Errorf("the run's stop over its own late move answered %v", err)
		}
		if answer := <-landed; answer.Code != http.StatusOK {
			t.Fatalf("the late move answered %d: %s", answer.Code, answer.Body)
		}
		if d, _ := journal(t, c, holdID); last(t, d).State != holdrecord.StateStop || last(t, d).Row.Gen != prepared.Gen+1 {
			t.Errorf("the journal ends %+v, want the stop under the row at gen %d", last(t, d), prepared.Gen+1)
		}
	})

	t.Run("a takeover that follows the lost move is another run's", func(t *testing.T) {
		t.Parallel()
		const holdID = "h-lost-then-taken"
		r := newRig(t)
		c := r.client(t)
		prepared := prepareRow(t, c, holdID)
		if err := c.StartJournal(ctx, holdID, holdrecord.WorkflowBucketsRestore, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Admit(ctx, holdID, cmd(holdrecord.CommandSet), nil); err != nil {
			t.Fatal(err)
		}
		r.once(rowPut, lose(r.Routes()))
		if _, err := c.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseHeld, holdID, "hold set"); err == nil {
			t.Fatal("a move whose answer was lost answered no error")
		}
		takeOver(t, r.client(t), holdID)
		if err := c.AppendStop(ctx, holdID, holdrecord.CommandSet, "the move's answer was lost"); !errors.Is(err, holdrecord.ErrTakenOver) {
			t.Errorf("the old run's stop after the takeover answered %v, want ErrTakenOver", err)
		}
	})
}

func TestARunRefusedATakeoverWritesNothingInTheHold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const holdID = "h-raced"
	r := newRig(t)
	hold(t, r.client(t), holdID, holdrecord.WorkflowBucketsRestore, nil)
	late, winner := r.client(t), r.client(t)
	read := row(t, late)
	takeOver(t, winner, holdID)
	_, before := journal(t, winner, holdID)

	var refusal *holdrecord.RouteError
	if _, err := late.MoveRow(ctx, read.Gen, natsgrant.OperatorPhaseHeld, holdID, "a second takeover"); !errors.As(err, &refusal) || refusal.Code != "gen_mismatch" {
		t.Fatalf("the second takeover from gen %d answered %v, want gen_mismatch", read.Gen, err)
	}
	if _, err := late.Admit(ctx, holdID, cmd("buckets restore"), nil); !errors.Is(err, holdrecord.ErrTakenOver) {
		t.Errorf("a command of the refused run answered %v, want ErrTakenOver", err)
	}
	if _, err := late.PutRecord(ctx, holdID, "selection", "inputs", 0, json.RawMessage(`{"a":1}`)); !errors.Is(err, holdrecord.ErrTakenOver) {
		t.Errorf("a record of the refused run answered %v, want ErrTakenOver", err)
	}
	if _, after := journal(t, winner, holdID); after != before {
		t.Errorf("the refused run moved the journal from gen %d to %d", before, after)
	}
	run(t, winner, holdID, cmd("buckets restore"), nil, nil)
}

func TestARunWhoseRowReadIsOlderThanATakeoverWritesNothing(t *testing.T) {
	t.Parallel()
	const holdID = "h-stale-read"
	const command = "buckets restore"
	for name, write := range map[string]func(ctx context.Context, c *holdrecord.Client) error{
		"an admission": func(ctx context.Context, c *holdrecord.Client) error {
			_, err := c.Admit(ctx, holdID, cmd(command), nil)
			return err
		},
		"a stop entry": func(ctx context.Context, c *holdrecord.Client) error {
			return c.AppendStop(ctx, holdID, command, "stopped")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			first, replacement := r.client(t), r.client(t)
			hold(t, first, holdID, holdrecord.WorkflowBucketsRestore, nil)
			if _, err := first.Admit(t.Context(), holdID, cmd(command), nil); err != nil {
				t.Fatal(err)
			}
			_, before := journal(t, replacement, holdID)
			rowGet := func(req *http.Request) bool {
				return req.Method == http.MethodGet && req.URL.Path == "/v1/nats-hold"
			}
			fired := r.once(rowGet, func(w http.ResponseWriter, req *http.Request) bool {
				read := httptest.NewRecorder()
				r.Routes().ServeHTTP(read, req)
				takeOver(t, replacement, holdID)
				maps.Copy(w.Header(), read.Header())
				w.WriteHeader(read.Code)
				_, _ = w.Write(read.Body.Bytes())
				return true
			})
			err := write(t.Context(), r.client(t))
			if !fired.Load() {
				t.Fatal("the run read no row, so no takeover followed its read")
			}
			if !errors.Is(err, holdrecord.ErrTakenOver) {
				t.Errorf("the write after a row read older than the takeover answered %v, want ErrTakenOver", err)
			}
			if _, after := journal(t, replacement, holdID); after != before {
				t.Errorf("the journal moved from gen %d to %d", before, after)
			}
		})
	}
}

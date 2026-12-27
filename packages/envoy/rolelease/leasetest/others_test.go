package leasetest_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func TestAFakePresenceKeepsEmptyIDPresenceApartFromProcessHeartbeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := leasetest.NewPresence()
		start := time.Now()
		p.Heartbeat("ses-1", "", start)
		time.Sleep(10 * time.Minute)
		p.Heartbeat("ses-1", "proc-1", time.Now())
		record, err := p.Read(t.Context(), "ses-1", "")
		if err != nil || !record.StoredAt.Equal(start) {
			t.Fatalf("the empty-id presence reads %+v, %v; a process heartbeat refreshed it", record, err)
		}
		time.Sleep(rolelease.PresenceExpiry - 10*time.Minute - time.Nanosecond)
		if _, err := p.Read(t.Context(), "ses-1", ""); err != nil {
			t.Errorf("the empty-id presence is gone before its expiry: %v", err)
		}
		time.Sleep(time.Nanosecond)
		if _, err := p.Read(t.Context(), "ses-1", ""); !errors.Is(err, rolelease.ErrNotFound) {
			t.Errorf("the empty-id presence at its expiry reads %v, not gone", err)
		}
		if record, err := p.Read(t.Context(), "ses-1", "proc-1"); err != nil || record.ClientInstanceID != "proc-1" {
			t.Errorf("the process presence reads %+v, %v", record, err)
		}
	})
}

func TestAFakeGenerationObjectReplacesOnlyTheCopyItRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := leasetest.NewGenerationObject()
		if _, err := o.Read(t.Context()); !errors.Is(err, rolelease.ErrNoObject) {
			t.Fatalf("a missing object reads %v", err)
		}
		stamp := "serving:3:12:0f1e2d3c4b5a69788796a5b4c3d2e1f0"
		from := uint64(2)
		first, err := o.Create(rolelease.GenerationBody{Generation: 3, RecoveryID: "bootstrap", State: rolelease.GenerationServing, From: &from, Stamp: &stamp})
		if err != nil {
			t.Fatal(err)
		}
		read, err := o.Read(t.Context())
		if err != nil || read.Token != first.Token || *read.Body.Stamp != stamp || *read.Body.From != 2 {
			t.Fatalf("the object reads %+v, %v", read, err)
		}
		*read.Body.From = 9
		if again, _ := o.Read(t.Context()); *again.Body.From != 2 {
			t.Errorf("a change to a read copy changed the object")
		}
		moved, err := o.Replace(t.Context(), read, rolelease.GenerationBody{Generation: 4, RecoveryID: "bootstrap", State: rolelease.GenerationMoving})
		if err != nil || moved.Token == read.Token || moved.Body.Generation != 4 {
			t.Fatalf("a replace of the copy read answered %+v, %v", moved, err)
		}
		if _, err := o.Replace(t.Context(), read, rolelease.GenerationBody{Generation: 5, RecoveryID: "r", State: rolelease.GenerationMoving}); !errors.Is(err, rolelease.ErrObjectConflict) {
			t.Errorf("a replace of a stale copy answered %v", err)
		}
		if _, err := o.Replace(t.Context(), moved, rolelease.GenerationBody{Generation: 3, RecoveryID: "r", State: rolelease.GenerationMoving}); !errors.Is(err, rolelease.ErrLowerGeneration) {
			t.Errorf("a replace that lowers the generation answered %v", err)
		}
		if _, err := o.Replace(t.Context(), moved, rolelease.GenerationBody{Generation: 67108864, RecoveryID: "r", State: rolelease.GenerationMoving}); !errors.Is(err, rolelease.ErrObjectRefused) {
			t.Errorf("a replace at generation 2^26 answered %v", err)
		}
		if _, err := o.Replace(t.Context(), moved, rolelease.GenerationBody{Generation: 5, State: rolelease.GenerationMoving}); !errors.Is(err, rolelease.ErrObjectRefused) {
			t.Errorf("a replace with no recovery id answered %v", err)
		}
		o.LoseNextAnswer()
		if _, err := o.Replace(t.Context(), moved, rolelease.GenerationBody{Generation: 5, RecoveryID: "lost", State: rolelease.GenerationMoving}); !errors.Is(err, rolelease.ErrAnswerLost) {
			t.Errorf("a replace whose answer is lost answered %v", err)
		}
		if read, _ := o.Read(t.Context()); read.Body.Generation != 5 || read.Body.RecoveryID != "lost" {
			t.Errorf("the replace whose answer was lost reads back as %+v; it landed", read.Body)
		}

		rolled := o.Rollback(rolelease.GenerationBody{Generation: 2, RecoveryID: "old", State: rolelease.GenerationServing})
		if _, err := o.Replace(t.Context(), moved, rolelease.GenerationBody{Generation: 6, RecoveryID: "r", State: rolelease.GenerationMoving}); !errors.Is(err, rolelease.ErrObjectConflict) {
			t.Errorf("a replace of the copy read before an outside rollback answered %v", err)
		}
		if read, _ := o.Read(t.Context()); read.Body.Generation != 2 || read.Token != rolled.Token {
			t.Errorf("after the rollback the object reads %+v", read)
		}
		o.SetUnreadable(true)
		if _, err := o.Read(t.Context()); !errors.Is(err, rolelease.ErrObjectUnreadable) {
			t.Errorf("an unreadable object reads %v", err)
		}
		o.SetUnreadable(false)
		o.Delete()
		if _, err := o.Read(t.Context()); !errors.Is(err, rolelease.ErrNoObject) {
			t.Errorf("a deleted object reads %v", err)
		}
		recreated, err := o.Create(rolelease.GenerationBody{Generation: 1, RecoveryID: "fresh", State: rolelease.GenerationMoving})
		if err != nil || recreated.Token == first.Token || recreated.Token == moved.Token || recreated.Token == rolled.Token {
			t.Errorf("the recreated object answered %+v, %v; a token is never given twice", recreated, err)
		}
		if _, err := o.Create(rolelease.GenerationBody{Generation: 1, RecoveryID: "fresh", State: rolelease.GenerationMoving}); !errors.Is(err, rolelease.ErrObjectConflict) {
			t.Errorf("a create over an existing object answered %v", err)
		}
		var reads, refused int
		var landed []string
		for _, call := range o.Calls() {
			switch {
			case !call.Replace:
				reads++
			case call.Landed:
				landed = append(landed, call.Next.RecoveryID)
			default:
				refused++
			}
		}
		if reads != 7 || refused != 5 || len(landed) != 2 || landed[0] != "bootstrap" || landed[1] != "lost" {
			t.Errorf("the object records %d reads, %d refused replaces and the landed replaces %q; want 7, 5 and [bootstrap lost]", reads, refused, landed)
		}
	})
}

func TestAFakeExecutorRecordsEveryCallAndCanHoldAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		journal := leasetest.NewJournal()
		e := leasetest.NewExecutor(journal)
		held := e.Hold(leasetest.ExecutorAnswer{Result: rolelease.ExecutionResult{Outcome: rolelease.ExecutionNotSent}})
		e.Answer(leasetest.ExecutorAnswer{Result: rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored}})
		e.Answer(leasetest.ExecutorAnswer{Err: rolelease.ErrAnswerLost})
		action := rolelease.ExecutorAction{Target: "notifications.envoy.role.PROJ.reviewer", MsgID: "msg-1"}

		var first rolelease.ExecutionResult
		done := make(chan struct{})
		go func() {
			defer close(done)
			first, _ = e.Execute(context.Background(), action)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the held execution answered before its release")
		default:
		}
		second, err := e.Execute(t.Context(), action)
		if err != nil || second.Outcome != rolelease.ExecutionStored {
			t.Errorf("the second execution answered %+v, %v", second, err)
		}
		held.Release()
		<-done
		if first.Outcome != rolelease.ExecutionNotSent {
			t.Errorf("the released execution answered %+v", first)
		}
		if _, err := e.Execute(t.Context(), action); !errors.Is(err, rolelease.ErrAnswerLost) {
			t.Errorf("the third execution answered %v", err)
		}
		if _, err := e.Execute(t.Context(), action); err == nil {
			t.Errorf("an execution with no scripted answer succeeded")
		}
		if calls := journal.ExecutorCalls(); len(calls) != 4 || len(e.Calls()) != 4 || len(journal.Landed()) != 0 {
			t.Errorf("the journal records %d executor calls and %d landed writes", len(calls), len(journal.Landed()))
		}
	})
}

func TestAFakeGenerationObjectHoldsOnlyTheBodiesThatTheRealObjectHolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		shortest, err := rolegeneration.Body{Generation: 3, RecoveryID: "r", State: rolegeneration.Serving}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		longest := rolegeneration.MaxBodyBytes - len(shortest) + 1
		text := func(s string) *string { return &s }
		over := int64(67108864)
		overU := uint64(67108864)
		atMax := int64(67108863)
		atMaxU := uint64(67108863)
		for _, row := range []struct {
			name       string
			generation int64
			from       *int64
			fromU      *uint64
			recovery   string
			stamp      *string
			held       bool
		}{
			{"a body at the byte limit", 3, nil, nil, strings.Repeat("r", longest), nil, true},
			{"a body one byte over the limit", 3, nil, nil, strings.Repeat("r", longest+1), nil, false},
			{"a recovery id whose escapes pass the limit", 3, nil, nil, strings.Repeat("<", longest/2), nil, false},
			{"a stamp that passes the limit", 3, nil, nil, "r", text(strings.Repeat("s", longest+2)), false},
			{"a recovery id that is not UTF-8", 3, nil, nil, "r\xff", nil, false},
			{"a stamp that is not UTF-8", 3, nil, nil, "r", text("s\xff"), false},
			{"generation at 67108863", 67108863, &atMax, &atMaxU, "r", nil, true},
			{"generation at 67108864", 67108864, nil, nil, "r", nil, false},
			{"from at 67108864", 3, &over, &overU, "r", nil, false},
		} {
			_, refused := rolegeneration.Body{Generation: row.generation, RecoveryID: row.recovery, State: rolegeneration.Serving, From: row.from, Stamp: row.stamp}.Encode()
			if (refused == nil) != row.held {
				t.Fatalf("%s: the real object's body encodes with %v, want held %t", row.name, refused, row.held)
			}
			body := rolelease.GenerationBody{Generation: uint64(row.generation), RecoveryID: row.recovery, State: rolelease.GenerationServing, From: row.fromU, Stamp: row.stamp}
			var want error
			if !row.held {
				want = rolelease.ErrObjectRefused
			}
			if _, err := leasetest.NewGenerationObject().Create(body); !errors.Is(err, want) {
				t.Errorf("%s: a create answered %v, want %v", row.name, err, want)
			}
			o := leasetest.NewGenerationObject()
			read, err := o.Create(rolelease.GenerationBody{Generation: 2, RecoveryID: "r", State: rolelease.GenerationMoving})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := o.Replace(t.Context(), read, body); !errors.Is(err, want) {
				t.Errorf("%s: a replace answered %v, want %v", row.name, err, want)
			}
			o.Rollback(body)
			want = nil
			if !row.held {
				want = rolelease.ErrObjectUnreadable
			}
			if _, err := o.Read(t.Context()); !errors.Is(err, want) {
				t.Errorf("%s: a read of the body that a writer outside the protocol stored answered %v, want %v", row.name, err, want)
			}
		}
	})
}

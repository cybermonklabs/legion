package roleservice

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func mutationLease(r *engineRig, holder bool) rolelease.Lease {
	lease := rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 1, Count: 4}, Side: rolelease.SideListener,
		Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: testStream}},
	}}
	if holder {
		lease.Active.Holder = &rolelease.Holder{Session: testSession, ClientInstanceID: "process-one", LivePushContext: r.caller.Outer.ContextID, ClaimedAt: rolelease.RecordTime(r.clock.now)}
		r.presence.Heartbeat(testSession, "process-one", r.clock.now)
	}
	return lease
}

func mutationClaimRequest() rolelease.ClaimRequest {
	return rolelease.ClaimRequest{ClientInstanceID: "process-one", Mode: rolelease.ClaimSoft, Coordinator: true}
}

func mutationStoredLease(t *testing.T, r *engineRig) rolelease.Lease {
	t.Helper()
	key, err := rolelease.LeaseKey(1, testRole)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := r.store.Peek(key)
	if !ok {
		t.Fatal("lease missing")
	}
	lease, err := rolelease.DecodeLease(key, entry.Value)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func mutationCopy(t *testing.T, r *engineRig, publication string, accepting bool) (string, rolelease.MailboxCopy) {
	t.Helper()
	caller := rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: testSession, Session: testSession}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: rolelease.SendKeyHash(caller, publication)})
	if err != nil {
		t.Fatal(err)
	}
	record, batch, err := rolelease.AdmitSend(key, rolelease.CanonicalSend{
		PublicationID: publication, OriginSubject: "envoy.roles.v1.send.session." + testSession + "." + r.caller.Outer.ContextID,
		StatedSender: testSession, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: &caller,
		Role: testRole, Project: "INFRA", Envelope: r.request.Envelope, CreatedAt: r.clock.now,
	}, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Apply(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleMailboxSubject("INFRA", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	last, err := r.mail.Last(t.Context(), subject)
	if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
		t.Fatal(err)
	}
	publish, err := rolelease.SendCopy(record, testStream, last.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	r.mail.NextStoredAt(r.clock.now)
	ack, err := r.mail.Publish(t.Context(), publish)
	if err != nil {
		t.Fatal(err)
	}
	copy, err := r.mail.Get(t.Context(), ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if !accepting {
		stored, err := rolelease.VerifyRoleCopy(record, ack, copy)
		if err != nil {
			t.Fatal(err)
		}
		index, err := rolelease.IndexWrite(key, record, stored)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.Apply(t.Context(), index); err != nil {
			t.Fatal(err)
		}
		entry, _ := r.store.Peek(key)
		indexed, _ := r.store.Peek(index.Ops[0].Key)
		_, batch, err = rolelease.MarkStored(key, entry, stored, indexed, strings.Repeat("b", 32))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.Apply(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}
	return key, copy
}

func mutationReceipt(copy rolelease.MailboxCopy) rolelease.ReceiptRequest {
	return rolelease.ReceiptRequest{ClientInstanceID: "process-one", Pair: rolelease.Pair{Generation: 1, Count: 4}, Project: "INFRA", PublicationID: copy.PublicationID, Sequence: copy.Sequence}
}

func mutationInput(copy rolelease.MailboxCopy, attempt string) rolelease.InputClaimRequest {
	return rolelease.InputClaimRequest{ClientInstanceID: "process-one", Pair: rolelease.Pair{Generation: 1, Count: 4}, Binding: rolelease.InputBinding{
		AttemptID: attempt, PublicationID: copy.PublicationID, Role: testRole, Project: "INFRA", StreamID: testStream, Sequence: copy.Sequence,
	}}
}

func TestMutationClaimAnswersCommittedBoundsWithoutReread(t *testing.T) {
	r := newEngineRig(t)
	lease := mutationLease(r, false)
	lease.Active.Projects["INFRA"] = rolelease.ProjectState{StreamID: testStream, Handled: 7, Floor: 9}
	lease.Active.Projects["OTHER"] = rolelease.ProjectState{StreamID: testStream, Handled: 10}
	putEngineLease(t, r, lease)
	r.caller.Effective.Process = "process-one"
	r.gen.beforeRight = func() {
		current := mutationStoredLease(t, r)
		if current.Active.Holder != nil {
			state := current.Active.Projects["INFRA"]
			state.Handled = 21
			current.Active.Projects["INFRA"] = state
			putEngineLease(t, r, current)
		}
	}
	decision, err := r.e.claim(t.Context(), r.caller, testRole, mutationClaimRequest())
	if err != nil || decision.Outcome != rolelease.ClaimGranted || decision.Answer == nil {
		t.Fatalf("claim=%+v, %v", decision, err)
	}
	answer := decision.Answer
	if answer.Session != testSession || answer.ClientInstanceID != "process-one" || answer.Pair.Count != 5 || answer.Projects["INFRA"].Handled != 7 || answer.Projects["INFRA"].Floor != 9 || len(answer.Projects) != 1 {
		t.Fatalf("claim answer changed after its commit: %+v", answer)
	}
	if r.store.gets != 1 {
		t.Fatalf("claim rebuilt its answer with %d reads", r.store.gets)
	}
}

func TestMutationConcurrentClaimsHaveOneWinner(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, false))
	r.e.cfg.Store = r.store.Bucket
	start := make(chan struct{})
	type result struct {
		decision rolelease.ClaimDecision
		err      error
	}
	results := make(chan result, 100)
	var ready sync.WaitGroup
	ready.Add(100)
	for i := range 100 {
		caller := r.caller
		caller.Effective.Session = fmt.Sprintf("ses_claimant%d", i)
		caller.Effective.Identity = caller.Effective.Session
		caller.Outer.Identity = caller.Effective.Session
		caller.Effective.Process = "process-one"
		r.presence.Heartbeat(caller.Effective.Session, "process-one", r.clock.now)
		go func() {
			ready.Done()
			<-start
			decision, err := r.e.claim(t.Context(), caller, testRole, mutationClaimRequest())
			results <- result{decision, err}
		}()
	}
	ready.Wait()
	close(start)
	wins := 0
	for range 100 {
		result := <-results
		if result.err != nil {
			t.Fatal(result.err)
		}
		switch result.decision.Outcome {
		case rolelease.ClaimGranted:
			wins++
		case rolelease.ClaimHeld:
		default:
			t.Fatalf("claim outcome=%s", result.decision.Outcome)
		}
	}
	if wins != 1 || mutationStoredLease(t, r).Active.Pair.Count != 5 {
		t.Fatalf("wins=%d lease=%+v", wins, mutationStoredLease(t, r).Active)
	}
}

func TestMutationAuthorityCannotComeFromRequests(t *testing.T) {
	for _, mode := range []string{"read-only", "approve-only", "foreign-project", "foreign-session", "foreign-process", "service"} {
		t.Run(mode, func(t *testing.T) {
			r := newEngineRig(t)
			putEngineLease(t, r, mutationLease(r, true))
			_, copy := mutationCopy(t, r, "authority-copy", false)
			claim := mutationClaimRequest()
			claim.Session, claim.Projects = testSession, []string{"INFRA"}
			receipt := mutationReceipt(copy)
			input := mutationInput(copy, "authority-attempt")
			scope, _ := (rolelease.ReadCaller{Projects: []string{"INFRA"}}).Scope()
			receipt.Scope, input.Scope = scope, scope
			switch mode {
			case "read-only":
				r.caller.Effective.Scope.ReadOnly = true
			case "approve-only":
				r.caller.Effective.Scope.ApproveOnly = true
			case "foreign-project":
				r.caller.Effective.Scope.Projects = []string{"OTHER"}
			case "foreign-session":
				claim.Session, receipt.Session, input.Session = "ses_foreign", "ses_foreign", "ses_foreign"
			case "foreign-process":
				r.caller.Effective.Process = "verified-process"
			case "service":
				r.caller = r.listener()
			}
			before := r.store.LastSequence()
			d, err := r.e.claim(t.Context(), r.caller, testRole, claim)
			if err == nil && d.Outcome == rolelease.ClaimGranted {
				t.Fatalf("unauthorized claim=%+v", d)
			}
			rd, err := r.e.receipt(t.Context(), r.caller, testRole, receipt)
			if err == nil && (rd.Outcome == rolelease.ReceiptCommitted || rd.Outcome == rolelease.ReceiptSettled) {
				t.Fatalf("unauthorized receipt=%+v", rd)
			}
			id, err := r.e.inputClaim(t.Context(), r.caller, input)
			if err == nil && id.Outcome == rolelease.InputAuthorized {
				t.Fatalf("unauthorized input=%+v", id)
			}
			if r.store.LastSequence() != before {
				t.Fatal("unauthorized mutation wrote durable state")
			}
		})
	}
}

func TestMutationClaimFailureNeverReturnsAuthorization(t *testing.T) {
	for _, mode := range []string{"full", "lost", "conflict", "attempt-ended", "generation-ended"} {
		t.Run(mode, func(t *testing.T) {
			r := newEngineRig(t)
			putEngineLease(t, r, mutationLease(r, false))
			applies := 0
			r.store.beforeApply = func(rolelease.Batch) error {
				applies++
				if mode == "conflict" && applies == 1 {
					return rolelease.ErrConditionFailed
				}
				return nil
			}
			switch mode {
			case "full":
				r.store.SetMaxBytes(r.store.StoredBytes())
			case "lost":
				r.store.LoseNextAnswer()
			case "attempt-ended":
				r.gen.beforeRight = r.cancel
			case "generation-ended":
				r.gen.beforeRight = func() { r.gen.ended = true }
			}
			d, err := r.e.claim(t.Context(), r.caller, testRole, mutationClaimRequest())
			if mode == "conflict" {
				if err != nil || d.Outcome != rolelease.ClaimGranted || applies != 2 {
					t.Fatalf("conflict retry=%+v,%v applies=%d", d, err, applies)
				}
				return
			}
			if d.Outcome != rolelease.ClaimUnavailable || d.Answer != nil || d.Lease != nil || applies != 1 {
				t.Fatalf("failed claim=%+v,%v applies=%d", d, err, applies)
			}
		})
	}
}

func TestMutationNoLeaseAndActivationNeverCreateLease(t *testing.T) {
	for _, activating := range []bool{false, true} {
		r := newEngineRig(t)
		if activating {
			lease := rolelease.Lease{Generation: 1, Role: testRole, Activating: &rolelease.Activating{ActivationID: strings.Repeat("a", 32), Deadline: rolelease.RecordTime(r.clock.now), Mover: rolelease.MoverFirstUse, Phase: rolelease.PhasePrepared}}
			putEngineLease(t, r, lease)
		}
		before := r.store.LastSequence()
		d, err := r.e.claim(t.Context(), r.caller, testRole, mutationClaimRequest())
		if err != nil {
			t.Fatal(err)
		}
		if activating {
			if d.Outcome != rolelease.ClaimUnavailable {
				t.Fatalf("activating claim=%+v", d)
			}
		} else if d.Outcome != rolelease.ClaimNoLease || d.NoLease == nil || d.NoLease.RetryAfter != rolelease.NoLeaseRetryAfter {
			t.Fatalf("no-lease claim=%+v", d)
		}
		if r.store.LastSequence() != before {
			t.Fatal("claim enabled first lease")
		}
	}
}

func TestMutationReleaseAndReleaseAllPreserveScopeAndNoop(t *testing.T) {
	r := newEngineRig(t)
	lease := mutationLease(r, true)
	lease.Active.Projects["INFRA"] = rolelease.ProjectState{StreamID: testStream, Handled: 3, Floor: 5, ExposedThrough: 8}
	putEngineLease(t, r, lease)
	foreign := mutationLease(r, true)
	foreign.Role = "OTHER.reviewer"
	foreign.Active.Projects = map[string]rolelease.ProjectState{"OTHER": {StreamID: testStream}}
	putEngineLease(t, r, foreign)
	foreignKey, _ := foreign.Key()
	foreignBefore, _ := r.store.Peek(foreignKey)
	ds, err := r.e.releaseAll(t.Context(), r.caller, rolelease.ReleaseAllRequest{ClientInstanceID: "process-one"})
	if err != nil || len(ds) != 1 || ds[0].Outcome != rolelease.ReleaseReleased {
		t.Fatalf("release-all=%+v,%v", ds, err)
	}
	current := mutationStoredLease(t, r)
	state := current.Active.Projects["INFRA"]
	if current.Active.Holder != nil || current.Active.Pair.Count != 5 || state.Handled != 3 || state.Floor != 5 || state.UncertainThrough != 8 {
		t.Fatalf("release discarded state: %+v", current)
	}
	foreignAfter, _ := r.store.Peek(foreignKey)
	if foreignAfter.Revision != foreignBefore.Revision {
		t.Fatal("release-all wrote outside the caller's projects")
	}
	r.store.beforeApply = func(rolelease.Batch) error { t.Error("no-op reached Apply"); return rolelease.ErrStoreFull }
	d, err := r.e.release(t.Context(), r.caller, testRole, rolelease.ReleaseRequest{ClientInstanceID: "process-one"})
	if err != nil || d.Outcome != rolelease.ReleaseUnchanged {
		t.Fatalf("vacant release=%+v,%v", d, err)
	}
	if _, err := r.e.releaseAll(t.Context(), r.caller, rolelease.ReleaseAllRequest{ClientInstanceID: "process-one"}); err != nil {
		t.Fatal(err)
	}
}

func TestMutationReceiptUsesStoredPrefixAndCompletesAdmission(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, first := mutationCopy(t, r, "first-copy", true)
	secondKey, second := mutationCopy(t, r, "second-copy", true)
	before := mutationStoredLease(t, r).Active.Projects["INFRA"].Handled
	d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(second))
	if err != nil || d.Outcome != rolelease.ReceiptRetry || d.Blocker == nil || d.Blocker.Sequence != first.Sequence || d.Credit {
		t.Fatalf("later receipt skipped blocker: %+v,%v", d, err)
	}
	if mutationStoredLease(t, r).Active.Projects["INFRA"].Handled != before {
		t.Fatal("blocked receipt moved handled position")
	}
	entry, _ := r.store.Peek(secondKey)
	record, err := admission(entry)
	if err != nil || record.State != rolelease.SendStored {
		t.Fatalf("accepting admission not completed: %+v,%v", record, err)
	}
	for _, copy := range []rolelease.MailboxCopy{first, second} {
		d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
		if err != nil || d.Outcome != rolelease.ReceiptCommitted || !d.Credit || d.Position != copy.Sequence {
			t.Fatalf("receipt=%+v,%v", d, err)
		}
		answer, ok := d.Answer(copy.Sequence)
		if !ok {
			t.Fatal("committed decision has no canonical receipt answer")
		}
		body, err := native.EncodeRoleReceiptAnswer(answer)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := native.DecodeRoleReceiptAnswer(body)
		if err != nil || decoded.Outcome != native.ReceiptOutcomeSuccess || decoded.Position != copy.Sequence {
			t.Fatalf("receipt codec=%+v,%v", decoded, err)
		}
	}
}

func TestMutationOldReceiptLosesClaimCASRace(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, copy := mutationCopy(t, r, "race-copy", false)
	other := r.caller
	other.Outer.Identity, other.Effective.Session, other.Effective.Identity = "ses_next", "ses_next", "ses_next"
	fired := false
	r.store.beforeApply = func(batch rolelease.Batch) error {
		for _, kind := range batch.Kinds {
			if kind == rolelease.WriteReceipt && !fired {
				fired = true
				r.store.beforeApply = nil
				request := mutationClaimRequest()
				request.Mode = rolelease.ClaimHard
				if d, err := r.e.claim(t.Context(), other, testRole, request); err != nil || d.Outcome != rolelease.ClaimGranted {
					t.Fatalf("racing claim=%+v,%v", d, err)
				}
			}
		}
		return nil
	}
	d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
	if err != nil || d.Outcome != rolelease.ReceiptOtherHolder || d.Credit || !fired || mutationStoredLease(t, r).Active.Projects["INFRA"].Handled != 0 {
		t.Fatalf("stale receipt=%+v,%v raced=%v", d, err, fired)
	}
}

func TestMutationReceiptUnknownAndFullCASGiveNoCredit(t *testing.T) {
	for _, lost := range []bool{false, true} {
		r := newEngineRig(t)
		putEngineLease(t, r, mutationLease(r, true))
		_, copy := mutationCopy(t, r, "uncertain-receipt", false)
		applies := 0
		r.store.beforeApply = func(rolelease.Batch) error { applies++; return nil }
		if lost {
			r.store.LoseNextAnswer()
		} else {
			r.store.SetMaxBytes(r.store.StoredBytes())
		}
		d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
		if d.Outcome != rolelease.ReceiptRetry || d.Credit || d.Write != nil || applies != 1 {
			t.Fatalf("uncertain receipt=%+v,%v applies=%d", d, err, applies)
		}
		if lost && err == nil {
			t.Fatal("lost answer did not report unavailable")
		}
	}
}

func TestMutationReceiptRetainedIndexAndWrongPublication(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, copy := mutationCopy(t, r, "retained-receipt", false)
	if err := r.mail.Delete(copy.Sequence); err != nil {
		t.Fatal(err)
	}
	wrong := mutationReceipt(copy)
	wrong.PublicationID = "another-publication"
	d, err := r.e.receipt(t.Context(), r.caller, testRole, wrong)
	if err != nil || d.Outcome != rolelease.ReceiptNotOwed || d.Credit {
		t.Fatalf("wrong publication=%+v,%v", d, err)
	}
	d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
	if err != nil || d.Outcome != rolelease.ReceiptCommitted || d.Position != copy.Sequence {
		t.Fatalf("retained admission receipt=%+v,%v", d, err)
	}
}

func TestMutationInputAndClearKeepExactOwnerAndProof(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, first := mutationCopy(t, r, "first-input", false)
	_, second := mutationCopy(t, r, "second-input", false)
	one, err := r.e.inputClaim(t.Context(), r.caller, mutationInput(first, "attempt-one"))
	if err != nil || one.Outcome != rolelease.InputAuthorized || one.Owner == nil {
		t.Fatalf("input=%+v,%v", one, err)
	}
	before := r.store.LastSequence()
	replay, err := r.e.inputClaim(t.Context(), r.caller, mutationInput(first, "attempt-one"))
	if err != nil || replay.Outcome != rolelease.InputAuthorized || r.store.LastSequence() != before {
		t.Fatalf("input replay=%+v,%v", replay, err)
	}
	conflict := mutationInput(second, "attempt-one")
	if d, err := r.e.inputClaim(t.Context(), r.caller, conflict); err != nil || d.Outcome != rolelease.InputConflict {
		t.Fatalf("conflicting binding=%+v,%v", d, err)
	}
	for _, proof := range []rolelease.AttemptEvidence{rolelease.AttemptsTimedOut, rolelease.AttemptsCancelRequested, rolelease.AttemptsQueueEmpty, rolelease.AttemptsAdmitted} {
		d, err := r.e.ownerClear(t.Context(), r.caller, *one.Owner, proof)
		if err != nil || d.Outcome == rolelease.ClearCleared || r.store.LastSequence() != before {
			t.Fatalf("unproved clear=%+v,%v", d, err)
		}
	}
	two, err := r.e.inputClaim(t.Context(), r.caller, mutationInput(second, "attempt-two"))
	if err != nil || two.Outcome != rolelease.InputAuthorized || two.Owner == nil {
		t.Fatalf("second input=%+v,%v", two, err)
	}
	before = r.store.LastSequence()
	stale, err := r.e.ownerClear(t.Context(), r.caller, *one.Owner, rolelease.AttemptsJoined)
	if err != nil || stale.Outcome != rolelease.ClearStale || r.store.LastSequence() != before {
		t.Fatalf("late clear=%+v,%v", stale, err)
	}
	foreign := r.caller
	foreign.Effective.Session = "ses_foreign"
	if d, err := r.e.ownerClear(t.Context(), foreign, *two.Owner, rolelease.AttemptsJoined); err == nil && d.Outcome == rolelease.ClearCleared {
		t.Fatalf("foreign owner cleared=%+v", d)
	}
	cleared, err := r.e.ownerClear(t.Context(), r.caller, *two.Owner, rolelease.AttemptsCannotCommit)
	if err != nil || cleared.Outcome != rolelease.ClearCleared {
		t.Fatalf("proved clear=%+v,%v", cleared, err)
	}
	state := mutationStoredLease(t, r).Active.Projects["INFRA"]
	if state.Owner != nil || state.ExposedThrough != first.Sequence || state.UncertainThrough != first.Sequence {
		t.Fatalf("clear discarded inherited exposure: %+v", state)
	}
}

func TestMutationInputUnknownCASNeverAuthorizes(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, copy := mutationCopy(t, r, "uncertain-input", false)
	r.store.LoseNextAnswer()
	d, err := r.e.inputClaim(t.Context(), r.caller, mutationInput(copy, "immutable-attempt"))
	if err == nil || d.Outcome != rolelease.InputUnavailable || d.Owner != nil || d.Lease != nil {
		t.Fatalf("unknown input authorization=%+v,%v", d, err)
	}
	d, err = r.e.inputClaim(t.Context(), r.caller, mutationInput(copy, "immutable-attempt"))
	if err != nil || d.Outcome != rolelease.InputAuthorized || d.Owner == nil || d.Owner.AttemptID != "immutable-attempt" {
		t.Fatalf("same binding replay=%+v,%v", d, err)
	}
}

func TestMutationMalformedInputAndReceiptNeverWrite(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, copy := mutationCopy(t, r, "malformed-copy", false)
	before := r.store.LastSequence()
	request := mutationInput(copy, "")
	if d, err := r.e.inputClaim(t.Context(), r.caller, request); err == nil || d.Outcome != rolelease.InputUnavailable {
		t.Fatalf("malformed input=%+v,%v", d, err)
	}
	receipt := mutationReceipt(copy)
	receipt.Sequence = 0
	if d, err := r.e.receipt(t.Context(), r.caller, testRole, receipt); err == nil || d.Outcome != rolelease.ReceiptRetry {
		t.Fatalf("malformed receipt=%+v,%v", d, err)
	}
	if r.store.LastSequence() != before {
		t.Fatal("malformed request wrote durable state")
	}
}

func mutationPendingRefusal(t *testing.T, r *engineRig, copy rolelease.MailboxCopy) {
	t.Helper()
	lease := mutationStoredLease(t, r)
	state := lease.Active.Projects["INFRA"]
	caller := rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: testSession, Session: testSession}
	state.Pending = &rolelease.PendingSlot{Refusal: &rolelease.PendingRefusal{
		PublicationID: copy.PublicationID, Digest: copy.Digest.String(), IDHash: rolelease.SendKeyHash(caller, copy.PublicationID),
		StreamID: testStream, Subject: copy.Subject, Sequence: copy.Sequence,
		Reason: "unsupported_input", Nonce: strings.Repeat("c", 32), Holder: testSession, Pair: lease.Active.Pair,
	}}
	lease.Active.Projects["INFRA"] = state
	putEngineLease(t, r, lease)
}

func TestMutationReceiptPendingRefusalWaitsWithoutSettlement(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	key, copy := mutationCopy(t, r, "pending-refusal", false)
	if err := r.e.wake(t.Context(), r.gen.state, key); err != nil {
		t.Fatal(err)
	}
	mutationPendingRefusal(t, r, copy)
	for attempt := range 2 {
		d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
		if err != nil || d.Outcome != rolelease.ReceiptRetry || d.Help != rolelease.HelpDrain || d.Credit || d.Write != nil {
			t.Fatalf("attempt %d: pending refusal receipt=%+v,%v", attempt, d, err)
		}
		answer, ok := d.Answer(copy.Sequence)
		if !ok || answer.ReceiptSeq != copy.Sequence || answer.RetryAfterMs != 1000 || answer.Position != 0 {
			t.Fatalf("pending refusal retry answer=%+v,ok=%t", answer, ok)
		}
	}
	state := mutationStoredLease(t, r).Active.Projects["INFRA"]
	if state.Handled != copy.Sequence || state.Pending == nil || state.Pending.Refusal == nil {
		t.Fatalf("partial help state=%+v", state)
	}
	if len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || len(r.journal.Of(rolelease.WriteRefusalMove)) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || len(r.journal.Of(rolelease.WriteReceipt)) != 0 {
		t.Fatalf("partial help journal=%+v", r.journal.Landed())
	}
	stored, err := r.notes.Get(t.Context(), r.journal.Of(rolelease.WriteDeadLetter)[0].Sequence)
	if err != nil {
		t.Fatal(err)
	}
	letter, err := native.DecodeDeadLetter(stored.Body)
	if err != nil || letter.Identity.MailboxSubject != copy.Subject || letter.Identity.MailboxSeq != copy.Sequence || letter.MailboxStreamID != testStream || letter.Reason.Kind != "unsupported_input" || letter.DeadLetterHolder == nil || letter.DeadLetterHolder.Holder != testSession || letter.DeadLetterHolder.HolderEpoch != 4 {
		t.Fatalf("partial help dead letter=%+v,%v", letter, err)
	}
	entry, _ := r.store.Peek(key)
	record, err := admission(entry)
	if err != nil || record.State != rolelease.SendStored {
		t.Fatalf("receipt settled the refused admission: %+v,%v", record, err)
	}
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	subject, err := bus.KeptSessionSubject("INFRA", testSession)
	if err != nil {
		t.Fatal(err)
	}
	notices := r.journal.Of(rolelease.WriteSenderNotice)
	if len(notices) != 1 || notices[0].Subject != subject || notices[0].MsgID != rolelease.NoticeMsgID(copy.PublicationID, strings.Repeat("c", 32)) {
		t.Fatalf("pass sender notices=%+v", notices)
	}
	entry, _ = r.store.Peek(key)
	record, err = admission(entry)
	if err != nil || record.State != rolelease.SendSettled || mutationStoredLease(t, r).Active.Projects["INFRA"].Pending != nil {
		t.Fatalf("pass left the refusal unfinished: %+v,%v", record, err)
	}
	before := len(r.journal.Landed())
	d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
	if err != nil || d.Outcome != rolelease.ReceiptSettled || d.Position != copy.Sequence || d.Credit || len(r.journal.Landed()) != before {
		t.Fatalf("receipt after the completed refusal=%+v,%v", d, err)
	}
}

func TestMutationReceiptAfterCommittedExpiryHasNoCredit(t *testing.T) {
	r := newEngineRig(t)
	lease := mutationLease(r, true)
	lease.Active.Projects["INFRA"] = rolelease.ProjectState{StreamID: testStream, Floor: 7}
	putEngineLease(t, r, lease)
	before := r.store.LastSequence()
	d, err := r.e.receipt(t.Context(), r.caller, testRole, rolelease.ReceiptRequest{
		ClientInstanceID: "process-one", Pair: lease.Active.Pair, Project: "INFRA", PublicationID: "expired-copy", Sequence: 5,
	})
	if err != nil || d.Outcome != rolelease.ReceiptSettled || d.Position != 7 || d.Credit || r.store.LastSequence() != before {
		t.Fatalf("covered receipt=%+v,%v", d, err)
	}
}

func TestMutationInputCoveredCopyNeedsNoMailbox(t *testing.T) {
	for _, handled := range []bool{false, true} {
		r := newEngineRig(t)
		lease := mutationLease(r, true)
		state := lease.Active.Projects["INFRA"]
		want := rolelease.InputExpired
		if handled {
			state.Handled, want = 5, rolelease.InputHandled
		} else {
			state.Floor = 5
		}
		lease.Active.Projects["INFRA"] = state
		putEngineLease(t, r, lease)
		before := r.store.LastSequence()
		request := rolelease.InputClaimRequest{ClientInstanceID: "process-one", Pair: lease.Active.Pair, Binding: rolelease.InputBinding{
			AttemptID: "covered-attempt", PublicationID: "covered-copy", Role: testRole, Project: "INFRA", StreamID: testStream, Sequence: 4,
		}}
		d, err := r.e.inputClaim(t.Context(), r.caller, request)
		if err != nil || d.Outcome != want || d.Owner != nil || r.store.LastSequence() != before {
			t.Fatalf("covered input=%+v,%v want=%s", d, err, want)
		}
	}
}

func TestMutationOwnerClearUnknownCASNeverReportsCleared(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, copy := mutationCopy(t, r, "clear-unknown", false)
	input, err := r.e.inputClaim(t.Context(), r.caller, mutationInput(copy, "clear-attempt"))
	if err != nil || input.Owner == nil {
		t.Fatalf("input=%+v,%v", input, err)
	}
	r.store.LoseNextAnswer()
	d, err := r.e.ownerClear(t.Context(), r.caller, *input.Owner, rolelease.AttemptsJoined)
	if err == nil || d.Outcome != rolelease.ClearUnavailable || d.Lease != nil {
		t.Fatalf("unknown clear=%+v,%v", d, err)
	}
}

func TestMutationClaimAllScopeIncludesEveryCommittedProject(t *testing.T) {
	r := newEngineRig(t)
	lease := mutationLease(r, false)
	lease.Active.Projects["OTHER"] = rolelease.ProjectState{StreamID: testStream, Handled: 13, Floor: 17}
	putEngineLease(t, r, lease)
	r.caller.Effective.Scope = native.CanonicalScope{Scope: native.RoleScopeAll}
	d, err := r.e.claim(t.Context(), r.caller, testRole, mutationClaimRequest())
	if err != nil || d.Answer == nil || len(d.Answer.Projects) != 2 || d.Answer.Projects["OTHER"].Handled != 13 || d.Answer.Projects["OTHER"].Floor != 17 {
		t.Fatalf("all-project claim=%+v,%v", d, err)
	}
}

func TestMutationVerifiedProcessOverridesEmptyRequest(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, false))
	r.caller.Effective.Process = "verified-process"
	request := mutationClaimRequest()
	request.ClientInstanceID = ""
	d, err := r.e.claim(t.Context(), r.caller, testRole, request)
	if err != nil || d.Answer == nil || d.Answer.ClientInstanceID != "verified-process" {
		t.Fatalf("verified process=%+v,%v", d, err)
	}
}

func TestMutationReleaseUnknownCASNeverReportsReleased(t *testing.T) {
	for _, all := range []bool{false, true} {
		r := newEngineRig(t)
		putEngineLease(t, r, mutationLease(r, true))
		r.store.LoseNextAnswer()
		if all {
			ds, err := r.e.releaseAll(t.Context(), r.caller, rolelease.ReleaseAllRequest{ClientInstanceID: "process-one"})
			if err == nil || len(ds) != 0 {
				t.Fatalf("unknown release-all=%+v,%v", ds, err)
			}
			continue
		}
		d, err := r.e.release(t.Context(), r.caller, testRole, rolelease.ReleaseRequest{ClientInstanceID: "process-one"})
		if err == nil || d.Outcome != rolelease.ReleaseUnavailable || d.Lease != nil {
			t.Fatalf("unknown release=%+v,%v", d, err)
		}
	}
}

func TestMutationReleaseFreezesHandBackPresence(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	d, err := r.e.release(t.Context(), r.caller, testRole, rolelease.ReleaseRequest{NamesLaneTopic: true})
	if err != nil || d.Outcome != rolelease.ReleaseHandedBack || d.Lease == nil || d.Lease.Active.Holder.HandBack == nil {
		t.Fatalf("hand-back=%+v,%v", d, err)
	}
	if d.Lease.Active.Holder.HandBack.AgeBase != rolelease.RecordTime(r.clock.now) || d.Lease.Active.Pair.Count != 4 {
		t.Fatalf("hand-back changed age or epoch: %+v", d.Lease.Active)
	}
	before := r.store.LastSequence()
	d, err = r.e.release(t.Context(), r.caller, testRole, rolelease.ReleaseRequest{NamesLaneTopic: true})
	if err != nil || d.Outcome != rolelease.ReleaseUnchanged || r.store.LastSequence() != before {
		t.Fatalf("repeated hand-back=%+v,%v", d, err)
	}
}

func TestMutationInputNewClaimRequiresExactCurrentCopy(t *testing.T) {
	for _, wrong := range []string{"publication", "stream", "absent"} {
		r := newEngineRig(t)
		putEngineLease(t, r, mutationLease(r, true))
		_, copy := mutationCopy(t, r, "bound-input", false)
		request := mutationInput(copy, "bound-attempt")
		switch wrong {
		case "publication":
			request.Binding.PublicationID = "wrong-publication"
		case "stream":
			request.Binding.StreamID = strings.Repeat("f", 32)
		case "absent":
			if err := r.mail.Delete(copy.Sequence); err != nil {
				t.Fatal(err)
			}
		}
		before := r.store.LastSequence()
		d, err := r.e.inputClaim(t.Context(), r.caller, request)
		if err != nil || d.Outcome != rolelease.InputUnresolved || d.Owner != nil || r.store.LastSequence() != before {
			t.Fatalf("%s binding=%+v,%v", wrong, d, err)
		}
	}
}

func TestMutationScopeUsesCanonicalRefusalDispositions(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, copy := mutationCopy(t, r, "hidden-input", false)
	r.caller.Effective.Scope.Projects = []string{"OTHER"}
	before := r.store.LastSequence()
	receipt, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
	if err != nil || receipt.Outcome != rolelease.ReceiptNotOwed || receipt.Credit {
		t.Fatalf("hidden receipt=%+v,%v", receipt, err)
	}
	input, err := r.e.inputClaim(t.Context(), r.caller, mutationInput(copy, "hidden-attempt"))
	if err != nil || input.Outcome != rolelease.InputForbidden || input.Owner != nil {
		t.Fatalf("hidden input=%+v,%v", input, err)
	}
	if r.store.LastSequence() != before {
		t.Fatal("hidden copy mutation wrote durable state")
	}
}

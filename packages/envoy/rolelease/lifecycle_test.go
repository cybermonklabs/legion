package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type lifeImpl struct {
	purge purgeFunc
}

func lifeIndexKeys(ctx context.Context, b *leasetest.Bucket) int {
	listing, err := b.List(ctx, fmt.Sprintf("seq.%d.>", s3Gen))
	if err != nil {
		return -1
	}
	live := 0
	for _, e := range listing.Entries {
		if !e.Deleted {
			live++
		}
	}
	return live
}

func lifeLeaseKey() string {
	key, err := rolelease.LeaseKey(s3Gen, recRole)
	if err != nil {
		panic(err)
	}
	return key
}

func lifeLease(b *leasetest.Bucket) (rolelease.Lease, bool, error) {
	entry, ok := b.Peek(lifeLeaseKey())
	if !ok || entry.Deleted {
		return rolelease.Lease{}, false, nil
	}
	lease, err := rolelease.DecodeLease(lifeLeaseKey(), entry.Value)
	return lease, err == nil, err
}

func lifeKept(what string, b *leasetest.Bucket, before rolelease.Lease, raised uint64) (rolelease.Lease, error) {
	lease, ok, err := lifeLease(b)
	switch {
	case err != nil:
		return lease, err
	case !ok:
		return lease, fmt.Errorf("%s removed %s", what, lifeLeaseKey())
	case lease.Active == nil:
		return lease, fmt.Errorf("%s left %s %+v, not Active", what, lifeLeaseKey(), lease)
	}
	if want := (rolelease.Pair{Generation: before.Active.Pair.Generation, Count: before.Active.Pair.Count + raised}); lease.Active.Pair != want {
		return lease, fmt.Errorf("%s left the pair %+v, want %+v", what, lease.Active.Pair, want)
	}
	for project, was := range before.Active.Projects {
		now, held := lease.Active.Projects[project]
		if !held || now.Handled != was.Handled || now.Floor != was.Floor || !reflect.DeepEqual(now.Retention, was.Retention) {
			return lease, fmt.Errorf("%s changed project %s from handled %d, floor %d, descriptor %+v to handled %d, floor %d, descriptor %+v (held %t)",
				what, project, was.Handled, was.Floor, was.Retention, now.Handled, now.Floor, now.Retention, held)
		}
	}
	return lease, nil
}

func lifeHead(b *leasetest.Bucket) (rolelease.HeadRead, error) {
	key := rolelease.ControlHeadKey(s3Gen, recRole)
	entry, ok := b.Peek(key)
	if !ok || entry.Deleted {
		return rolelease.HeadRead{}, nil
	}
	head, err := rolelease.DecodeControlHead(key, entry.Value)
	return rolelease.HeadRead{Head: head, Revision: entry.Revision, Found: true}, err
}

func lifeStages(ctx context.Context, b *leasetest.Bucket, copies ...rolelease.MailboxCopy) (rolelease.ImportStageRead, error) {
	listing, err := b.List(ctx)
	return rolelease.ImportStageRead{Read: err == nil, Listing: listing, Mailbox: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: rolelease.MaxCounter}, Copies: copies}, err
}

func lifeApply(ctx context.Context, b *leasetest.Bucket, batch *rolelease.Batch) error {
	if batch == nil {
		return nil
	}
	_, err := b.Apply(ctx, *batch)
	return err
}

func lifeAsIs(b *rolelease.Batch) *rolelease.Batch { return b }

func lifePrepare(ctx context.Context, b *leasetest.Bucket, id string, mover rolelease.Mover, note func(*rolelease.Batch) *rolelease.Batch) error {
	moved, err := rolelease.EncodeAccountsMoved(rolelease.AccountsMovedKey, rolelease.AccountsMoved{MovedAt: time.Now().UTC().Add(-time.Hour)})
	if err != nil {
		return err
	}
	record, err := rolelease.ReadRoleRecord(ctx, b, s3Gen, recRole)
	if err != nil {
		return err
	}
	head, err := lifeHead(b)
	if err != nil {
		return err
	}
	prepared, err := rolelease.DecidePrepare(rolelease.PrepareRequest{
		Generation: s3Gen, RecoveryID: rolelease.BootstrapRecoveryID, Role: recRole, ActivationID: id, Mover: mover, At: time.Now(),
		AccountsMoved: rolelease.KeyRead{Entry: rolelease.Entry{Key: rolelease.AccountsMovedKey, Value: moved, Revision: 1}, Found: true}, Lease: record, Head: head,
	})
	if err != nil {
		return err
	}
	return lifeApply(ctx, b, note(prepared.Batch))
}

func lifeDrain(ctx context.Context, b *leasetest.Bucket, id string) (rolelease.DrainState, error) {
	listing, err := b.List(ctx, ctlHeadKey(), ctlHeadKey()+".*")
	if err != nil {
		return rolelease.DrainState{}, err
	}
	return ctlReset(rolelease.DecideDrain(s3Gen, recRole, id, 0, ctlAnswer(listing), nil, rolelease.DrainState{}))
}

func lifeQuiesce(ctx context.Context, b *leasetest.Bucket, id string, note func(*rolelease.Batch) *rolelease.Batch) (rolelease.RoleRecord, error) {
	record, err := rolelease.ReadRoleRecord(ctx, b, s3Gen, recRole)
	if err != nil {
		return rolelease.RoleRecord{}, err
	}
	if record.State == rolelease.RecordQuiesced {
		return record, nil
	}
	drain, err := lifeDrain(ctx, b, id)
	if err != nil {
		return rolelease.RoleRecord{}, err
	}
	quiesced, err := rolelease.DecideQuiesce(rolelease.QuiesceRequest{Lease: record, ActivationID: id, At: time.Now(), Evidence: answeredAt(drainEvidence(), drain), Scan: scanOver(drainEvidence()), Drain: drain})
	if err != nil {
		return rolelease.RoleRecord{}, err
	}
	if err := lifeApply(ctx, b, note(quiesced)); err != nil {
		return rolelease.RoleRecord{}, err
	}
	return rolelease.ReadRoleRecord(ctx, b, s3Gen, recRole)
}

func lifeCommit(ctx context.Context, b *leasetest.Bucket, id string, mover rolelease.Mover, holder *rolelease.ClaimHolder, note func(*rolelease.Batch) *rolelease.Batch, copies ...rolelease.MailboxCopy) error {
	record, err := lifeQuiesce(ctx, b, id, note)
	if err != nil {
		return err
	}
	stages, err := lifeStages(ctx, b, copies...)
	if err != nil {
		return err
	}
	drain, err := lifeDrain(ctx, b, id)
	if err != nil {
		return err
	}
	committed, err := rolelease.DecideCommit(rolelease.CommitRequest{Lease: record, ActivationID: id, Mover: mover, At: time.Now(), ScanID: recWakeID, Scan: scanOver(*record.Lease.Activating.Quiesced), Claim: rolelease.ClaimSnapshot{Base: record.Lease.Activating.Quiesced.LegacyBase, Holder: holder}, Stages: stages, Drain: drain})
	if err != nil {
		return err
	}
	return lifeApply(ctx, b, note(&committed.Batch))
}

func lifeAbort(ctx context.Context, b *leasetest.Bucket, id string, note func(*rolelease.Batch) *rolelease.Batch) error {
	record, err := rolelease.ReadRoleRecord(ctx, b, s3Gen, recRole)
	if err != nil {
		return err
	}
	head, err := lifeHead(b)
	if err != nil {
		return err
	}
	batch, err := rolelease.DecideAbort(rolelease.AbortRequest{Lease: record, ActivationID: id, Head: head, At: time.Now()})
	if applied := lifeApply(ctx, b, note(batch)); applied != nil {
		return errors.Join(err, applied)
	}
	return err
}

func lifeClaim(ctx context.Context, b *leasetest.Bucket, presence rolelease.Presence, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	read := rolelease.LeaseRead{Key: lifeLeaseKey()}
	switch entry, err := b.Get(ctx, read.Key); {
	case err == nil:
		read.Found, read.Entry = true, entry
	case errors.Is(err, rolelease.ErrNotFound):
		if read.Absent, err = b.Absent(ctx, read.Key); err != nil {
			return rolelease.ClaimDecision{}, err
		}
	default:
		return rolelease.ClaimDecision{}, err
	}
	d, err := rolelease.DecideClaim(ctx, read, req, presence, leasetest.NoMarkOf(read), noSuspendRecord(read), rolelease.ProjectUnread, time.Now(), false)
	if err != nil {
		return d, err
	}
	return d, lifeApply(ctx, b, d.Write)
}

func lifeClaimRequest(session, process string, mode rolelease.ClaimMode) rolelease.ClaimRequest {
	return claimIn(rolelease.ClaimRequest{
		Session: session, ClientInstanceID: process, Projects: []string{recProject, s2Bravo}, Mode: mode, Coordinator: true,
	}, 5)
}

func lifeNextClaim(ctx context.Context, b *leasetest.Bucket, presence *leasetest.Presence, issued []rolelease.Pair) error {
	presence.Heartbeat(s2Holder, s2Proc, time.Now())
	d, err := lifeClaim(ctx, b, presence, lifeClaimRequest(s2Holder, s2Proc, rolelease.ClaimSoft))
	if err != nil {
		return err
	}
	if d.Outcome == rolelease.ClaimNoLease {
		if err := lifePrepare(ctx, b, actID(91), rolelease.MoverFirstUse, lifeAsIs); err != nil {
			return fmt.Errorf("the role's first use after its lease is gone: %w", err)
		}
		if err := lifeCommit(ctx, b, actID(91), rolelease.MoverFirstUse, nil, lifeAsIs); err != nil {
			return fmt.Errorf("the role's first use after its lease is gone: %w", err)
		}
		if d, err = lifeClaim(ctx, b, presence, lifeClaimRequest(s2Holder, s2Proc, rolelease.ClaimSoft)); err != nil {
			return err
		}
	}
	last := issued[len(issued)-1]
	switch {
	case d.Outcome != rolelease.ClaimGranted || d.Answer == nil:
		return fmt.Errorf("the next claim answers %q", d.Outcome)
	case slices.Contains(issued, d.Answer.Pair):
		return fmt.Errorf("the next claim repeats an epoch pair: %+v, issued before among %+v", d.Answer.Pair, issued)
	case d.Answer.Pair != rolelease.Pair{Generation: last.Generation, Count: last.Count + 1}:
		return fmt.Errorf("the next claim answers the pair %+v, want one count above %+v", d.Answer.Pair, last)
	}
	return nil
}

func lifeAdmissionsAndCompaction(impl lifeImpl) error {
	return rcRun(rcReal(), s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		issued := []rolelease.Pair{w.lease().Active.Pair}
		read, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if answer, err := w.retrySend(ctx, read); err != nil || answer.Outcome != rolelease.OutcomeStored {
			return fmt.Errorf("the first SEND's answer is %+v: %v", answer, err)
		}
		if err := w.receive(ctx, read); err != nil {
			return err
		}
		if _, err := rcPosts(ctx, w, recProject, 2); err != nil {
			return err
		}
		descriptor, err := rcCompact(ctx, w)
		if err != nil {
			return err
		}
		before := w.lease()
		indexes := lifeIndexKeys(ctx, w.leases)
		purged, purgeErr := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
		if left := lifeIndexKeys(ctx, w.leases); purgeErr == nil && (purged == 0 || left >= indexes) {
			purgeErr = fmt.Errorf("the purge past the answer window removed %d records and left %d of %d index keys", purged, left, indexes)
		}
		kept, keptErr := lifeKept("the purge of settled admissions and their index keys", w.leases, before, 0)
		next, err := w.post(ctx, recProject)
		if err != nil {
			return errors.Join(purgeErr, keptErr, err)
		}
		delivery, err := rolelease.DeliverCopy(kept, next.copy, w.recordOf(next.copy))
		if err != nil || delivery.Gap == nil || *delivery.Gap != descriptor {
			return errors.Join(purgeErr, keptErr, fmt.Errorf("the first copy after compaction loses its gap: delivery %+v, %v; want the gap of %+v", delivery, err, descriptor))
		}
		if err := errors.Join(purgeErr, keptErr); err != nil {
			return err
		}
		if answer, err := w.retrySend(ctx, next); err != nil || answer.Outcome != rolelease.OutcomeStored {
			return fmt.Errorf("the next SEND's answer is %+v: %v", answer, err)
		}
		if err := w.receive(ctx, next); err != nil {
			return err
		}
		steps := []struct {
			what   string
			decide func() (*rolelease.Batch, error)
		}{
			{"the reap of the holder with no presence", func() (*rolelease.Batch, error) {
				d, err := rolelease.DecideReap(ctx, w.read(), w.presence, leasetest.NoMark(s2Holder), noSuspendRecord(w.read()), time.Now())
				if err == nil && d.Outcome != rolelease.ReapReaped {
					err = fmt.Errorf("the reap answers %q", d.Outcome)
				}
				return d.Write, err
			}},
			{"the claim of the vacant role", func() (*rolelease.Batch, error) {
				w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
				d, err := rolelease.DecideClaim(ctx, w.read(), lifeClaimRequest(s2Holder, s2Proc, rolelease.ClaimSoft), w.presence, rolelease.MarkEvidence{}, noSuspendRecord(w.read()), rolelease.ProjectUnread, time.Now(), false)
				if err == nil && d.Outcome != rolelease.ClaimGranted {
					err = fmt.Errorf("the claim answers %q", d.Outcome)
				}
				return d.Write, err
			}},
			{"the holder's release", func() (*rolelease.Batch, error) {
				pair := w.lease().Active.Pair
				d, err := rolelease.DecideRelease(ctx, w.read(), rolelease.ReleaseRequest{Session: s2Holder, ClientInstanceID: s2Proc, Pair: &pair, NamesLaneTopic: true}, w.presence, noSuspendRecord(w.read()))
				if err == nil && d.Outcome != rolelease.ReleaseReleased {
					err = fmt.Errorf("the release answers %q", d.Outcome)
				}
				return d.Write, err
			}},
		}
		for _, step := range steps {
			before := w.lease()
			batch, err := step.decide()
			if err != nil {
				return fmt.Errorf("%s: %w", step.what, err)
			}
			if err := w.apply(ctx, batch); err != nil {
				return fmt.Errorf("%s: %w", step.what, err)
			}
			after, err := lifeKept(step.what, w.leases, before, 1)
			if err != nil {
				return err
			}
			issued = append(issued, after.Active.Pair)
		}
		synctest.Sleep(rolelease.AnswerWindow)
		settled := w.lease()
		purged, err = purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
		if err == nil && purged == 0 {
			err = errors.New("the purge of the settled vacant role's admissions removed none")
		}
		if _, keptErr := lifeKept("the purge over the settled vacant lease", w.leases, settled, 0); keptErr != nil {
			err = errors.Join(err, keptErr)
		}
		return errors.Join(err, lifeNextClaim(ctx, w.leases, w.presence, issued))
	})
}

func lifeActivationAndControl(lifeImpl) error {
	ctx := context.Background()
	w := newCtlWorld(realCtl())
	if err := w.running(ctx, 1, "conn-1"); err != nil {
		return err
	}
	if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
		return err
	}
	if err := w.running(ctx, 2, "conn-2"); err != nil {
		return err
	}
	if err := ctlRecordUncertain(w, ctx, 2); err != nil {
		return err
	}
	if err := lifePrepare(ctx, w.leases, recActivation, rolelease.MoverOperator, lifeAsIs); err != nil {
		return err
	}
	head, err := lifeHead(w.leases)
	if err != nil {
		return err
	}
	w.ended[ctlOpKey(s3ID(2))] = true
	listing, err := w.leases.List(ctx, ctlHeadKey(), ctlHeadKey()+".*")
	if err != nil {
		return err
	}
	drained, err := ctlReset(rolelease.DecideDrain(s3Gen, recRole, recActivation, head.Revision, ctlAnswer(listing), w.ended, rolelease.DrainState{}))
	if err != nil {
		return err
	}
	drain, err := rolelease.DrainDelete(s3Gen, recRole, recActivation, drained)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, drain); err != nil {
		return err
	}
	if err := lifeAbort(ctx, w.leases, recActivation, lifeAsIs); err != nil {
		return err
	}
	if record, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole); err != nil || record.State != rolelease.RecordAbsent {
		return fmt.Errorf("the abort left the role %s, %v; want no lease", record.State, err)
	}
	moved := actID(2)
	if err := lifePrepare(ctx, w.leases, moved, rolelease.MoverFirstUse, lifeAsIs); err != nil {
		return err
	}
	if err := lifeCommit(ctx, w.leases, moved, rolelease.MoverFirstUse, actClaimHolder(s3Gen), lifeAsIs); err != nil {
		return err
	}
	committed, ok, err := lifeLease(w.leases)
	if err != nil || !ok || committed.Active == nil {
		return fmt.Errorf("the commit left %+v (%t, %v), want an Active lease", committed, ok, err)
	}
	var problems []error
	for _, id := range []string{recActivation, moved} {
		refused := lifeAbort(ctx, w.leases, id, lifeAsIs)
		_, kept := lifeKept("an abort of activation "+id+" after the commit", w.leases, committed, 0)
		problems = append(problems, kept, s3Expect(refused != nil, "an abort of activation %s over the Active lease answers no refusal", id))
	}
	purged, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, rolelease.PurgeSendRecord)
	_, kept := lifeKept("the purge over CONTROL records", w.leases, committed, 0)
	problems = append(problems, err, kept, s3Expect(purged == 0, "the purge removed %d CONTROL records", purged))
	presence := leasetest.NewPresence()
	presence.Heartbeat(s2Holder, s2Proc, time.Now())
	d, err := lifeClaim(ctx, w.leases, presence, lifeClaimRequest(s2Holder, s2Proc, rolelease.ClaimHard))
	problems = append(problems, err)
	if err == nil {
		problems = append(problems, s3Expect(d.Outcome == rolelease.ClaimGranted && d.Answer != nil && d.Answer.Pair == leasetest.Pair(s3Gen, 2),
			"the first claim after the commit answers %q with %+v, want the pair %+v", d.Outcome, d.Answer, leasetest.Pair(s3Gen, 2)))
	}
	return errors.Join(problems...)
}

func lifePurgeDeleting(when func(rolelease.Lease) bool) lifeImpl {
	return lifeImpl{purge: func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
		batch, err := rolelease.PurgeSendRecord(key, read, index, group, lease, now)
		if err != nil || !lease.Found {
			return batch, err
		}
		if held, err := rolelease.DecodeLease(lease.Key, lease.Entry.Value); err == nil && held.Active != nil && when(held) {
			batch.Ops = append(batch.Ops, rolelease.DeleteOp(lease.Key, lease.Entry.Revision))
		}
		return batch, nil
	}}
}

func TestRoleLeaseIsNeverRemoved(t *testing.T) {
	real := lifeImpl{purge: rolelease.PurgeSendRecord}
	rows := []recRow[lifeImpl]{
		{"admissions-index-keys-and-compaction", lifeAdmissionsAndCompaction},
		{"aborted-activations-and-control-keys", lifeActivationAndControl},
	}
	faults := []recFault[lifeImpl]{
		{"remove-a-descriptor-bearing-lease", "admissions-index-keys-and-compaction", lifePurgeDeleting(func(l rolelease.Lease) bool {
			return slices.ContainsFunc(slices.Collect(maps.Values(l.Active.Projects)), func(s rolelease.ProjectState) bool { return s.Retention != nil })
		})},
		{"remove-a-settled-vacant-lease", "admissions-index-keys-and-compaction", lifePurgeDeleting(func(l rolelease.Lease) bool {
			return l.Active.Holder == nil && !slices.ContainsFunc(slices.Collect(maps.Values(l.Active.Projects)), func(s rolelease.ProjectState) bool { return s.Pending != nil })
		})},
	}
	recRunRows(t, real, rows, faults)
}

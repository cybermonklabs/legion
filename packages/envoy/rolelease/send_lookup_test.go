package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const lookKeepAgain = `{"event_id":"dispatch-42","source_event_id":"42","source":"dispatch","topic":"roles.INFRA.reviewer","payload":"the payload","payload_summary":"the summary"}`

func s3LeaseKey(generation uint64, role string) string {
	key, err := rolelease.LeaseKey(generation, role)
	if err != nil {
		panic(err)
	}
	return key
}

func s3ActiveLease(generation uint64, role string) rolelease.RoleRecord {
	return rolelease.RoleRecord{
		Key: s3LeaseKey(generation, role), State: rolelease.RecordActive, Revision: 1,
		Lease: rolelease.Lease{Generation: generation, Role: role, Active: vacantActive(generation)},
	}
}

func s3LeasedIn(b *leasetest.Bucket, generation uint64, role string) rolelease.RoleRecord {
	held, err := rolelease.ReadRoleRecord(context.Background(), b, generation, role)
	if err == nil && held.State != rolelease.RecordActive {
		held, err = s3PutLease(b, s3ActiveLease(generation, role).Lease)
	}
	if err != nil {
		panic(err)
	}
	return held
}

func s3NewIn(b *leasetest.Bucket, key string, send rolelease.CanonicalSend) rolelease.SendLookup {
	found := s3NewAt(key, send)
	found.Lease = s3LeasedIn(b, found.Lease.Lease.Generation, send.Role)
	return found
}

func s3NewAt(key string, send rolelease.CanonicalSend) rolelease.SendLookup {
	info, err := rolelease.ParseKey(key)
	if err != nil {
		panic(err)
	}
	return rolelease.SendLookup{Step: rolelease.LookupNew, Key: key, Lease: s3ActiveLease(info.Generation, send.Role)}
}

type lookImpl struct {
	lookUp func(context.Context, rolelease.Bucket, rolelease.RoleRecord, rolelease.SendIdentity) (rolelease.SendLookup, error)
	join   func(context.Context, rolelease.Bucket, rolelease.SendLookup, rolelease.KeepAgainSend) (rolelease.SendLookup, error)
	admit  func(rolelease.CanonicalSend, rolelease.SendLookup, rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error)
	refuse func(rolelease.CanonicalSend, rolelease.SendLookup, *rolelease.LegacyRoute, rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error)
	legacy func(string, rolelease.LegacySend, rolelease.LegacyRoute, *rolelease.ForwardRead) (rolelease.SendRecord, rolelease.Batch, error)
}

func (i lookImpl) with(change func(i *lookImpl)) lookImpl {
	change(&i)
	return i
}

func lookReal() lookImpl {
	return lookImpl{lookUp: rolelease.LookUpSend, join: rolelease.JoinKeepAgain, admit: rolelease.AdmitSend, refuse: rolelease.AdmitRefusal, legacy: rolelease.AdmitLegacyAction}
}

type lookWorld struct {
	impl    lookImpl
	b       *leasetest.Bucket
	mailbox *leasetest.Mailbox
}

func lookSend(pub, envelope string) rolelease.CanonicalSend {
	return rolelease.CanonicalSend{
		PublicationID: pub, OriginSubject: "envoy.roles.v1.send.dispatch.dispatch", SenderKind: rolelease.CallerDispatch, Route: rolelease.RouteDirect,
		Caller: &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}, Role: recRole, Project: recProject, Envelope: []byte(envelope), CreatedAt: recAt(0),
	}
}

func lookSends() map[string]rolelease.CanonicalSend {
	return map[string]rolelease.CanonicalSend{
		"an ordinary send":  lookSend(importBase().PublicationID, admissionEnvelope),
		"a keep-again send": lookSend("dk-again", lookKeepAgain),
	}
}

func lookJoin(send rolelease.CanonicalSend) rolelease.KeepAgainSend {
	join := rolelease.KeepAgainSend{Caller: *send.Caller, Role: send.Role, Source: "agent", EventID: "e-1"}
	if string(send.Envelope) == lookKeepAgain {
		join.Source, join.EventID, join.SourceEventID = rolelease.KeepAgainSource, "dispatch-42", "42"
		join.IssuedAt, join.Payload, join.Summary, join.DedupeKey = recAt(0).UnixMilli(), "the payload", "the summary", importDedupe
	}
	return join
}

func (w lookWorld) find(ctx context.Context, b rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.CanonicalSend) (rolelease.SendLookup, error) {
	caller := rolelease.VerifiedCaller{Kind: send.Caller.Kind, Identity: send.Caller.Identity, Session: send.Caller.Session, Projects: []string{send.Project}}
	found, err := w.impl.lookUp(ctx, b, lease, rolelease.SendIdentity{Sender: rolelease.VerifiedSender{Caller: caller}, PublicationID: send.PublicationID, StatedSender: send.StatedSender, At: recAt(0)})
	if err != nil || found.Step != rolelease.LookupNew {
		return found, err
	}
	return w.impl.join(ctx, b, found, lookJoin(send))
}

func (w lookWorld) lease(ctx context.Context) rolelease.RoleRecord {
	lease, err := rolelease.ReadRoleRecord(ctx, w.b, 3, recRole)
	if err != nil {
		panic(err)
	}
	return lease
}

func (w lookWorld) deliver(ctx context.Context, send rolelease.CanonicalSend, found rolelease.SendLookup) error {
	record, batch, err := w.impl.admit(send, found, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
	if err != nil {
		return err
	}
	if _, err := w.b.Apply(ctx, batch); err != nil {
		return err
	}
	info, err := w.mailbox.Info(ctx)
	if err != nil {
		return err
	}
	var last uint64
	for _, c := range w.mailbox.Stored() {
		last = max(last, c.Sequence)
	}
	publish, err := rolelease.SendCopy(record, info.StreamID, last)
	if err != nil {
		return err
	}
	_, err = w.mailbox.Publish(ctx, publish)
	return err
}

func (w lookWorld) restage(change func(stagedBy *string)) error {
	listing, err := w.b.List(context.Background(), "adm.>", "kimp.>")
	if err != nil {
		return err
	}
	for _, e := range listing.Entries {
		if e.Deleted {
			continue
		}
		var value []byte
		if record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil {
			change(&record.Send.StagedBy)
			if value, err = rolelease.EncodeAdmissionRecord(e.Key, record); err != nil {
				return err
			}
		} else {
			group, err := rolelease.DecodeImportGroup(e.Key, e.Value)
			if err != nil {
				return err
			}
			change(&group.StagedBy)
			if value, err = rolelease.EncodeImportGroup(e.Key, group); err != nil {
				return err
			}
		}
		w.b.Put(e.Key, value)
	}
	return nil
}

func (w lookWorld) complete(ctx context.Context) error {
	if err := w.restage(func(stagedBy *string) { *stagedBy = "" }); err != nil {
		return err
	}
	lease := w.lease(ctx).Lease
	lease.Active.PendingImport = nil
	_, err := s3PutLease(w.b, lease)
	return err
}

type lookUpTo struct {
	rolelease.Bucket
	upTo uint64
}

func (b lookUpTo) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	entry, err := b.Bucket.Get(ctx, key)
	entry.UpTo = b.upTo
	return entry, err
}

func TestSendAdmissionFollowsItsLookup(t *testing.T) {
	refusal := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped}
	staged := func(impl lookImpl) lookWorld {
		b, mailbox, _, _, _ := stageWorld(t)
		return lookWorld{impl: impl, b: b, mailbox: mailbox}
	}
	known := func(ctx context.Context, w lookWorld, send rolelease.CanonicalSend) error {
		found, err := w.find(ctx, w.b, w.lease(ctx), send)
		if err != nil {
			return err
		}
		bound := found.Join != nil && found.Join.Case == rolelease.JoinBound
		return s3Check(
			s3Expect(found.Step == rolelease.LookupImported || bound, "the lookup after the commit answers %s with the join %+v", found.Step, found.Join),
			s3Expect(errors.Is(w.deliver(ctx, send, found), rolelease.ErrLookupUnbound), "a send that the import answers is admitted"),
			s3Expect(len(w.mailbox.Stored()) == 1, "the message has %d copies, want the imported one alone", len(w.mailbox.Stored())))
	}
	rows := []recRow[lookImpl]{
		{"commit-after-the-lookup", func(impl lookImpl) error {
			ctx := context.Background()
			var errs []error
			for name, send := range lookSends() {
				w := staged(impl)
				found, err := w.find(ctx, w.b, w.lease(ctx), send)
				if err != nil || found.Step != rolelease.LookupNew || !found.Join.Ordinary() {
					return fmt.Errorf("%s before the commit: %+v, %v", name, found, err)
				}
				before := legacyRoute(w.b, 3)
				stageCommit(t, w.b, w.mailbox)
				landed := w.b.LastSequence()
				late, after := w.deliver(ctx, send, found), legacyRoute(w.b, 3)
				errs = append(errs, s3Expect(errors.Is(late, rolelease.ErrLookupUnbound) && w.b.LastSequence() == landed, "%s: the admission over the commit answers %v", name, late))
				for route, want := range map[*rolelease.LegacyRoute]error{nil: rolelease.ErrLookupUnbound, &before: rolelease.ErrConflictingPreparation, &after: rolelease.ErrRoleLeased} {
					_, batch, err := w.impl.refuse(send, found, route, refusal)
					errs = append(errs, s3Expect(errors.Is(err, want) && len(batch.Ops) == 0, "%s: the refusal over the commit answers %v, want %v", name, err, want))
				}
				if err := known(ctx, w, send); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", name, err))
				}
			}
			return s3Check(errs...)
		}},
		{"another-lookup", func(impl lookImpl) error {
			ctx := context.Background()
			w := lookWorld{impl: impl, b: leasetest.NewBucket(rolelease.LeaseBucket, nil), mailbox: leasetest.NewMailbox("mailboxes", recOtherStream, nil)}
			leases := map[string]rolelease.RoleRecord{}
			for name, lease := range map[string]rolelease.Lease{
				"own": {Generation: 3, Role: recRole}, "role": {Generation: 3, Role: "INFRA.tester"}, "generation": {Generation: 4, Role: recRole},
			} {
				lease.Active = vacantActive(lease.Generation)
				held, err := s3PutLease(w.b, lease)
				if err != nil {
					return err
				}
				leases[name] = held
			}
			ordinary, again := lookSend("dk-1", admissionEnvelope), lookSend("dk-again", lookKeepAgain)
			look := func(lease string, send rolelease.CanonicalSend) rolelease.SendLookup {
				found, err := w.find(ctx, w.b, leases[lease], send)
				if err != nil {
					panic(err)
				}
				return found
			}
			own, joined := look("own", ordinary), look("own", again)
			mixed, unjoined, elsewhere := own, joined, joined
			mixed.Lease, unjoined.Join = leases["generation"], nil
			pair := *joined.Join
			pair.Group = joined.Join.Group[:len(joined.Join.Group)-1]
			elsewhere.Join = &pair
			landed := w.b.LastSequence()
			var errs []error
			for name, c := range map[string]struct {
				send   rolelease.CanonicalSend
				lookup rolelease.SendLookup
				want   error
			}{
				"no lookup":                               {ordinary, rolelease.SendLookup{}, rolelease.ErrInvalidRequest},
				"a lookup after another role's lease":     {ordinary, look("role", ordinary), rolelease.ErrLookupUnbound},
				"a lease of another generation":           {ordinary, mixed, rolelease.ErrLookupUnbound},
				"another send's lookup":                   {ordinary, look("own", lookSend("dk-2", admissionEnvelope)), rolelease.ErrMalformed},
				"a keep-again send that joined nothing":   {again, unjoined, rolelease.ErrLookupUnbound},
				"a keep-again send joined on another key": {again, elsewhere, rolelease.ErrLookupUnbound},
			} {
				err := w.deliver(ctx, c.send, c.lookup)
				_, batch, refused := w.impl.refuse(c.send, c.lookup, nil, refusal)
				errs = append(errs, s3Expect(err != nil && refused != nil && len(batch.Ops) == 0 && w.b.LastSequence() == landed, "over %s the admission answers %v and the refusal %v", name, err, refused),
					s3Expect(name == "no lookup" || errors.Is(err, c.want) && errors.Is(refused, c.want), "over %s the admission answers %v and the refusal %v, want %v", name, err, refused, c.want))
			}
			errs = append(errs, w.deliver(ctx, ordinary, own))
			leases["own"] = w.lease(ctx)
			errs = append(errs, w.deliver(ctx, again, look("own", again)))
			repeated := w.deliver(ctx, ordinary, look("own", ordinary))
			return s3Check(append(errs, s3Expect(errors.Is(repeated, rolelease.ErrLookupUnbound), "a send with a record of its own is admitted again: %v", repeated))...)
		}},
		{"stale-replica", func(impl lookImpl) error {
			ctx := context.Background()
			replaced := func(w lookWorld, away func() error) (leasetest.BucketCut, error) {
				if err := away(); err != nil {
					return leasetest.BucketCut{}, err
				}
				return w.b.Cut(), w.restage(func(stagedBy *string) { *stagedBy = recActivation })
			}
			var errs []error
			for state, setup := range map[string]struct {
				behind bool
				run    func(w lookWorld) (leasetest.BucketCut, error)
			}{
				"a committed import": {false, func(w lookWorld) (leasetest.BucketCut, error) {
					cut := w.b.Cut()
					stageCommit(t, w.b, w.mailbox)
					return cut, nil
				}},
				"a completed import": {true, func(w lookWorld) (leasetest.BucketCut, error) {
					cut := w.b.Cut()
					stageCommit(t, w.b, w.mailbox)
					return cut, w.complete(ctx)
				}},
				"a committed import over an aborted move's stage": {true, func(w lookWorld) (leasetest.BucketCut, error) {
					cut, err := replaced(w, func() error { return w.restage(func(stagedBy *string) { *stagedBy = recOtherMove }) })
					stageCommit(t, w.b, w.mailbox)
					return cut, err
				}},
				"a committed import over a deleted stage": {true, func(w lookWorld) (leasetest.BucketCut, error) {
					cut, err := lookDeleted(ctx, w.b)
					stageCommit(t, w.b, w.mailbox)
					return cut, err
				}},
			} {
				for name, send := range lookSends() {
					behind := false
					for reads := range 7 {
						w := staged(impl)
						cut, err := setup.run(w)
						if err != nil {
							return err
						}
						lease := w.lease(ctx)
						w.b.Lag(cut, reads)
						found, err := w.find(ctx, w.b, lease, send)
						w.b.Lag(cut, 0)
						switch {
						case errors.Is(err, rolelease.ErrReadBehind):
							behind = true
						case err != nil:
							return err
						default:
							_ = w.deliver(ctx, send, found)
						}
						if err := known(ctx, w, send); err != nil {
							errs = append(errs, fmt.Errorf("%s of %s, the first %d reads from a replica behind the lease: %w", name, state, reads, err))
						}
					}
					want := setup.behind || string(send.Envelope) == lookKeepAgain
					errs = append(errs, s3Expect(behind == want, "%s of %s: a lookup asked for a later reading %t, want %t", name, state, behind, want))
				}
			}
			return s3Check(errs...)
		}},
		{"aborted-stage", func(impl lookImpl) error {
			ctx := context.Background()
			var errs []error
			for name, send := range lookSends() {
				w := staged(impl)
				if err := w.restage(func(stagedBy *string) { *stagedBy = recOtherMove }); err != nil {
					return err
				}
				lease := s3ActiveLease(3, recRole).Lease
				held, err := s3PutLease(w.b, lease)
				if err != nil {
					return err
				}
				_, unknown := w.find(ctx, lookUpTo{Bucket: w.b}, held, send)
				found, err := w.find(ctx, w.b, held, send)
				if err != nil {
					return fmt.Errorf("%s beside the stage of an aborted move: %w", name, err)
				}
				errs = append(errs, w.deliver(ctx, send, found),
					s3Expect(errors.Is(unknown, rolelease.ErrReadBehind), "%s: an answer that states no sequence counts as absence: %v", name, unknown))
			}
			return s3Check(errs...)
		}},
		{"beside-a-receipt-and-another-send", func(impl lookImpl) error {
			return s2Run(s2Real(), true, func(ctx context.Context, s *s2World) error {
				w := lookWorld{impl: impl, b: s.leases, mailbox: s.mailbox}
				m, err := s.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				lease := w.lease(ctx)
				sends := []rolelease.CanonicalSend{s3Send("pub-90"), s3Send("pub-91")}
				var found []rolelease.SendLookup
				for _, send := range sends {
					lookup, err := w.find(ctx, w.b, lease, send)
					if err != nil {
						return err
					}
					found = append(found, lookup)
				}
				first := w.deliver(ctx, sends[0], found[0])
				if _, err := s.receipt(ctx, s.req(m), false); err != nil {
					return err
				}
				late := w.deliver(ctx, sends[1], found[1])
				again, err := w.find(ctx, w.b, w.lease(ctx), sends[1])
				if err != nil {
					return err
				}
				return s3Check(first, w.deliver(ctx, sends[1], again),
					s3Expect(errors.Is(late, rolelease.ErrConditionFailed), "a send on the lease from before another send and a receipt answers %v", late),
					s3Expect(s.state(recProject).Handled == m.seq && len(s.mailbox.Stored()) == 3, "the receipt left the position at %d and the mailbox %d copies, want %d and 3", s.state(recProject).Handled, len(s.mailbox.Stored()), m.seq))
			})
		}},
		{"commit-onto-an-active-lease", func(impl lookImpl) error {
			ctx := context.Background()
			var errs []error
			commitOnto := func(b *leasetest.Bucket, held rolelease.RoleRecord) error {
				pending := s3ActiveLease(3, recRole).Lease
				pending.Active.PendingImport = stageDescriptor()
				value, err := rolelease.EncodeLease(pending)
				if err != nil {
					return err
				}
				_, err = b.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteRecoveryGuard}, rolelease.UpdateOp(held.Key, value, held.Revision)))
				return err
			}
			for name, send := range lookSends() {
				for _, first := range []string{"the admission", "the refusal"} {
					w := staged(impl)
					held, err := s3PutLease(w.b, s3ActiveLease(3, recRole).Lease)
					if err != nil {
						return err
					}
					found, err := w.find(ctx, w.b, held, send)
					if err != nil {
						return err
					}
					if first == "the admission" {
						err = w.deliver(ctx, send, found)
					} else if _, refused, refuseErr := w.impl.refuse(send, found, nil, refusal); refuseErr != nil {
						err = refuseErr
					} else {
						_, err = w.b.Apply(ctx, refused)
					}
					if err != nil {
						return fmt.Errorf("%s, %s before the commit: %w", name, first, err)
					}
					late := commitOnto(w.b, held)
					errs = append(errs, s3Expect(errors.Is(late, rolelease.ErrConditionFailed), "%s, %s before the commit: the late commit of its import answers %v", name, first, late))
				}
				for _, order := range []string{"the lookup before the commit", "a lookup on a replica from before it"} {
					w := staged(impl)
					held, err := s3PutLease(w.b, s3ActiveLease(3, recRole).Lease)
					if err != nil {
						return err
					}
					cut := w.b.Cut()
					commit := func() error { return commitOnto(w.b, held) }
					stale := order != "the lookup before the commit"
					if stale {
						err = commit()
						w.b.Lag(cut, 100)
					}
					found, lookErr := w.find(ctx, w.b, w.lease(ctx), send)
					w.b.Lag(cut, 0)
					if !stale {
						err = commit()
					}
					if err != nil || lookErr != nil || found.Step != rolelease.LookupNew {
						return fmt.Errorf("%s, %s: %+v, %v, %v", name, order, found, err, lookErr)
					}
					_, refused, refuseErr := w.impl.refuse(send, found, nil, refusal)
					if refuseErr == nil {
						_, refuseErr = w.b.Apply(ctx, refused)
					}
					late := w.deliver(ctx, send, found)
					errs = append(errs, s3Expect(errors.Is(late, rolelease.ErrConditionFailed) && errors.Is(refuseErr, rolelease.ErrConditionFailed), "%s, %s: the admission answers %v and the refusal %v", name, order, late, refuseErr))
					if err := known(ctx, w, send); err != nil {
						errs = append(errs, fmt.Errorf("%s, %s: %w", name, order, err))
					}
				}
			}
			return s3Check(errs...)
		}},
		{"another-holders-answer", func(impl lookImpl) error {
			ctx := context.Background()
			holder := func(session string, count uint64) *rolelease.HolderSnapshot {
				return &rolelease.HolderSnapshot{Session: session, Process: "proc-1", State: rolelease.HolderUnresponsive, Pair: rolelease.Pair{Generation: 3, Count: count}}
			}
			refused := func(reason rolelease.RefusalReason, h *rolelease.HolderSnapshot) rolelease.SelectedAnswer {
				return rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: reason, Holder: h}
			}
			var errs []error
			for _, held := range []bool{true, false} {
				lease := s3ActiveLease(3, recRole).Lease
				if held {
					lease.Active = heldActive(recSession, "proc-1", rolelease.Pair{Generation: 3, Count: leasetest.Count(3, 5)})
				}
				count := lease.Active.Pair.Count
				for name, c := range map[string]struct {
					answer rolelease.SelectedAnswer
					fits   bool
				}{
					"stored":                              {s3Selected(), true},
					"too_large":                           {refused(rolelease.ReasonTooLarge, nil), true},
					"no_source_session":                   {refused(rolelease.ReasonNoSourceSession, nil), true},
					"delivered to the holder":             {rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: holder(recSession, count)}, held},
					"holder_lapsed for the holder":        {refused(rolelease.ReasonHolderLapsed, holder(recSession, count)), held},
					"delivered to the one before":         {rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: holder("ses-before", count-1)}, false},
					"holder_lapsed for the one before":    {refused(rolelease.ReasonHolderLapsed, holder("ses-before", count-1)), false},
					"session_stopped at an earlier epoch": {refused(rolelease.ReasonSessionStopped, holder(recSession, count-1)), false},
					"session_stopped with no holder":      {refused(rolelease.ReasonSessionStopped, nil), !held},
					"unclaimed":                           {refused(rolelease.ReasonUnclaimed, nil), !held},
				} {
					w := lookWorld{impl: impl, b: leasetest.NewBucket(rolelease.LeaseBucket, nil)}
					if _, err := s3PutLease(w.b, lease); err != nil {
						return err
					}
					send := s3Send("pub-1")
					found, err := w.find(ctx, w.b, w.lease(ctx), send)
					if err != nil {
						return err
					}
					var batch rolelease.Batch
					if c.answer.Outcome == rolelease.OutcomeRefused {
						_, batch, err = w.impl.refuse(send, found, nil, c.answer)
					} else {
						_, batch, err = w.impl.admit(send, found, c.answer)
					}
					if c.fits && err == nil {
						_, err = w.b.Apply(ctx, batch)
					}
					want := error(nil)
					if !c.fits {
						want = rolelease.ErrLookupUnbound
					}
					errs = append(errs, s3Expect(errors.Is(err, want), "on a held lease %t the answer %s is admitted with %v, want %v", held, name, err, want))
				}
			}
			return s3Check(errs...)
		}},
		{"way-without-a-lease", func(impl lookImpl) error {
			ctx := context.Background()
			w := staged(impl)
			stageCommit(t, w.b, w.mailbox)
			unprepared, committed := legacyRoute(leasetest.NewBucket(rolelease.LeaseBucket, nil), 3), legacyRoute(w.b, 3)
			var errs []error
			for name, c := range map[string]struct {
				route rolelease.LegacyRoute
				want  error
			}{
				"read before the prepare":            {unprepared, rolelease.ErrConditionFailed},
				"with the lease read before it":      {rolelease.LegacyRoute{Lease: unprepared.Lease, Head: committed.Head}, rolelease.ErrConflictingPreparation},
				"read after the commit of an import": {committed, rolelease.ErrRoleLeased},
			} {
				_, batch, err := w.impl.legacy(s3Key(1), s3Legacy("pub-1", rolelease.ActionKeep), c.route, nil)
				if err == nil {
					_, err = w.b.Apply(ctx, batch)
				}
				_, landed := w.b.Peek(s3Key(1))
				errs = append(errs, s3Expect(errors.Is(err, c.want) && !landed, "a legacy action on a route %s answers %v and leaves a record %t, want %v", name, err, landed, c.want))
			}
			return s3Check(errs...)
		}},
		{"refusal-without-a-lease", func(impl lookImpl) error {
			ctx := context.Background()
			var errs []error
			for _, prepared := range []bool{false, true} {
				w := lookWorld{impl: impl, b: leasetest.NewBucket(rolelease.LeaseBucket, nil)}
				send := s3Send("pub-1")
				found, err := w.find(ctx, w.b, w.lease(ctx), send)
				if err != nil {
					return err
				}
				route := legacyRoute(w.b, 3)
				_, batch, err := w.impl.refuse(send, found, &route, refusal)
				if err != nil {
					return err
				}
				var want error
				if prepared {
					want = rolelease.ErrConditionFailed
					if err := lifePrepare(ctx, w.b, recActivation, rolelease.MoverFirstUse, lifeAsIs); err != nil {
						return err
					}
				}
				_, err = w.b.Apply(ctx, batch)
				errs = append(errs, s3Expect(errors.Is(err, want), "a refusal with a prepare before it %t lands with %v, want %v", prepared, err, want))
				own := found
				own.Step = rolelease.LookupOwn
				_, _, again := w.impl.refuse(send, own, &route, refusal)
				errs = append(errs, s3Expect(errors.Is(again, rolelease.ErrLookupUnbound), "a send with a record is refused anew: %v", again))
			}
			return s3Check(errs...)
		}},
	}
	real := lookReal()
	anyLookup := real.with(func(i *lookImpl) {
		show := func(send rolelease.CanonicalSend, lookup rolelease.SendLookup) rolelease.SendLookup {
			shown := s3NewAt(rolelease.AdmissionKey(3, rolelease.SendKeyHash(*send.Caller, send.PublicationID)), send)
			joined, err := rolelease.JoinKeepAgain(context.Background(), leasetest.NewBucket(rolelease.LeaseBucket, nil), shown, lookJoin(send))
			if err != nil {
				return lookup
			}
			return joined
		}
		i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
			return rolelease.AdmitSend(send, show(send, lookup), answer)
		}
		i.refuse = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, _ *rolelease.LegacyRoute, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
			return rolelease.AdmitRefusal(send, show(send, lookup), nil, answer)
		}
	})
	refuseAny := real.with(func(i *lookImpl) { i.refuse = anyLookup.refuse })
	anyJoin := real.with(func(i *lookImpl) {
		i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
			if lookup.Step == rolelease.LookupNew && lookup.Lease.State == rolelease.RecordActive {
				return anyLookup.admit(send, lookup, answer)
			}
			return rolelease.AdmitSend(send, lookup, answer)
		}
	})
	anyReading := real.with(func(i *lookImpl) {
		i.lookUp = func(ctx context.Context, b rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
			return rolelease.LookUpSend(ctx, lookUpTo{Bucket: b, upTo: rolelease.MaxCounter}, lease, send)
		}
	})
	anyGroupReading := real.with(func(i *lookImpl) {
		i.join = func(ctx context.Context, b rolelease.Bucket, lookup rolelease.SendLookup, send rolelease.KeepAgainSend) (rolelease.SendLookup, error) {
			return rolelease.JoinKeepAgain(ctx, lookUpTo{Bucket: b, upTo: rolelease.MaxCounter}, lookup, send)
		}
	})
	secondLease := real.with(func(i *lookImpl) {
		i.lookUp = func(ctx context.Context, b rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
			second, err := rolelease.ReadRoleRecord(ctx, b, 3, recRole)
			if err != nil {
				return rolelease.SendLookup{}, err
			}
			found, err := rolelease.LookUpSend(ctx, b, second, send)
			found.Lease = lease
			return found, err
		}
	})
	unleasedAdmit := real.with(func(i *lookImpl) {
		i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
			record, batch, err := rolelease.AdmitSend(send, lookup, answer)
			batch.Ops = batch.Ops[:min(1, len(batch.Ops))]
			return record, batch, err
		}
	})
	faults := []recFault[lookImpl]{
		{"admit-on-any-lookup", "commit-after-the-lookup", anyLookup},
		{"refuse-on-any-lookup", "commit-after-the-lookup", refuseAny},
		{"admit-on-any-lookup", "another-lookup", anyLookup},
		{"admit-a-keep-again-send-on-any-join", "another-lookup", anyJoin},
		{"take-a-hidden-record-from-a-stale-replica-as-absent", "stale-replica", anyReading},
		{"take-a-hidden-group-from-a-stale-replica-as-absent", "stale-replica", anyGroupReading},
		{"judge-the-import-by-a-second-lease-read", "stale-replica", secondLease},
		{"take-an-answer-that-states-no-sequence", "aborted-stage", anyReading},
		{"take-a-group-answer-that-states-no-sequence", "aborted-stage", anyGroupReading},
		{"admit-with-no-condition-on-the-lease", "beside-a-receipt-and-another-send", unleasedAdmit},
		{"admit-with-no-condition-on-the-lease", "commit-onto-an-active-lease", unleasedAdmit},
		{"refuse-with-no-condition-on-the-lease", "commit-onto-an-active-lease", real.with(func(i *lookImpl) {
			i.refuse = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, route *rolelease.LegacyRoute, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
				record, batch, err := rolelease.AdmitRefusal(send, lookup, route, answer)
				batch.Ops = batch.Ops[:min(1, len(batch.Ops))]
				return record, batch, err
			}
		})},
		{"admit-the-answer-of-any-holder", "another-holders-answer", real.with(func(i *lookImpl) {
			i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, _ rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
				return rolelease.AdmitSend(send, lookup, s3Selected())
			}
		})},
		{"refuse-with-the-answer-of-any-holder", "another-holders-answer", real.with(func(i *lookImpl) {
			i.refuse = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, route *rolelease.LegacyRoute, _ rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
				return rolelease.AdmitRefusal(send, lookup, route, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonTooLarge})
			}
		})},
		{"admit-a-legacy-action-on-any-route", "way-without-a-lease", real.with(func(i *lookImpl) {
			i.legacy = func(key string, send rolelease.LegacySend, _ rolelease.LegacyRoute, forward *rolelease.ForwardRead) (rolelease.SendRecord, rolelease.Batch, error) {
				record, batch, err := rolelease.AdmitLegacyAction(key, send, legacyRoute(leasetest.NewBucket(rolelease.LeaseBucket, nil), 3), forward)
				batch.Ops = batch.Ops[:1]
				return record, batch, err
			}
		})},
		{"refuse-without-the-head", "refusal-without-a-lease", real.with(func(i *lookImpl) {
			i.refuse = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, route *rolelease.LegacyRoute, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
				record, batch, err := rolelease.AdmitRefusal(send, lookup, route, answer)
				batch.Ops = batch.Ops[:min(1, len(batch.Ops))]
				return record, batch, err
			}
		})},
	}
	recRunRows(t, real, rows, faults)
}

func lookDeleted(ctx context.Context, b *leasetest.Bucket) (leasetest.BucketCut, error) {
	listing, err := b.List(ctx, "adm.>", "kimp.>")
	if err != nil {
		return leasetest.BucketCut{}, err
	}
	for _, e := range listing.Entries {
		if _, err := b.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteStageDisposal}, rolelease.DeleteOp(e.Key, e.Revision))); err != nil {
			return leasetest.BucketCut{}, err
		}
	}
	cut := b.Cut()
	for _, e := range listing.Entries {
		b.Put(e.Key, e.Value)
	}
	return cut, nil
}

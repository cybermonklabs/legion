package rolelease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func s3Committed(generation uint64, activation string) rolelease.RoleRecord {
	active := vacantActive(generation)
	active.PendingImport = stageDescriptor()
	active.PendingImport.ActivationID = activation
	return rolelease.RoleRecord{State: rolelease.RecordActive, Lease: rolelease.Lease{Generation: generation, Role: recRole, Active: active}}
}

func s3PutLease(b *leasetest.Bucket, l rolelease.Lease) (rolelease.RoleRecord, error) {
	key, err := l.Key()
	if err != nil {
		return rolelease.RoleRecord{}, err
	}
	value, err := rolelease.EncodeLease(l)
	if err != nil {
		return rolelease.RoleRecord{}, err
	}
	b.Put(key, value)
	return rolelease.ReadRoleRecord(context.Background(), b, l.Generation, l.Role)
}

func s3QuiescedIn(b *leasetest.Bucket, generation uint64, activation string) (rolelease.RoleRecord, error) {
	held, err := rolelease.ReadRoleRecord(context.Background(), b, generation, recRole)
	if err != nil || held.State == rolelease.RecordQuiesced && held.Lease.Activating.ActivationID == activation {
		return held, err
	}
	return s3PutLease(b, rolelease.Lease{Generation: generation, Role: recRole, Activating: new(s3ListenerFree(activation, 7))})
}

func s3CommittedIn(b *leasetest.Bucket, generation uint64, activation string) (rolelease.RoleRecord, error) {
	held, err := rolelease.ReadRoleRecord(context.Background(), b, generation, recRole)
	if err != nil || held.Commits(activation) {
		return held, err
	}
	return s3PutLease(b, s3Committed(generation, activation).Lease)
}

func s3HeldBy(b *leasetest.Bucket, lease rolelease.RoleRecord, holder rolelease.HolderSnapshot) (rolelease.RoleRecord, error) {
	if h := rolelease.SnapshotHolder(*lease.Lease.Active, holder.State); h != nil && *h == holder {
		return lease, nil
	}
	active := *lease.Lease.Active
	active.Pair = holder.Pair
	active.Holder = &rolelease.Holder{Session: holder.Session, ClientInstanceID: holder.Process, LivePushContext: recDigest, ClaimedAt: rolelease.RecordTime(time.Now().UTC())}
	return s3PutLease(b, rolelease.Lease{Generation: lease.Lease.Generation, Role: lease.Lease.Role, Active: &active})
}

func s3AnswerNamesTheHolder(impl s3Impl) error {
	var errs []error
	live := *s3HolderIn(rolelease.HolderLive)
	other := func(change func(h *rolelease.HolderSnapshot)) *rolelease.HolderSnapshot {
		h := live
		change(&h)
		return &h
	}
	for name, c := range map[string]struct{ holds, names *rolelease.HolderSnapshot }{
		"a vacant lease and a named holder":      {nil, &live},
		"a held lease and no holder":             {&live, nil},
		"a held lease and another session":       {&live, other(func(h *rolelease.HolderSnapshot) { h.Session = "ses_09other" })},
		"a held lease and an earlier process":    {&live, other(func(h *rolelease.HolderSnapshot) { h.Process = "proc-0" })},
		"a held lease and an earlier epoch pair": {&live, other(func(h *rolelease.HolderSnapshot) { h.Pair.Count-- })},
	} {
		err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key := s3KeyFor(rolelease.CallerDaemon, "pub-1")
			if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerDaemon); err != nil {
				return err
			}
			if err := w.moveSend(ctx, key, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}); err != nil {
				return err
			}
			lease, err := s3CommittedIn(w.leases, s3Gen, recActivation)
			if err == nil && c.holds != nil {
				lease, err = s3HeldBy(w.leases, lease, *c.holds)
			}
			if err != nil {
				return err
			}
			apply := rolelease.MoveApply{Lease: lease, Stage: s3StageRead(w.leases, key), Holder: c.names}
			batch, refused := w.impl.applyMoveSend(key, w.entry(key), apply)
			apply.Holder = c.holds
			right, err := w.impl.applyMoveSend(key, w.entry(key), apply)
			if err != nil {
				return err
			}
			if err := w.applyOptional(ctx, right); err != nil {
				return err
			}
			record, _, err := w.record(key)
			if err != nil {
				return err
			}
			return s3Check(
				s3Expect(errors.Is(refused, rolelease.ErrInvalidRequest) && batch == nil, "the application writes %t and answers %v", batch != nil, refused),
				s3Expect(record.Answer != nil && (c.holds == nil) == (record.Answer.Holder == nil) && (c.holds == nil || *record.Answer.Holder == *c.holds), "with the lease's own holder the action answers %+v", record.Answer))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("over %s: %w", name, err))
		}
	}
	return s3Check(errs...)
}

func s3DeleteLease(ctx context.Context, b *leasetest.Bucket, generation uint64) error {
	held, err := rolelease.ReadRoleRecord(ctx, b, generation, recRole)
	if err != nil {
		return err
	}
	_, err = b.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.DeleteOp(held.Key, held.Revision)))
	return err
}

func legacyRoute(b *leasetest.Bucket, generation uint64) rolelease.LegacyRoute {
	leaseKey, err := rolelease.LeaseKey(generation, recRole)
	if err != nil {
		panic(err)
	}
	lease, held := b.Peek(leaseKey)
	route := rolelease.LegacyRoute{Lease: rolelease.LeaseRead{Key: leaseKey, Found: held, Entry: lease, Absent: !held}}
	headKey := rolelease.ControlHeadKey(generation, recRole)
	if entry, ok := b.Peek(headKey); ok && !entry.Deleted {
		head, err := rolelease.DecodeControlHead(headKey, entry.Value)
		if err != nil {
			panic(err)
		}
		route.Head = rolelease.HeadRead{Head: head, Revision: entry.Revision, Found: true}
	}
	return route
}

func s3StageKey(actionKey string) string {
	info, err := rolelease.ParseKey(actionKey)
	if err != nil {
		panic(err)
	}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindMoveDecision, Generation: info.Generation, Role: recRole, IDHash: info.IDHash})
	if err != nil {
		panic(err)
	}
	return key
}

func s3StageRead(b *leasetest.Bucket, actionKey string) rolelease.KeyRead {
	key := s3StageKey(actionKey)
	entry, ok := b.Peek(key)
	entry.Key = key
	return rolelease.KeyRead{Entry: entry, Found: ok && !entry.Deleted}
}

func s3Stages(b *leasetest.Bucket) int {
	return len(s3Live(b, "kdec.>"))
}

func s3Live(b *leasetest.Bucket, filter string) []rolelease.Entry {
	listing, err := b.List(context.Background(), filter)
	if err != nil {
		panic(err)
	}
	return slices.DeleteFunc(slices.Clone(listing.Entries), func(e rolelease.Entry) bool { return e.Deleted })
}

type s3StageFunc func(rolelease.MoveStage, rolelease.MoveDecision) (*rolelease.Batch, error)

func s3StageBatch(stage s3StageFunc, b *leasetest.Bucket, actionKey string, d rolelease.MoveDecision) (*rolelease.Batch, error) {
	info, err := rolelease.ParseKey(actionKey)
	if err != nil {
		return nil, err
	}
	lease, err := s3QuiescedIn(b, info.Generation, d.ActivationID)
	if err != nil {
		return nil, err
	}
	action, _ := b.Peek(actionKey)
	return stage(rolelease.MoveStage{Lease: lease, ActivationID: d.ActivationID, Action: action, Stage: s3StageRead(b, actionKey)}, d)
}

func s3StageDecision(w *s3World, ctx context.Context, key string, d rolelease.MoveDecision) error {
	batch, err := s3StageBatch(w.impl.stageMove, w.leases, key, d)
	if err != nil {
		return err
	}
	return w.applyOptional(ctx, batch)
}

func (w *s3World) stagedBatch(key string, read rolelease.Entry, holder *rolelease.HolderSnapshot) (*rolelease.Batch, error) {
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return nil, err
	}
	lease, err := s3CommittedIn(w.leases, info.Generation, recActivation)
	if err != nil {
		return nil, err
	}
	if holder != nil {
		if lease, err = s3HeldBy(w.leases, lease, *holder); err != nil {
			return nil, err
		}
	}
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return nil, err
	}
	apply := rolelease.MoveApply{Lease: lease, Stage: s3StageRead(w.leases, key), Holder: holder, Forward: w.forwardRead(info.Generation)}
	if record.Control != nil {
		return w.impl.applyMoveCtl(key, read, apply)
	}
	return w.impl.applyMoveSend(key, read, apply)
}

func (w *s3World) applyStaged(ctx context.Context, key string, holder *rolelease.HolderSnapshot) error {
	batch, err := w.stagedBatch(key, w.entry(key), holder)
	if err != nil {
		return err
	}
	return w.applyOptional(ctx, batch)
}

func s3StagedAs(a rolelease.MoveApply, change func(d *rolelease.MoveDecision)) rolelease.MoveApply {
	key := a.Stage.Entry.Key
	d, err := rolelease.DecodeMoveDecision(key, a.Stage.Entry.Value)
	if !a.Stage.Found || err != nil {
		return a
	}
	change(&d)
	if a.Stage.Entry.Value, err = rolelease.EncodeMoveDecision(key, d); err != nil {
		panic(err)
	}
	return a
}

func s3AsCommitted(a rolelease.MoveApply) rolelease.MoveApply {
	info, err := rolelease.ParseKey(a.Stage.Entry.Key)
	if !a.Stage.Found || err != nil {
		return a
	}
	d, err := rolelease.DecodeMoveDecision(a.Stage.Entry.Key, a.Stage.Entry.Value)
	if err != nil {
		return a
	}
	committed := s3Committed(info.Generation, d.ActivationID)
	committed.Key, committed.Revision = a.Lease.Key, max(a.Lease.Revision, 1)
	a.Lease = committed
	return a
}

func s3DropKind(batch *rolelease.Batch, err error, kind rolelease.Kind) (*rolelease.Batch, error) {
	if batch == nil || err != nil {
		return batch, err
	}
	b := *batch
	b.Ops = slices.DeleteFunc(slices.Clone(b.Ops), func(op rolelease.KeyOp) bool {
		info, err := rolelease.ParseKey(op.Key)
		return err == nil && info.Kind == kind
	})
	return &b, nil
}

func s3AdmissionDigest(r rolelease.ControlRecord) string {
	d, err := rolelease.DecideMoveControl(ctlQuiesced(recWakeID), r)
	if err != nil {
		return ""
	}
	return d.Digest
}

func s3NeedsTheCommit(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		send, ctl := s3Key(1), ctlKey(2)
		if err := s3Check(w.openAction(ctx, send, "pub-1", rolelease.ActionKeep, rolelease.CallerSession), w.openControl(ctx, 2, false)); err != nil {
			return err
		}
		if err := s3Check(w.moveSend(ctx, send, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}), w.moveControl(ctx, 2, s3MoveAt(time.Now()))); err != nil {
			return err
		}
		beforeCommit, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole)
		if err != nil {
			return err
		}
		as := func(activation string, change func(l *rolelease.Lease)) rolelease.RoleRecord {
			record := s3Committed(s3Gen, activation)
			record.Key, record.Revision = beforeCommit.Key, beforeCommit.Revision
			change(&record.Lease)
			return record
		}
		var errs []error
		for name, c := range map[string]struct {
			lease rolelease.RoleRecord
			want  error
		}{
			"no lease, after the abort":     {rolelease.RoleRecord{Key: beforeCommit.Key, State: rolelease.RecordAbsent}, nil},
			"the move before its commit":    {beforeCommit, nil},
			"another move's commit":         {as(recOtherMove, func(*rolelease.Lease) {}), nil},
			"an import completed already":   {as(recActivation, func(l *rolelease.Lease) { l.Active = vacantActive(s3Gen) }), nil},
			"the commit in another role":    {as(recActivation, func(l *rolelease.Lease) { l.Role = "INFRA.tester" }), rolelease.ErrInvalidRequest},
			"the commit of a generation on": {as(recActivation, func(l *rolelease.Lease) { l.Generation++ }), rolelease.ErrInvalidRequest},
		} {
			sent, sendErr := w.impl.applyMoveSend(send, w.entry(send), rolelease.MoveApply{Lease: c.lease, Stage: s3StageRead(w.leases, send)})
			closed, closeErr := w.impl.applyMoveCtl(ctl, w.entry(ctl), rolelease.MoveApply{Lease: c.lease, Stage: s3StageRead(w.leases, ctl)})
			errs = append(errs,
				s3Expect(errors.Is(sendErr, c.want) && sent == nil, "under %s the send's decision writes %t and answers %v, want %v", name, sent != nil, sendErr, c.want),
				s3Expect(errors.Is(closeErr, c.want) && closed == nil, "under %s the close writes %t and answers %v, want %v", name, closed != nil, closeErr, c.want))
		}
		staged := s3Stages(w.leases)
		errs = append(errs, w.applyStaged(ctx, send, nil), w.applyStaged(ctx, ctl, nil))
		sent, _, _ := w.record(send)
		closed, _, _ := w.admission(ctl)
		return s3Check(append(errs,
			s3Expect(staged == 2 && s3Stages(w.leases) == 0, "%d stages stood before the commit and %d after the applications, want 2 and 0", staged, s3Stages(w.leases)),
			s3Expect(sent.Converted && closed.Control.State == rolelease.ControlNeverExecuted, "after the commit the send is converted %t and the CONTROL %s", sent.Converted, closed.Control.State))...)
	})
}

func s3StageStands(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		record, _, _ := w.record(key)
		first, err := w.impl.decideMoveSend(s3MoveAt(time.Now()), record, rolelease.MoveSendEvidence{})
		if err != nil {
			return err
		}
		quiesced, err := s3QuiescedIn(w.leases, s3Gen, recActivation)
		if err != nil {
			return err
		}
		stage := func(change func(in *rolelease.MoveStage), d rolelease.MoveDecision) (*rolelease.Batch, error) {
			in := rolelease.MoveStage{Lease: quiesced, ActivationID: recActivation, Action: w.entry(key), Stage: s3StageRead(w.leases, key)}
			change(&in)
			return w.impl.stageMove(in, d)
		}
		lease := func(state rolelease.RecordState, l rolelease.Lease) func(in *rolelease.MoveStage) {
			return func(in *rolelease.MoveStage) { in.Lease.State, in.Lease.Lease = state, l }
		}
		elsewhere := func(change func(l *rolelease.Lease)) func(in *rolelease.MoveStage) {
			return func(in *rolelease.MoveStage) { change(&in.Lease.Lease) }
		}
		prepared := rolelease.Lease{Generation: s3Gen, Role: recRole, Activating: &rolelease.Activating{ActivationID: recActivation, Phase: rolelease.PhasePrepared}}
		var errs []error
		for name, c := range map[string]struct {
			change func(in *rolelease.MoveStage)
			want   error
		}{
			"no lease":                           {lease(rolelease.RecordAbsent, rolelease.Lease{}), rolelease.ErrActivationMismatch},
			"a move that is only prepared":       {lease(rolelease.RecordPrepared, prepared), rolelease.ErrNotQuiesced},
			"a committed lease":                  {lease(rolelease.RecordActive, s3Committed(s3Gen, recActivation).Lease), rolelease.ErrActivationMismatch},
			"another move's quiesced lease":      {func(in *rolelease.MoveStage) { in.ActivationID = recOtherMove }, rolelease.ErrActivationMismatch},
			"another role's quiesced lease":      {elsewhere(func(l *rolelease.Lease) { l.Role = "INFRA.tester" }), rolelease.ErrInvalidRequest},
			"a quiesced lease a generation on":   {elsewhere(func(l *rolelease.Lease) { l.Generation++ }), rolelease.ErrInvalidRequest},
			"the stage of another action":        {func(in *rolelease.MoveStage) { in.Stage.Entry.Key, in.Stage.Found = s3StageKey(s3Key(2)), true }, rolelease.ErrInvalidRequest},
			"a record that a purge deleted":      {func(in *rolelease.MoveStage) { in.Action.Deleted = true }, rolelease.ErrRecordState},
			"an action that has settled already": {func(in *rolelease.MoveStage) { in.Action.Value = s3SettledValue(key, record) }, rolelease.ErrRecordState},
		} {
			batch, err := stage(c.change, first)
			errs = append(errs, s3Expect(errors.Is(err, c.want) && batch == nil, "the stage over %s writes %t and answers %v, want %v", name, batch != nil, err, c.want))
		}
		unchanged := func(*rolelease.MoveStage) {}
		foreign := first
		foreign.ActivationID = recOtherMove
		_, foreignErr := stage(unchanged, foreign)
		batch, err := stage(unchanged, first)
		if err != nil || batch == nil {
			return s3Check(append(errs, fmt.Errorf("the stage of an open action writes %t: %v", batch != nil, err))...)
		}
		if err := s3DeleteLease(ctx, w.leases, s3Gen); err != nil {
			return err
		}
		late := w.applyOptional(ctx, batch)
		errs = append(errs, s3Expect(errors.Is(foreignErr, rolelease.ErrInvalidRequest), "the stage of another activation's decision answers %v", foreignErr),
			s3Expect(errors.Is(late, rolelease.ErrConditionFailed) && s3Stages(w.leases) == 0, "a stage that lands after its move's abort answers %v and leaves %d stages", late, s3Stages(w.leases)))
		second := rolelease.MoveDecision{ActivationID: recActivation, Digest: first.Digest, Lost: true}
		if err := s3Check(s3StageDecision(w, ctx, key, first), s3StageDecision(w, ctx, key, second), w.applyStaged(ctx, key, nil)); err != nil {
			return s3Check(append(errs, err)...)
		}
		applied, _, _ := w.record(key)
		return s3Check(append(errs, s3Expect(applied.Converted, "a later decision of the same move replaced its first: the action is %s, converted %t", applied.State, applied.Converted))...)
	})
}

func s3SettledValue(key string, record rolelease.SendRecord) []byte {
	record.State, record.Copy = rolelease.SendStored, &rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: 4, StoredAt: time.Now().UTC()}
	value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
	if err != nil {
		panic(err)
	}
	return value
}

func s3StaleApplication(impl s3Impl) error {
	action := func(kind rolelease.ActionKind) func(w *s3World, ctx context.Context) (string, error) {
		return func(w *s3World, ctx context.Context) (string, error) {
			return s3Key(1), s3Check(w.openAction(ctx, s3Key(1), "pub-1", kind, rolelease.CallerSession), w.moveSend(ctx, s3Key(1), s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}))
		}
	}
	var errs []error
	for name, staged := range map[string]func(w *s3World, ctx context.Context) (string, error){
		"keep": action(rolelease.ActionKeep), "counted forward": action(rolelease.ActionForward),
		"CONTROL": func(w *s3World, ctx context.Context) (string, error) {
			return ctlKey(1), s3Check(w.openControl(ctx, 1, false), w.moveControl(ctx, 1, s3MoveAt(time.Now())))
		},
	} {
		moved := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key, err := staged(w, ctx)
			if err != nil {
				return err
			}
			first, err := w.stagedBatch(key, w.entry(key), nil)
			if err != nil || first == nil {
				return fmt.Errorf("the application writes %t: %v", first != nil, err)
			}
			if _, err := s3PutLease(w.leases, s3Committed(s3Gen, recActivation).Lease); err != nil {
				return err
			}
			before := w.entry(key)
			lost := w.applyOptional(ctx, first)
			untouched := w.entry(key).Revision == before.Revision && s3Stages(w.leases) == 1
			second, err := w.stagedBatch(key, w.entry(key), nil)
			if err != nil {
				return err
			}
			landed, repeated := w.applyOptional(ctx, second), w.applyOptional(ctx, second)
			return s3Check(landed,
				s3Expect(errors.Is(lost, rolelease.ErrConditionFailed) && untouched, "an application over a lease that another write moved on answers %v and leaves the action and its stage %t", lost, untouched),
				s3Expect(errors.Is(repeated, rolelease.ErrConditionFailed), "the second of two applications on one read answers %v", repeated))
		})
		unanswered := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key, err := staged(w, ctx)
			if err != nil {
				return err
			}
			w.leases.LoseNextAnswer()
			lost := w.applyStaged(ctx, key, nil)
			applied, landed := w.entry(key), s3Landed(w)
			if err := w.applyStaged(ctx, key, nil); err != nil {
				return err
			}
			return s3Check(s3Expect(errors.Is(lost, rolelease.ErrAnswerLost), "the application answers %v, want its lost answer", lost),
				s3Expect(w.entry(key).Revision == applied.Revision && s3Landed(w) == landed && s3Stages(w.leases) == 0, "the application after a lost answer wrote again or left %d stages", s3Stages(w.leases)))
		})
		if err := s3Check(moved, unanswered); err != nil {
			errs = append(errs, fmt.Errorf("a %s: %w", name, err))
		}
	}
	return s3Check(errs...)
}

func s3CloseNamesItsAdmission(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		if err := w.openControl(ctx, 1, false); err != nil {
			return err
		}
		record, _, _ := w.admission(ctlKey(1))
		decision, err := w.impl.decideMoveCtl(s3MoveAt(time.Now()), *record.Control)
		if err != nil {
			return err
		}
		var errs []error
		for name, change := range map[string]func(c *rolelease.ControlRecord){
			"id":      func(c *rolelease.ControlRecord) { c.ID = ctlID(2) },
			"owner":   func(c *rolelease.ControlRecord) { c.Owner.Identity = "operator-2" },
			"scope":   func(c *rolelease.ControlRecord) { c.Scope = []string{recProject, "LEGION"} },
			"command": func(c *rolelease.ControlRecord) { c.Command, c.Digest = "{}", rolelease.ControlCommandDigest("{}") },
			"attempt": func(c *rolelease.ControlRecord) { c.AttemptID = "attempt-2" },
		} {
			other := *record.Control
			change(&other)
			key := rolelease.AdmissionKey(s3Gen, rolelease.ControlKeyHash(other.ID))
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Control: &other})
			if err != nil {
				return fmt.Errorf("a CONTROL with another %s: %w", name, err)
			}
			lease, err := s3QuiescedIn(w.leases, s3Gen, recActivation)
			if err != nil {
				return err
			}
			batch, err := w.impl.stageMove(rolelease.MoveStage{Lease: lease, ActivationID: recActivation, Action: rolelease.Entry{Key: key, Value: value, Revision: 9}}, decision)
			errs = append(errs, s3Expect(errors.Is(err, rolelease.ErrInvalidRequest) && batch == nil, "the close of one CONTROL is staged %t for one with another %s, and the stage answers %v", batch != nil, name, err))
			if key != ctlKey(1) {
				crossed, crossErr := w.impl.applyMoveCtl(key, rolelease.Entry{Key: key, Value: value, Revision: 9}, rolelease.MoveApply{Lease: s3Committed(s3Gen, recActivation), Stage: rolelease.KeyRead{Found: true, Entry: rolelease.Entry{Key: s3StageKey(ctlKey(1)), Revision: 5}}})
				errs = append(errs, s3Expect(errors.Is(crossErr, rolelease.ErrInvalidRequest) && crossed == nil, "the stage of one CONTROL closes another: it writes %t and answers %v", crossed != nil, crossErr))
			}
		}
		return s3Check(errs...)
	})
}

func s3StaleClose(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := ctlKey(1)
		if err := w.openControl(ctx, 1, false); err != nil {
			return err
		}
		closeAndRetry := func(generation uint64, activation string) (rolelease.KeyRead, error) {
			record, _, _ := w.admission(key)
			d, err := w.impl.decideMoveCtl(ctlQuiesced(activation), *record.Control)
			if err != nil {
				return rolelease.KeyRead{}, err
			}
			if err := s3StageDecision(w, ctx, key, d); err != nil {
				return rolelease.KeyRead{}, err
			}
			stage := s3StageRead(w.leases, key)
			lease, err := s3CommittedIn(w.leases, generation, activation)
			if err != nil {
				return stage, err
			}
			batch, err := w.impl.applyMoveCtl(key, w.entry(key), rolelease.MoveApply{Lease: lease, Stage: stage})
			if err != nil || batch == nil {
				return stage, fmt.Errorf("the close by %s of the admission that it staged writes %t: %v", activation, batch != nil, err)
			}
			if err := w.applyOptional(ctx, batch); err != nil {
				return stage, err
			}
			_, retry, err := w.impl.admitSuperseding(key, w.entry(key), ctlRequest(1), legacyRoute(w.leases, generation))
			if err != nil {
				return stage, err
			}
			return stage, w.apply(ctx, retry)
		}
		lost, err := closeAndRetry(s3Gen, recActivation)
		if err != nil {
			return err
		}
		next, value, carried, err := rolelease.CopyRecordToGeneration(key, w.entry(key).Value, s3Gen+1)
		if err != nil || !carried {
			return fmt.Errorf("the generation copy of the retry: carried %t, %v", carried, err)
		}
		w.leases.Put(next, value)
		key = next
		if _, err := closeAndRetry(s3Gen+1, recOtherMove); err != nil {
			return err
		}
		current, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen+1, recRole)
		if err != nil {
			return err
		}
		record, _, _ := w.admission(key)
		anew, err := w.impl.decideMoveCtl(ctlQuiesced(recActivation), *record.Control)
		if err != nil {
			return err
		}
		staged, stageErr := w.impl.stageMove(rolelease.MoveStage{Lease: current, ActivationID: recActivation, Action: w.entry(key), Stage: s3StageRead(w.leases, key)}, anew)
		survivor := rolelease.KeyRead{Found: true, Entry: rolelease.Entry{Key: s3StageKey(key), Value: lost.Entry.Value, Revision: 5}}
		applied, applyErr := w.impl.applyMoveCtl(key, w.entry(key), rolelease.MoveApply{Lease: current, Stage: survivor})
		return s3Check(
			s3Expect(errors.Is(stageErr, rolelease.ErrActivationMismatch) && staged == nil, "the lost move stages a close of the latest retry: it writes %t and answers %v", staged != nil, stageErr),
			s3Expect(applyErr == nil && applied == nil, "a stage of the lost move closes the latest retry: it writes %t and answers %v", applied != nil, applyErr))
	})
}

func s3ReusedID(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		open := func() error { return w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession) }
		if err := open(); err != nil {
			return err
		}
		first, opened, _ := w.record(key)
		act, err := rolelease.DecideAct(first, s3PastTurn(rolelease.ExecutionEvidence{TooLarge: true}))
		if err != nil {
			return err
		}
		if err := w.deliver(ctx, key, rolelease.ExecutionResult{Outcome: rolelease.ExecutionBound, Binding: act.Binding}, s3Listener); err != nil {
			return err
		}
		if _, err := w.retry(ctx, key, s3Retry()); err != nil {
			return err
		}
		closed := w.entry(key)
		synctest.Sleep(74 * time.Hour)
		purge, err := rolelease.PurgeSendRecord(key, closed, nil, nil, legacyRoute(w.leases, s3Gen).Lease, time.Now())
		if err != nil {
			return err
		}
		if err := s3Check(w.apply(ctx, purge), open()); err != nil {
			return err
		}
		stage := func(action rolelease.Entry) error {
			record, err := rolelease.DecodeAdmissionRecord(key, action.Value)
			if err != nil {
				return err
			}
			d, err := w.impl.decideMoveSend(s3MoveAt(time.Now()), *record.Send, rolelease.MoveSendEvidence{})
			if err != nil {
				return err
			}
			lease, err := s3QuiescedIn(w.leases, s3Gen, recActivation)
			if err != nil {
				return err
			}
			batch, err := w.impl.stageMove(rolelease.MoveStage{Lease: lease, ActivationID: recActivation, Action: action, Stage: s3StageRead(w.leases, key)}, d)
			if err != nil {
				return err
			}
			return w.applyOptional(ctx, batch)
		}
		stale, current := stage(opened), stage(w.entry(key))
		consume, err := w.stagedBatch(key, closed, nil)
		if err != nil {
			return err
		}
		late, left := w.applyOptional(ctx, consume), s3Stages(w.leases)
		applied := w.applyStaged(ctx, key, nil)
		moved, _, err := w.record(key)
		return s3Check(current, applied, err,
			s3Expect(errors.Is(stale, rolelease.ErrConditionFailed), "a decision of the id's purged action stages with %v", stale),
			s3Expect(errors.Is(late, rolelease.ErrConditionFailed) && left == 1, "an application on the purged action's closed record answers %v and leaves %d stages", late, left),
			s3Expect(moved.Converted, "the open action under the id is %s with the answer %+v, not converted", moved.State, moved.Answer))
	})
}

func s3StageFaults(real s3Impl) []recFault[s3Impl] {
	applies := func(change func(a rolelease.MoveApply) rolelease.MoveApply) s3Impl {
		return s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				return rolelease.ApplyMoveSend(key, read, change(a))
			}
			i.applyMoveCtl = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				return rolelease.ApplyMoveControl(key, read, change(a))
			}
		})
	}
	drops := func(kind rolelease.Kind) s3Impl {
		return s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				batch, err := rolelease.ApplyMoveSend(key, read, a)
				return s3DropKind(batch, err, kind)
			}
			i.applyMoveCtl = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				batch, err := rolelease.ApplyMoveControl(key, read, a)
				return s3DropKind(batch, err, kind)
			}
		})
	}
	return []recFault[s3Impl]{
		{"apply-a-stage-with-no-commit", "needs-the-commit", applies(s3AsCommitted)},
		{"apply-the-stage-of-a-lost-move", "stale-close", applies(s3AsCommitted)},
		{"apply-with-no-condition-on-the-lease", "stale-application", drops(rolelease.KindLease)},
		{"leave-the-stage-after-its-application", "control-never-executed", drops(rolelease.KindMoveDecision)},
		{"leave-the-stage-of-every-application", "needs-the-commit", drops(rolelease.KindMoveDecision)},
		{"name-any-holder-in-the-answer", "answer-names-the-leases-holder", s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				if a.Lease.Lease.Active != nil {
					active := *a.Lease.Lease.Active
					active.Holder = nil
					if a.Holder != nil {
						active.Pair = a.Holder.Pair
						active.Holder = &rolelease.Holder{Session: a.Holder.Session, ClientInstanceID: a.Holder.Process, LivePushContext: recDigest, ClaimedAt: rolelease.RecordTime(recNow)}
					}
					a.Lease.Lease.Active = &active
				}
				return rolelease.ApplyMoveSend(key, read, a)
			}
		})},
		{"stage-with-no-condition-on-the-lease", "stage-stands", s3With(real, func(i *s3Impl) {
			i.stageMove = func(in rolelease.MoveStage, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				batch, err := rolelease.StageMoveDecision(in, d)
				return s3DropKind(batch, err, rolelease.KindLease)
			}
		})},
		{"replace-the-moves-own-stage", "stage-stands", s3With(real, func(i *s3Impl) {
			i.stageMove = func(in rolelease.MoveStage, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				if held, err := rolelease.DecodeMoveDecision(in.Stage.Entry.Key, in.Stage.Entry.Value); in.Stage.Found && err == nil {
					held.ActivationID = recWakeID
					in.Stage.Entry.Value, _ = rolelease.EncodeMoveDecision(in.Stage.Entry.Key, held)
				}
				return rolelease.StageMoveDecision(in, d)
			}
		})},
		{"keep-the-stage-of-an-aborted-move", "bound-to-commit", s3With(real, func(i *s3Impl) {
			i.stageMove = func(in rolelease.MoveStage, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				if in.Stage.Found {
					return nil, nil
				}
				return rolelease.StageMoveDecision(in, d)
			}
		})},
		{"stage-any-close-for-the-control", "close-names-its-admission", s3With(real, func(i *s3Impl) {
			i.stageMove = func(in rolelease.MoveStage, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				if r, err := rolelease.DecodeAdmissionRecord(in.Action.Key, in.Action.Value); err == nil && r.Control != nil {
					d.Digest = s3AdmissionDigest(*r.Control)
				}
				return rolelease.StageMoveDecision(in, d)
			}
		})},
		{"stage-with-no-condition-on-the-action", "reused-id", s3With(real, func(i *s3Impl) {
			i.stageMove = func(in rolelease.MoveStage, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				batch, err := rolelease.StageMoveDecision(in, d)
				return s3DropKind(batch, err, rolelease.KindAdmission)
			}
		})},
		{"consume-the-stage-with-no-condition-on-the-closed-action", "reused-id", s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				batch, err := rolelease.ApplyMoveSend(key, read, a)
				if r, decodeErr := rolelease.DecodeAdmissionRecord(key, read.Value); decodeErr != nil || r.Send.State == rolelease.SendAccepting {
					return batch, err
				}
				return s3DropKind(batch, err, rolelease.KindAdmission)
			}
		})},
	}
}

type s3AdmitFunc func(w *s3World, n int, route rolelease.LegacyRoute) (string, rolelease.Batch, error)

func s3Admits() map[string]s3AdmitFunc {
	action := func(kind rolelease.ActionKind) s3AdmitFunc {
		return func(w *s3World, n int, route rolelease.LegacyRoute) (string, rolelease.Batch, error) {
			_, batch, err := w.impl.admitAction(s3Key(n), s3Legacy(fmt.Sprintf("pub-%d", n), kind), route, w.forwardRead(s3Gen))
			return s3Key(n), batch, err
		}
	}
	return map[string]s3AdmitFunc{
		"keep": action(rolelease.ActionKeep), "counted forward": action(rolelease.ActionForward),
		"CONTROL": func(w *s3World, n int, route rolelease.LegacyRoute) (string, rolelease.Batch, error) {
			_, batch, err := w.impl.admitControl(ctlKey(n), ctlRequest(n), route)
			return ctlKey(n), batch, err
		},
	}
}

func s3EachAdmit(impl s3Impl, run func(ctx context.Context, w *s3World, admit s3AdmitFunc) error) error {
	var errs []error
	for name, admit := range s3Admits() {
		err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			if err := w.startForward(ctx, s3Gen); err != nil {
				return err
			}
			return run(ctx, w, admit)
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("a %s: %w", name, err))
		}
	}
	return s3Check(errs...)
}

func TestLegacyAdmissionTakesTheOpenHead(t *testing.T) {
	real := realS3()
	rows := []recRow[s3Impl]{
		{"prepare-first", func(impl s3Impl) error {
			return s3EachAdmit(impl, func(ctx context.Context, w *s3World, admit s3AdmitFunc) error {
				key, batch, err := admit(w, 1, legacyRoute(w.leases, s3Gen))
				if err != nil {
					return err
				}
				if err := w.controls().prepare(ctx); err != nil {
					return err
				}
				lost := w.apply(ctx, batch)
				_, there := w.leases.Peek(key)
				route := legacyRoute(w.leases, s3Gen)
				_, held, refused := admit(w, 1, route)
				route.Lease = rolelease.LeaseRead{Key: route.Lease.Key, Absent: true}
				_, closed, closedErr := admit(w, 1, route)
				return s3Check(s3Expect(errors.Is(lost, rolelease.ErrConditionFailed) && !there, "an admission behind a prepare answers %v and leaves a record %t", lost, there),
					s3Expect(errors.Is(refused, rolelease.ErrConflictingPreparation) && len(held.Ops) == 0, "an admission over the prepared lease answers %v with %d writes", refused, len(held.Ops)),
					s3Expect(errors.Is(closedErr, rolelease.ErrConflictingPreparation) && len(closed.Ops) == 0, "an admission over the closed head answers %v with %d writes", closedErr, len(closed.Ops)))
			})
		}},
		{"admission-first", func(impl s3Impl) error {
			return s3EachAdmit(impl, func(ctx context.Context, w *s3World, admit s3AdmitFunc) error {
				stale, err := w.controls().prepareBatch(ctx)
				if err != nil {
					return err
				}
				key, batch, err := admit(w, 1, legacyRoute(w.leases, s3Gen))
				if err != nil {
					return err
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				lost := w.apply(ctx, *stale)
				_, late, err := admit(w, 2, legacyRoute(w.leases, s3Gen))
				if err != nil {
					return err
				}
				if err := w.controls().prepare(ctx); err != nil {
					return err
				}
				behind := w.apply(ctx, late)
				_, _, refused := admit(w, 2, legacyRoute(w.leases, s3Gen))
				listed := s3Live(w.leases, "adm.>")
				return s3Check(s3Expect(errors.Is(lost, rolelease.ErrConditionFailed), "a prepare on the head from before the admission answers %v", lost),
					s3Expect(errors.Is(behind, rolelease.ErrConditionFailed) && errors.Is(refused, rolelease.ErrConflictingPreparation), "the admission after the prepare answers %v, and on a new read %v", behind, refused),
					s3Expect(len(listed) == 1 && listed[0].Key == key, "the move's listing holds %d records, want the one admitted before its prepare", len(listed)))
			})
		}},
		{"many-on-one-head", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				ctl := w.controls()
				if err := s3Check(w.startForward(ctx, s3Gen), ctl.startMaintained(ctx, true, 0, 1, 2)); err != nil {
					return err
				}
				admits := s3Admits()
				builds := map[string]func() (rolelease.Batch, error){
					"reset": func() (rolelease.Batch, error) {
						in, err := ctl.startInput(ctx, rolelease.ControlOperation{ID: ctlMaintenance(9), Kind: rolelease.ControlOperationClearingReset, Executor: "conn-r", Clears: ctlMaintenance(0)}, nil)
						if err != nil {
							return rolelease.Batch{}, err
						}
						return ctl.impl.start(in)
					},
				}
				for n, kind := range []string{"keep", "keep", "keep", "counted forward"} {
					builds[fmt.Sprintf("send %d", n+1)] = func() (rolelease.Batch, error) {
						_, batch, err := admits[kind](w, n+1, legacyRoute(w.leases, s3Gen))
						return batch, err
					}
				}
				before, _, _ := ctl.head()
				first := map[string][]byte{}
				var errs []error
				for round := 1; len(builds) > 0; round++ {
					batches := map[string]rolelease.Batch{}
					for name, build := range builds {
						batch, err := build()
						if err != nil {
							return fmt.Errorf("round %d, %s: %w", round, name, err)
						}
						batches[name] = batch
						if _, built := first[name]; !built && name != "reset" {
							first[name] = batch.Ops[0].Value
						}
					}
					landed := 0
					for name, batch := range batches {
						switch err := w.apply(ctx, batch); {
						case err == nil:
							landed++
							delete(builds, name)
							if name != "reset" {
								errs = append(errs, s3Expect(bytes.Equal(w.entry(batch.Ops[0].Key).Value, first[name]), "%s landed another record after %d tries", name, round))
							}
						case !errors.Is(err, rolelease.ErrConditionFailed):
							return fmt.Errorf("round %d, %s: %w", round, name, err)
						}
					}
					if landed != 1 {
						return s3Check(append(errs, fmt.Errorf("%d of the writes that read one head landed in round %d, want 1", landed, round))...)
					}
				}
				after, _, _ := ctl.head()
				return s3Check(append(errs, s3Expect(len(s3Live(w.leases, "adm.>")) == 4 && w.forwardRead(s3Gen).Record.Outstanding == 1, "four sends left %d records and the forward count %d", len(s3Live(w.leases, "adm.>")), w.forwardRead(s3Gen).Record.Outstanding),
					s3Expect(after.Open == before.Open && after.Clearing == ctlMaintenance(9), "the head went from %+v to %+v, want the same count and the reset's place", before, after))...)
			})
		}},
		{"head-kept", func(impl s3Impl) error {
			return s3EachAdmit(impl, func(ctx context.Context, w *s3World, admit s3AdmitFunc) error {
				headKey := ctlHeadKey()
				_, fresh, err := admit(w, 1, legacyRoute(w.leases, s3Gen))
				if err != nil {
					return err
				}
				if err := w.apply(ctx, fresh); err != nil {
					return err
				}
				created, _, _ := w.controls().head()
				full := rolelease.ControlHead{Open: w.controls().nctl, Clearing: ctlMaintenance(9), ReopenedAt: recNow}
				value, err := rolelease.EncodeControlHead(headKey, full)
				if err != nil {
					return err
				}
				revision := w.leases.Put(headKey, value)
				key, batch, err := admit(w, 2, legacyRoute(w.leases, s3Gen))
				if err != nil {
					return err
				}
				w.leases.SetMaxBytes(1)
				crowded := w.apply(ctx, batch)
				_, there := w.leases.Peek(key)
				untouched := w.entry(headKey).Revision == revision
				w.leases.SetMaxBytes(0)
				landed := w.apply(ctx, batch)
				kept := w.entry(headKey)
				return s3Check(landed, s3Expect(created != nil && *created == rolelease.ControlHead{}, "the first admission made the head %+v", created),
					s3Expect(batch.Class == rolelease.Ordinary && errors.Is(crowded, rolelease.ErrStoreFull) && !there && untouched, "at a full store the %s admission answers %v and leaves a record %t", batch.Class, crowded, there),
					s3Expect(bytes.Equal(kept.Value, value) && kept.Revision > revision, "an admission at N_ctl changed the head from %s to %s", value, kept.Value))
			})
		}},
		{"route-evidence", func(impl s3Impl) error {
			return s3EachAdmit(impl, func(ctx context.Context, w *s3World, admit s3AdmitFunc) error {
				key := legacyRoute(w.leases, s3Gen).Lease.Key
				other, err := rolelease.LeaseKey(s3Gen, "INFRA.tester")
				if err != nil {
					return err
				}
				later, err := rolelease.LeaseKey(s3Gen+1, recRole)
				if err != nil {
					return err
				}
				active, err := rolelease.EncodeLease(s3Committed(s3Gen, recActivation).Lease)
				if err != nil {
					return err
				}
				var errs []error
				for name, c := range map[string]struct {
					lease rolelease.LeaseRead
					want  error
				}{
					"no read":                          {rolelease.LeaseRead{}, rolelease.ErrInvalidRequest},
					"an unconfirmed absence":           {rolelease.LeaseRead{Key: key}, rolelease.ErrAbsenceUnconfirmed},
					"another role's absence":           {rolelease.LeaseRead{Key: other, Absent: true}, rolelease.ErrInvalidRequest},
					"another generation's absence":     {rolelease.LeaseRead{Key: later, Absent: true}, rolelease.ErrInvalidRequest},
					"an Active lease under a new head": {rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Value: active, Revision: 9}}, rolelease.ErrRoleLeased},
				} {
					_, batch, err := admit(w, 1, rolelease.LegacyRoute{Lease: c.lease})
					errs = append(errs, s3Expect(errors.Is(err, c.want) && len(batch.Ops) == 0, "an admission on %s answers %v with %d writes, want %v", name, err, len(batch.Ops), c.want))
				}
				return s3Check(errs...)
			})
		}},
		{"superseding", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := ctlKey(1)
				if err := s3Check(w.openControl(ctx, 1, false), w.moveControl(ctx, 1, s3MoveAt(time.Now())), w.applyStaged(ctx, key, nil)); err != nil {
					return err
				}
				closed := w.entry(key)
				retry := func() (rolelease.Batch, error) {
					_, batch, err := w.impl.admitSuperseding(key, closed, ctlRequest(1), legacyRoute(w.leases, s3Gen))
					return batch, err
				}
				leased, err := retry()
				if err != nil {
					return err
				}
				if err := s3DeleteLease(ctx, w.leases, s3Gen); err != nil {
					return err
				}
				unleased, err := retry()
				if err != nil {
					return err
				}
				if err := w.controls().prepare(ctx); err != nil {
					return err
				}
				lost := w.apply(ctx, unleased)
				_, refused := retry()
				return s3Check(s3Expect(len(leased.Ops) == 1 && leased.Ops[0].Key == key, "under the Active lease the retry writes %+v, want its record alone", leased.Ops),
					s3Expect(errors.Is(lost, rolelease.ErrConditionFailed) && errors.Is(refused, rolelease.ErrConflictingPreparation) && w.entry(key).Revision == closed.Revision, "with the lease lost and a move prepared, the retry answers %v and on a new read %v", lost, refused))
			})
		}},
	}
	edits := func(change func(route rolelease.LegacyRoute) rolelease.LegacyRoute, after func(batch *rolelease.Batch)) s3Impl {
		done := func(batch rolelease.Batch, err error) (rolelease.Batch, error) {
			if err == nil {
				batch.Ops = slices.Clone(batch.Ops)
				after(&batch)
			}
			return batch, err
		}
		return s3With(real, func(i *s3Impl) {
			i.admitAction = func(key string, send rolelease.LegacySend, route rolelease.LegacyRoute, forward *rolelease.ForwardRead) (rolelease.SendRecord, rolelease.Batch, error) {
				record, batch, err := rolelease.AdmitLegacyAction(key, send, change(route), forward)
				batch, err = done(batch, err)
				return record, batch, err
			}
			i.admitControl = func(key string, req rolelease.ControlRequest, route rolelease.LegacyRoute) (rolelease.ControlRecord, rolelease.Batch, error) {
				record, batch, err := rolelease.AdmitControl(key, req, change(route))
				batch, err = done(batch, err)
				return record, batch, err
			}
			i.admitSuperseding = func(key string, read rolelease.Entry, req rolelease.ControlRequest, route rolelease.LegacyRoute) (rolelease.ControlRecord, rolelease.Batch, error) {
				record, batch, err := rolelease.AdmitSupersedingControl(key, read, req, change(route))
				batch, err = done(batch, err)
				return record, batch, err
			}
		})
	}
	asRead := func(route rolelease.LegacyRoute) rolelease.LegacyRoute { return route }
	asBuilt := func(*rolelease.Batch) {}
	dropHead := func(batch *rolelease.Batch) {
		batch.Ops = slices.DeleteFunc(batch.Ops, func(op rolelease.KeyOp) bool { return op.Key == ctlHeadKey() })
	}
	recRunRows(t, real, rows, []recFault[s3Impl]{
		{"admit-without-the-head", "prepare-first", edits(asRead, dropHead)},
		{"admit-behind-a-prepare", "admission-first", edits(asRead, dropHead)},
		{"supersede-without-the-head-after-a-loss", "superseding", edits(asRead, dropHead)},
		{"rewrite-the-head-with-no-condition", "many-on-one-head", edits(asRead, func(batch *rolelease.Batch) {
			for n, op := range batch.Ops {
				if op.Key == ctlHeadKey() {
					batch.Ops[n] = rolelease.PutOp(op.Key, op.Value)
				}
			}
		})},
		{"admit-on-a-closed-head", "prepare-first", edits(func(route rolelease.LegacyRoute) rolelease.LegacyRoute {
			route.Head.Head.Closed = ""
			return route
		}, asBuilt)},
		{"count-a-send-in-open", "head-kept", edits(asRead, func(batch *rolelease.Batch) {
			ctlEditHead(batch, func(h *rolelease.ControlHead) { h.Open++ })
		})},
		{"rewrite-the-head-from-its-count-alone", "head-kept", edits(func(route rolelease.LegacyRoute) rolelease.LegacyRoute {
			route.Head.Head = rolelease.ControlHead{Open: route.Head.Head.Open}
			return route
		}, asBuilt)},
		{"admit-on-any-lease-read", "route-evidence", edits(func(route rolelease.LegacyRoute) rolelease.LegacyRoute {
			key, err := rolelease.LeaseKey(s3Gen, recRole)
			if err != nil {
				panic(err)
			}
			route.Lease = rolelease.LeaseRead{Key: key, Absent: true}
			return route
		}, asBuilt)},
	})
}

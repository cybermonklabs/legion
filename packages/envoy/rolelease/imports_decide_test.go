package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type importDecide func(generation uint64, evidence rolelease.ImportEvidence, target rolelease.StoredCopy) (rolelease.ImportDecision, error)

func storedNow() time.Time { return time.Now().UTC().Round(0) }

func importFields(issued time.Time) rolelease.ImportFields {
	return rolelease.ImportFields{Source: rolelease.KeepAgainSource, SourceEventID: "42", IssuedAt: issued.UnixMilli(), Payload: "the payload", Summary: "the summary"}
}

func importEvidence(t0 time.Time) rolelease.ImportEvidence {
	fields := importFields(t0)
	return rolelease.ImportEvidence{Role: recRole, EventID: "dispatch-42", Occurrences: []rolelease.ImportedOccurrence{
		{ImportOccurrence: rolelease.ImportOccurrence{Kind: rolelease.OccurrenceOriginal, Subject: importSubject, StreamID: recStream, Sequence: 10, StoredAt: t0, Identities: []string{importDedupe}}, Fields: fields, EndRead: true, DeliveryRead: true},
		{ImportOccurrence: rolelease.ImportOccurrence{Kind: rolelease.OccurrenceForward, Subject: "notifications.session.ses_01holder", StreamID: recStream, Sequence: 11, StoredAt: t0.Add(time.Hour), Identities: []string{importMention, "role-forward-ses_01holder"}}, Fields: fields, DeliveryRead: true, DeliverySequence: 11},
	}}
}

func importTarget(t0 time.Time) rolelease.StoredCopy {
	return rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 7, StoredAt: t0.Add(2 * time.Hour)}
}

func importBase() rolelease.SendRecord {
	r := canonicalSend()
	r.PublicationID, r.OriginSubject, r.StatedSender, r.SenderKind, r.Route = "dk-42", importSubject, "", rolelease.CallerDispatch, rolelease.RouteDirect
	r.Caller = &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}
	r.Message = `{"event_id":"dispatch-42","source":"dispatch","source_event_id":"42","topic":"roles.INFRA.reviewer","payload":"the payload","payload_summary":"the summary"}`
	return r
}

func importKey(generation uint64) string {
	return rolelease.AdmissionKey(generation, rolelease.ImportedKeyHash(importBase().PublicationID))
}

func TestImportedDeadlineUsesOriginalStoredTime(t *testing.T) {
	importTime := func(generation uint64, e rolelease.ImportEvidence, target rolelease.StoredCopy) (rolelease.ImportDecision, error) {
		d, err := rolelease.DecideImport(generation, e, target)
		d.Group.Deadline = time.Now().Add(rolelease.CopyWindow)
		return d, err
	}
	earlierAnchor := func(generation uint64, e rolelease.ImportEvidence, target rolelease.StoredCopy) (rolelease.ImportDecision, error) {
		d, err := rolelease.DecideImport(generation, e, target)
		issued := time.UnixMilli(e.Occurrences[0].Fields.IssuedAt).UTC()
		d.Anchor.StoredAt, d.Group.Deadline = issued, issued.Add(rolelease.CopyWindow)
		return d, err
	}

	rows := []recRow[importDecide]{
		{"original-stored-time", func(decide importDecide) error {
			t0 := storedNow()
			synctest.Sleep(2 * time.Hour)
			d, err := decide(3, importEvidence(t0), importTarget(t0))
			if err != nil {
				return err
			}
			if want := t0.Add(72 * time.Hour); !d.Group.Deadline.Equal(want) {
				return fmt.Errorf("sources at 0h and 1h imported at 2h give deadline %s, want %s (72h, not 74h)", d.Group.Deadline.Sub(t0), want.Sub(t0))
			}
			if want := (rolelease.ImportAnchor{StreamID: recStream, Sequence: 10, StoredAt: t0}); d.Anchor != want {
				return fmt.Errorf("the anchor is %+v, want the original occurrence %+v", d.Anchor, want)
			}
			return nil
		}},
		{"restored-store-anchor", func(decide importDecide) error {
			t0 := storedNow()
			evidence := importEvidence(t0)
			evidence.Occurrences = evidence.Occurrences[1:]
			synctest.Sleep(2 * time.Hour)
			d, err := decide(3, evidence, importTarget(t0))
			if err != nil {
				return err
			}
			if want := t0.Add(73 * time.Hour); !d.Group.Deadline.Equal(want) {
				return fmt.Errorf("a restored store that keeps only the 1h forward gives deadline %s, want 73h from its earliest retained occurrence", d.Group.Deadline.Sub(t0))
			}
			if d.Anchor.Sequence != 11 || !d.Anchor.StoredAt.Equal(t0.Add(time.Hour)) {
				return fmt.Errorf("the anchor is %+v, want the earliest retained occurrence, not a historical first", d.Anchor)
			}
			return nil
		}},
		{"preserves-evidence", func(decide importDecide) error {
			t0 := storedNow()
			evidence := importEvidence(t0)
			d, err := decide(3, evidence, importTarget(t0))
			if err != nil {
				return err
			}
			g := d.Group
			fields := evidence.Occurrences[0].Fields
			if g.Role != recRole || g.EventID != "dispatch-42" || g.Source != fields.Source || g.SourceEventID != fields.SourceEventID || g.IssuedAt != fields.IssuedAt || g.Payload != fields.Payload || g.Summary != fields.Summary {
				return fmt.Errorf("the group %+v does not keep the evidence's identity and equality fields", g)
			}
			var occurrences []rolelease.ImportOccurrence
			for _, o := range evidence.Occurrences {
				occurrences = append(occurrences, o.ImportOccurrence)
			}
			if !reflect.DeepEqual(g.Occurrences, occurrences) || g.Target != importTarget(t0) {
				return fmt.Errorf("the group keeps occurrences %+v and target %+v", g.Occurrences, g.Target)
			}
			if want := rolelease.ImportGroupKey(3, recRole, rolelease.ImportGroupID(recRole, fields.Source, "dispatch-42", fields.SourceEventID)); d.GroupKey != want {
				return fmt.Errorf("the group key is %s, want %s", d.GroupKey, want)
			}
			value, err := rolelease.EncodeImportGroup(d.GroupKey, g)
			if err != nil {
				return err
			}
			if again, err := rolelease.DecodeImportGroup(d.GroupKey, value); err != nil || !reflect.DeepEqual(again, g) {
				return fmt.Errorf("the stored group reads back %+v, %v", again, err)
			}
			return nil
		}},
		{"crash-after-the-import", func(decide importDecide) error {
			t0 := storedNow()
			key := importKey(3)
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			lease := stageLease(t, b, false)
			reads := stageReads(t, b)
			batchOf := func() (rolelease.Batch, error) {
				d, err := decide(3, importEvidence(t0), importTarget(t0))
				if err != nil {
					return rolelease.Batch{}, err
				}
				reads.Copies = []rolelease.MailboxCopy{stageTargetCopy(t, d, importBase())}
				return d.Batch(rolelease.ImportBatchInput{Lease: lease, ActivationID: recActivation, Key: key, Record: importBase(), Reads: reads})
			}
			first, err := batchOf()
			if err != nil {
				return err
			}
			ctx := context.Background()
			b.LoseNextAnswer()
			if _, err := b.Apply(ctx, first); !errors.Is(err, rolelease.ErrAnswerLost) {
				return fmt.Errorf("the import whose answer was lost answers %v", err)
			}
			landed := b.LastSequence()
			again, err := batchOf()
			if err != nil {
				return err
			}
			_, repeated := b.Apply(ctx, again)
			stored, _ := b.Peek(key)
			record, err := rolelease.DecodeAdmissionRecord(key, stored.Value)
			return errors.Join(err,
				s2Expect(reflect.DeepEqual(again, first), "the restarted import decides another batch"),
				s2Expect(errors.Is(repeated, rolelease.ErrConditionFailed) && b.LastSequence() == landed, "the restarted import answers %v and the bucket moved from %d to %d; want a failed create and no write", repeated, landed, b.LastSequence()),
				s2Expect(record.Send != nil && record.Send.ReadUnknown && record.Send.State == rolelease.SendStored, "after the restart the target's record reads %+v", record.Send),
			)
		}},
		{"refuses-unusable-evidence", func(decide importDecide) error {
			for _, c := range []struct {
				name   string
				want   error
				change func(*rolelease.ImportEvidence)
			}{
				{"payload-conflict", rolelease.ErrImmutableConflict, func(e *rolelease.ImportEvidence) { e.Occurrences[1].Fields.Payload = "another payload" }},
				{"issued-at-conflict", rolelease.ErrImmutableConflict, func(e *rolelease.ImportEvidence) { e.Occurrences[1].Fields.IssuedAt++ }},
				{"source-event-conflict", rolelease.ErrImmutableConflict, func(e *rolelease.ImportEvidence) { e.Occurrences[0].Fields.SourceEventID = "43" }},
				{"no-event-id", rolelease.ErrUnusableIdentity, func(e *rolelease.ImportEvidence) { e.EventID = "" }},
				{"no-role", rolelease.ErrUnusableIdentity, func(e *rolelease.ImportEvidence) { e.Role = "Not A Role" }},
				{"no-original-identity", rolelease.ErrUnusableIdentity, func(e *rolelease.ImportEvidence) { e.Occurrences[0].Identities = nil }},
				{"empty-identity", rolelease.ErrUnusableIdentity, func(e *rolelease.ImportEvidence) { e.Occurrences[1].Identities = []string{""} }},
				{"no-stream", rolelease.ErrUnusableIdentity, func(e *rolelease.ImportEvidence) { e.Occurrences[0].StreamID = "" }},
				{"no-occurrence", rolelease.ErrUnusableIdentity, func(e *rolelease.ImportEvidence) { e.Occurrences = nil }},
				{"no-stored-time", rolelease.ErrMissingTimeEvidence, func(e *rolelease.ImportEvidence) { e.Occurrences[1].StoredAt = time.Time{} }},
				{"origin-subject-of-an-empty-token", rolelease.ErrUnusableIdentity, func(e *rolelease.ImportEvidence) { e.OriginSubject = "envoy.roles..send" }},
			} {
				evidence := importEvidence(time.Now())
				c.change(&evidence)
				if d, err := decide(3, evidence, importTarget(time.Now())); !errors.Is(err, c.want) {
					return fmt.Errorf("%s: the import answers %+v, %v; want %v", c.name, d.Group, err, c.want)
				}
			}
			return nil
		}},
		{"import-batch", func(decide importDecide) error {
			t0 := storedNow()
			d, err := decide(3, importEvidence(t0), importTarget(t0))
			if err != nil {
				return err
			}
			key := importKey(3)
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			lease := stageLease(t, b, false)
			batch, err := d.Batch(rolelease.ImportBatchInput{Lease: lease, ActivationID: recActivation, Key: key, Record: importBase(), Reads: stageReads(t, b, stageTargetCopy(t, d, importBase()))})
			if err != nil {
				return err
			}
			ctx := context.Background()
			if _, err := b.Apply(ctx, batch); err != nil {
				return err
			}
			group, ok := b.Peek(d.GroupKey)
			if !ok {
				return fmt.Errorf("the import stored no group at %s", d.GroupKey)
			}
			d.Group.StagedBy = recActivation
			if got, err := rolelease.DecodeImportGroup(d.GroupKey, group.Value); err != nil || !reflect.DeepEqual(got, d.Group) {
				return fmt.Errorf("the stored group reads %+v, %v; want %+v", got, err, d.Group)
			}
			stored, ok := b.Peek(key)
			if !ok {
				return fmt.Errorf("the import stored no record at %s", key)
			}
			want, err := d.ImportedRecord(importBase())
			if err != nil {
				return err
			}
			record, err := rolelease.DecodeAdmissionRecord(key, stored.Value)
			want.StagedBy, want.Anchor.Fence = recActivation, stagePlace
			if err != nil || record.Send == nil || !reflect.DeepEqual(*record.Send, want) {
				return fmt.Errorf("the stored record reads %+v, %v; want the imported target's record", record.Send, err)
			}
			index, ok := b.Peek(rolelease.IndexKey(3, recRole, recProject, importTarget(t0).Sequence))
			if !ok {
				return fmt.Errorf("the import stored no index key for the target at %d", importTarget(t0).Sequence)
			}
			if entry, err := rolelease.DecodeIndexEntry(index.Key, index.Value); err != nil || entry.Admission != key {
				return fmt.Errorf("the index key names %+v, %v; want %s", entry, err, key)
			}
			if _, err := b.Apply(ctx, batch); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("a repeated import answers %v, want a failed create condition", err)
			}
			return nil
		}},
	}
	faults := []recFault[importDecide]{
		{"use-the-import-time", "original-stored-time", importTime},
		{"invent-an-earlier-anchor", "restored-store-anchor", earlierAnchor},
	}
	recRunRows(t, importDecide(rolelease.DecideImport), rows, faults)
}

type retireDecide func(b *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error)

func settlesTarget(b *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error) {
	batch, err := rolelease.DecideRetirement(r)
	if batch == nil {
		return batch, err
	}
	listing, _ := b.List(context.Background(), "adm.>")
	for _, entry := range listing.Entries {
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
		if err != nil || record.Send == nil || record.Send.Copy == nil || *record.Send.Copy != r.Target {
			continue
		}
		record.Send.State, record.Send.ReadUnknown = rolelease.SendSettled, false
		value, err := rolelease.EncodeAdmissionRecord(entry.Key, record)
		if err != nil {
			return nil, err
		}
		batch.Ops = append(batch.Ops, rolelease.UpdateOp(entry.Key, value, entry.Revision))
	}
	return batch, err
}

type retirementWorld struct {
	b                  *leasetest.Bucket
	pKey, xKey, lease  string
	p                  rolelease.SendRecord
	group              rolelease.ImportGroup
	xValue, leaseValue []byte
}

func newRetirementWorld(t *testing.T, activating bool) *retirementWorld {
	w := &retirementWorld{b: leasetest.NewBucket(rolelease.LeaseBucket, nil), group: importGroup()}
	w.pKey, w.xKey = recKey(3, rolelease.SendRecord{Caller: &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}, PublicationID: legacyForward().PublicationID}), importKey(3)
	keep := legacyForward()
	keep.SenderKind, keep.Caller, keep.Notice = rolelease.CallerDispatch, &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}, nil
	keep.Action = &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: importSubject, Envelope: admissionEnvelope, MessageID: importDedupe + ":" + importSubject, Mode: rolelease.ModeOrdinary}
	keep.State = rolelease.SendStored
	original := w.group.Occurrences[0]
	keep.Copy = &rolelease.StoredCopy{StreamID: original.StreamID, Sequence: original.Sequence, StoredAt: original.StoredAt}
	keep.AnsweredAt = recAt(time.Hour)
	w.p = keep
	w.b.Put(w.pKey, encodeSend(t, w.pKey, keep))

	x := importBase()
	x.State, x.Message, x.Caller, x.ReadUnknown, x.Source = rolelease.SendStored, "", nil, true, storedSend().Source
	target := w.group.Target
	x.Copy = &target
	x.Anchor = &rolelease.ImportAnchor{StreamID: original.StreamID, Sequence: original.Sequence, StoredAt: original.StoredAt, Fence: stagePlace}
	w.xValue = encodeSend(t, w.xKey, x)
	w.b.Put(w.xKey, w.xValue)

	lease := rolelease.Lease{Generation: 3, Role: recRole}
	if activating {
		lease.Activating = quiesced(recActivation, rolelease.MoverFirstUse, recAt(time.Minute), drainEvidence())
		putClosedHead(w.b, 3, recRole, recActivation)
	} else {
		active := vacantActive(3)
		active.PendingImport = &rolelease.ImportDescriptor{ActivationID: recActivation, Boundary: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}, LegacyBase: rolelease.LegacyBase{Revision: 812}, ScanID: recWakeID}
		active.Projects = map[string]rolelease.ProjectState{recProject: {
			Handled: 5, Floor: 4, StreamID: recOtherStream,
			Pending: &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{PublicationID: "pub-0", Digest: recDigest, IDHash: recDigest, Sequence: 4, Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnknown, Nonce: leaseNonce, EvidenceStreamID: recOtherStream}},
		}}
		lease.Active = active
	}
	w.lease, _ = lease.Key()
	w.leaseValue, _ = rolelease.EncodeLease(lease)
	w.b.Put(w.lease, w.leaseValue)
	return w
}

func (w *retirementWorld) request(t testing.TB) rolelease.RetirementRequest {
	t.Helper()
	entry, _ := w.b.Peek(w.pKey)
	record, err := rolelease.DecodeAdmissionRecord(w.pKey, entry.Value)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := rolelease.ReadRoleRecord(context.Background(), w.b, 3, recRole)
	if err != nil {
		t.Fatal(err)
	}
	return rolelease.RetirementRequest{Key: w.pKey, Record: record, Revision: entry.Revision, Lease: lease, Group: w.group, Target: w.group.Target, ActivationID: recActivation, Reads: w.reads(t)}
}

func keptCopy(target rolelease.StoredCopy) rolelease.MailboxCopy {
	return rolelease.MailboxCopy{
		StreamID: target.StreamID, Sequence: target.Sequence, StoredAt: target.StoredAt,
		Headers: native.Headers{{Name: native.HeaderMailboxStreamID, Value: target.StreamID}},
	}
}

func (w *retirementWorld) reads(t testing.TB) rolelease.ImportStageRead {
	t.Helper()
	read := stageReads(t, w.b, keptCopy(w.group.Target))
	read.Fence = stageFence(recActivation)
	return read
}

func (w *retirementWorld) retire(t testing.TB, decide retireDecide, r rolelease.RetirementRequest) error {
	batch, err := decide(w.b, r)
	if err != nil || batch == nil {
		return err
	}
	_, err = w.b.Apply(context.Background(), *batch)
	return err
}

func (w *retirementWorld) targetUnchanged() error {
	if entry, _ := w.b.Peek(w.xKey); string(entry.Value) != string(w.xValue) {
		return fmt.Errorf("the retirement changed canonical X: %s", entry.Value)
	}
	if entry, _ := w.b.Peek(w.lease); string(entry.Value) != string(w.leaseValue) {
		return fmt.Errorf("the retirement changed the lease's position, floor, receipt state or pending notice: %s", entry.Value)
	}
	return nil
}

func TestLegacyRetirementPreservesTerminalAnswerAndUnreadTarget(t *testing.T) {
	real := retireDecide(func(_ *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error) {
		return rolelease.DecideRetirement(r)
	})
	rows := []recRow[retireDecide]{
		{"retires-only-the-transport", func(decide retireDecide) error {
			w := newRetirementWorld(t, false)
			request := w.request(t)
			batch, err := decide(w.b, request)
			if err != nil {
				return err
			}
			if batch.Class != rolelease.Settling || !slices.Equal(batch.Kinds, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}) {
				return fmt.Errorf("the retirement describes itself as %s %v", batch.Class, batch.Kinds)
			}
			if _, err := w.b.Apply(context.Background(), *batch); err != nil {
				return err
			}
			entry, _ := w.b.Peek(w.pKey)
			got, err := rolelease.DecodeAdmissionRecord(w.pKey, entry.Value)
			if err != nil {
				return err
			}
			if got.Send.Retired == nil || *got.Send.Retired != w.group.Target {
				return fmt.Errorf("P records retirement to %+v, want X %+v", got.Send.Retired, w.group.Target)
			}
			want := w.p
			want.Retired = got.Send.Retired
			if !reflect.DeepEqual(*got.Send, want) {
				return fmt.Errorf("the retirement changed more of P than its transport: %+v", got.Send)
			}
			if got.Send.State != rolelease.SendStored || got.Send.Answer != nil {
				return fmt.Errorf("P's retry no longer answers stored: %s %+v", got.Send.State, got.Send.Answer)
			}
			return w.targetUnchanged()
		}},
		{"same-target-is-idempotent", func(decide retireDecide) error {
			w := newRetirementWorld(t, false)
			if err := w.retire(t, decide, w.request(t)); err != nil {
				return err
			}
			sequence := w.b.LastSequence()
			if err := w.retire(t, decide, w.request(t)); err != nil || w.b.LastSequence() != sequence {
				return fmt.Errorf("a second retirement to the same X answers %v and writes %d versions", err, w.b.LastSequence()-sequence)
			}
			return w.targetUnchanged()
		}},
		{"a-gone-target-needs-its-own-end", func(decide retireDecide) error {
			for name, c := range map[string]struct {
				change func(x *rolelease.SendRecord)
				want   error
			}{
				"undecided": {func(*rolelease.SendRecord) {}, rolelease.ErrCopyUnverified},
				"handled":   {func(x *rolelease.SendRecord) { x.State = rolelease.SendSettled }, nil},
				"expired": {func(x *rolelease.SendRecord) {
					x.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
				}, nil},
			} {
				w := newRetirementWorld(t, false)
				x, err := rolelease.DecodeAdmissionRecord(w.xKey, w.xValue)
				if err != nil {
					return err
				}
				c.change(x.Send)
				w.b.Put(w.xKey, encodeSend(t, w.xKey, *x.Send))
				request := w.request(t)
				request.Reads.Copies = nil
				if err := w.retire(t, decide, request); !errors.Is(err, c.want) {
					return fmt.Errorf("%s: the retirement over a gone target answers %v, want %v", name, err, c.want)
				}
			}
			return nil
		}},
		{"wrong-revision-or-target", func(decide retireDecide) error {
			w := newRetirementWorld(t, false)
			stale := w.request(t)
			entry, _ := w.b.Peek(w.pKey)
			w.b.Put(w.pKey, entry.Value)
			if err := w.retire(t, decide, stale); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("a retirement at a stale revision answers %v", err)
			}
			other := w.request(t)
			other.Target.Sequence++
			if err := w.retire(t, decide, other); !errors.Is(err, rolelease.ErrWrongTarget) {
				return fmt.Errorf("a retirement to another target answers %v", err)
			}
			foreign := w.request(t)
			foreign.Group.Occurrences = foreign.Group.Occurrences[1:]
			if err := w.retire(t, decide, foreign); !errors.Is(err, rolelease.ErrWrongTarget) {
				return fmt.Errorf("a retirement of a copy that the group does not hold answers %v", err)
			}
			if err := w.retire(t, decide, w.request(t)); err != nil {
				return err
			}
			moved := w.request(t)
			moved.Group.Target.Sequence, moved.Target.Sequence = 8, 8
			if err := w.retire(t, decide, moved); !errors.Is(err, rolelease.ErrWrongTarget) {
				return fmt.Errorf("a retirement of retired P to another X answers %v", err)
			}
			for name, change := range map[string]func(*rolelease.RetirementRequest){
				"control": func(r *rolelease.RetirementRequest) {
					control := controlRecord(rolelease.ControlDone)
					r.Record = rolelease.AdmissionRecord{Control: &control}
				},
				"canonical": func(r *rolelease.RetirementRequest) {
					send := storedSend()
					r.Record = rolelease.AdmissionRecord{Send: &send}
				},
				"open-action": func(r *rolelease.RetirementRequest) {
					send := legacyForward()
					r.Record = rolelease.AdmissionRecord{Send: &send}
				},
			} {
				r := w.request(t)
				change(&r)
				if err := w.retire(t, decide, r); !errors.Is(err, rolelease.ErrNotRetirable) {
					return fmt.Errorf("a retirement of a %s record answers %v, want ErrNotRetirable", name, err)
				}
			}
			before := newRetirementWorld(t, true)
			if err := before.retire(t, decide, before.request(t)); !errors.Is(err, rolelease.ErrNotCommitted) {
				return fmt.Errorf("a retirement before the commit answers %v, want ErrNotCommitted", err)
			}
			return w.targetUnchanged()
		}},
		{"single-notifier", func(decide retireDecide) error {
			ctx := context.Background()
			w := newS2World(s2Real())
			w.put(s2Lease(true))
			t0 := storedNow()
			u := unreadDecisions{decide: rolelease.DecideImport, record: rolelease.ImportDecision.ImportedRecord, retire: decide, expire: rolelease.DecideExpiry}
			x, err := u.importTarget(ctx, w, t0)
			if err != nil {
				return err
			}
			pKey := recKey(s3Gen, rolelease.SendRecord{Caller: &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}, PublicationID: "legacy-p"})
			keep := legacyForward()
			keep.PublicationID, keep.SenderKind, keep.Caller, keep.Notice = "legacy-p", rolelease.CallerDispatch, &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}, nil
			keep.Action = &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: importSubject, Envelope: admissionEnvelope, MessageID: importDedupe + ":" + importSubject, Mode: rolelease.ModeOrdinary}
			keep.State = rolelease.SendStored
			original := importEvidence(t0).Occurrences[0]
			keep.Copy = &rolelease.StoredCopy{StreamID: original.StreamID, Sequence: original.Sequence, StoredAt: original.StoredAt}
			w.leases.Put(pKey, encodeSend(t, pKey, keep))
			w.change(func(a *rolelease.Active) {
				a.PendingImport = &rolelease.ImportDescriptor{ActivationID: recActivation, Boundary: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}, LegacyBase: rolelease.LegacyBase{Revision: 812}, ScanID: recWakeID}
			})
			d, err := rolelease.DecideImport(s3Gen, importEvidence(t0), rolelease.StoredCopy{StreamID: s3MailboxStream, Sequence: x.seq, StoredAt: x.copy.StoredAt})
			if err != nil {
				return err
			}
			entry, _ := w.leases.Peek(pKey)
			lease, err := w.read().Record()
			if err != nil {
				return err
			}
			read := stageReads(t, w.leases, x.copy)
			read.Fence = stageFence(recActivation)
			retired, err := decide(w.leases, rolelease.RetirementRequest{Key: pKey, Record: rolelease.AdmissionRecord{Send: &keep}, Revision: entry.Revision, Lease: lease, Group: d.Group, Target: d.Group.Target, ActivationID: recActivation, Reads: read})
			if err != nil || retired == nil {
				return fmt.Errorf("retiring P to unread X answers %v, %v", retired, err)
			}
			if err := w.apply(ctx, retired); err != nil {
				return err
			}
			w.change(func(a *rolelease.Active) { a.PendingImport = nil })
			afterP, _, err := w.record(pKey)
			if err != nil {
				return err
			}
			synctest.Sleep(rolelease.ExpiryWindow)
			if _, err := w.expire(ctx, recProject); err != nil {
				return err
			}
			if afterP.Retired == nil {
				_, _ = w.notes.Publish(ctx, rolelease.Publish{Subject: s2NoticeTopic, MsgID: "role-expired:" + x.pub + ":retired-source", Body: []byte(`{"event_id":"retired"}`)})
			}
			return s2Expect(w.noticeCount(x.pub) == 1, "at X's deadline the fake recorded %d notices for %s, want one canonical notice and none from retired P", w.noticeCount(x.pub), x.pub)
		}},
	}
	faults := []recFault[retireDecide]{
		{"settle-x-from-retirement", "retires-only-the-transport", settlesTarget},
		{"retire-the-last-copy", "a-gone-target-needs-its-own-end", func(_ *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error) {
			r.Reads.Copies = append(r.Reads.Copies, keptCopy(r.Target))
			return rolelease.DecideRetirement(r)
		}},
		{"let-retired-source-notify-too", "single-notifier", func(_ *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error) {
			batch, err := rolelease.DecideRetirement(r)
			if batch == nil {
				return batch, err
			}
			record, err := rolelease.DecodeAdmissionRecord(r.Key, batch.Ops[0].Value)
			if err != nil {
				return nil, err
			}
			record.Send.Retired = nil
			batch.Ops[0].Value, err = rolelease.EncodeAdmissionRecord(r.Key, record)
			return batch, err
		}},
	}
	recRunRows(t, real, rows, faults)
}

type unreadDecisions struct {
	decide importDecide
	record func(d rolelease.ImportDecision, base rolelease.SendRecord) (rolelease.SendRecord, error)
	retire retireDecide
	expire func(read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error)
}

func (u unreadDecisions) world() *s2World {
	w := newS2World(s2Real().with(func(s *s2Impl) {
		s.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			return u.expire(read, c, record, scan, now)
		}
	}))
	w.put(s2Lease(true))
	return w
}

func (u unreadDecisions) importTarget(ctx context.Context, w *s2World, t0 time.Time) (s2Msg, error) {
	base := importBase()
	plan := rolelease.PlannedImport{
		Candidate: rolelease.ImportCandidate{Evidence: importEvidence(t0), SenderKey: base.PublicationID, Send: base}, PublicationID: base.PublicationID,
		ActivationID: recActivation, Fence: stagePlace, Predecessor: w.lastOn(ctx, w.mailbox, s2Subject(base.Project)),
	}
	copied, err := plan.Copy(s3MailboxStream)
	if err != nil {
		return s2Msg{}, err
	}
	published, err := w.mailbox.Publish(ctx, copied)
	if err != nil {
		return s2Msg{}, err
	}
	stored, err := w.mailbox.Get(ctx, published.Sequence)
	if err != nil {
		return s2Msg{}, err
	}
	base.OriginSubject = importSubject
	verify := base
	verify.Anchor = &rolelease.ImportAnchor{}
	target, err := rolelease.VerifyRoleCopy(verify, published, stored)
	if err != nil {
		return s2Msg{}, err
	}
	d, err := u.decide(s3Gen, importEvidence(t0), target)
	if err != nil {
		return s2Msg{}, err
	}
	key := rolelease.AdmissionKey(s3Gen, rolelease.ImportedKeyHash(base.PublicationID))
	lease, err := w.read().Record()
	if err != nil {
		return s2Msg{}, err
	}
	listing, err := w.leases.List(ctx)
	if err != nil {
		return s2Msg{}, err
	}
	mailbox := rolelease.StreamPosition{StreamID: stored.StreamID, Sequence: stored.Sequence}
	batch, err := d.Batch(rolelease.ImportBatchInput{Lease: lease, ActivationID: recActivation, Key: key, Record: base, Reads: rolelease.ImportStageRead{Read: true, Listing: listing, Mailbox: mailbox, Copies: []rolelease.MailboxCopy{stored}}})
	if err != nil {
		return s2Msg{}, err
	}
	if err := w.apply(ctx, &batch); err != nil {
		return s2Msg{}, err
	}
	w.change(func(a *rolelease.Active) {
		a.PendingImport = &rolelease.ImportDescriptor{ActivationID: recActivation, Boundary: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}, LegacyBase: rolelease.LegacyBase{Revision: 812}, ScanID: recWakeID}
	})
	for {
		lease, err = w.read().Record()
		if err != nil {
			return s2Msg{}, err
		}
		listing, err = w.leases.List(ctx)
		if err != nil {
			return s2Msg{}, err
		}
		completion, err := rolelease.DecideImportCompletion(lease, recActivation, rolelease.ImportStageRead{Read: true, Listing: listing, Mailbox: mailbox, Copies: []rolelease.MailboxCopy{stored}, Fence: stageFence(recActivation)}, time.Now())
		if err != nil {
			return s2Msg{}, err
		}
		if completion.Done {
			break
		}
		if completion.Write == nil {
			return s2Msg{}, fmt.Errorf("import completion requires an unexpected retirement")
		}
		if err := w.apply(ctx, completion.Write); err != nil {
			return s2Msg{}, err
		}
	}
	w.byPub[base.PublicationID] = key
	return s2Msg{key: key, pub: base.PublicationID, project: base.Project, seq: target.Sequence, copy: stored}, nil
}

func unreadNotice(what string, d rolelease.ExpiryDecision, err error, reason rolelease.NoticeReason) error {
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", what, err)
	case d.Notice == nil:
		return fmt.Errorf("%s decides %q with no notice", what, d.Outcome)
	case d.Notice.ReadState != rolelease.ReadUnknown || d.Notice.Reason != reason:
		return fmt.Errorf("%s freezes read state %q with reason %q, want read state %q kept apart from the reason %q", what, d.Notice.ReadState, d.Notice.Reason, rolelease.ReadUnknown, reason)
	}
	return nil
}

func TestReadUnknownStartsUnreadAndPreservesIdentity(t *testing.T) {
	real := unreadDecisions{
		decide: rolelease.DecideImport,
		record: rolelease.ImportDecision.ImportedRecord,
		retire: func(_ *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error) {
			return rolelease.DecideRetirement(r)
		},
		expire: rolelease.DecideExpiry,
	}
	markedRead := real
	markedRead.record = func(d rolelease.ImportDecision, base rolelease.SendRecord) (rolelease.SendRecord, error) {
		r, err := d.ImportedRecord(base)
		r.ReadUnknown = false
		return r, err
	}
	settled := real
	settled.retire = settlesTarget
	dropped := real
	dropped.expire = func(read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
		d, err := rolelease.DecideExpiry(read, c, record, scan, now)
		if err != nil || d.Notice == nil {
			return d, err
		}
		notice := *d.Notice
		notice.ReadState = rolelease.ReadUnread
		d.Notice = &notice
		d.Write, err = rcRewriteLease(d.Write, func(l *rolelease.Lease) {
			state := l.Active.Projects[recProject]
			if state.Pending != nil && state.Pending.Notice != nil {
				state.Pending = &rolelease.PendingSlot{Notice: &notice}
				l.Active.Projects[recProject] = state
			}
		})
		return d, err
	}

	rows := []recRow[unreadDecisions]{
		{"imported-target-starts-unread", func(u unreadDecisions) error {
			t0 := storedNow()
			d, err := u.decide(3, importEvidence(t0), importTarget(t0))
			if err != nil {
				return err
			}
			d.Anchor.Fence = stagePlace
			x, err := u.record(d, importBase())
			if err != nil {
				return err
			}
			key := importKey(3)
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &x})
			if err != nil {
				return err
			}
			stored, err := rolelease.DecodeAdmissionRecord(key, value)
			if err != nil {
				return err
			}
			got := stored.Send
			if !got.ReadUnknown || got.State != rolelease.SendStored || got.Caller != nil || got.Anchor == nil || *got.Anchor != d.Anchor || *got.Copy != importTarget(t0) {
				return fmt.Errorf("the imported target is stored as %+v; want stored at its target, anchored, with no caller and read_state unknown", got)
			}
			w := newActWorld(t, nil, recRole)
			if err := w.move(realActivation, recActivation, rolelease.MoverFirstUse, drainEvidence()); err != nil {
				return err
			}
			if err := w.commit(realActivation, recActivation, rolelease.MoverFirstUse); err != nil {
				return err
			}
			active, _ := w.active()
			if handled := active.Projects[recProject].Handled; handled >= got.Copy.Sequence {
				return fmt.Errorf("the first lease's handled position %d passes the imported target at %d", handled, got.Copy.Sequence)
			}
			return nil
		}},
		{"retirement-keeps-target-unread", func(u unreadDecisions) error {
			w := newRetirementWorld(t, false)
			if err := w.retire(t, u.retire, w.request(t)); err != nil {
				return err
			}
			entry, _ := w.b.Peek(w.xKey)
			x, err := rolelease.DecodeAdmissionRecord(w.xKey, entry.Value)
			if err != nil || !x.Send.ReadUnknown || x.Send.State != rolelease.SendStored {
				return fmt.Errorf("after P's retirement X reads %+v, %v; want stored with read_state unknown", x.Send, err)
			}
			return w.targetUnchanged()
		}},
		{"preserves-identity", func(u unreadDecisions) error {
			t0 := storedNow()
			evidence := importEvidence(t0)
			d, err := u.decide(3, evidence, importTarget(t0))
			if err != nil {
				return err
			}
			for i, o := range d.Group.Occurrences {
				if !slices.Equal(o.Identities, evidence.Occurrences[i].Identities) {
					return fmt.Errorf("occurrence %d keeps identities %v, want the origin ids %v", i, o.Identities, evidence.Occurrences[i].Identities)
				}
			}
			base := importBase()
			base.OriginSubject = recDirectOrigin
			x, err := u.record(d, base)
			if err != nil {
				return err
			}
			if x.PublicationID != base.PublicationID || x.Role != base.Role || x.Project != base.Project || d.Group.EventID != evidence.EventID || d.Group.SourceEventID != "42" {
				return fmt.Errorf("the imported target keeps publication id %q and event %q/%q; want the origin's", x.PublicationID, d.Group.EventID, d.Group.SourceEventID)
			}
			if x.OriginSubject != importSubject {
				return fmt.Errorf("the imported target of an original that carries no origin subject keeps %q, want the subject %q on which the original was published", x.OriginSubject, importSubject)
			}
			evidence.OriginSubject = "envoy.roles.v1.send.dispatch.dispatch"
			carried, err := u.decide(3, evidence, importTarget(t0))
			if err != nil {
				return err
			}
			if x, err := u.record(carried, base); err != nil || x.OriginSubject != evidence.OriginSubject {
				return fmt.Errorf("the imported target keeps origin %q, want the original's origin subject %q", x.OriginSubject, evidence.OriginSubject)
			}
			return nil
		}},
		{"receipt-at-hour-71", func(u unreadDecisions) error {
			ctx := context.Background()
			w := u.world()
			m, err := u.importTarget(ctx, w, storedNow())
			if err != nil {
				return err
			}
			synctest.Sleep(71 * time.Hour)
			d, err := w.receipt(ctx, w.req(m), true)
			if err != nil || d.Outcome != rolelease.ReceiptCommitted {
				return fmt.Errorf("the receipt of the imported target at hour 71 answers %q, %v", d.Outcome, err)
			}
			synctest.Sleep(2 * time.Hour)
			if _, err := w.expire(ctx, recProject); err != nil {
				return err
			}
			return s2Expect(w.state(recProject).Pending == nil && w.noticeCount(m.pub) == 0, "after a receipt at hour 71 the target holds pending %+v and %d notices", w.state(recProject).Pending, w.noticeCount(m.pub))
		}},
		{"expired-and-lost-keep-unknown-read-state", func(u unreadDecisions) error {
			ctx := context.Background()
			w := u.world()
			m, err := u.importTarget(ctx, w, storedNow())
			if err != nil {
				return err
			}
			synctest.Sleep(72 * time.Hour)
			expired, err := w.expire(ctx, recProject)
			lost := rcRun(rcReal(), s2Lease(true), func(ctx context.Context, rw *rcWorld) error {
				cut := rw.mailbox.Cut()
				target, err := u.importTarget(ctx, rw.s2World, storedNow())
				if err != nil {
					return err
				}
				rw.ids[target.pub] = rolelease.ImportedKeyHash(target.pub)
				rw.mailbox.Restore(cut, rcNewStream)
				if err := rw.recover(ctx, true); err != nil {
					return err
				}
				slot := rw.state(recProject).Pending
				if slot == nil || slot.Notice == nil {
					return fmt.Errorf("the recovery of the imported target %s installs %+v, want its lost notice", target.pub, slot)
				}
				return unreadNotice("the loss of the imported target "+target.pub, rolelease.ExpiryDecision{Notice: slot.Notice}, nil, rolelease.NoticeLost)
			})
			return errors.Join(unreadNotice("the expiry of the imported target "+m.pub, expired, err, rolelease.NoticeExpired), lost)
		}},
		{"read-state-values", func(u unreadDecisions) error {
			t0 := storedNow()
			d, err := u.decide(3, importEvidence(t0), importTarget(t0))
			if err != nil {
				return err
			}
			x, err := u.record(d, importBase())
			if err != nil {
				return err
			}
			key := importKey(3)
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &x})
			if err != nil {
				return err
			}
			var errs []error
			for _, c := range []struct {
				name    string
				value   []byte
				unknown bool
				refused bool
			}{
				{"present unknown", value, true, false},
				{"absent", recSet(t, value, "send.read_state", recDelete), false, false},
				{"present empty", recSet(t, value, "send.read_state", ""), false, true},
				{"a future value", recSet(t, value, "send.read_state", "unread"), false, true},
			} {
				got, err := rolelease.DecodeAdmissionRecord(key, c.value)
				switch {
				case c.refused:
					errs = append(errs, s2Expect(recDecodeError(err, rolelease.KindAdmission) == nil, "a %s read_state decodes as %+v, %v; want a refusal", c.name, got.Send, err))
				case err != nil:
					errs = append(errs, fmt.Errorf("a %s read_state: %w", c.name, err))
				default:
					errs = append(errs, s2Expect(got.Send.ReadUnknown == c.unknown, "a %s read_state decodes with unknown %t, want %t", c.name, got.Send.ReadUnknown, c.unknown))
				}
			}
			return errors.Join(errs...)
		}},
	}
	faults := []recFault[unreadDecisions]{
		{"mark-imported-uncertainty-read", "imported-target-starts-unread", markedRead},
		{"settle-from-retirement", "retirement-keeps-target-unread", settled},
		{"drop-present-uncertainty-or-fold-it-into-the-reason", "expired-and-lost-keep-unknown-read-state", dropped},
	}
	recRunRows(t, real, rows, faults)
}

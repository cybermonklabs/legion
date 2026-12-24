package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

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
		{ImportOccurrence: rolelease.ImportOccurrence{Kind: rolelease.OccurrenceOriginal, Subject: importSubject, StreamID: recStream, Sequence: 10, StoredAt: t0, Identities: []string{importDedupe}}, Fields: fields},
		{ImportOccurrence: rolelease.ImportOccurrence{Kind: rolelease.OccurrenceForward, Subject: "notifications.session.ses_01holder", StreamID: recStream, Sequence: 11, StoredAt: t0.Add(time.Hour), Identities: []string{importMention, "role-forward-ses_01holder"}}, Fields: fields},
	}}
}

func importTarget(t0 time.Time) rolelease.StoredCopy {
	return rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 7, StoredAt: t0.Add(2 * time.Hour)}
}

func importBase() rolelease.SendRecord {
	r := canonicalSend()
	r.PublicationID, r.StatedSender, r.SenderKind, r.Route = "dk-42", "", rolelease.CallerDispatch, rolelease.RouteDirect
	r.Caller = &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}
	return r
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
			time.Sleep(2 * time.Hour)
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
			time.Sleep(2 * time.Hour)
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
			} {
				evidence := importEvidence(time.Now())
				c.change(&evidence)
				if d, err := decide(3, evidence, importTarget(time.Now())); !errors.Is(err, c.want) {
					return fmt.Errorf("%s: the import answers %+v, %v; want %v", c.name, d.Group, err, c.want)
				}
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
	w.pKey, w.xKey = rolelease.AdmissionKey(3, recIDHash), rolelease.AdmissionKey(3, keyHash64)
	keep := legacyForward()
	keep.SenderKind, keep.Caller, keep.Notice = rolelease.CallerDispatch, &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}, nil
	keep.Action = &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: importSubject, Envelope: admissionEnvelope, MessageID: importDedupe + ":" + importSubject, Mode: rolelease.ModeOrdinary}
	keep.State = rolelease.SendStored
	original := w.group.Occurrences[0]
	keep.Copy = &rolelease.StoredCopy{StreamID: original.StreamID, Sequence: original.Sequence, StoredAt: original.StoredAt}
	w.p = keep
	w.b.Put(w.pKey, encodeSend(t, w.pKey, keep))

	x := importBase()
	x.State, x.Message, x.Caller, x.ReadUnknown = rolelease.SendStored, "", nil, true
	target := w.group.Target
	x.Copy = &target
	x.Anchor = &rolelease.ImportAnchor{StreamID: original.StreamID, Sequence: original.Sequence, StoredAt: original.StoredAt}
	w.xValue = encodeSend(t, w.xKey, x)
	w.b.Put(w.xKey, w.xValue)

	lease := rolelease.Lease{Generation: 3, Role: recRole}
	if activating {
		lease.Activating = quiesced(recActivation, rolelease.MoverFirstUse, recAt(time.Minute), drainEvidence())
	} else {
		active := vacantActive(3)
		active.PendingImport = &rolelease.ImportDescriptor{ActivationID: recActivation, Boundary: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}, LegacyBase: rolelease.LegacyBase{Revision: 812}, ScanID: recWakeID}
		active.Projects = map[string]rolelease.ProjectState{recProject: {
			Handled: 5, Floor: 4, StreamID: recOtherStream,
			Pending: &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{PublicationID: "pub-0", Sequence: 4, Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnknown, Nonce: leaseNonce, EvidenceStreamID: recOtherStream}},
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
	return rolelease.RetirementRequest{Key: w.pKey, Record: record, Revision: entry.Revision, Lease: lease, Group: w.group, Target: w.group.Target}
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
	}
	faults := []recFault[retireDecide]{
		{"settle-x-from-retirement", "retires-only-the-transport", settlesTarget},
	}
	recRunRows(t, real, rows, faults)
}

type unreadDecisions struct {
	decide importDecide
	record func(d rolelease.ImportDecision, base rolelease.SendRecord) rolelease.SendRecord
	retire retireDecide
}

func TestReadUnknownStartsUnreadAndPreservesIdentity(t *testing.T) {
	real := unreadDecisions{
		decide: rolelease.DecideImport,
		record: rolelease.ImportDecision.ImportedRecord,
		retire: func(_ *leasetest.Bucket, r rolelease.RetirementRequest) (*rolelease.Batch, error) {
			return rolelease.DecideRetirement(r)
		},
	}
	markedRead := real
	markedRead.record = func(d rolelease.ImportDecision, base rolelease.SendRecord) rolelease.SendRecord {
		r := d.ImportedRecord(base)
		r.ReadUnknown = false
		return r
	}
	settled := real
	settled.retire = settlesTarget

	rows := []recRow[unreadDecisions]{
		{"imported-target-starts-unread", func(u unreadDecisions) error {
			t0 := storedNow()
			d, err := u.decide(3, importEvidence(t0), importTarget(t0))
			if err != nil {
				return err
			}
			x := u.record(d, importBase())
			key := rolelease.AdmissionKey(3, keyHash64)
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
			x := u.record(d, base)
			if x.PublicationID != base.PublicationID || x.Role != base.Role || x.Project != base.Project || d.Group.EventID != evidence.EventID || d.Group.SourceEventID != "42" {
				return fmt.Errorf("the imported target keeps publication id %q and event %q/%q; want the origin's", x.PublicationID, d.Group.EventID, d.Group.SourceEventID)
			}
			return nil
		}},
	}
	faults := []recFault[unreadDecisions]{
		{"mark-imported-uncertainty-read", "imported-target-starts-unread", markedRead},
		{"settle-from-retirement", "retirement-keeps-target-unread", settled},
	}
	recRunRows(t, real, rows, faults)
}

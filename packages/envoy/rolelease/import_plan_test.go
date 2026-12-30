package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type importPlan func(rolelease.ImportPlanInput) ([]rolelease.PlannedImport, error)

func groupCandidate(group rolelease.ImportGroup) rolelease.ImportCandidate {
	fields := rolelease.ImportFields{Source: group.Source, SourceEventID: group.SourceEventID, IssuedAt: group.IssuedAt, Payload: group.Payload, Summary: group.Summary}
	c := rolelease.ImportCandidate{Evidence: rolelease.ImportEvidence{Role: group.Role, EventID: group.EventID}, SenderKey: importBase().PublicationID, Send: importBase()}
	for _, o := range group.Occurrences {
		c.Evidence.Occurrences = append(c.Evidence.Occurrences, rolelease.ImportedOccurrence{ImportOccurrence: o, Fields: fields, EndRead: true})
	}
	return c
}

func otherCandidate(at time.Time) rolelease.ImportCandidate {
	c := stageCandidate(at)
	c.Evidence.EventID = "dispatch-43"
	for i := range c.Evidence.Occurrences {
		c.Evidence.Occurrences[i].Fields.SourceEventID = "43"
		c.Evidence.Occurrences[i].Sequence += 20
	}
	return c
}

func TestImportPlanKeepsIdentityAcrossCollisionsAndLeftovers(t *testing.T) {
	real := importPlan(rolelease.PlanImports)
	scanOrder := importPlan(func(in rolelease.ImportPlanInput) ([]rolelease.PlannedImport, error) {
		var plans []rolelease.PlannedImport
		for i, c := range in.Candidates {
			one := in
			one.Candidates = []rolelease.ImportCandidate{c}
			got, err := rolelease.PlanImports(one)
			if err != nil {
				return nil, err
			}
			if i > 0 {
				got[0].PublicationID = "role-import:later-in-the-scan"
			}
			plans = append(plans, got...)
		}
		return plans, nil
	})
	currentOnly := importPlan(func(in rolelease.ImportPlanInput) ([]rolelease.PlannedImport, error) {
		in.Records.Entries = slices.DeleteFunc(slices.Clone(in.Records.Entries), func(e rolelease.Entry) bool {
			info, err := rolelease.ParseKey(e.Key)
			return err == nil && info.Generation < in.Generation
		})
		return rolelease.PlanImports(in)
	})
	keepsLeftover := importPlan(func(in rolelease.ImportPlanInput) ([]rolelease.PlannedImport, error) {
		plans, err := rolelease.PlanImports(in)
		leftover := importGroup()
		for i := range plans {
			plans[i].Group = &leftover
		}
		return plans, err
	})
	rows := []recRow[importPlan]{
		{"earliest-keeps-the-sender-key", func(plan importPlan) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			lease := stageLease(t, b, false)
			later, earlier := otherCandidate(recAt(time.Hour)), stageCandidate(recAt(0))
			plans, err := plan(rolelease.ImportPlanInput{Generation: 3, ActivationID: recActivation, Lease: lease, Candidates: []rolelease.ImportCandidate{later, earlier}, Records: stageReads(t, b).Listing})
			if err != nil {
				return err
			}
			ids := map[string]string{}
			for _, p := range plans {
				ids[p.Candidate.Evidence.EventID] = p.PublicationID
			}
			return s2Expect(ids["dispatch-42"] == "dk-42" && strings.HasSuffix(ids["dispatch-43"], ":30"), "two messages of one sender key take the ids %v", ids)
		}},
		{"a-settled-record-of-an-older-generation-joins", func(plan importPlan) error {
			ctx := context.Background()
			w := newRetirementWorld(t, true)
			candidate := groupCandidate(w.group)
			old := stageRecord(t, w.b, w.xKey)
			old.State = rolelease.SendSettled
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			b.Put(importKey(2), encodeSend(t, importKey(2), old))
			putComplete(t, b, 2, 0)
			b.Put(w.pKey, encodeSend(t, w.pKey, w.p))
			lease := stageLease(t, b, false)
			plans, err := plan(rolelease.ImportPlanInput{Generation: 3, ActivationID: recActivation, Lease: lease, Candidates: []rolelease.ImportCandidate{candidate}, Records: stageReads(t, b).Listing})
			if err != nil || len(plans) != 1 || !plans[0].Join || plans[0].Key != importKey(2) {
				return fmt.Errorf("a message handled before the recovery is planned as %+v, %v; want a join", plans, err)
			}
			p := plans[0]
			d, err := rolelease.DecideImport(3, candidate.Evidence, *p.Existing.Copy)
			if err != nil {
				return err
			}
			batch, err := d.Batch(rolelease.ImportBatchInput{Lease: lease, ActivationID: recActivation, Key: p.Key, Record: *p.Existing, Join: true, Reads: stageReads(t, b)})
			if err != nil {
				return err
			}
			if _, err := b.Apply(ctx, batch); err != nil {
				return err
			}
			lease = stageCommit(t, b, leasetest.NewMailbox("mailboxes", recOtherStream, nil))
			read := stageReads(t, b)
			read.Proved, read.Fence = true, stageFence(recActivation)
			read.Mailbox = rolelease.StreamPosition{StreamID: w.group.Target.StreamID, Sequence: w.group.Target.Sequence}
			next, err := rolelease.DecideImportCompletion(lease, recActivation, read, recAt(time.Hour))
			if err != nil || next.Retire == nil || next.Retire.Entry.Key != w.pKey {
				return fmt.Errorf("the completion of an older settled join decides %+v, %v; want the retirement of its original", next, err)
			}
			retired, err := rolelease.DecideRetirement(rolelease.RetirementRequest{Key: next.Retire.Entry.Key, Record: rolelease.AdmissionRecord{Send: &next.Retire.Record}, Revision: next.Retire.Entry.Revision, Lease: lease, Group: next.Retire.Group, Target: next.Retire.Group.Target, ActivationID: recActivation, Reads: read})
			return errors.Join(err, s2Expect(retired != nil, "the original of an older settled join is not retired"),
				s2Expect(next.Retire.Group.Outcome.Final == rolelease.ImportSettled, "the group joined a record that no later generation holds, and has the outcome %+v", next.Retire.Group.Outcome))
		}},
		{"a-join-replaces-another-moves-leftover-group", func(plan importPlan) error {
			ctx := context.Background()
			w := newRetirementWorld(t, true)
			leftover := w.group
			leftover.StagedBy, leftover.Target.Sequence = recOtherMove, 60
			key := importGroupKey(3, leftover)
			value, err := rolelease.EncodeImportGroup(key, leftover)
			if err != nil {
				return err
			}
			w.b.Put(key, value)
			candidate := groupCandidate(w.group)
			plans, err := plan(rolelease.ImportPlanInput{Generation: 3, ActivationID: recActivation, Lease: stageReadLease(t, w.b), Candidates: []rolelease.ImportCandidate{candidate}, Records: stageReads(t, w.b).Listing})
			if err != nil || len(plans) != 1 || !plans[0].Join {
				return fmt.Errorf("the canonical record is planned as %+v, %v; want a join", plans, err)
			}
			if p := plans[0]; p.Group == nil {
				d, err := rolelease.DecideImport(3, candidate.Evidence, *p.Existing.Copy)
				if err != nil {
					return err
				}
				batch, err := d.Batch(rolelease.ImportBatchInput{Lease: stageReadLease(t, w.b), ActivationID: recActivation, Key: p.Key, Record: *p.Existing, Join: true, Reads: stageReads(t, w.b)})
				if err != nil {
					return err
				}
				if _, err := w.b.Apply(ctx, batch); err != nil {
					return err
				}
			}
			committed, err := rolelease.DecideCommit(rolelease.CommitRequest{Lease: stageReadLease(t, w.b), ActivationID: recActivation, Mover: rolelease.MoverFirstUse, At: recAt(0), ScanID: recWakeID, Scan: scanOver(drainEvidence()), Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase}, Stages: stageReads(t, w.b), Drain: drainRead(w.b, s3Gen, recRole, recActivation, nil)})
			if err != nil {
				return fmt.Errorf("the joining move does not commit: %w", err)
			}
			if _, err := w.b.Apply(ctx, committed.Batch); err != nil {
				return err
			}
			read := stageReads(t, w.b, keptCopy(w.group.Target))
			read.Fence = stageFence(recActivation)
			lease := stageReadLease(t, w.b)
			next, err := rolelease.DecideImportCompletion(lease, recActivation, read, recAt(0))
			if err != nil || next.Retire == nil || next.Retire.Entry.Key != w.pKey {
				return fmt.Errorf("the completion decides %+v, %v; want the retirement of the joined original", next, err)
			}
			retired, err := rolelease.DecideRetirement(rolelease.RetirementRequest{Key: next.Retire.Entry.Key, Record: rolelease.AdmissionRecord{Send: &next.Retire.Record}, Revision: next.Retire.Entry.Revision, Lease: lease, Group: next.Retire.Group, Target: next.Retire.Group.Target, ActivationID: recActivation, Reads: read})
			return errors.Join(err, s2Expect(retired != nil, "the joined original is not retired"))
		}},
	}
	recRunRows(t, real, rows, []recFault[importPlan]{
		{"key-by-scan-order", "earliest-keeps-the-sender-key", scanOrder},
		{"read-this-generation-only", "a-settled-record-of-an-older-generation-joins", currentOnly},
		{"keep-the-leftover-group", "a-join-replaces-another-moves-leftover-group", keepsLeftover},
	})
}

type stageLoss func(rolelease.StageLossInput) (*rolelease.Batch, error)

func endedAt(place uint64, group rolelease.ImportGroup) []rolelease.ImportCandidate {
	c := groupCandidate(group)
	for n := range c.Evidence.Occurrences {
		c.Evidence.Occurrences[n].Left, c.Evidence.Occurrences[n].EndSequence = rolelease.ImportEnded, place
	}
	return []rolelease.ImportCandidate{c}
}

func TestStageLossIsOwedUnlessItsOwnOriginalEnded(t *testing.T) {
	history := rolelease.StreamHistory{StreamID: recStream}
	decide := func(loss stageLoss, shape string, place uint64, now time.Time) (*rolelease.SendRecord, error) {
		b, mailbox, d, entry, _ := stageWorld(t)
		send := stageRecord(t, b, entry.Key)
		send.StageDebt = true
		b.Put(entry.Key, encodeSend(t, entry.Key, send))
		entry, _ = b.Peek(entry.Key)
		gone := d.Group
		gone.Occurrences = gone.Occurrences[:1]
		switch shape {
		case "a later attempt that its group names":
			group, later := d.Group, d.Group.Occurrences[0]
			later.Sequence, later.StoredAt = 30, recAt(20*time.Hour)
			group.Occurrences = append(slices.Clone(group.Occurrences), later)
			value, err := rolelease.EncodeImportGroup(d.GroupKey, group)
			if err != nil {
				return nil, err
			}
			b.Put(d.GroupKey, value)
		case "a later attempt that nobody names":
			del := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteStageDisposal}, rolelease.DeleteOp(d.GroupKey, stageEntry(b, d.GroupKey).Revision))
			if _, err := b.Apply(context.Background(), del); err != nil {
				return nil, err
			}
		case "another message":
			gone.EventID, gone.SourceEventID = "dispatch-43", "43"
			gone.Occurrences = slices.Clone(gone.Occurrences)
			gone.Occurrences[0].Sequence = 40
		}
		info, err := mailbox.Info(context.Background())
		if err != nil {
			return nil, err
		}
		batch, err := loss(rolelease.StageLossInput{Key: entry.Key, Read: entry, CanonicalRead: true, Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, Copies: mailbox.Stored(), OldEndRead: true, Ended: endedAt(place, gone), History: history, Keys: stageReads(t, b).Listing, Now: now})
		if err != nil || batch == nil {
			return nil, err
		}
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, batch.Ops[0].Value)
		return record.Send, err
	}
	owes := func(loss stageLoss, shape string, place uint64, want bool) error {
		got, err := decide(loss, shape, place, recAt(72*time.Hour))
		if err != nil || got == nil || got.Decision == nil {
			return fmt.Errorf("%s, with an end at %d: the debt decides %+v, %v", shape, place, got, err)
		}
		return s2Expect(got.Decision.Owed == want && got.Decision.Origin == rolelease.LossRecovery && got.Original != nil && got.Source != nil,
			"%s, with an end at %d: the debt decides %+v and keeps %+v, want its notice owed %t and its genuine coordinates and notice inputs", shape, place, got.Decision, got, want)
	}
	rows := []recRow[stageLoss]{
		{"groups-older-than-the-record", func(loss stageLoss) error {
			b, mailbox, d, entry, _ := stageWorld(t)
			send := stageRecord(t, b, entry.Key)
			send.StageDebt = true
			before := stageReads(t, b).Listing
			b.Put(entry.Key, encodeSend(t, entry.Key, send))
			entry, _ = b.Peek(entry.Key)
			batch, err := loss(rolelease.StageLossInput{Key: entry.Key, Read: entry, CanonicalRead: true, Mailbox: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 1}, Copies: mailbox.Stored(), OldEndRead: true, Ended: endedAt(100, d.Group), History: history, Keys: before, Now: recAt(72 * time.Hour)})
			return s2Expect(batch == nil && errors.Is(err, rolelease.ErrIncompleteEvidence), "a loss on groups listed before the record answers %v and writes %v, want ErrIncompleteEvidence", err, batch)
		}},
		{"foreign-or-earlier-evidence-tells-nothing", func(loss stageLoss) error {
			for _, c := range []struct {
				name    string
				at      time.Duration
				project string
				history string
				reason  rolelease.NoticeReason
				owed    bool
			}{
				{"earlier", -time.Hour, recProject, recOtherStream, rolelease.NoticeLost, true},
				{"other-project", time.Hour, s2Bravo, recOtherStream, rolelease.NoticeLost, true},
				{"other-history", time.Hour, recProject, rcThirdStream, rolelease.NoticeLost, true},
				{"expired-notice", time.Hour, recProject, recOtherStream, rolelease.NoticeExpired, true},
				{"exact", time.Hour, recProject, recOtherStream, rolelease.NoticeLost, false},
			} {
				b, mailbox, _, entry, copy := stageWorld(t)
				send := stageRecord(t, b, entry.Key)
				send.StageDebt = true
				b.Put(entry.Key, encodeSend(t, entry.Key, send))
				entry, _ = b.Peek(entry.Key)
				digest, err := rolelease.RecordDigest(send)
				if err != nil {
					return err
				}
				template, err := rolelease.GapMarker(recRole, c.project, rolelease.PendingNotice{PublicationID: send.PublicationID, Digest: digest.String(), IDHash: recDigest, Reason: rolelease.NoticeLost, ReadState: rolelease.ReadUnknown, Nonce: leaseNonce, EvidenceStreamID: copy.StreamID})
				if err != nil {
					return err
				}
				predecessor := copy.Sequence
				if c.project != recProject {
					predecessor = 0
				}
				bound, err := rolelease.BindRoleGapPredecessor(template, predecessor)
				if err != nil {
					return err
				}
				mailbox.NextStoredAt(copy.StoredAt.Add(c.at))
				published, err := mailbox.Publish(context.Background(), bound)
				if err != nil {
					return err
				}
				marker, err := mailbox.Get(context.Background(), published.Sequence)
				if err != nil {
					return err
				}
				marker.StreamID = c.history
				notice := rolelease.SentNotice{Reason: c.reason, MailboxCopy: rolelease.MailboxCopy{
					StreamID: recStream, Sequence: 60, MsgID: rolelease.NoticeMsgID(send.PublicationID, leaseNonce), StoredAt: marker.StoredAt, Headers: native.Headers{{Name: native.HeaderPublicationDigest, Value: digest.String()}},
				}}
				batch, err := loss(rolelease.StageLossInput{Key: entry.Key, Read: entry, CanonicalRead: true, Mailbox: rolelease.StreamPosition{StreamID: copy.StreamID, Sequence: marker.Sequence}, Copies: []rolelease.MailboxCopy{copy, marker}, OldEndRead: true, Notices: []rolelease.SentNotice{notice}, History: history, Keys: stageReads(t, b).Listing, Now: recAt(72 * time.Hour)})
				if err != nil {
					return err
				}
				got, err := rolelease.DecodeAdmissionRecord(entry.Key, batch.Ops[0].Value)
				if err != nil || got.Send.Decision == nil || got.Send.Decision.Owed != c.owed {
					return fmt.Errorf("%s: the loss decides %+v, %v; want its notice owed: %t", c.name, got.Send.Decision, err, c.owed)
				}
			}
			return nil
		}},
		{"not-before-the-original-deadline", func(loss stageLoss) error {
			early, err := decide(loss, "its own attempt", 100, recAt(72*time.Hour-time.Millisecond))
			return errors.Join(err, s2Expect(early == nil, "a debt before its deadline decides %+v", early))
		}},
		{"an-end-after-the-fence-owes-no-second-notice", func(loss stageLoss) error {
			return errors.Join(
				owes(loss, "its own attempt", 100, false),
				owes(loss, "a later attempt that its group names", 100, false),
				owes(loss, "a later attempt that nobody names", 100, false))
		}},
		{"an-end-before-the-fence-keeps-the-notice-owed", func(loss stageLoss) error {
			return errors.Join(
				owes(loss, "its own attempt", 14, true),
				owes(loss, "a later attempt that its group names", 14, true),
				owes(loss, "a later attempt that nobody names", 14, true))
		}},
		{"another-messages-end-keeps-the-notice-owed", func(loss stageLoss) error { return owes(loss, "another message", 100, true) }},
	}
	placed := func(at uint64) stageLoss {
		return func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
			in.Ended = cloneLanes(in.Ended)
			eachOccurrence(in.Ended, func(o *rolelease.ImportedOccurrence) { o.EndSequence = at })
			return rolelease.DecideStageLoss(in)
		}
	}
	recRunRows(t, stageLoss(rolelease.DecideStageLoss), rows, []recFault[stageLoss]{
		{"count-an-earlier-attempts-notice", "an-end-before-the-fence-keeps-the-notice-owed", placed(1000)},
		{"ask-for-the-end-of-every-attempt", "an-end-after-the-fence-owes-no-second-notice", func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
			for _, e := range in.Keys.Entries {
				if g, err := rolelease.DecodeImportGroup(e.Key, e.Value); err == nil && len(g.Occurrences) > len(in.Ended[0].Evidence.Occurrences)+1 {
					in.Ended = nil
					break
				}
			}
			return rolelease.DecideStageLoss(in)
		}},
		{"take-any-end-notice-for-its-own", "another-messages-end-keeps-the-notice-owed", func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
			in.Ended = cloneLanes(in.Ended)
			in.Ended[0].Evidence.EventID = "dispatch-42"
			eachOccurrence(in.Ended, func(o *rolelease.ImportedOccurrence) { o.Fields.SourceEventID = "42" })
			return rolelease.DecideStageLoss(in)
		}},
		{"take-the-groups-of-an-older-listing", "groups-older-than-the-record", func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
			in.Keys.LastSequence = in.Read.Revision
			return rolelease.DecideStageLoss(in)
		}},
		{"take-an-earlier-sends-marker", "foreign-or-earlier-evidence-tells-nothing", func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
			for i, c := range in.Copies {
				in.Copies[i].StoredAt = maxTime(c.StoredAt, in.Copies[0].StoredAt)
			}
			return rolelease.DecideStageLoss(in)
		}},
	})
}

func stageEntry(b *leasetest.Bucket, key string) rolelease.Entry {
	entry, _ := b.Peek(key)
	return entry
}

func TestGenerationCopyCarriesDebtAndNoOtherAbortedStage(t *testing.T) {
	for _, debt := range []bool{false, true} {
		recBubble(t, fmt.Sprintf("debt-%t", debt), func(t *testing.T) {
			b, _, d, entry, _ := stageWorld(t)
			if debt {
				send := stageRecord(t, b, entry.Key)
				send.StageDebt = true
				b.Put(entry.Key, encodeSend(t, entry.Key, send))
			}
			from := uint64(3)
			copy := rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: 4, State: rolelease.GenerationMoving, From: &from}, Token: "7"}
			plan, err := rcMoveCopy(copy, 0, stageReads(t, b).Listing, recAt(0))
			if err != nil {
				t.Fatal(err)
			}
			var keys []string
			for _, batch := range plan.Batches {
				for _, op := range batch.Ops {
					keys = append(keys, op.Key)
					if op.Key != importKey(4) {
						continue
					}
					record, err := rolelease.DecodeAdmissionRecord(op.Key, op.Value)
					if err != nil || record.Send == nil || record.Send.StagedBy != "" || !record.Send.StageDebt {
						t.Fatalf("the carried debt is %+v, %v; want it owed and staged by no activation of this generation", record.Send, err)
					}
				}
			}
			slices.Sort(keys)
			var want []string
			if debt {
				want = []string{importKey(4), importGroupKey(4, d.Group)}
			}
			if !slices.Equal(keys, want) {
				t.Fatalf("the generation copy carries %v, want %v", keys, want)
			}
		})
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

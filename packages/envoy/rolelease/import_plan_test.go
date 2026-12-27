package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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
			plans, err := plan(rolelease.ImportPlanInput{Generation: 3, Lease: lease, Candidates: []rolelease.ImportCandidate{later, earlier}})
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
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			handled := storedSend()
			handled.State, handled.WakePending, handled.WakeID, handled.ReadUnknown = rolelease.SendSettled, false, "", true
			handled.PublicationID, handled.OriginSubject, handled.StatedSender, handled.SenderKind, handled.Caller = "dk-42", importSubject, "", rolelease.CallerDispatch, nil
			handled.Anchor = &rolelease.ImportAnchor{StreamID: recStream, Sequence: 10, StoredAt: recAt(0)}
			b.Put(importKey(2), encodeSend(t, importKey(2), handled))
			lease := stageLease(t, b, false)
			plans, err := plan(rolelease.ImportPlanInput{Generation: 3, Lease: lease, Candidates: []rolelease.ImportCandidate{stageCandidate(recAt(0))}, Records: stageReads(t, b).Listing})
			if err != nil {
				return err
			}
			return s2Expect(len(plans) == 1 && plans[0].Join && plans[0].Key == importKey(2), "a message handled before the recovery is planned as %+v, want a join", plans)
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
			plans, err := plan(rolelease.ImportPlanInput{Generation: 3, Lease: stageReadLease(t, w.b), Candidates: []rolelease.ImportCandidate{candidate}, Records: stageReads(t, w.b).Listing})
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
			committed, err := rolelease.DecideCommit(rolelease.CommitRequest{Lease: stageReadLease(t, w.b), ActivationID: recActivation, Mover: rolelease.MoverFirstUse, At: recAt(0), ScanID: recWakeID, Stages: stageReads(t, w.b)})
			if err != nil {
				return fmt.Errorf("the joining move does not commit: %w", err)
			}
			if _, err := w.b.Apply(ctx, committed.Batch); err != nil {
				return err
			}
			read := stageReads(t, w.b)
			read.Fence = stageFence(recActivation)
			lease := stageReadLease(t, w.b)
			next, err := rolelease.DecideImportCompletion(lease, recActivation, read, recAt(0))
			if err != nil || next.Retire == nil || next.Retire.Entry.Key != w.pKey {
				return fmt.Errorf("the completion decides %+v, %v; want the retirement of the joined original", next, err)
			}
			retired, err := rolelease.DecideRetirement(rolelease.RetirementRequest{Key: next.Retire.Entry.Key, Record: rolelease.AdmissionRecord{Send: &next.Retire.Record}, Revision: next.Retire.Entry.Revision, Lease: lease, Group: next.Retire.Group, Target: next.Retire.Group.Target, ActivationID: recActivation, Fence: read.Fence})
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

func TestStageLossIsOwedUnlessItsOwnOriginalEnded(t *testing.T) {
	anchorAlone := stageLoss(func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
		in.Groups = nil
		return rolelease.DecideStageLoss(in)
	})
	decide := func(loss stageLoss, live bool, now time.Time) (*rolelease.SendRecord, error) {
		b, mailbox, d, entry, _ := stageWorld(t)
		send := stageRecord(t, b, entry.Key)
		send.StageDebt = true
		b.Put(entry.Key, encodeSend(t, entry.Key, send))
		entry, _ = b.Peek(entry.Key)
		group := d.Group
		if live {
			later := group.Occurrences[0]
			later.Sequence, later.StoredAt = 30, recAt(20*time.Hour)
			group.Occurrences = append(slices.Clone(group.Occurrences), later)
		}
		batch, err := loss(rolelease.StageLossInput{Key: entry.Key, Read: entry, CanonicalRead: true, Copies: mailbox.Stored(), OldEndRead: true, Ended: d.Group.Occurrences[:1], Groups: []rolelease.ImportGroup{group}, Now: now})
		if err != nil || batch == nil {
			return nil, err
		}
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, batch.Ops[0].Value)
		return record.Send, err
	}
	rows := []recRow[stageLoss]{
		{"not-before-the-original-deadline", func(loss stageLoss) error {
			early, err := decide(loss, false, recAt(72*time.Hour-time.Millisecond))
			return errors.Join(err, s2Expect(early == nil, "a debt before its deadline decides %+v", early))
		}},
		{"its-exact-end-owes-no-second-notice", func(loss stageLoss) error {
			got, err := decide(loss, false, recAt(72*time.Hour))
			if err != nil || got == nil || got.Decision == nil {
				return fmt.Errorf("the ended debt decides %+v, %v", got, err)
			}
			return s2Expect(!got.Decision.Owed && got.Original != nil && got.Source != nil, "the ended debt keeps %+v, want nothing owed and its genuine coordinates and notice inputs", got)
		}},
		{"a-live-later-attempt-keeps-the-notice-owed", func(loss stageLoss) error {
			got, err := decide(loss, true, recAt(72*time.Hour))
			if err != nil || got == nil || got.Decision == nil {
				return fmt.Errorf("the debt decides %+v, %v", got, err)
			}
			return s2Expect(got.Decision.Owed && got.Decision.Origin == rolelease.LossRecovery, "the end of an earlier attempt discharges the later one: %+v", got.Decision)
		}},
	}
	recRunRows(t, stageLoss(rolelease.DecideStageLoss), rows, []recFault[stageLoss]{{"take-the-anchors-end-alone", "a-live-later-attempt-keeps-the-notice-owed", anchorAlone}})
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

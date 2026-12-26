package roleservice

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestRetryMarkerBindsFreshPredecessorAfterConflict(t *testing.T) {
	r := newPendingTestRig(t, false)
	conflicted := false
	var predecessors []uint64
	r.e.cfg.Mailbox = pendingTestMailbox{Mailbox: r.mail, before: func(p rolelease.Publish) error {
		if p.Kind != rolelease.WriteExpiryMarker { return nil }
		if p.ExpectLastSubjectSequence == nil { t.Fatal("negative control: marker has no store guard") }
		predecessors = append(predecessors, *p.ExpectLastSubjectSequence)
		if pendingHeader(p.Headers, native.HeaderRolePredecessor) != strconv.FormatUint(*p.ExpectLastSubjectSequence, 10) { t.Fatal("marker header and guard disagree") }
		if !conflicted {
			conflicted = true
			_, err := r.mail.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteRoleWake, p.Subject, "competing-tail", nil, []byte("other")))
			return err
		}
		return nil
	}}
	if err := pendingTestRun(t, r); err != nil { t.Fatal(err) }
	if !slices.Equal(predecessors, []uint64{1, 2}) { t.Fatalf("negative control: conflict retried stale predecessor: %v", predecessors) }
	if len(r.journal.Markers()) != 1 { t.Fatalf("markers=%v", r.journal.Markers()) }
}

func TestRetryMarkerRejectsWrongNonceCoverageAndBinding(t *testing.T) {
	for _, wrong := range []string{"nonce", "coverage", "predecessor", "ttl"} {
		t.Run(wrong, func(t *testing.T) {
			r := newPendingTestRig(t, false)
			_, record := r.record(t)
			slot := *pendingTestLease(t, r).Active.Projects["INFRA"].Pending
			digest, err := rolelease.RecordDigest(record)
			if err != nil { t.Fatal(err) }
			p, err := rolelease.GapMarker(record.Role, record.Project, *slot.Notice, digest)
			if err != nil { t.Fatal(err) }
			p, err = rolelease.BindRoleGapPredecessor(p, 1)
			if err != nil { t.Fatal(err) }
			if wrong == "nonce" { p.Body, _ = json.Marshal(map[string]string{"nonce": "not-a-128-bit-nonce"}) }
			for i := range p.Headers {
				if wrong == "coverage" && p.Headers[i].Name == native.HeaderGapSeq { p.Headers[i].Value = "999" }
				if wrong == "predecessor" && p.Headers[i].Name == native.HeaderRolePredecessor { p.Headers[i].Value = "999" }
				if wrong == "ttl" && p.Headers[i].Name == native.HeaderNatsTTL { p.Headers[i].Value = "1s" }
			}
			if _, err := r.mail.Publish(t.Context(), p); err != nil { t.Fatal(err) }
			if err := pendingTestRun(t, r); !errors.Is(err, rolelease.ErrCopyUnverified) { t.Fatalf("negative control: %s marker accepted: %v", wrong, err) }
			if len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil { t.Fatal("wrong marker cleared pending state") }
		})
	}
}

func TestRetryMarkerFindsStoredOriginalBeyondDuplicateWindow(t *testing.T) {
	r := newPendingTestRig(t, false)
	_, record := r.record(t)
	slot := *pendingTestLease(t, r).Active.Projects["INFRA"].Pending
	digest, err := rolelease.RecordDigest(record)
	if err != nil { t.Fatal(err) }
	p, err := rolelease.GapMarker(record.Role, record.Project, *slot.Notice, digest)
	if err != nil { t.Fatal(err) }
	p, err = rolelease.BindRoleGapPredecessor(p, 1)
	if err != nil { t.Fatal(err) }
	r.mail.NextStoredAt(r.clock.now.Add(-2*rolelease.ExpiryWindow))
	ack, err := r.mail.Publish(t.Context(), p)
	if err != nil { t.Fatal(err) }
	if _, err := r.mail.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteRoleWake, p.Subject, "newer-tail", nil, nil)); err != nil { t.Fatal(err) }
	if err := pendingTestRun(t, r); err != nil { t.Fatal(err) }
	stored, err := r.mail.Get(t.Context(), ack.Sequence)
	if err != nil { t.Fatal(err) }
	if len(r.journal.Markers()) != 1 || pendingHeader(stored.Headers, native.HeaderRolePredecessor) != "1" || !slices.Equal(stored.Body, p.Body) { t.Fatalf("negative control: original stored marker rebound/replaced: %+v", stored) }
}

func TestRetryMarkerPreservesOriginalNonceAfterRestart(t *testing.T) {
	r := newPendingTestRig(t, false)
	_, record := r.record(t)
	lease := pendingTestLease(t, r)
	slot := lease.Active.Projects["INFRA"].Pending
	digest, err := rolelease.RecordDigest(record)
	if err != nil { t.Fatal(err) }
	p, err := rolelease.GapMarker(record.Role, record.Project, *slot.Notice, digest)
	if err != nil { t.Fatal(err) }
	p, err = rolelease.BindRoleGapPredecessor(p, 1)
	if err != nil { t.Fatal(err) }
	ack, err := r.mail.Publish(t.Context(), p)
	if err != nil { t.Fatal(err) }
	slot.Notice.Nonce = "ffffffffffffffffffffffffffffffff"
	putEngineLease(t, r, lease)
	if err := pendingTestRun(t, r); err != nil { t.Fatal(err) }
	stored, err := r.mail.Get(t.Context(), ack.Sequence)
	if err != nil { t.Fatal(err) }
	if len(r.journal.Markers()) != 1 || !slices.Equal(stored.Body, p.Body) || pendingHeader(stored.Headers, native.HeaderRolePredecessor) != "1" {
		t.Fatalf("negative control: replacement slot nonce rewrote stored marker: %+v", stored)
	}
	pendingTestNotice(t, r)
}

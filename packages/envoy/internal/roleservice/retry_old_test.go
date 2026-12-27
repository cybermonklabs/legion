package roleservice

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestStoreRetryOldRecordWaitsThenEndsMarkerFirst(t *testing.T) {
	r, key, original, _ := pendingTestTrustedSend(t, rolelease.CallerSession, false)
	r.clock.now = original.CreatedAt.Add(rolelease.CopyWindow)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	entry, _ := r.store.Peek(key)
	record, err := admission(entry)
	if err != nil || record.State != rolelease.SendAccepting || len(r.journal.Markers()) != 0 || len(r.journal.DataStores()) != 0 {
		t.Fatalf("negative control: 72-to-73h wait changed record=%+v err=%v", record, err)
	}
	r.clock.now = original.CreatedAt.Add(rolelease.OldRecordAge)
	r.e.cfg.Mailbox = pendingTestMailbox{Mailbox: r.mail, before: func(p rolelease.Publish) error {
		if p.Kind == rolelease.WriteLossMarker {
			return rolelease.ErrStoreFull
		}
		return nil
	}}
	_ = r.e.Pass(t.Context())
	entry, _ = r.store.Peek(key)
	record, err = admission(entry)
	if err != nil || record.State != rolelease.SendEnded || record.Decision == nil || record.Decision.Reason != rolelease.NoticeLost || record.Decision.Origin != rolelease.LossOldRecord || !record.Decision.Owed || len(r.journal.Markers()) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
		t.Fatalf("negative control: refused marker dropped owed loss or slot: %+v %v", record, err)
	}
	r.e.cfg.Mailbox = r.mail
	if err := r.e.Pass(t.Context()); err != nil && !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	entry, _ = r.store.Peek(key)
	record, err = admission(entry)
	if err != nil || record.State != rolelease.SendEnded || len(r.journal.Markers()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
		t.Fatalf("marker-first old end=%+v err=%v markers=%v", record, err, r.journal.Markers())
	}
	for _, copy := range r.mail.Stored() {
		if pendingHeader(copy.Headers, native.HeaderGapKind) != native.GapKindLost {
			t.Fatalf("wrong lost marker=%+v", copy)
		}
	}
	if !record.CreatedAt.Equal(original.CreatedAt) || !record.AnsweredAt.IsZero() || record.Copy != nil || r.clock.now.Sub(record.CreatedAt) != 73*time.Hour {
		t.Fatalf("old end changed original identity/time: %+v", record)
	}
}

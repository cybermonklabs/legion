package leasetest_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	mailboxStream  = "00112233445566778899aabbccddeeff"
	mailboxStream2 = "ffeeddccbbaa99887766554433221100"
	roleSubject    = "notifications.envoy.mailbox.role.PROJ.reviewer"
	digestHex      = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestAFakeMailboxStoresCopiesByTheirConditions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		journal := leasetest.NewJournal()
		later := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		first := rolelease.NewSendCopy(roleSubject, "copy-1", native.Headers{{Name: native.HeaderPublicationDigest, Value: digestHex}}, []byte("one"), later.Add(-time.Hour))
		first.PublicationID = "pub-1"
		m := leasetest.NewMailbox("ENVOY_MAILBOXES", mailboxStream, journal)
		m.NextStoredAt(later)
		stored, err := m.Publish(t.Context(), first.WithExpectedLastSubjectSequence(0))
		if err != nil || stored.Sequence != 1 || stored.StreamID != mailboxStream || stored.Duplicate || !stored.StoredAt.Equal(later) {
			t.Fatalf("the first copy answered %+v, %v", stored, err)
		}
		copy, err := m.Get(t.Context(), 1)
		if err != nil || copy.PublicationID != "pub-1" || copy.Digest.String() != digestHex || copy.Subject != roleSubject || copy.MsgID != "copy-1" {
			t.Fatalf("the stored copy reads %+v, %v", copy, err)
		}

		second := rolelease.NewPublish(rolelease.WriteExpiryMarker, roleSubject, "marker-1", nil, []byte("marker"))
		if _, err := m.Publish(t.Context(), second.WithExpectedLastSubjectSequence(0)); !errors.Is(err, rolelease.ErrConditionFailed) {
			t.Errorf("a publication on a stale expected subject sequence answered %v", err)
		}
		earlier := later.Add(-time.Hour)
		m.NextStoredAt(earlier)
		stored, err = m.Publish(t.Context(), second.WithExpectedLastSubjectSequence(1))
		if err != nil || stored.Sequence != 2 || !stored.StoredAt.Equal(earlier) {
			t.Fatalf("a later copy with a falling stored time answered %+v, %v", stored, err)
		}

		again, err := m.Publish(t.Context(), first)
		if err != nil || !again.Duplicate || again.Sequence != 1 {
			t.Errorf("a repeated message id answered %+v, %v; want a duplicate of sequence 1", again, err)
		}
		m.DuplicateOnce(2)
		uncertain, err := m.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteSenderNotice, roleSubject, "notice-1", nil, []byte("n")))
		if err != nil || !uncertain.Duplicate || uncertain.Sequence != 2 {
			t.Errorf("the uncertain duplicate answered %+v, %v", uncertain, err)
		}
		if info, _ := m.Info(t.Context()); info.LastSequence != 2 {
			t.Errorf("the duplicate answers stored a copy: last sequence %d", info.LastSequence)
		}

		stopped := rolelease.NewSendCopy(roleSubject, "copy-2", nil, []byte("two"), later.Add(-rolelease.CopyWindow))
		m.NextStoredAt(later)
		if _, err := m.Publish(t.Context(), stopped); !errors.Is(err, rolelease.ErrCopyStopped) {
			t.Errorf("a send copy at its stop time answered %v", err)
		}
		unstopped := rolelease.NewPublish(rolelease.WriteSendCopy, roleSubject, "copy-3", nil, []byte("three"))
		if _, err := m.Publish(t.Context(), unstopped); !errors.Is(err, rolelease.ErrCopyStopped) {
			t.Errorf("a send copy described with no stop time answered %v", err)
		}
		imported, err := rolelease.EncodeStoredRoleCopy([]byte(`{}`), rolelease.StoredRoleWrapper{
			PublicationID: "pub-4", Role: "PROJ.reviewer", Project: "PROJ", SenderKind: rolelease.CallerDispatch, Route: rolelease.RouteDirect,
			Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}, Anchor: &rolelease.ImportAnchor{StreamID: mailboxStream2, Sequence: 3, StoredAt: later.Add(-2 * rolelease.CopyWindow)},
		})
		if err != nil {
			t.Fatal(err)
		}
		m.NextStoredAt(later)
		overdue := rolelease.NewPublish(rolelease.WriteSendCopy, roleSubject, "copy-4", nil, imported)
		if stored, err := m.Publish(t.Context(), overdue); err != nil || stored.Sequence != 3 {
			t.Errorf("an import's copy past its original's deadline answered %+v, %v; want it stored, since an import has no stop time", stored, err)
		}

		info, _ := m.Info(t.Context())
		m.SetMaxBytes(m.StoredBytes())
		if _, err := m.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteRoleWake, roleSubject, "wake-1", nil, []byte("w"))); !errors.Is(err, rolelease.ErrStoreFull) {
			t.Errorf("a publication at a full mailbox answered %v", err)
		}
		m.SetMaxBytes(0)
		m.LoseNextAnswer()
		if _, err := m.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteDeadLetter, roleSubject, "dead-1", nil, []byte("d"))); !errors.Is(err, rolelease.ErrAnswerLost) {
			t.Errorf("the publication whose answer is lost answered %v", err)
		}
		copies, err := m.Copies(t.Context(), roleSubject, info.LastSequence, 10)
		if err != nil || len(copies) != 1 || copies[0].MsgID != "dead-1" {
			t.Errorf("the copies above sequence %d are %+v, %v", info.LastSequence, copies, err)
		}
		if len(journal.DataStores()) != 2 || len(journal.Markers()) != 1 || len(journal.Notices()) != 1 {
			t.Errorf("the journal holds %d data stores, %d markers and %d notices", len(journal.DataStores()), len(journal.Markers()), len(journal.Notices()))
		}

		if err := m.Delete(1); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Get(t.Context(), 1); !errors.Is(err, rolelease.ErrNotFound) {
			t.Errorf("a deleted copy reads %v", err)
		}
		repeated := rolelease.NewPublish(rolelease.WriteRoleWake, roleSubject, "copy-1", nil, []byte("again"))
		if answer, err := m.Publish(t.Context(), repeated); err != nil || !answer.Duplicate || answer.Sequence != 1 {
			t.Errorf("the id of a deleted copy answered %+v, %v; want a duplicate at sequence 1, which holds nothing", answer, err)
		}
		cut := m.Cut()
		m.Recreate(mailboxStream2)
		if info, _ := m.Info(t.Context()); info.StreamID != mailboxStream2 || info.LastSequence != 0 {
			t.Errorf("the recreated mailbox is %+v", info)
		}
		m.Restore(cut, mailboxStream2)
		if info, _ := m.Info(t.Context()); info.StreamID != mailboxStream2 || info.LastSequence != 4 {
			t.Errorf("the restored mailbox is %+v", info)
		}
		if copy, err := m.Get(t.Context(), 2); err != nil || copy.StreamID != mailboxStream2 {
			t.Errorf("a restored copy reads %+v, %v; it takes the restored stream's identity", copy, err)
		}
		if err := m.Delete(2); err != nil {
			t.Fatal(err)
		}
		m.Restart()
		reused := rolelease.NewPublish(rolelease.WriteExpiryMarker, roleSubject, "marker-1", nil, []byte("marker"))
		if answer, err := m.Publish(t.Context(), reused); err != nil || answer.Duplicate || answer.Sequence != 5 {
			t.Errorf("the id of a deleted copy answered %+v, %v after a restart; want it stored at 5", answer, err)
		}
	})
}

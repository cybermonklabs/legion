package rolelease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const copyRecordKey = "copy.3.INFRA.reviewer.88"

func copyRecord(state rolelease.CopyState) rolelease.CopyRecord {
	record := rolelease.CopyRecord{State: state, StreamID: recStream, Sequence: 88, StoredAt: recNow, Nonce: leaseNonce}
	if state == rolelease.CopyTold {
		record.EndedBy = &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: recOtherStream, Sequence: 12}
	}
	return record
}

func recordedCopy(role string) rolelease.MailboxCopy {
	subject, err := native.RoleMailboxSubject(recProject, role)
	if err != nil {
		panic(err)
	}
	return rolelease.MailboxCopy{StreamID: recStream, Sequence: 88, StoredAt: recNow, Subject: subject}
}

type copyRecordReads struct {
	read  func(generation uint64, role string, listing rolelease.Listing) (rolelease.CopyRecords, error)
	of    func(records rolelease.CopyRecords, c rolelease.MailboxCopy) (*rolelease.HeldCopyRecord, error)
	write func(records rolelease.CopyRecords, next rolelease.CopyRecord) (rolelease.KeyOp, rolelease.WriteKind, error)
	copy  func(key string, value []byte, to uint64) (string, []byte, bool, error)
}

func TestACopysRecordBindsExactlyItsCopy(t *testing.T) {
	ctx := context.Background()
	real := copyRecordReads{read: rolelease.ReadCopyRecords, of: rolelease.CopyRecords.Of, write: rolelease.CopyRecordWrite, copy: rolelease.CopyRecordToGeneration}
	held := func(filters ...string) (*leasetest.Bucket, rolelease.Listing, error) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		value, err := rolelease.EncodeCopyRecord(copyRecordKey, copyRecord(rolelease.CopyUnread))
		putValue(t, b, copyRecordKey, value, err)
		putValue(t, b, "copy.3.INFRA.author.88", value, err)
		putValue(t, b, "copy.2.INFRA.reviewer.88", value, err)
		listing, err := b.List(ctx, filters...)
		return b, listing, err
	}
	own := []string{"copy.3.INFRA.reviewer.*"}

	rows := []recRow[copyRecordReads]{
		{"the-recorded-copy-and-no-other", func(r copyRecordReads) error {
			for _, filters := range [][]string{own, {rolelease.CopyRecordFilter(3)}, rolelease.RoleFilters(3, recRole)} {
				b, listing, err := held(filters...)
				if err != nil {
					return err
				}
				records, err := r.read(3, recRole, listing)
				if err != nil || records.Through != b.LastSequence() {
					return fmt.Errorf("the records under %v read through %d, %w", filters, records.Through, err)
				}
				found, err := r.of(records, recordedCopy("reviewer"))
				if err != nil || found == nil || found.State != rolelease.CopyUnread || found.Key != copyRecordKey || found.Revision != 1 {
					return fmt.Errorf("the recorded copy reads %+v, %w", found, err)
				}
				for name, change := range map[string]func(*rolelease.MailboxCopy){
					"another stream identity": func(c *rolelease.MailboxCopy) { c.StreamID = recOtherStream },
					"another stored time":     func(c *rolelease.MailboxCopy) { c.StoredAt = recAt(time.Nanosecond) },
					"another sequence":        func(c *rolelease.MailboxCopy) { c.Sequence = 89 },
				} {
					c := recordedCopy("reviewer")
					change(&c)
					if found, err := r.of(records, c); err != nil || found != nil {
						return fmt.Errorf("a copy with %s takes the record %+v, %v", name, found, err)
					}
				}
			}
			return nil
		}},
		{"a-copy-of-another-role", func(r copyRecordReads) error {
			_, listing, err := held(own...)
			if err != nil {
				return err
			}
			records, err := r.read(3, recRole, listing)
			if err != nil {
				return err
			}
			if found, err := r.of(records, recordedCopy("author")); !errors.Is(err, rolelease.ErrInvalidRequest) {
				return fmt.Errorf("another role's copy reads %+v, %v; want a refusal", found, err)
			}
			return nil
		}},
		{"records-that-nobody-read", func(r copyRecordReads) error {
			if found, err := r.of(rolelease.CopyRecords{}, recordedCopy("reviewer")); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("records that were never read answer %+v, %v; want ErrIncompleteEvidence", found, err)
			}
			if op, _, err := r.write(rolelease.CopyRecords{Generation: 3, Role: recRole}, copyRecord(rolelease.CopyPending)); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("over records that were never read the write is %+v, %v", op, err)
			}
			return nil
		}},
		{"a-listing-that-is-not-whole", func(r copyRecordReads) error {
			_, behind, err := held(own...)
			if err != nil {
				return err
			}
			behind.LastSequence--
			behind.Entries = behind.Entries[:0]
			if records, err := r.read(3, recRole, behind); !errors.Is(err, rolelease.ErrReadBehind) {
				return fmt.Errorf("a listing from before its tail reads %+v, %v", records, err)
			}
			_, other, err := held("copy.3.INFRA.author.*")
			if err != nil {
				return err
			}
			if records, err := r.read(3, recRole, other); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("another role's listing reads %+v, %v", records, err)
			}
			return nil
		}},
		{"a-record-that-does-not-decode", func(r copyRecordReads) error {
			b, _, err := held()
			if err != nil {
				return err
			}
			b.Put(copyRecordKey, []byte(`{"state":"unread"}`))
			listing, err := b.List(ctx, own...)
			if err != nil {
				return err
			}
			records, err := r.read(3, recRole, listing)
			if refused := recDecodeError(err, rolelease.KindCopyRecord); refused != nil {
				return fmt.Errorf("the read is %+v: %w", records, refused)
			}
			return nil
		}},
		{"generation-copy-carries-a-copy-record-unchanged", func(r copyRecordReads) error {
			for _, state := range []rolelease.CopyState{rolelease.CopyUnread, rolelease.CopyPending, rolelease.CopyTold} {
				value, err := rolelease.EncodeCopyRecord(copyRecordKey, copyRecord(state))
				if err != nil {
					return err
				}
				copiedKey, copiedValue, carried, err := r.copy(copyRecordKey, value, 4)
				if err != nil || !carried || copiedKey != "copy.4.INFRA.reviewer.88" || !bytes.Equal(copiedValue, value) {
					return fmt.Errorf("the generation copy of a %s record writes %q (%t, %v), want copy.4.INFRA.reviewer.88 with its own bytes", state, copiedKey, carried, err)
				}
			}
			return nil
		}},
		{"write-at-the-revision-read", func(r copyRecordReads) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			for _, step := range []struct {
				state rolelease.CopyState
				kind  rolelease.WriteKind
				op    rolelease.OpKind
			}{
				{rolelease.CopyUnread, rolelease.WriteUnreadCopy, rolelease.OpCreate},
				{rolelease.CopyPending, rolelease.WriteCopyRecord, rolelease.OpUpdate},
				{rolelease.CopyTold, rolelease.WriteCopyRecord, rolelease.OpUpdate},
			} {
				listing, err := b.List(ctx, own...)
				if err != nil {
					return err
				}
				records, err := r.read(3, recRole, listing)
				if err != nil {
					return err
				}
				op, kind, err := r.write(records, copyRecord(step.state))
				if err != nil || op.Op != step.op || kind != step.kind {
					return fmt.Errorf("the %s record is written by %s as %s, %v; want %s as %s", step.state, op.Op, kind, err, step.op, step.kind)
				}
				late := op
				if _, err := b.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{kind}, op)); err != nil {
					return fmt.Errorf("the write of the %s record: %w", step.state, err)
				}
				if _, err := b.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{kind}, late)); !errors.Is(err, rolelease.ErrConditionFailed) {
					return fmt.Errorf("a second replica's write of the %s record answers %v", step.state, err)
				}
			}
			return nil
		}},
	}
	with := func(change func(*copyRecordReads)) copyRecordReads {
		impl := real
		change(&impl)
		return impl
	}
	recRunRows(t, real, rows, []recFault[copyRecordReads]{
		{"take-the-record-of-the-sequence-alone", "the-recorded-copy-and-no-other", with(func(r *copyRecordReads) {
			r.of = func(records rolelease.CopyRecords, c rolelease.MailboxCopy) (*rolelease.HeldCopyRecord, error) {
				c.StreamID, c.StoredAt = recStream, recNow
				return records.Of(c)
			}
		})},
		{"take-an-unread-list-for-no-record", "records-that-nobody-read", with(func(r *copyRecordReads) {
			r.of = func(records rolelease.CopyRecords, c rolelease.MailboxCopy) (*rolelease.HeldCopyRecord, error) {
				found, _ := records.Of(c)
				return found, nil
			}
		})},
		{"take-another-roles-copy-for-one-without-a-record", "a-copy-of-another-role", with(func(r *copyRecordReads) {
			r.of = func(records rolelease.CopyRecords, c rolelease.MailboxCopy) (*rolelease.HeldCopyRecord, error) {
				found, _ := records.Of(c)
				return found, nil
			}
		})},
		{"trust-any-listing", "a-listing-that-is-not-whole", with(func(r *copyRecordReads) {
			r.read = func(generation uint64, role string, listing rolelease.Listing) (rolelease.CopyRecords, error) {
				listing.Tail, listing.Filters = listing.LastSequence, own
				return rolelease.ReadCopyRecords(generation, role, listing)
			}
		})},
		{"pass-over-a-record-that-does-not-decode", "a-record-that-does-not-decode", with(func(r *copyRecordReads) {
			r.read = func(generation uint64, role string, listing rolelease.Listing) (rolelease.CopyRecords, error) {
				listing.Entries = nil
				return rolelease.ReadCopyRecords(generation, role, listing)
			}
		})},
		{"write-with-no-condition", "write-at-the-revision-read", with(func(r *copyRecordReads) {
			r.write = func(records rolelease.CopyRecords, next rolelease.CopyRecord) (rolelease.KeyOp, rolelease.WriteKind, error) {
				op, kind, err := rolelease.CopyRecordWrite(records, next)
				return rolelease.PutOp(op.Key, op.Value), kind, err
			}
		})},
		{"drop-a-copy-record-on-a-generation-copy", "generation-copy-carries-a-copy-record-unchanged", with(func(r *copyRecordReads) {
			r.copy = func(string, []byte, uint64) (string, []byte, bool, error) { return "", nil, false, nil }
		})},
		{"give-an-unread-record-the-class-of-a-debt", "write-at-the-revision-read", with(func(r *copyRecordReads) {
			r.write = func(records rolelease.CopyRecords, next rolelease.CopyRecord) (rolelease.KeyOp, rolelease.WriteKind, error) {
				op, _, err := rolelease.CopyRecordWrite(records, next)
				return op, rolelease.WriteCopyRecord, err
			}
		})},
	})

	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindCopyRecord}
		byMarker := copyRecord(rolelease.CopyTold)
		byMarker.EndedBy = &rolelease.DebtEnd{Stream: native.MailboxStream, StreamID: recStream, Sequence: 91}
		largestKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindCopyRecord, Generation: rolelease.MaxGeneration, Role: longestCopyRole(), Sequence: rolelease.MaxCounter - 1})
		if err != nil {
			t.Fatal(err)
		}
		largest := copyRecord(rolelease.CopyTold)
		largest.Sequence = rolelease.MaxCounter - 1
		largest.EndedBy = &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: recOtherStream, Sequence: rolelease.MaxCounter}
		values := map[string]string{}
		for _, named := range []struct {
			name, key string
			record    rolelease.CopyRecord
		}{
			{"unread", copyRecordKey, copyRecord(rolelease.CopyUnread)},
			{"pending", copyRecordKey, copyRecord(rolelease.CopyPending)},
			{"told-by-a-notice", copyRecordKey, copyRecord(rolelease.CopyTold)},
			{"told-by-the-copys-marker", copyRecordKey, byMarker},
			{"largest", largestKey, largest},
		} {
			value, err := rolelease.EncodeCopyRecord(named.key, named.record)
			vectors.valid(named.name, named.key, value, err)
			values[named.name] = string(value)
		}
		pending, told, marked := []byte(values["pending"]), []byte(values["told-by-a-notice"]), []byte(values["told-by-the-copys-marker"])
		for _, member := range []string{"state", "stream_id", "sequence", "stored_at", "nonce"} {
			vectors.malformed("no-"+member, copyRecordKey, string(recSet(t, pending, member, recDelete)))
		}
		for _, member := range []string{"stream", "stream_id", "sequence"} {
			vectors.malformed("an-end-with-no-"+member, copyRecordKey, string(recSet(t, told, "ended_by."+member, recDelete)))
		}
		vectors.malformed("unknown-state", copyRecordKey, string(recSet(t, pending, "state", "expired")))
		vectors.malformed("unknown-member", copyRecordKey, string(recSet(t, pending, "project", recProject)))
		vectors.malformed("unknown-member-of-the-end", copyRecordKey, string(recSet(t, told, "ended_by.stored_at", rolelease.FormatFixedTime(recNow))))
		vectors.malformed("a-pending-record-with-an-end", copyRecordKey, string(recSet(t, told, "state", "pending")))
		vectors.malformed("an-unread-record-with-an-end", copyRecordKey, string(recSet(t, told, "state", "unread")))
		vectors.malformed("a-told-record-with-no-end", copyRecordKey, string(recSet(t, told, "ended_by", recDelete)))
		vectors.malformed("the-sequence-of-another-key", copyRecordKey, string(recSet(t, pending, "sequence", 89)))
		vectors.malformed("sequence-above-2^53-1", copyRecordKey, string(recSet(t, pending, "sequence", 9007199254740992)))
		vectors.malformed("an-end-above-2^53-1", copyRecordKey, string(recSet(t, told, "ended_by.sequence", 9007199254740992)))
		vectors.malformed("an-end-at-sequence-0", copyRecordKey, string(recSet(t, told, "ended_by.sequence", 0)))
		vectors.malformed("an-end-on-no-stream-of-the-role", copyRecordKey, string(recSet(t, told, "ended_by.stream", "ENVOY_CONTROL")))
		vectors.malformed("a-marker-in-another-history", copyRecordKey, string(recSet(t, marked, "ended_by.stream_id", recOtherStream)))
		vectors.malformed("a-marker-below-its-copy", copyRecordKey, string(recSet(t, marked, "ended_by.sequence", 88)))
		vectors.malformed("short-nonce", copyRecordKey, string(recSet(t, pending, "nonce", "0f1e")))
		vectors.malformed("short-stream-identity", copyRecordKey, string(recSet(t, pending, "stream_id", "0011")))
		vectors.malformed("stored-time-in-seconds", copyRecordKey, string(recSet(t, pending, "stored_at", "2026-12-24T17:33:01Z")))
		vectors.malformed("key-with-no-sequence", "copy.3.INFRA.reviewer", string(pending))
		vectors.malformed("key-of-sequence-0", "copy.3.INFRA.reviewer.0", string(pending))
		vectors.malformed("empty", copyRecordKey, "")
		recCheckVectors(t, vectors, func(key string, value []byte) ([]byte, error) {
			record, err := rolelease.DecodeCopyRecord(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeCopyRecord(key, record)
		})
	})
}

func longestCopyRole() string {
	role := longestRoleKey()
	spare := len("copy.") + len(".") + len("9007199254740991") - len("lease.")
	return role[:len(role)-spare]
}

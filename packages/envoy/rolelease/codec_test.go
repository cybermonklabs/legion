package rolelease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type kindVector struct {
	name  string
	value []byte
}

type registryKindRow struct {
	kind      rolelease.Kind
	key       string
	valid     []byte
	malformed []kindVector
	unknown   []byte
	overMax   []byte
}

type valueDecoder func(key string, value []byte) (rolelease.Record, error)

var otherOwnerKeys = []string{rolelease.HoldBarrierKey, rolelease.HoldBarrierPrefix + "hold-0123", rolelease.WakeKey, rolelease.RolesFenceKey}

func registryKindRows(t testing.TB) []registryKindRow {
	t.Helper()
	leases := generatedLeaseVectors(t)
	var leaseValid []byte
	var leaseMalformed []kindVector
	for _, v := range leases.Valid {
		if v.Name == leaseEveryMember {
			leaseValid = []byte(v.Value)
		}
	}
	for _, v := range leases.Malformed {
		leaseMalformed = append(leaseMalformed, kindVector{v.Name, []byte(v.Value)})
	}
	stamps := generatedStampVectors(t)
	var stampMalformed, completeMalformed []kindVector
	for _, v := range stamps.Malformed {
		if v.Key == rolelease.StampKey {
			stampMalformed = append(stampMalformed, kindVector{v.Name, []byte(v.Value)})
		} else {
			completeMalformed = append(completeMalformed, kindVector{v.Name, []byte(v.Value)})
		}
	}
	return append([]registryKindRow{
		{
			kind: rolelease.KindLease, key: leaseKey, valid: leaseValid, malformed: leaseMalformed,
			unknown: setLeaseMember(t, leaseValid, "/active/x_unknown", 1),
			overMax: setLeaseMember(t, leaseValid, "/active/holder_epoch", leaseOverMax),
		},
		{
			kind: rolelease.KindStamp, key: rolelease.StampKey, valid: encodeStampFixture(t, stampFixtures()[1]), malformed: stampMalformed,
			unknown: []byte(`{"x_unknown":1}`),
			overMax: []byte(`"moving:9007199254740992:12:` + leaseStream + `:` + s3MailboxStream + `"`),
		},
		{
			kind: rolelease.KindComplete, key: "complete.7", valid: []byte(`{"generation":7,"from":3,"stream_id":"` + leaseStream + `","mailbox_stream_id":"` + s3MailboxStream + `"}`), malformed: completeMalformed,
			unknown: []byte(`{"generation":7,"from":3,"stream_id":"` + leaseStream + `","mailbox_stream_id":"` + s3MailboxStream + `","x_unknown":1}`),
			overMax: []byte(`{"generation":7,"from":9007199254740992,"stream_id":"` + leaseStream + `","mailbox_stream_id":"` + s3MailboxStream + `"}`),
		},
		{
			kind: rolelease.KindProbe, key: rolelease.ProbeKey, valid: []byte(`{}`),
			malformed: []kindVector{
				{"a probe value with a field", []byte(`{"stamp":"moving:7:12"}`)},
				{"a null probe value", []byte(`null`)},
				{"a probe value that is not JSON", []byte(`probe`)},
				{"a probe value that is an array", []byte(`[]`)},
				{"an empty probe value", []byte{}},
				{"a probe value with text after it", []byte(`{} {}`)},
			},
			unknown: []byte(`{"x_unknown":1}`),
		},
	}, recordRegistryRows(t)...)
}

func registryRowFailures(decode valueDecoder, rows []registryKindRow, otherValues [][]byte) []string {
	var failed []string
	refusedAs := func(kind rolelease.Kind, record rolelease.Record, err error) bool {
		var refused *rolelease.DecodeError
		return errors.As(err, &refused) && refused.Kind == kind && errors.Is(err, rolelease.ErrMalformed) && record.Value == nil
	}
	for _, row := range rows {
		if record, err := decode(row.key, row.valid); err != nil || record.Key.Kind != row.kind || record.Value == nil {
			failed = append(failed, fmt.Sprintf("%s: a valid value decodes", row.kind))
		}
		for _, v := range row.malformed {
			if record, err := decode(row.key, v.value); !refusedAs(row.kind, record, err) {
				failed = append(failed, fmt.Sprintf("%s: %s refuses", row.kind, v.name))
			}
		}
		if record, err := decode(row.key, row.unknown); !refusedAs(row.kind, record, err) {
			failed = append(failed, fmt.Sprintf("%s: an unknown member refuses", row.kind))
		}
		if record, err := decode(row.key, row.overMax); row.overMax != nil && !refusedAs(row.kind, record, err) {
			failed = append(failed, fmt.Sprintf("%s: a counter above 2^53-1 refuses", row.kind))
		}
	}
	for _, key := range otherOwnerKeys {
		for _, value := range otherValues {
			record, err := decode(key, value)
			if err != nil || record.Key.Kind != rolelease.KindOtherOwner || record.Key.Generation != 0 || record.Value != nil {
				failed = append(failed, fmt.Sprintf("another owner's key %s classes and decodes nothing", key))
				break
			}
		}
	}
	return failed
}

func TestEachLeaseBucketKeyKindFailsClosedOnAnUndecodableValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rows := registryKindRows(t)
		covered := map[rolelease.Kind]bool{}
		for _, row := range rows {
			covered[row.kind] = true
		}
		for _, kind := range rolelease.RegistryKinds() {
			if !covered[kind] {
				t.Errorf("the registry decodes kind %s, which has no row", kind)
			}
		}
		otherValues := [][]byte{rows[0].valid, []byte("hold-0123"), {}, []byte("{")}
		if failed := registryRowFailures(rolelease.DecodeValue, rows, otherValues); len(failed) > 0 {
			t.Fatalf("the registry fails the rows %q", failed)
		}
		if failed := admissionKeyFailures(realAdmissionKeys); len(failed) > 0 {
			t.Fatalf("the admission keys fail the rows %q", failed)
		}
		for _, fault := range admissionKeyFaults() {
			if !slices.Contains(admissionKeyFailures(fault.keys), fault.row) {
				t.Errorf("the fault %q passes the row %q", fault.name, fault.row)
			}
		}

		otherKind := func(key string) bool {
			info, err := rolelease.ParseKey(key)
			return err == nil && info.Kind == rolelease.KindOtherOwner
		}
		faults := []struct {
			name, row string
			decode    valueDecoder
		}{
			{"decode another owner's key as a lease record", "another owner's key hold.barrier classes and decodes nothing", func(key string, value []byte) (rolelease.Record, error) {
				if otherKind(key) {
					return rolelease.DecodeValue(leaseKey, value)
				}
				return rolelease.DecodeValue(key, value)
			}},
			{"refuse a hold.barrier.<hold-id> key as a key of unknown form", "another owner's key hold.barrier.hold-0123 classes and decodes nothing", func(key string, value []byte) (rolelease.Record, error) {
				if otherKind(key) {
					return rolelease.Record{}, &rolelease.DecodeError{Kind: rolelease.KindUnknownForm, Key: key, Err: errors.New("unknown form")}
				}
				return rolelease.DecodeValue(key, value)
			}},
			{"accept an unknown member in a lease value", "lease: an unknown member refuses", func(key string, value []byte) (rolelease.Record, error) {
				if key == leaseKey && bytes.Contains(value, []byte(`"x_unknown"`)) {
					value = editLeaseJSON(t, value, func(doc map[string]any) {
						delete(doc, "x_unknown")
						if active, ok := doc["active"].(map[string]any); ok {
							delete(active, "x_unknown")
						}
					})
				}
				return rolelease.DecodeValue(key, value)
			}},
			{"accept a counter above 2^53-1 in a stamp", "stamp: a counter above 2^53-1 refuses", func(key string, value []byte) (rolelease.Record, error) {
				return rolelease.DecodeValue(key, bytes.ReplaceAll(value, []byte("9007199254740992"), []byte("9007199254740991")))
			}},
			{"accept a recipient-refusal pending slot without a part of its committed identity", "lease: an evidenced pending refusal with no subject refuses", func(key string, value []byte) (rolelease.Record, error) {
				if key == leaseKey && bytes.Contains(value, []byte(`"refusal"`)) && !bytes.Contains(value, []byte(`"subject"`)) {
					value = editLeaseJSON(t, value, func(doc map[string]any) {
						refusal := doc["active"].(map[string]any)["projects"].(map[string]any)["OTHER"].(map[string]any)["pending"].(map[string]any)["refusal"].(map[string]any)
						refusal["subject"] = leaseMailbox("OTHER", "reviewer")
					})
				}
				return rolelease.DecodeValue(key, value)
			}},
		}
		for _, fault := range append(faults, admissionDecodeFaults()...) {
			failed := registryRowFailures(fault.decode, rows, otherValues)
			found := false
			for _, f := range failed {
				found = found || f == fault.row
			}
			if !found {
				t.Errorf("the fault %q passes the row %q; it fails %q", fault.name, fault.row, failed)
			}
		}

		bucket := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		for _, row := range rows {
			bucket.Put(row.key, row.valid)
		}
		for _, key := range otherOwnerKeys {
			bucket.Put(key, []byte("hold-0123"))
		}
		listing, err := bucket.List(context.Background(), ">")
		if err != nil {
			t.Fatal(err)
		}
		decoded := map[rolelease.Kind]int{}
		for _, entry := range listing.Entries {
			record, err := rolelease.DecodeValue(entry.Key, entry.Value)
			if err != nil {
				t.Errorf("the scan refuses %s: %v", entry.Key, err)
				continue
			}
			if _, isLease := record.Value.(rolelease.Lease); isLease && record.Key.Kind != rolelease.KindLease {
				t.Errorf("the scan decodes %s as a lease record", entry.Key)
			}
			decoded[record.Key.Kind]++
		}
		if decoded[rolelease.KindOtherOwner] != len(otherOwnerKeys) || decoded[rolelease.KindLease] != 1 || decoded[rolelease.KindStamp] != 1 || decoded[rolelease.KindComplete] != 1 {
			t.Errorf("the scan of the bucket decodes %v", decoded)
		}
	})
}

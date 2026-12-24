package rolelease_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
)

type refundCodec struct {
	key func(r rolelease.PendingRefund) string
}

func TestPendingRefundKeyBindsGenerationAndInstance(t *testing.T) {
	refund := rolelease.PendingRefund{Generation: 4, Sender: recSender, PublicationID: "pub-1", Instance: "0123456789abcdef0123456789abcdef"}
	key := refund.Key().String()
	value, err := rolelease.EncodePendingRefund(key, refund)
	if err != nil {
		t.Fatal(err)
	}
	real := refundCodec{key: func(r rolelease.PendingRefund) string { return r.Key().String() }}

	rows := []recRow[refundCodec]{
		{"round-trip", func(codec refundCodec) error {
			parsed, err := rolelease.ParsePendingRefundKey(codec.key(refund))
			if err != nil || parsed != refund.Key() {
				return fmt.Errorf("the key parses as %+v, %v; want %+v", parsed, err, refund.Key())
			}
			decoded, err := rolelease.DecodePendingRefund(codec.key(refund), value)
			if err != nil || decoded != refund {
				return fmt.Errorf("the value decodes as %+v, %v; want %+v", decoded, err, refund)
			}
			return nil
		}},
		{"missing-generation", func(refundCodec) error {
			unbound := strings.Replace(key, "refund.4.", "refund.", 1)
			if _, err := rolelease.ParsePendingRefundKey(unbound); recDecodeError(err, rolelease.KindPendingRefund) != nil {
				return fmt.Errorf("a key without its generation: %v", recDecodeError(err, rolelease.KindPendingRefund))
			}
			if _, err := rolelease.DecodePendingRefund(key, recSet(t, value, "generation", recDelete)); recDecodeError(err, rolelease.KindPendingRefund) != nil {
				return fmt.Errorf("a value without its generation: %v", recDecodeError(err, rolelease.KindPendingRefund))
			}
			return nil
		}},
		{"key-value-mismatch", func(refundCodec) error {
			for member, replacement := range map[string]any{"generation": 5, "sender": "ses_other", "publication_id": "pub-2", "instance": "fedcba9876543210fedcba9876543210"} {
				if _, err := rolelease.DecodePendingRefund(key, recSet(t, value, member, replacement)); recDecodeError(err, rolelease.KindPendingRefund) != nil {
					return fmt.Errorf("a value whose %s differs from its key: %v", member, recDecodeError(err, rolelease.KindPendingRefund))
				}
			}
			return nil
		}},
		{"distinct-key", func(codec refundCodec) error {
			moved := refund.ForGeneration(5)
			if codec.key(moved) == codec.key(refund) {
				return fmt.Errorf("generations 4 and 5 share the key %s", codec.key(refund))
			}
			if moved.Instance != refund.Instance || moved.Sender != refund.Sender || moved.PublicationID != refund.PublicationID {
				return fmt.Errorf("the copy into generation 5 is %+v, want the same sender, publication and instance", moved)
			}
			copiedKey, copiedValue, carried, err := rolelease.CopyRecordToGeneration(key, value, 5)
			if err != nil || !carried {
				return fmt.Errorf("the generation copy gives carried %t, %v", carried, err)
			}
			decoded, err := rolelease.DecodePendingRefund(copiedKey, copiedValue)
			if err != nil || decoded != moved || copiedKey != codec.key(moved) {
				return fmt.Errorf("the generation copy writes %s = %+v, %v; want %s = %+v", copiedKey, decoded, err, codec.key(moved), moved)
			}
			return nil
		}},
	}
	faults := []recFault[refundCodec]{
		{"refund-key-omits-generation", "distinct-key", refundCodec{key: func(r rolelease.PendingRefund) string {
			k := r.Key()
			return "refund." + k.SenderHash + "." + k.PublicationHash + "." + k.Instance
		}}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindPendingRefund}
		vectors.valid("generation-4", key, value, nil)
		largest := rolelease.PendingRefund{Generation: rolelease.MaxCounter, Sender: strings.Repeat("s", 1905), PublicationID: strings.Repeat("d", 4096) + ":notifications.envoy.kept.role.INFRA.reviewer:attempt:9", Instance: "ffffffffffffffffffffffffffffffff"}
		largestValue, err := rolelease.EncodePendingRefund(largest.Key().String(), largest)
		vectors.valid("largest", largest.Key().String(), largestValue, err)
		if got := len(largest.Key().String()); got != rolelease.PendingRefundKeyMaxBytes {
			t.Errorf("the key at the largest generation has %d bytes, and PendingRefundKeyMaxBytes is %d", got, rolelease.PendingRefundKeyMaxBytes)
		}
		vectors.malformed("generation-mismatch", key, string(recSet(t, value, "generation", 5)))
		vectors.malformed("sender-mismatch", key, string(recSet(t, value, "sender", "ses_other")))
		vectors.malformed("publication-mismatch", key, string(recSet(t, value, "publication_id", "pub-2")))
		vectors.malformed("instance-mismatch", key, string(recSet(t, value, "instance", "fedcba9876543210fedcba9876543210")))
		vectors.malformed("no-generation", key, string(recSet(t, value, "generation", recDelete)))
		vectors.malformed("key-without-generation", strings.Replace(key, "refund.4.", "refund.", 1), string(value))
		vectors.malformed("short-instance", strings.TrimSuffix(key, "f"), string(value))
		vectors.malformed("uppercase-sender-hash", strings.Replace(key, refund.Key().SenderHash, strings.ToUpper(refund.Key().SenderHash), 1), string(value))
		vectors.malformed("unknown-member", key, string(recSet(t, value, "amount", 1)))
		vectors.malformed("generation-above-2^53-1", key, string(recSet(t, value, "generation", 9007199254740992)))
		vectors.malformed("empty", key, "")
		recCheckVectors(t, vectors, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodePendingRefund(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodePendingRefund(key, decoded)
		})
	})
}

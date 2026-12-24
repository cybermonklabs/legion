package rolelease_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

type markerDecoder func(key string, data []byte) (rolelease.MarkerCollectionCheckpoint, error)

func TestMarkerCollectionCheckpointCodecFailsClosed(t *testing.T) {
	leaseKey := rolelease.MarkersKey(7)
	leaseCheckpoint := rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.LeasesBucketName, Generation: 7, StreamID: recStream, StreamCreated: recAt(-48 * time.Hour), Frontier: 1042}
	successionCheckpoint := rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.SuccessionBucketName, Generation: 7, StreamID: recOtherStream, StreamCreated: recAt(-96 * time.Hour), Frontier: 1}
	leaseValue, err := rolelease.EncodeMarkerCollectionCheckpoint(leaseKey, leaseCheckpoint)
	if err != nil {
		t.Fatal(err)
	}
	successionValue, err := rolelease.EncodeMarkerCollectionCheckpoint(recSuccessionMarkersKey, successionCheckpoint)
	if err != nil {
		t.Fatal(err)
	}
	sweepCheckpoint, err := rolelease.EncodeSuccessionCheckpoint(rolelease.SuccessionCheckpointKey, rolelease.SuccessionCheckpoint{CoveredThrough: recNow, CompletedAt: recNow})
	if err != nil {
		t.Fatal(err)
	}
	type bad struct{ name, key, value string }
	malformedStates := []bad{
		{"no-kind", leaseKey, string(recSet(t, leaseValue, "kind", recDelete))},
		{"no-version", leaseKey, string(recSet(t, leaseValue, "version", recDelete))},
		{"no-bucket", leaseKey, string(recSet(t, leaseValue, "bucket", recDelete))},
		{"no-generation", leaseKey, string(recSet(t, leaseValue, "generation", recDelete))},
		{"no-stream-identity", leaseKey, string(recSet(t, leaseValue, "stream_id", recDelete))},
		{"no-created-time", leaseKey, string(recSet(t, leaseValue, "stream_created", recDelete))},
		{"no-frontier", leaseKey, string(recSet(t, leaseValue, "frontier", recDelete))},
		{"frontier-zero", leaseKey, string(recSet(t, leaseValue, "frontier", 0))},
		{"frontier-above-2^53-1", leaseKey, string(recSet(t, leaseValue, "frontier", 9007199254740992))},
		{"frontier-negative", leaseKey, string(recSet(t, leaseValue, "frontier", -1))},
		{"frontier-fraction", leaseKey, string(recSet(t, leaseValue, "frontier", 1.5))},
		{"unknown-kind", leaseKey, string(recSet(t, leaseValue, "kind", "succession_checkpoint"))},
		{"unknown-version", leaseKey, string(recSet(t, leaseValue, "version", 2))},
		{"unknown-member", leaseKey, string(recSet(t, leaseValue, "skip_to", 5000))},
		{"malformed-stream-identity", leaseKey, string(recSet(t, leaseValue, "stream_id", "0123456789ABCDEF0123456789ABCDEF"))},
		{"key-body-generation-mismatch", rolelease.MarkersKey(8), string(leaseValue)},
		{"lease-body-at-succession-key", recSuccessionMarkersKey, string(leaseValue)},
		{"succession-body-at-lease-key", leaseKey, string(successionValue)},
		{"succession-sweep-checkpoint", recSuccessionMarkersKey, string(sweepCheckpoint)},
		{"sweep-checkpoint-key", rolelease.SuccessionCheckpointKey, string(successionValue)},
		{"empty", leaseKey, ""},
		{"null", leaseKey, "null"},
	}

	rows := []recRow[markerDecoder]{
		{"round-trip", func(decode markerDecoder) error {
			for key, want := range map[string]rolelease.MarkerCollectionCheckpoint{leaseKey: leaseCheckpoint, recSuccessionMarkersKey: successionCheckpoint} {
				value := map[string][]byte{leaseKey: leaseValue, recSuccessionMarkersKey: successionValue}[key]
				if got, err := decode(key, value); err != nil || got != want {
					return fmt.Errorf("%s decodes as %+v, %v; want %+v", key, got, err, want)
				}
			}
			return nil
		}},
		{"malformed-state", func(decode markerDecoder) error {
			for _, state := range malformedStates {
				got, err := decode(state.key, []byte(state.value))
				if err := recDecodeError(err, rolelease.KindMarkerCheckpoint); err != nil {
					return fmt.Errorf("%s gives frontier %d: %v", state.name, got.Frontier, err)
				}
				if got != (rolelease.MarkerCollectionCheckpoint{}) {
					return fmt.Errorf("%s gives %+v beside its refusal, want no frontier", state.name, got)
				}
			}
			return nil
		}},
	}
	faults := []recFault[markerDecoder]{
		{"marker-checkpoint-defaults-frontier", "malformed-state", func(key string, data []byte) (rolelease.MarkerCollectionCheckpoint, error) {
			checkpoint, err := rolelease.DecodeMarkerCollectionCheckpoint(key, data)
			if err != nil {
				return rolelease.MarkerCollectionCheckpoint{Frontier: 0}, nil
			}
			return checkpoint, nil
		}},
	}
	recRunRows(t, markerDecoder(rolelease.DecodeMarkerCollectionCheckpoint), rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindMarkerCheckpoint}
		vectors.valid("lease-bucket", leaseKey, leaseValue, nil)
		vectors.valid("succession-bucket", recSuccessionMarkersKey, successionValue, nil)
		largestKey := rolelease.MarkersKey(rolelease.MaxCounter)
		largest, err := rolelease.EncodeMarkerCollectionCheckpoint(largestKey, rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.LeasesBucketName, Generation: rolelease.MaxCounter, StreamID: recStream, StreamCreated: recNow, Frontier: rolelease.MaxCounter})
		vectors.valid("largest", largestKey, largest, err)
		for _, state := range malformedStates {
			vectors.malformed(state.name, state.key, state.value)
		}
		recCheckVectors(t, vectors, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodeMarkerCollectionCheckpoint(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeMarkerCollectionCheckpoint(key, decoded)
		})
	})
}

package rolelease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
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
		largestKey := rolelease.MarkersKey(rolelease.MaxGeneration)
		largest, err := rolelease.EncodeMarkerCollectionCheckpoint(largestKey, rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.LeasesBucketName, Generation: rolelease.MaxGeneration, StreamID: recStream, StreamCreated: recNow, Frontier: rolelease.MaxCounter})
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

type markerPassOps struct {
	begin   func(key string, read rolelease.KeyRead, generation uint64, stream rolelease.MarkerCheckpointStream) (rolelease.MarkerCollectionCheckpoint, rolelease.Batch, error)
	advance func(key string, read rolelease.KeyRead, next rolelease.MarkerCollectionCheckpoint) (*rolelease.Batch, error)
}

func readMarkerKey(b *leasetest.Bucket, key string) rolelease.KeyRead {
	entry, found := b.Peek(key)
	return rolelease.KeyRead{Entry: entry, Found: found}
}

func applyMarkerCheckpoint(ctx context.Context, b *leasetest.Bucket, key string, batch rolelease.Batch, want rolelease.MarkerCollectionCheckpoint) error {
	sequence := b.LastSequence() + 1
	applied, err := b.Apply(ctx, batch)
	if err != nil || len(applied.Revisions) != 1 || applied.Revisions[0] != sequence {
		return fmt.Errorf("checkpoint apply = %+v, %v; want revision %d", applied, err, sequence)
	}
	entry, found := b.Peek(key)
	got, err := rolelease.DecodeMarkerCollectionCheckpoint(key, entry.Value)
	if !found || entry.Revision != sequence || err != nil || got != want {
		return fmt.Errorf("stored checkpoint at revision %d = %+v, %v; want %+v at %d", entry.Revision, got, err, want, sequence)
	}
	return nil
}

func checkMarkerBegin(ops markerPassOps, b *leasetest.Bucket, key string, generation uint64, stream rolelease.MarkerCheckpointStream, want rolelease.MarkerCollectionCheckpoint) error {
	read := readMarkerKey(b, key)
	got, batch, err := ops.begin(key, read, generation, stream)
	if err != nil || got != want || len(batch.Ops) != 1 {
		return fmt.Errorf("begin = %+v, %+v, %v; want %+v and one write", got, batch, err, want)
	}
	operation, revision := rolelease.OpCreate, uint64(0)
	if read.Found && !read.Entry.Deleted {
		operation, revision = rolelease.OpUpdate, read.Entry.Revision
	}
	op := batch.Ops[0]
	if batch.Bucket != want.Bucket || op.Key != key || op.Op != operation || op.Revision != revision {
		return fmt.Errorf("begin batch = %+v; want %s of %s in %s at revision %d", batch, operation, key, want.Bucket, revision)
	}
	return applyMarkerCheckpoint(context.Background(), b, key, batch, want)
}

func TestMarkerCheckpointPassStartsFromValidatedHistory(t *testing.T) {
	ctx := context.Background()
	const gen uint64 = 7
	key := rolelease.MarkersKey(gen)
	created := recAt(-2 * time.Hour)
	stream := rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: created, FirstSequence: 3, LastSequence: 12}
	checkpoint := rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.LeaseBucket, Generation: gen, StreamID: recStream, StreamCreated: created, Frontier: 3}
	real := markerPassOps{begin: rolelease.BeginMarkerCheckpoint, advance: rolelease.AdvanceMarkerCheckpoint}
	rows := []recRow[markerPassOps]{
		{"retained-frontier-always-writes", func(ops markerPassOps) error {
			for _, target := range []struct{ bucket, key string }{
				{rolelease.LeaseBucket, key},
				{rolelease.SuccessionBucket, rolelease.SuccessionMarkersKey},
			} {
				for _, tc := range []struct {
					name        string
					prior, want uint64
				}{
					{"missing", 0, 3},
					{"below-first", 2, 2},
					{"retained", 9, 9},
					{"equal-tail", 12, 12},
				} {
					b := leasetest.NewBucket(target.bucket, nil)
					want := checkpoint
					want.Bucket, want.Frontier = target.bucket, tc.want
					if tc.prior != 0 {
						value, err := rolelease.EncodeMarkerCollectionCheckpoint(target.key, want)
						if err != nil {
							return err
						}
						b.Put(target.key, value)
					}
					for range 2 {
						if err := checkMarkerBegin(ops, b, target.key, gen, stream, want); err != nil {
							return fmt.Errorf("%s/%s: %w", target.bucket, tc.name, err)
						}
					}
					read := readMarkerKey(b, target.key)
					if batch, err := ops.advance(target.key, read, want); err != nil || batch != nil {
						return fmt.Errorf("equal completed frontier writes %+v, %v", batch, err)
					}
					lower := want
					lower.Frontier--
					if batch, err := ops.advance(target.key, read, lower); err == nil || batch != nil {
						return fmt.Errorf("lower completed frontier writes %+v, %v", batch, err)
					}
				}
			}
			return nil
		}},
		{"unusable-identity-or-tail-resets", func(ops markerPassOps) error {
			for _, tc := range []struct {
				name, key, bucket string
				generation        uint64
				id                string
				created           time.Time
				frontier          uint64
			}{
				{"other-generation-on-succession", rolelease.SuccessionMarkersKey, rolelease.SuccessionBucket, 6, recStream, created, 10},
				{"other-stream-id", key, rolelease.LeaseBucket, gen, recOtherStream, created, 10},
				{"other-stream-created", key, rolelease.LeaseBucket, gen, recStream, recAt(-time.Hour), 10},
				{"frontier-above-tail", key, rolelease.LeaseBucket, gen, recStream, created, 13},
				{"frontier-above-tail-on-succession", rolelease.SuccessionMarkersKey, rolelease.SuccessionBucket, gen, recStream, created, 17},
			} {
				b := leasetest.NewBucket(tc.bucket, nil)
				prior := rolelease.MarkerCollectionCheckpoint{Bucket: tc.bucket, Generation: tc.generation, StreamID: tc.id, StreamCreated: tc.created, Frontier: tc.frontier}
				value, err := rolelease.EncodeMarkerCollectionCheckpoint(tc.key, prior)
				if err != nil {
					return err
				}
				b.Put(tc.key, value)
				want := checkpoint
				want.Bucket = tc.bucket
				if err := checkMarkerBegin(ops, b, tc.key, gen, stream, want); err != nil {
					return fmt.Errorf("%s: %w", tc.name, err)
				}
			}
			for _, frontier := range []uint64{10, 4} {
				b := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
				prior := checkpoint
				prior.Bucket, prior.Generation, prior.Frontier = rolelease.SuccessionBucket, 6, 10
				value, err := rolelease.EncodeMarkerCollectionCheckpoint(rolelease.SuccessionMarkersKey, prior)
				if err != nil {
					return err
				}
				b.Put(rolelease.SuccessionMarkersKey, value)
				next := prior
				next.Generation, next.Frontier = gen, frontier
				read := readMarkerKey(b, rolelease.SuccessionMarkersKey)
				batch, err := ops.advance(rolelease.SuccessionMarkersKey, read, next)
				if err != nil || batch == nil {
					return fmt.Errorf("advance across generations to %d = %+v, %v; want a write", frontier, batch, err)
				}
				if err := applyMarkerCheckpoint(ctx, b, rolelease.SuccessionMarkersKey, *batch, next); err != nil {
					return err
				}
			}
			return nil
		}},
		{"malformed-refuses-without-write", func(ops markerPassOps) error {
			wrong := checkpoint
			wrong.Generation = gen + 1
			wrongGeneration, err := rolelease.EncodeMarkerCollectionCheckpoint(rolelease.MarkersKey(gen+1), wrong)
			if err != nil {
				return err
			}
			for _, tc := range []struct {
				name, bucket, key string
				value             []byte
			}{
				{"corrupt-json", rolelease.LeaseBucket, key, []byte(`{"frontier":0}`)},
				{"key-body-generation-mismatch", rolelease.LeaseBucket, key, wrongGeneration},
				{"key-body-bucket-mismatch", rolelease.SuccessionBucket, rolelease.SuccessionMarkersKey, wrongGeneration},
				{"corrupt-succession", rolelease.SuccessionBucket, rolelease.SuccessionMarkersKey, []byte(`not-json`)},
			} {
				b := leasetest.NewBucket(tc.bucket, nil)
				revision := b.Put(tc.key, tc.value)
				got, batch, err := ops.begin(tc.key, readMarkerKey(b, tc.key), gen, stream)
				if err := recDecodeError(err, rolelease.KindMarkerCheckpoint); err != nil {
					return fmt.Errorf("%s: %w", tc.name, err)
				}
				if got != (rolelease.MarkerCollectionCheckpoint{}) || len(batch.Ops) != 0 || batch.Bucket != "" || len(batch.Kinds) != 0 || batch.Class != "" {
					return fmt.Errorf("%s returned checkpoint %+v and batch %+v beside refusal", tc.name, got, batch)
				}
				after, found := b.Peek(tc.key)
				if !found || after.Revision != revision || !bytes.Equal(after.Value, tc.value) {
					return fmt.Errorf("%s changed the malformed stored value", tc.name)
				}
			}
			return nil
		}},
		{"empty-ranges-and-stream-validation", func(ops markerPassOps) error {
			for _, tc := range []struct {
				name                     string
				first, last, prior, want uint64
			}{
				{"empty", 1, 0, 0, 1},
				{"empty-rewrite", 1, 0, 1, 1},
				{"empty-retained-missing", 5, 4, 0, 5},
				{"empty-retained-rewrite", 5, 4, 5, 5},
				{"empty-retained-below-first", 5, 4, 4, 4},
				{"maximum-sequences", rolelease.MaxCounter, rolelease.MaxCounter, 0, rolelease.MaxCounter},
				{"maximum-empty", rolelease.MaxCounter, rolelease.MaxCounter - 1, 0, rolelease.MaxCounter},
			} {
				b := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
				s := stream
				s.FirstSequence, s.LastSequence = tc.first, tc.last
				want := checkpoint
				want.Bucket, want.Frontier = rolelease.SuccessionBucket, tc.want
				if tc.prior != 0 {
					prior := want
					prior.Frontier = tc.prior
					value, err := rolelease.EncodeMarkerCollectionCheckpoint(rolelease.SuccessionMarkersKey, prior)
					if err != nil {
						return err
					}
					b.Put(rolelease.SuccessionMarkersKey, value)
				}
				if err := checkMarkerBegin(ops, b, rolelease.SuccessionMarkersKey, gen, s, want); err != nil {
					return fmt.Errorf("%s: %w", tc.name, err)
				}
			}
			for _, tc := range []struct {
				name, key  string
				generation uint64
				stream     rolelease.MarkerCheckpointStream
			}{
				{"zero-first-empty", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: created, FirstSequence: 0, LastSequence: 0}},
				{"zero-first-nonempty", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: created, FirstSequence: 0, LastSequence: 5}},
				{"first-past-empty-tail", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: created, FirstSequence: 2, LastSequence: 0}},
				{"first-past-tail", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: created, FirstSequence: 7, LastSequence: 5}},
				{"first-above-max", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: created, FirstSequence: rolelease.MaxCounter + 1, LastSequence: rolelease.MaxCounter}},
				{"last-above-max", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: created, FirstSequence: 1, LastSequence: rolelease.MaxCounter + 1}},
				{"bad-stream-id", key, gen, rolelease.MarkerCheckpointStream{StreamID: "NOT-HEX", StreamCreated: created, FirstSequence: 1, LastSequence: 0}},
				{"zero-created", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, FirstSequence: 1, LastSequence: 0}},
				{"created-before-range", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC), FirstSequence: 1, LastSequence: 0}},
				{"created-after-range", key, gen, rolelease.MarkerCheckpointStream{StreamID: recStream, StreamCreated: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), FirstSequence: 1, LastSequence: 0}},
				{"zero-generation", rolelease.SuccessionMarkersKey, 0, stream},
				{"generation-above-max", rolelease.SuccessionMarkersKey, 67108864, stream},
				{"key-generation-mismatch", key, gen + 1, stream},
				{"wrong-key-kind", rolelease.SuccessionCheckpointKey, gen, stream},
			} {
				got, batch, err := ops.begin(tc.key, rolelease.KeyRead{}, tc.generation, tc.stream)
				if err == nil || got != (rolelease.MarkerCollectionCheckpoint{}) || len(batch.Ops) != 0 || batch.Bucket != "" || len(batch.Kinds) != 0 || batch.Class != "" {
					return fmt.Errorf("%s returned %+v, %+v, %v; want refusal without checkpoint or batch", tc.name, got, batch, err)
				}
			}
			return nil
		}},
		{"store-full-lost-ack-and-revision-conflict", func(ops markerPassOps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			if err := checkMarkerBegin(ops, b, key, gen, stream, checkpoint); err != nil {
				return err
			}
			read := readMarkerKey(b, key)
			got, batch, err := ops.begin(key, read, gen, stream)
			if err != nil || got != checkpoint {
				return fmt.Errorf("begin rewrite = %+v, %v", got, err)
			}
			b.SetMaxBytes(b.StoredBytes())
			applied, err := b.Apply(ctx, batch)
			if !errors.Is(err, rolelease.ErrStoreFull) || len(applied.Revisions) != 0 {
				return fmt.Errorf("full-store begin apply = %+v, %v", applied, err)
			}
			after, found := b.Peek(key)
			if !found || after.Revision != read.Entry.Revision || !bytes.Equal(after.Value, read.Entry.Value) {
				return fmt.Errorf("full-store begin changed the prior checkpoint to %+v", after)
			}
			b.SetMaxBytes(0)
			b.LoseNextAnswer()
			applied, err = b.Apply(ctx, batch)
			if !errors.Is(err, rolelease.ErrAnswerLost) || len(applied.Revisions) != 0 {
				return fmt.Errorf("lost-ack begin apply = %+v, %v", applied, err)
			}
			after, found = b.Peek(key)
			decoded, err := rolelease.DecodeMarkerCollectionCheckpoint(key, after.Value)
			if !found || after.Revision != read.Entry.Revision+1 || err != nil || decoded != checkpoint {
				return fmt.Errorf("lost-ack begin stored %+v, %v at revision %d", decoded, err, after.Revision)
			}
			staleRead := readMarkerKey(b, key)
			_, staleBatch, err := ops.begin(key, staleRead, gen, stream)
			if err != nil {
				return err
			}
			winner := checkpoint
			winner.Frontier = 11
			advance, err := ops.advance(key, staleRead, winner)
			if err != nil || advance == nil {
				return fmt.Errorf("concurrent advance = %+v, %v", advance, err)
			}
			if err := applyMarkerCheckpoint(ctx, b, key, *advance, winner); err != nil {
				return err
			}
			won := readMarkerKey(b, key).Entry
			applied, err = b.Apply(ctx, staleBatch)
			if !errors.Is(err, rolelease.ErrConditionFailed) || len(applied.Revisions) != 0 {
				return fmt.Errorf("stale begin apply = %+v, %v", applied, err)
			}
			after, found = b.Peek(key)
			decoded, err = rolelease.DecodeMarkerCollectionCheckpoint(key, after.Value)
			if !found || after.Revision != won.Revision || !bytes.Equal(after.Value, won.Value) || err != nil || decoded != winner {
				return fmt.Errorf("stale begin changed the winner to %+v, %v at revision %d", decoded, err, after.Revision)
			}
			return nil
		}},
	}
	faults := []recFault[markerPassOps]{
		{"skip-unchanged-pass-start-write", "retained-frontier-always-writes", markerPassOps{
			begin: func(key string, read rolelease.KeyRead, generation uint64, s rolelease.MarkerCheckpointStream) (rolelease.MarkerCollectionCheckpoint, rolelease.Batch, error) {
				cp, batch, err := real.begin(key, read, generation, s)
				if err == nil && read.Found && !read.Entry.Deleted {
					if prior, err := rolelease.DecodeMarkerCollectionCheckpoint(key, read.Entry.Value); err == nil && prior == cp {
						batch = rolelease.Batch{}
					}
				}
				return cp, batch, err
			},
			advance: real.advance,
		}},
		{"ignore-above-tail-frontier", "unusable-identity-or-tail-resets", markerPassOps{
			begin: func(key string, read rolelease.KeyRead, generation uint64, s rolelease.MarkerCheckpointStream) (rolelease.MarkerCollectionCheckpoint, rolelease.Batch, error) {
				s.LastSequence = rolelease.MaxCounter
				return real.begin(key, read, generation, s)
			},
			advance: real.advance,
		}},
		{"ignore-generation-mismatch-in-advance", "unusable-identity-or-tail-resets", markerPassOps{
			begin: real.begin,
			advance: func(key string, read rolelease.KeyRead, next rolelease.MarkerCollectionCheckpoint) (*rolelease.Batch, error) {
				if prior, err := rolelease.DecodeMarkerCollectionCheckpoint(key, read.Entry.Value); err == nil {
					next.Generation = prior.Generation
				}
				return real.advance(key, read, next)
			},
		}},
		{"rewrite-malformed-checkpoint", "malformed-refuses-without-write", markerPassOps{
			begin: func(key string, read rolelease.KeyRead, generation uint64, s rolelease.MarkerCheckpointStream) (rolelease.MarkerCollectionCheckpoint, rolelease.Batch, error) {
				cp, batch, err := real.begin(key, read, generation, s)
				if errors.Is(err, rolelease.ErrMalformed) {
					cp, batch, err = real.begin(key, rolelease.KeyRead{}, generation, s)
					if err == nil {
						batch.Ops[0] = rolelease.UpdateOp(key, batch.Ops[0].Value, read.Entry.Revision)
					}
				}
				return cp, batch, err
			},
			advance: real.advance,
		}},
	}
	recRunRows(t, real, rows, faults)
}

func TestTheSweepWatermarkWaitsForAnUndecidedRole(t *testing.T) {
	type raise func(read rolelease.LeaseRead, through rolelease.StreamPosition) (*rolelease.Batch, error)
	through := rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: 5}
	rows := []recRow[raise]{{"marked-then-open", func(raise raise) error {
		return copyRun(func(_ context.Context, w *copyWorld) error {
			open := w.lease()
			w.closeAs("marked")
			held, refused := raise(w.read(), through)
			w.put(open)
			batch, err := raise(w.read(), through)
			return errors.Join(err, s2Expect(held == nil && errors.Is(refused, rolelease.ErrUndecided), "under an undecided mark the watermark rises with %+v, %v", held, refused),
				s2Expect(batch != nil, "once the role is open the watermark stays"))
		})
	}}}
	recRunRows(t, raise(rolelease.RaiseSweepWatermark), rows, []recFault[raise]{
		{"raise-under-an-undecided-mark", "marked-then-open", func(read rolelease.LeaseRead, through rolelease.StreamPosition) (*rolelease.Batch, error) {
			return rolelease.RaiseSweepWatermark(unmarkedRead(read), through)
		}},
	})
}

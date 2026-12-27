package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const oldPathNonce = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"

var oldPathStreams = rolelease.StreamIdentities{Lease: leaseStream, Mailbox: leaseStream2}

func servingAt(generation uint64) rolelease.Stamp {
	return rolelease.ServingStamp(generation, "token-1", oldPathNonce, oldPathStreams)
}

func movingAt(generation uint64) rolelease.Stamp {
	return rolelease.MovingStamp(generation, "token-1", oldPathStreams)
}

func stampValue(t testing.TB, stamp rolelease.Stamp) []byte {
	t.Helper()
	value, err := rolelease.EncodeStamp(stamp)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func confirmedAbsent(key string, upTo uint64) rolelease.LeaseRead {
	return rolelease.LeaseRead{Key: key, Absent: true, UpTo: upTo}
}

func readOf(entry rolelease.Entry) rolelease.LeaseRead {
	return rolelease.LeaseRead{Key: entry.Key, Found: true, Entry: entry}
}

func closingAt(t testing.TB, generation, revision uint64) rolelease.LeaseRead {
	t.Helper()
	value, err := rolelease.EncodeRebuiltClosed(rolelease.RebuiltClosed{Generation: generation})
	if err != nil {
		t.Fatal(err)
	}
	return readOf(rolelease.Entry{Key: rolelease.RebuiltClosedKey, Value: value, Revision: revision})
}

func stampAt(t testing.TB, stamp rolelease.Stamp, revision, upTo uint64) rolelease.LeaseRead {
	t.Helper()
	return readOf(rolelease.Entry{Key: rolelease.StampKey, Value: stampValue(t, stamp), Revision: revision, UpTo: upTo})
}

type oldPathRule func(rolelease.OldPathRead) rolelease.OldPath

func TestTheOldPathStaysClosedUntilARecoveryHasEnded(t *testing.T) {
	noKey, noStamp := confirmedAbsent(rolelease.RebuiltClosedKey, 40), confirmedAbsent(rolelease.StampKey, 41)
	serving := stampAt(t, servingAt(5), 30, 41)
	key := closingAt(t, 5, 20)
	garbled := func(read rolelease.LeaseRead) rolelease.LeaseRead {
		read.Entry.Value = []byte(`{"generation":`)
		return read
	}
	open := func(generation uint64) rolelease.OldPath { return rolelease.OldPath{Generation: generation} }
	closed := func(generation uint64) rolelease.OldPath {
		return rolelease.OldPath{Closed: true, Generation: generation}
	}
	answers := func(want rolelease.OldPath, reads ...rolelease.OldPathRead) func(oldPathRule) error {
		return func(decide oldPathRule) error {
			for n, read := range reads {
				if got := decide(read); got != want {
					return fmt.Errorf("read %d: the old path is %+v, want %+v", n, got, want)
				}
			}
			return nil
		}
	}
	deleted := func(key string) rolelease.LeaseRead {
		return readOf(rolelease.Entry{Key: key, Revision: 35, Deleted: true})
	}

	rows := []recRow[oldPathRule]{
		{"no-generation-has-begun", answers(open(0), rolelease.OldPathRead{Closing: noKey, Stamp: noStamp})},
		{"a-generation-serves", answers(open(5), rolelease.OldPathRead{Closing: noKey, Stamp: serving}, rolelease.OldPathRead{Closing: deleted(rolelease.RebuiltClosedKey), Stamp: serving})},
		{"the-first-generation-moves", answers(open(1), rolelease.OldPathRead{Closing: noKey, Stamp: stampAt(t, movingAt(1), 30, 41)})},
		{"a-later-generation-moves", answers(closed(2), rolelease.OldPathRead{Closing: noKey, Stamp: stampAt(t, movingAt(2), 30, 41)})},
		{"the-key-stands", answers(closed(5), rolelease.OldPathRead{Closing: key, Stamp: serving}, rolelease.OldPathRead{Closing: closingAt(t, 4, 20), Stamp: serving})},
		{"the-key-does-not-decode", answers(closed(5), rolelease.OldPathRead{Closing: garbled(key), Stamp: serving})},
		{"the-stamp-does-not-decode", answers(closed(0), rolelease.OldPathRead{Closing: noKey, Stamp: garbled(serving)})},
		{"an-absence-that-nobody-confirmed", answers(closed(5),
			rolelease.OldPathRead{Closing: rolelease.LeaseRead{Key: rolelease.RebuiltClosedKey}, Stamp: serving},
			rolelease.OldPathRead{Closing: rolelease.LeaseRead{Key: rolelease.RebuiltClosedKey, Unreadable: true}, Stamp: serving})},
		{"a-stamp-that-nobody-read", answers(closed(0),
			rolelease.OldPathRead{Closing: noKey, Stamp: rolelease.LeaseRead{Key: rolelease.StampKey}},
			rolelease.OldPathRead{Closing: noKey, Stamp: rolelease.LeaseRead{Key: rolelease.StampKey, Unreadable: true}},
			rolelease.OldPathRead{Closing: noKey})},
		{"a-deleted-stamp-shows-a-generation", answers(closed(0), rolelease.OldPathRead{Closing: noKey, Stamp: deleted(rolelease.StampKey)})},
		{"a-read-of-another-key", answers(closed(5), rolelease.OldPathRead{Closing: confirmedAbsent(rolelease.RebuiltKey(5), 40), Stamp: serving})},
		{"a-stamp-from-before-the-keys-absence", answers(closed(0),
			rolelease.OldPathRead{Closing: noKey, Stamp: stampAt(t, servingAt(5), 30, 39)},
			rolelease.OldPathRead{Closing: noKey, Stamp: confirmedAbsent(rolelease.StampKey, 39)})},
	}
	variant := func(change func(read rolelease.OldPathRead, path rolelease.OldPath) rolelease.OldPath) oldPathRule {
		return func(read rolelease.OldPathRead) rolelease.OldPath { return change(read, rolelease.DecideOldPath(read)) }
	}
	stampOf := func(read rolelease.OldPathRead) uint64 {
		stamp, _ := rolelease.DecodeStamp(rolelease.StampKey, read.Stamp.Entry.Value)
		return stamp.Generation
	}
	byStamp := variant(func(read rolelease.OldPathRead, _ rolelease.OldPath) rolelease.OldPath {
		return rolelease.DecideOldPath(rolelease.OldPathRead{Closing: noKey, Stamp: read.Stamp})
	})
	byKey := variant(func(read rolelease.OldPathRead, path rolelease.OldPath) rolelease.OldPath {
		return rolelease.OldPath{Closed: read.Closing.Found, Generation: stampOf(read)}
	})
	recRunRows[oldPathRule](t, rolelease.DecideOldPath, rows, []recFault[oldPathRule]{
		{"go-by-the-stamp-alone", "the-key-stands", byStamp},
		{"open-over-a-key-that-does-not-decode", "the-key-does-not-decode", byStamp},
		{"take-a-plain-not-found-for-an-absent-key", "an-absence-that-nobody-confirmed", byKey},
		{"take-another-keys-absence", "a-read-of-another-key", byKey},
		{"go-by-the-key-alone", "a-later-generation-moves", byKey},
		{"close-for-each-move", "the-first-generation-moves", variant(func(read rolelease.OldPathRead, path rolelease.OldPath) rolelease.OldPath {
			path.Closed = path.Closed || strings.Contains(string(read.Stamp.Entry.Value), "moving")
			return path
		})},
		{"open-over-a-stamp-that-does-not-decode", "the-stamp-does-not-decode", byKey},
		{"take-an-unread-stamp-for-no-generation", "a-stamp-that-nobody-read", byKey},
		{"take-a-deleted-stamp-for-no-generation", "a-deleted-stamp-shows-a-generation", byKey},
		{"take-a-stamp-of-any-age", "a-stamp-from-before-the-keys-absence", variant(func(read rolelease.OldPathRead, _ rolelease.OldPath) rolelease.OldPath {
			read.Closing.UpTo = 0
			return rolelease.DecideOldPath(read)
		})},
		{"close-a-stack-with-no-generation", "no-generation-has-begun", variant(func(read rolelease.OldPathRead, path rolelease.OldPath) rolelease.OldPath {
			path.Closed = path.Closed || path.Generation == 0
			return path
		})},
		{"take-a-purged-key-for-a-standing-one", "a-generation-serves", byKey},
	})
}

type openingRule func(object rolelease.GenerationCopy, stamp rolelease.KeyRead, closing rolelease.LeaseRead) (*rolelease.Purge, bool, error)

func TestAStartOpensTheOldPathByTheKeyThatItRead(t *testing.T) {
	ctx := context.Background()
	objectOf := func(state rolelease.GenerationState, stamp rolelease.Stamp) rolelease.GenerationCopy {
		body := rolelease.GenerationBody{Generation: stamp.Generation, RecoveryID: "advance-5", State: state}
		if state == rolelease.GenerationServing {
			text := stamp.String()
			body.Stamp = &text
		}
		return rolelease.GenerationCopy{Body: body, Token: "token-2"}
	}
	serves := objectOf(rolelease.GenerationServing, servingAt(5))
	held := func(stamp rolelease.Stamp) rolelease.KeyRead {
		return rolelease.KeyRead{Found: true, Entry: rolelease.Entry{Key: rolelease.StampKey, Value: stampValue(t, stamp), Revision: 30}}
	}
	gone := confirmedAbsent(rolelease.RebuiltClosedKey, 50)
	step := func(rule openingRule, object rolelease.GenerationCopy, stamp rolelease.KeyRead, closing rolelease.LeaseRead, purges, ready bool, want error) error {
		purge, done, err := rule(object, stamp, closing)
		if (purge != nil) != purges || done != ready || !errors.Is(err, want) || want == nil && err != nil {
			return fmt.Errorf("the start answers purge %+v, ready %t, %v; want a purge %t, ready %t, %v", purge, done, err, purges, ready, want)
		}
		return nil
	}

	rows := []recRow[openingRule]{
		{"purge-then-ready", func(rule openingRule) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, leasetest.NewJournal())
			b.Skip(20)
			closing := closingAt(t, 5, 0)
			closing.Entry.Revision = b.Put(rolelease.RebuiltClosedKey, closing.Entry.Value)
			purge, ready, err := rule(serves, held(servingAt(5)), closing)
			switch {
			case err != nil || ready || purge == nil:
				return fmt.Errorf("over the standing key the start answers %+v, ready %t, %v; want its purge and not ready", purge, ready, err)
			case purge.Bucket != rolelease.LeaseBucket || purge.Key != rolelease.RebuiltClosedKey || purge.Through != closing.Entry.Revision:
				return fmt.Errorf("the purge is %+v, want the key through %d", purge, closing.Entry.Revision)
			}
			later := b.Put(rolelease.RebuiltClosedKey, closing.Entry.Value)
			if err := b.Purge(ctx, *purge); err != nil {
				return err
			}
			if entry, ok := b.Peek(rolelease.RebuiltClosedKey); !ok || entry.Revision != later {
				return fmt.Errorf("the purge through %d took the put at %d", purge.Through, later)
			}
			closing.Entry.Revision = later
			if purge, _, err = rule(serves, held(servingAt(5)), closing); err != nil || purge == nil {
				return fmt.Errorf("the second purge: %+v, %w", purge, err)
			}
			if err := b.Purge(ctx, *purge); err != nil {
				return err
			}
			if absent, err := b.Absent(ctx, rolelease.RebuiltClosedKey); err != nil || !absent {
				return fmt.Errorf("after its purge the key is absent %t, %v", absent, err)
			}
			return step(rule, serves, held(servingAt(5)), gone, false, true, nil)
		}},
		{"a-key-of-an-earlier-generation", func(rule openingRule) error {
			return step(rule, serves, held(servingAt(5)), closingAt(t, 4, 40), true, false, nil)
		}},
		{"a-key-of-a-later-generation", func(rule openingRule) error {
			return step(rule, serves, held(servingAt(5)), closingAt(t, 6, 40), false, false, nil)
		}},
		{"a-moving-object", func(rule openingRule) error {
			moving := objectOf(rolelease.GenerationMoving, movingAt(5))
			return errors.Join(step(rule, moving, held(movingAt(5)), closingAt(t, 5, 40), false, false, nil), step(rule, moving, held(movingAt(5)), gone, false, false, nil))
		}},
		{"a-stamp-that-is-not-the-objects", func(rule openingRule) error {
			for _, stamp := range []rolelease.KeyRead{held(servingAt(6)), held(movingAt(5)), {}} {
				if err := errors.Join(step(rule, serves, stamp, closingAt(t, 5, 40), false, false, nil), step(rule, serves, stamp, gone, false, false, nil)); err != nil {
					return err
				}
			}
			return nil
		}},
		{"an-absence-that-nobody-confirmed", func(rule openingRule) error {
			return errors.Join(
				step(rule, serves, held(servingAt(5)), rolelease.LeaseRead{Key: rolelease.RebuiltClosedKey}, false, false, rolelease.ErrAbsenceUnconfirmed),
				step(rule, serves, held(servingAt(5)), rolelease.LeaseRead{Key: rolelease.RebuiltClosedKey, Unreadable: true}, false, false, rolelease.ErrUnreadableSubject),
				step(rule, serves, held(servingAt(5)), confirmedAbsent(rolelease.RebuiltKey(5), 50), false, false, rolelease.ErrInvalidRequest))
		}},
		{"a-key-that-does-not-decode", func(rule openingRule) error {
			closing := closingAt(t, 5, 40)
			closing.Entry.Value = []byte(`{"generation":"5"}`)
			return step(rule, serves, held(servingAt(5)), closing, false, false, rolelease.ErrMalformed)
		}},
	}
	after := func(change func(object rolelease.GenerationCopy, stamp rolelease.KeyRead, closing rolelease.LeaseRead, purge *rolelease.Purge, ready bool, err error) (*rolelease.Purge, bool, error)) openingRule {
		return func(object rolelease.GenerationCopy, stamp rolelease.KeyRead, closing rolelease.LeaseRead) (*rolelease.Purge, bool, error) {
			purge, ready, err := rolelease.DecideOpening(object, stamp, closing)
			return change(object, stamp, closing, purge, ready, err)
		}
	}
	always := after(func(_ rolelease.GenerationCopy, _ rolelease.KeyRead, closing rolelease.LeaseRead, purge *rolelease.Purge, ready bool, err error) (*rolelease.Purge, bool, error) {
		if closing.Found {
			return &rolelease.Purge{Bucket: rolelease.LeaseBucket, Key: closing.Key, Through: closing.Entry.Revision}, false, nil
		}
		return nil, true, nil
	})
	recRunRows[openingRule](t, rolelease.DecideOpening, rows, []recFault[openingRule]{
		{"purge-without-comparing-the-generations", "a-key-of-a-later-generation", always},
		{"purge-only-the-keys-own-generation", "a-key-of-an-earlier-generation", after(func(object rolelease.GenerationCopy, _ rolelease.KeyRead, closing rolelease.LeaseRead, purge *rolelease.Purge, ready bool, err error) (*rolelease.Purge, bool, error) {
			if record, _ := rolelease.DecodeRebuiltClosed(closing.Key, closing.Entry.Value); record.Generation != object.Body.Generation {
				return nil, ready, err
			}
			return purge, ready, err
		})},
		{"open-while-the-object-moves", "a-moving-object", always},
		{"open-under-another-stamp", "a-stamp-that-is-not-the-objects", always},
		{"purge-every-version-of-the-key", "purge-then-ready", after(func(_ rolelease.GenerationCopy, _ rolelease.KeyRead, _ rolelease.LeaseRead, purge *rolelease.Purge, ready bool, err error) (*rolelease.Purge, bool, error) {
			if purge != nil {
				purge.Through = rolelease.MaxCounter
			}
			return purge, ready, err
		})},
		{"ready-with-the-purge-under-way", "purge-then-ready", after(func(_ rolelease.GenerationCopy, _ rolelease.KeyRead, _ rolelease.LeaseRead, purge *rolelease.Purge, ready bool, err error) (*rolelease.Purge, bool, error) {
			return purge, ready || purge != nil, err
		})},
		{"ready-on-a-plain-not-found", "an-absence-that-nobody-confirmed", always},
		{"purge-a-key-that-does-not-decode", "a-key-that-does-not-decode", always},
	})
}

func TestTheClosingKeysCodecIsStrict(t *testing.T) {
	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindRebuiltClosed}
		value, err := rolelease.EncodeRebuiltClosed(rolelease.RebuiltClosed{Generation: 5})
		vectors.valid("closed", rolelease.RebuiltClosedKey, value, err)
		largest, err := rolelease.EncodeRebuiltClosed(rolelease.RebuiltClosed{Generation: rolelease.MaxGeneration})
		vectors.valid("largest-generation", rolelease.RebuiltClosedKey, largest, err)
		vectors.malformed("empty", rolelease.RebuiltClosedKey, "")
		vectors.malformed("not-json", rolelease.RebuiltClosedKey, `{"generation":5`)
		vectors.malformed("no-generation", rolelease.RebuiltClosedKey, `{}`)
		vectors.malformed("generation-zero", rolelease.RebuiltClosedKey, `{"generation":0}`)
		vectors.malformed("generation-above-the-bound", rolelease.RebuiltClosedKey, `{"generation":67108864}`)
		vectors.malformed("generation-as-text", rolelease.RebuiltClosedKey, `{"generation":"5"}`)
		vectors.malformed("null-generation", rolelease.RebuiltClosedKey, `{"generation":null}`)
		vectors.malformed("unknown-member", rolelease.RebuiltClosedKey, `{"generation":5,"checked_at":"2026-12-24T17:33:01.762298000Z"}`)
		vectors.malformed("text-after-the-value", rolelease.RebuiltClosedKey, `{"generation":5} {}`)
		vectors.malformed("a-gates-key", rolelease.RebuiltKey(5), `{"generation":5}`)
		recCheckVectors(t, vectors, func(key string, value []byte) ([]byte, error) {
			record, err := rolelease.DecodeRebuiltClosed(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeRebuiltClosed(record)
		})
		for _, generation := range []uint64{0, rolelease.MaxGeneration + 1} {
			if _, err := rolelease.EncodeRebuiltClosed(rolelease.RebuiltClosed{Generation: generation}); recDecodeError(err, rolelease.KindRebuiltClosed) != nil {
				t.Errorf("a closing key of generation %d encodes: %v", generation, err)
			}
		}
	})
}

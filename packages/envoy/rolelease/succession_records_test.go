package rolelease_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type successionCodec struct {
	encodeCheckpoint func(key string, c rolelease.SuccessionCheckpoint) ([]byte, error)
	decodeCheckpoint func(key string, data []byte) (rolelease.SuccessionCheckpoint, error)
	decodeLink       func(key string, data []byte) (rolelease.SuccessionLink, error)
	mode             func(value []byte, found bool, now time.Time) rolelease.SuccessionMode
}

func TestSuccessionLinkAndCheckpointCodecsAreStrict(t *testing.T) {
	real := successionCodec{
		encodeCheckpoint: rolelease.EncodeSuccessionCheckpoint,
		decodeCheckpoint: rolelease.DecodeSuccessionCheckpoint,
		decodeLink:       rolelease.DecodeSuccessionLink,
		mode:             rolelease.DecideSuccessionMode,
	}
	linkKey := rolelease.SuccessionLinkKey("ses_successor", "ses_predecessor")
	link := rolelease.SuccessionLink{Successor: "ses_successor", Predecessor: "ses_predecessor", CreatedAt: recNow, End: recNow.Add(rolelease.SessionCopyTTL)}
	linkValue, err := rolelease.EncodeSuccessionLink(linkKey, link)
	if err != nil {
		t.Fatal(err)
	}
	replaced := link
	replaced.FirstCreatedAt, replaced.PriorEnd = recAt(-100*time.Hour), recAt(-28*time.Hour)
	replaced.RowUntil, replaced.Final = link.End.Add(rolelease.SessionCopyTTL), true
	replacedValue, err := rolelease.EncodeSuccessionLink(linkKey, replaced)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := rolelease.SuccessionCheckpoint{CoveredThrough: recAt(-10 * time.Minute), CompletedAt: recAt(-2 * time.Minute)}
	checkpointValue, err := rolelease.EncodeSuccessionCheckpoint(rolelease.SuccessionCheckpointKey, checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	malformedCheckpoint := recSet(t, checkpointValue, "covered_through", "2026-12-24T17:33:01Z")
	oldCheckpoint, err := rolelease.EncodeSuccessionCheckpoint(rolelease.SuccessionCheckpointKey, rolelease.SuccessionCheckpoint{CoveredThrough: recAt(-73 * time.Hour), CompletedAt: recAt(-72 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	rows := []recRow[successionCodec]{
		{"link-round-trip", func(codec successionCodec) error {
			decoded, err := codec.decodeLink(linkKey, linkValue)
			if err != nil || decoded != link {
				return fmt.Errorf("the link decodes as %+v, %v; want %+v", decoded, err, link)
			}
			if decoded, err := codec.decodeLink(linkKey, replacedValue); err != nil || decoded != replaced {
				return fmt.Errorf("a link in place of an ended one decodes as %+v, %v; want %+v", decoded, err, replaced)
			}
			for name, value := range map[string][]byte{
				"another successor than its key": recSet(t, linkValue, "successor", "ses_other"),
				"an end before its creation":     recSet(t, linkValue, "end", rolelease.FormatFixedTime(recAt(-time.Second))),
				"no creation time":               recSet(t, linkValue, "created_at", recDelete),
				"an unknown member":              recSet(t, linkValue, "principal", "p"),
			} {
				if _, err := codec.decodeLink(linkKey, value); recDecodeError(err, rolelease.KindSuccessionLink) != nil {
					return fmt.Errorf("a link with %s: %v", name, recDecodeError(err, rolelease.KindSuccessionLink))
				}
			}
			return nil
		}},
		{"checkpoint-round-trip", func(codec successionCodec) error {
			data, err := codec.encodeCheckpoint(rolelease.SuccessionCheckpointKey, checkpoint)
			if err != nil {
				return err
			}
			decoded, err := codec.decodeCheckpoint(rolelease.SuccessionCheckpointKey, data)
			if err != nil || decoded != checkpoint {
				return fmt.Errorf("the checkpoint decodes as %+v, %v; want coverage and completion apart, %+v", decoded, err, checkpoint)
			}
			if _, err := codec.decodeCheckpoint(rolelease.SuccessionCheckpointKey, recSet(t, data, "covered_through", rolelease.FormatFixedTime(recNow))); recDecodeError(err, rolelease.KindSuccessionCheckpoint) != nil {
				return fmt.Errorf("a coverage after its completion: %v", recDecodeError(err, rolelease.KindSuccessionCheckpoint))
			}
			return nil
		}},
		{"malformed-checkpoint-selects-fallback", func(codec successionCodec) error {
			for name, read := range map[string]struct {
				value []byte
				found bool
				want  rolelease.SuccessionMode
			}{
				"a fresh checkpoint":     {checkpointValue, true, rolelease.SuccessionExact},
				"no checkpoint":          {nil, false, rolelease.SuccessionRetainedOnly},
				"a malformed checkpoint": {malformedCheckpoint, true, rolelease.SuccessionRetainedOnly},
				"an empty checkpoint":    {[]byte{}, true, rolelease.SuccessionRetainedOnly},
				"a link's value":         {linkValue, true, rolelease.SuccessionRetainedOnly},
				"an old checkpoint":      {oldCheckpoint, true, rolelease.SuccessionRetainedOnly},
			} {
				if got := codec.mode(read.value, read.found, recNow); got != read.want {
					return fmt.Errorf("%s selects %s, want %s", name, got, read.want)
				}
			}
			return nil
		}},
		{"distinct-keys", func(codec successionCodec) error {
			if _, err := codec.decodeCheckpoint(linkKey, checkpointValue); recDecodeError(err, rolelease.KindSuccessionCheckpoint) != nil {
				return fmt.Errorf("a checkpoint at a link key: %v", recDecodeError(err, rolelease.KindSuccessionCheckpoint))
			}
			if _, err := codec.decodeCheckpoint(recSuccessionMarkersKey, checkpointValue); recDecodeError(err, rolelease.KindSuccessionCheckpoint) != nil {
				return fmt.Errorf("a checkpoint at the collection checkpoint's key: %v", recDecodeError(err, rolelease.KindSuccessionCheckpoint))
			}
			if _, err := codec.decodeCheckpoint(rolelease.SuccessionCheckpointKey, linkValue); recDecodeError(err, rolelease.KindSuccessionCheckpoint) != nil {
				return fmt.Errorf("a link's value at the checkpoint key: %v", recDecodeError(err, rolelease.KindSuccessionCheckpoint))
			}
			if _, err := codec.decodeLink(rolelease.SuccessionCheckpointKey, linkValue); recDecodeError(err, rolelease.KindSuccessionLink) != nil {
				return fmt.Errorf("a link at the checkpoint key: %v", recDecodeError(err, rolelease.KindSuccessionLink))
			}
			return nil
		}},
	}
	faults := []recFault[successionCodec]{
		{"forget-the-first-of-two-links", "link-round-trip", successionCodec{
			encodeCheckpoint: real.encodeCheckpoint, decodeCheckpoint: real.decodeCheckpoint, mode: real.mode,
			decodeLink: func(key string, data []byte) (rolelease.SuccessionLink, error) {
				decoded, err := rolelease.DecodeSuccessionLink(key, data)
				decoded.FirstCreatedAt = time.Time{}
				return decoded, err
			},
		}},
		{"collapse-coverage-and-completion", "checkpoint-round-trip", successionCodec{
			encodeCheckpoint: func(key string, c rolelease.SuccessionCheckpoint) ([]byte, error) {
				c.CoveredThrough = c.CompletedAt
				return rolelease.EncodeSuccessionCheckpoint(key, c)
			},
			decodeCheckpoint: real.decodeCheckpoint, decodeLink: real.decodeLink, mode: real.mode,
		}},
		{"malformed-checkpoint-as-fresh-coverage", "malformed-checkpoint-selects-fallback", successionCodec{
			encodeCheckpoint: real.encodeCheckpoint, decodeCheckpoint: real.decodeCheckpoint, decodeLink: real.decodeLink,
			mode: func(value []byte, found bool, now time.Time) rolelease.SuccessionMode {
				if _, err := rolelease.DecodeSuccessionCheckpoint(rolelease.SuccessionCheckpointKey, value); found && err != nil {
					return rolelease.SuccessionExact
				}
				return rolelease.DecideSuccessionMode(value, found, now)
			},
		}},
		{"decode-link-key-as-checkpoint", "distinct-keys", successionCodec{
			encodeCheckpoint: real.encodeCheckpoint, decodeLink: real.decodeLink, mode: real.mode,
			decodeCheckpoint: func(_ string, data []byte) (rolelease.SuccessionCheckpoint, error) {
				return rolelease.DecodeSuccessionCheckpoint(rolelease.SuccessionCheckpointKey, data)
			},
		}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		longSuccessor, longPredecessor := strings.Repeat("s", native.NativeSessionIDMaxBytes), strings.Repeat("p", native.NativeSessionIDMaxBytes)
		longestKey := rolelease.SuccessionLinkKey(longSuccessor, longPredecessor)
		links := recVectors{Kind: rolelease.KindSuccessionLink}
		links.valid("new-link", linkKey, linkValue, nil)
		links.valid("in-place-of-an-ended-link", linkKey, replacedValue, nil)
		open := link
		open.RowUntil = link.End
		openValue, err := rolelease.EncodeSuccessionLink(linkKey, open)
		links.valid("ended-while-a-link-is-owed", linkKey, openValue, err)
		longest, err := rolelease.EncodeSuccessionLink(longestKey, rolelease.SuccessionLink{
			Successor: longSuccessor, Predecessor: longPredecessor, CreatedAt: recNow, End: recAt(240 * time.Hour),
			FirstCreatedAt: recAt(-100 * time.Hour), PriorEnd: recNow, RowUntil: recAt(312 * time.Hour), Final: true,
		})
		links.valid("longest", longestKey, longest, err)
		links.malformed("successor-mismatch", linkKey, string(recSet(t, linkValue, "successor", "ses_other")))
		links.malformed("end-before-creation", linkKey, string(recSet(t, linkValue, "end", rolelease.FormatFixedTime(recAt(-time.Second)))))
		links.malformed("no-end", linkKey, string(recSet(t, linkValue, "end", recDelete)))
		links.malformed("unknown-member", linkKey, string(recSet(t, linkValue, "principal", "p")))
		links.malformed("first-creation-with-no-prior-end", linkKey, string(recSet(t, replacedValue, "prior_end", recDelete)))
		links.malformed("prior-end-with-no-first-creation", linkKey, string(recSet(t, replacedValue, "first_created_at", recDelete)))
		links.malformed("prior-end-before-the-first-creation", linkKey, string(recSet(t, replacedValue, "prior_end", rolelease.FormatFixedTime(recAt(-101*time.Hour)))))
		links.malformed("prior-end-after-the-creation", linkKey, string(recSet(t, replacedValue, "prior_end", rolelease.FormatFixedTime(recAt(time.Second)))))
		links.malformed("row-that-leaves-before-the-end", linkKey, string(recSet(t, replacedValue, "row_until", rolelease.FormatFixedTime(recNow))))
		links.malformed("final-with-no-row", linkKey, string(recSet(t, replacedValue, "row_until", recDelete)))
		links.malformed("final-of-false", linkKey, string(recSet(t, replacedValue, "final", false)))
		links.malformed("first-creation-in-seconds", linkKey, string(recSet(t, replacedValue, "first_created_at", "2026-12-20T17:33:01Z")))
		links.malformed("checkpoint-value", linkKey, string(checkpointValue))
		links.malformed("checkpoint-key", rolelease.SuccessionCheckpointKey, string(linkValue))
		links.malformed("key-with-a-dotted-session", "link.ses.a.b", string(linkValue))
		links.malformed("empty", linkKey, "")
		recCheckVectors(t, links, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodeSuccessionLink(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeSuccessionLink(key, decoded)
		})
		checkpoints := recVectors{Kind: rolelease.KindSuccessionCheckpoint}
		checkpoints.valid("fresh", rolelease.SuccessionCheckpointKey, checkpointValue, nil)
		checkpoints.valid("old", rolelease.SuccessionCheckpointKey, oldCheckpoint, nil)
		checkpoints.malformed("coverage-not-rfc3339-nanoseconds", rolelease.SuccessionCheckpointKey, string(malformedCheckpoint))
		checkpoints.malformed("coverage-after-completion", rolelease.SuccessionCheckpointKey, string(recSet(t, checkpointValue, "covered_through", rolelease.FormatFixedTime(recNow))))
		checkpoints.malformed("no-completion", rolelease.SuccessionCheckpointKey, string(recSet(t, checkpointValue, "completed_at", recDelete)))
		checkpoints.malformed("other-kind", rolelease.SuccessionCheckpointKey, string(recSet(t, checkpointValue, "kind", "marker_collection_checkpoint")))
		checkpoints.malformed("other-version", rolelease.SuccessionCheckpointKey, string(recSet(t, checkpointValue, "version", 2)))
		checkpoints.malformed("link-value", rolelease.SuccessionCheckpointKey, string(linkValue))
		checkpoints.malformed("collection-checkpoint-key", recSuccessionMarkersKey, string(checkpointValue))
		checkpoints.malformed("empty", rolelease.SuccessionCheckpointKey, "")
		recCheckVectors(t, checkpoints, func(key string, value []byte) ([]byte, error) {
			decoded, err := rolelease.DecodeSuccessionCheckpoint(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeSuccessionCheckpoint(key, decoded)
		})
	})
}

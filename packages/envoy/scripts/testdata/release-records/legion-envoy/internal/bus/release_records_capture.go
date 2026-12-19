package bus

import (
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/releaserecordtest"
	"github.com/sjawhar/envoy/listenerwire"
)

// ReleaseRecords is this release's expiry notice and the configuration it creates the stream with,
// each written and read with this package's own types, for capture-release-records.sh, which
// copies this file into the release's tree beside the capture program. Its cases carry the names
// the head's test reads (internal/bus/release_records_test.go).
func ReleaseRecords() []releaserecordtest.Record {
	return []releaserecordtest.Record{
		{Package: "internal/bus", Name: "kept-copy-expiry", Write: releaseRecordsExpiryNotices, Read: releaseRecordsReadExpiryNotice},
		{Package: "internal/bus", Name: "stream-config", Write: releaseRecordsStreamConfig},
	}
}

// releaseRecordsReadExpiryNotice is how this release's outbox takes a notice: decoded, and judged
// by its kind.
func releaseRecordsReadExpiryNotice(_ string, data []byte) (any, map[string]any, error) {
	var notice KeptCopyExpiry
	if err := json.Unmarshal(data, &notice); err != nil {
		return nil, nil, err
	}
	return notice, map[string]any{"copy_kind": notice.CopyKind()}, nil
}

// releaseRecordsExpiryNotices are this release's notices of an outbox copy, of a copy of Dispatch's
// delivery of a post whose forward no walk confirmed, of a copy kept for a time Dispatch chose, and
// an outbox copy's notice that carries a field of a later release.
func releaseRecordsExpiryNotices() ([]releaserecordtest.WrittenCase, error) {
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: "9b8c7d6e-5f4a-4b3c-8d2e-1f0a9b8c7d6e"}
	outbox := KeptCopyExpiry{
		EventID:       "evt-release-outbox",
		SourceEventID: "4343",
		Role:          "lead-reviewer",
		Attempt:       1,
		DedupeKey:     "dispatch-4343",
		Sequence:      27,
		KeptAt:        1796845400000,
		DroppedAt:     1796845700000,
	}
	cases := []struct {
		name   string
		notice KeptCopyExpiry
	}{
		{"outbox-copy", outbox},
		{"dispatch-delivery", KeptCopyExpiry{
			EventID:            "evt-release-delivery",
			SourceEventID:      DispatchPostEventID(post),
			Role:               "lead-reviewer",
			Attempt:            3,
			DedupeKey:          PublishDedupePrefix + post.ID,
			Sequence:           28,
			KeptAt:             1796845400000,
			DroppedAt:          1796845700000,
			ForwardUnconfirmed: true,
		}},
		{"dispatch-kept", KeptCopyExpiry{
			EventID:       "evt-release-kept",
			SourceEventID: "src-release-kept",
			Role:          "lead-reviewer",
			Attempt:       1,
			DedupeKey:     "dispatch-send-release",
			Sequence:      29,
			KeptAt:        1796845400000,
			DroppedAt:     1796845700000,
			KeepFor:       "2h0m0s",
		}},
		{"unknown-field", outbox},
	}
	written := make([]releaserecordtest.WrittenCase, 0, len(cases))
	for _, c := range cases {
		data, err := json.Marshal(c.notice)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", c.name, err)
		}
		if c.name == "unknown-field" {
			if data, err = releaserecordtest.WithUnknownField(data); err != nil {
				return nil, err
			}
		}
		writtenCase, err := releaserecordtest.NewCase(c.name, KeptExpiredSubject(c.notice.Role), data, c.notice, releaseRecordsReadExpiryNotice)
		if err != nil {
			return nil, err
		}
		written = append(written, writtenCase)
	}
	return written, nil
}

// releaseRecordsReadStreamConfig is how this release takes a deployed stream's configuration, with
// the generation and the identity its metadata holds under this release's keys.
func releaseRecordsReadStreamConfig(_ string, data []byte) (any, map[string]any, error) {
	var config nats.StreamConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, nil, err
	}
	return config, map[string]any{
		"generation": MetadataGeneration(config.Metadata, streamGenerationKey),
		"stream_id":  config.Metadata[StreamIDMetadataKey],
	}, nil
}

// releaseRecordsStreamConfig is the configuration this release's start creates the stream with
// (ensureStreamWithConfig): its compiled configuration, this release's generation stamped on it
// and an identity drawn for it, here a fixed one.
func releaseRecordsStreamConfig() ([]releaserecordtest.WrittenCase, error) {
	created := *streamCfg
	created.Metadata = stampGeneration(streamCfg.Metadata)
	created.Metadata[StreamIDMetadataKey] = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	data, err := json.Marshal(created)
	if err != nil {
		return nil, err
	}
	writtenCase, err := releaserecordtest.NewCase("created", Stream, data, created, releaseRecordsReadStreamConfig)
	if err != nil {
		return nil, err
	}
	return []releaserecordtest.WrittenCase{writtenCase}, nil
}

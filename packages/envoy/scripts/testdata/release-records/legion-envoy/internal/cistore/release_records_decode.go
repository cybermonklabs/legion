//go:build !release_records_decode_exported

package cistore

import "github.com/sjawhar/envoy/internal/kvwatch"

// releaseRecordsDecodeState is how this release's store decodes a stored CI record: decodeState,
// before the store exported it as DecodeState. capture-release-records.sh builds with the tag
// release_records_decode_exported where the release declares DecodeState
// (release_records_decode_exported.go).
func releaseRecordsDecodeState(entry kvwatch.Entry) (State, bool, error) {
	return decodeState(entry)
}

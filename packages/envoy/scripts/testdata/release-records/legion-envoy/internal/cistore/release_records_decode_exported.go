//go:build release_records_decode_exported

package cistore

import "github.com/sjawhar/envoy/internal/kvwatch"

// releaseRecordsDecodeState is how this release's store decodes a stored CI record: DecodeState,
// which a release declares once the store exported it (capture-release-records.sh then builds
// with the tag release_records_decode_exported).
func releaseRecordsDecodeState(entry kvwatch.Entry) (State, bool, error) {
	return DecodeState(entry)
}

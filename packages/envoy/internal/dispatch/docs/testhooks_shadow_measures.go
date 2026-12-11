package docs

import (
	"encoding/json"
	"strconv"
)

// The test hook of the shadows' departure path (shadow.go, dispatch://INFRA-7453, the plan's
// section 7): how many window classes this service stored as their rooms' observers recorded
// them, by the cause each measure took that path for. docs/folded_prefix_test.go reads it by
// reflection, so no file of that test names a symbol only the head has.

// ShadowMeasureCausesForTest is how many window classes this service's shadow measures stored
// through the departure path - the class its room's own update observer recorded, which is what
// a measure with no state left to measure on stores - by the cause each took it for, as JSON:
//
//	{"prefix folded": 1}
//
// The causes are shadowCausePrefixFolded, shadowCauseRebuildFailed and shadowCauseReleased, and
// one no measure took is left out. A failure to encode them is answered as the one entry naming
// it, so a caller reads the failure rather than an empty count.
//
// dispatch://INFRA-7385 will move this package's test hooks under `//go:build testhooks` with
// no-op twins.
func (s *Service) ShadowMeasureCausesForTest() []byte {
	encoded, err := json.Marshal(s.shadowMeasures.byCause())
	if err != nil {
		return []byte(`{` + strconv.Quote("encode the shadow measure causes: "+err.Error()) + `: 1}`)
	}
	return encoded
}

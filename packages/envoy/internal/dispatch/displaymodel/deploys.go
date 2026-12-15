package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Deploy is one recorded build of one deployed program. RunAttempt is the attempt of the run whose
// production job passed (delivery.RecordProductionDeploys), which need not be the run's latest; a
// nil RunAttempt means that GitHub has not supplied it, not attempt one. Route records have no run.
// Generation, ImageDigest and ConfigFingerprint are what a deploy's sender gave of the roll, each
// absent where it gave none: a deploy that names a generation is keyed by its program and its
// generation (delivery.RecordDeploy).
type Deploy struct {
	ID                int64       `json:"id"`
	Repo              string      `json:"repo"`
	Program           string      `json:"program"`
	Commit            string      `json:"commit"`
	DeployedAt        time.Time   `json:"deployed_at"`
	Source            string      `json:"source" enum:"delivery_run,route"`
	RunID             *int64      `json:"run_id,omitempty"`
	RunAttempt        *int        `json:"run_attempt"`
	URL               string      `json:"url"`
	RecordedAt        time.Time   `json:"recorded_at"`
	RecordedBy        model.Actor `json:"recorded_by"`
	Generation        *int64      `json:"generation,omitempty"`
	ImageDigest       *string     `json:"image_digest,omitempty"`
	ConfigFingerprint *string     `json:"config_fingerprint,omitempty"`
}

type CheckDeploy struct {
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
}

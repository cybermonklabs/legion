package displaymodel

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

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

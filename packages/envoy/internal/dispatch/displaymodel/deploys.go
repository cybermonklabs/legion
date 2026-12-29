package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	// Receipt is the Apply this row holds, where one proved it, and OrderOutcome what the write
	// that stored the row observed about the program's current build. Both are absent from a row
	// that no Apply receipt names.
	Receipt      *DeployReceipt `json:"receipt,omitempty"`
	OrderOutcome string         `json:"order_outcome,omitempty" enum:"current,superseded,same_clock,order_unresolved"`
}

// DeployReceipt is the Apply a deploy row holds: the durable key of that Apply and destination, and
// the digest of the archive the verifier read. Its identifiers are canonical decimal strings, which
// every JSON reader holds without the loss a 64 bit integer takes in a double.
type DeployReceipt struct {
	OriginRepositoryID string `json:"origin_repository_id"`
	RunID              string `json:"run_id"`
	RunAttempt         string `json:"run_attempt"`
	RecordKey          string `json:"record_key"`
	ArchiveDigest      string `json:"archive_digest"`
	Status             string `json:"receipt_status,omitempty" enum:"stored,already_stored"`
}

type CheckDeploy struct {
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
}

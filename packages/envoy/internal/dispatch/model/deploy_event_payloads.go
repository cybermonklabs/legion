package model

import "time"

// DeployRecordedEventPayload is the deployment announcement on an affected open issue.
type DeployRecordedEventPayload struct {
	Repo       string    `json:"repo"`
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
	Source     string    `json:"source"`
}

// Deploy is one recorded deployment of a program: the commit it put in service, when, and who
// recorded it. Receipt and OrderOutcome belong to a route's answer; deploy.written holds neither.
type Deploy struct {
	ID                int64          `json:"id"`
	Repo              string         `json:"repo"`
	Program           string         `json:"program"`
	Commit            string         `json:"commit"`
	DeployedAt        time.Time      `json:"deployed_at"`
	Source            string         `json:"source" enum:"delivery_run,route"`
	RunID             *int64         `json:"run_id,omitempty"`
	RunAttempt        *int           `json:"run_attempt"`
	URL               string         `json:"url"`
	RecordedAt        time.Time      `json:"recorded_at"`
	RecordedBy        Actor          `json:"recorded_by"`
	Generation        *int64         `json:"generation,omitempty"`
	ImageDigest       *string        `json:"image_digest,omitempty"`
	ConfigFingerprint *string        `json:"config_fingerprint,omitempty"`
	Receipt           *DeployReceipt `json:"receipt,omitempty"`
	OrderOutcome      string         `json:"order_outcome,omitempty" enum:"current,superseded,same_clock,order_unresolved"`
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

// DeployWrittenEventType is the type of the event of one deployment written to a project's record.
const DeployWrittenEventType = "deploy.written"

// DeployWrittenEventPayload is the payload of deploy.written: the stored members of the deploy row as
// the write left it, and the selection fact, whether the pair's current build is this row after the
// write.
type DeployWrittenEventPayload struct {
	ID                int64     `json:"id"`
	Repo              string    `json:"repo"`
	Program           string    `json:"program"`
	Commit            string    `json:"commit"`
	DeployedAt        time.Time `json:"deployed_at"`
	Source            string    `json:"source" enum:"delivery_run,route"`
	RunID             *int64    `json:"run_id,omitempty"`
	RunAttempt        *int      `json:"run_attempt"`
	URL               string    `json:"url"`
	RecordedAt        time.Time `json:"recorded_at"`
	RecordedBy        Actor     `json:"recorded_by"`
	Generation        *int64    `json:"generation,omitempty"`
	ImageDigest       *string   `json:"image_digest,omitempty"`
	ConfigFingerprint *string   `json:"config_fingerprint,omitempty"`
	Current           bool      `json:"current"`
}

// NewDeployWrittenEventPayload builds the payload of deploy.written for a write that left deploy as
// the row; current is whether the pair's pointer names it after the write.
func NewDeployWrittenEventPayload(deploy Deploy, current bool) DeployWrittenEventPayload {
	return DeployWrittenEventPayload{
		ID: deploy.ID, Repo: deploy.Repo, Program: deploy.Program, Commit: deploy.Commit, DeployedAt: deploy.DeployedAt,
		Source: deploy.Source, RunID: deploy.RunID, RunAttempt: deploy.RunAttempt, URL: deploy.URL,
		RecordedAt: deploy.RecordedAt, RecordedBy: deploy.RecordedBy, Generation: deploy.Generation,
		ImageDigest: deploy.ImageDigest, ConfigFingerprint: deploy.ConfigFingerprint, Current: current,
	}
}

// DeployWritten binds deploy.written writers and readers to its payload type.
var DeployWritten = declareEventPayload[DeployWrittenEventPayload](DeployWrittenEventType)

// DeployRecorded binds deploy.recorded writers and readers to its payload type.
var DeployRecorded = declareEventPayload[DeployRecordedEventPayload]("deploy.recorded")

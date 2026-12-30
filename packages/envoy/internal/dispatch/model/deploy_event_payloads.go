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
// recorded it.
type Deploy struct {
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
}

// DeployWrittenEventType is the type of the event of one deployment written to a project's record.
const DeployWrittenEventType = "deploy.written"

// DeployWritten binds deploy.written writers and readers to its payload type.
var DeployWritten = declareEventPayload[Deploy](DeployWrittenEventType)

// DeployRecorded binds deploy.recorded writers and readers to its payload type.
var DeployRecorded = declareEventPayload[DeployRecordedEventPayload]("deploy.recorded")

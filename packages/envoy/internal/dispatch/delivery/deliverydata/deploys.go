package deliverydata

import (
	"encoding/json"
	"time"
)

// Deploy is a stored deployment with its actor kept in encoded form.
type Deploy struct {
	ID                int64
	Repo              string
	Program           string
	Commit            string
	DeployedAt        time.Time
	Source            string
	RunID             *int64
	RunAttempt        *int
	URL               string
	RecordedAt        time.Time
	RecordedBy        json.RawMessage
	Generation        *int64
	ImageDigest       *string
	ConfigFingerprint *string
}

// ProductionDeployCandidate is a production run whose deployment record needs writing.
type ProductionDeployCandidate struct {
	RunID      *int64
	Commit     string
	RunAttempt *int
	URL        string
	DeployedAt time.Time
}

// ShippedPullRequest identifies a shipping run whose issue event is not yet recorded.
type ShippedPullRequest struct {
	Repo        string
	Number      int
	IssueKey    string
	RunID       int64
	CompletedAt time.Time
}

// UnattributedPullRequest is a merged pull request awaiting a containing deployment.
type UnattributedPullRequest struct {
	Repo     string
	Number   int
	Merge    string
	MergedAt time.Time
}

// DeployCandidate holds a deployment and any stored answer about its merge containment.
type DeployCandidate struct {
	ID     int64
	Commit string
	Stored *bool
}

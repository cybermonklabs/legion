package runner

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// This file is the contract of the runner's run events: their kinds, their fields, their identity
// and the one mapping between an Event and its payload on the bus. The runner publishes them on
// contracts.MergeBotRunSubject; the merge bot's consumer (mergebot.RunnerConsumer) reads them.

// EventKind names one of a run's events.
type EventKind string

// A run publishes started when its Bazel commands start, then exactly one of finished and
// unavailable.
const (
	EventStarted     EventKind = "started"
	EventFinished    EventKind = "finished"
	EventUnavailable EventKind = "unavailable"
	EventPublished   EventKind = "published"
)

// Event is one event of a run. Every event carries the fields up to OccurredAt; each kind adds
// its own group below.
type Event struct {
	Kind       EventKind
	RunID      string
	Repository string
	StagingID  string
	Push       int
	SHA        string
	Arch       string
	OccurredAt time.Time

	// started: the executor service's name, the count of the architecture's requested labels,
	// and the SHA-256 digest of the run's selection.json.
	ExecutorService  string
	RequestedTargets int
	SelectionDigest  string

	// finished: the verdict (green, red or unavailable, as RunnerEvidence.Verdict), its cause (a
	// RequiredChecks ID or "tests", empty when green), and the failed-target file's count and
	// digest.
	Verdict             string
	Cause               string
	FailedTargets       int
	FailedTargetsDigest string

	// unavailable: the reason (runner_lost, cancelled, run_bound, bazel_exit_34/36/37,
	// runner_setup, or no_executor_started with the start signal's reason as Detail), and the
	// failures the run saw before it ended, their count and the digest of their file.
	Reason             string
	Detail             string
	FailuresSeen       int
	FailuresSeenDigest string

	// published: the GitHub artifact's name, the archive's digest, and the workflow run that
	// downloaded it.
	ArtifactName   string
	ArtifactDigest string
	WorkflowRunID  string
}

// SourceEventID is the event's identity, "<run id>:<kind>": its source_event_id and its
// Nats-Msg-Id, so a repeat of one event stores one message.
func (e Event) SourceEventID() string { return e.RunID + ":" + string(e.Kind) }

// projectToken is a Legion project token as a subject's one token: a value with a dot or a
// wildcard in it would name another project's subject.
var projectToken = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidProjectToken reports whether token can name a Legion project in a run event's subject.
func ValidProjectToken(token string) bool { return projectToken.MatchString(token) }

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// ValidRepository reports whether repo is owner/name, each part letters, digits, '_', '.' or '-'.
func ValidRepository(repo string) bool { return repoName.MatchString(repo) }

// payload is an event's payload on the bus: the fields every event carries, and its kind's group.
// A group's fields are pointers so that the kind's own fields are written even when zero and the
// other kinds' are left out. MarshalPayload writes it and UnmarshalPayload reads it, the one
// mapping between Event and the wire.
type payload struct {
	SourceEventID string    `json:"source_event_id"`
	RunID         string    `json:"run_id"`
	Repository    string    `json:"repository"`
	StagingID     string    `json:"staging_id"`
	Push          int       `json:"push"`
	SHA           string    `json:"sha"`
	Arch          string    `json:"arch"`
	OccurredAt    time.Time `json:"occurred_at"`

	ExecutorService  *string `json:"executor_service,omitempty"`
	RequestedTargets *int    `json:"requested_targets,omitempty"`
	SelectionDigest  *string `json:"selection_digest,omitempty"`

	Verdict             *string `json:"verdict,omitempty"`
	Cause               *string `json:"cause,omitempty"`
	FailedTargets       *int    `json:"failed_targets,omitempty"`
	FailedTargetsDigest *string `json:"failed_targets_digest,omitempty"`

	Reason             *string `json:"reason,omitempty"`
	Detail             *string `json:"detail,omitempty"`
	FailuresSeen       *int    `json:"failures_seen,omitempty"`
	FailuresSeenDigest *string `json:"failures_seen_digest,omitempty"`

	ArtifactName   *string `json:"artifact_name,omitempty"`
	ArtifactDigest *string `json:"artifact_digest,omitempty"`
	WorkflowRunID  *string `json:"workflow_run_id,omitempty"`
}

// MarshalPayload is the event's payload: its identity, the fields every event carries, with
// occurred_at in UTC, and its kind's group alone, as the plan's Interfaces name them.
func (e Event) MarshalPayload() ([]byte, error) {
	p := payload{
		SourceEventID: e.SourceEventID(), RunID: e.RunID, Repository: e.Repository, StagingID: e.StagingID,
		Push: e.Push, SHA: e.SHA, Arch: e.Arch, OccurredAt: e.OccurredAt.UTC(),
	}
	switch e.Kind {
	case EventStarted:
		p.ExecutorService, p.RequestedTargets, p.SelectionDigest = &e.ExecutorService, &e.RequestedTargets, &e.SelectionDigest
	case EventFinished:
		p.Verdict, p.Cause, p.FailedTargets, p.FailedTargetsDigest = &e.Verdict, &e.Cause, &e.FailedTargets, &e.FailedTargetsDigest
	case EventUnavailable:
		p.Reason, p.Detail, p.FailuresSeen, p.FailuresSeenDigest = &e.Reason, &e.Detail, &e.FailuresSeen, &e.FailuresSeenDigest
	case EventPublished:
		p.ArtifactName, p.ArtifactDigest, p.WorkflowRunID = &e.ArtifactName, &e.ArtifactDigest, &e.WorkflowRunID
	}
	return json.Marshal(p)
}

// UnmarshalPayload reads a payload of kind that MarshalPayload wrote. It refuses one whose
// source_event_id is not the identity of the event it holds.
func UnmarshalPayload(kind EventKind, data []byte) (Event, error) {
	var p payload
	if err := json.Unmarshal(data, &p); err != nil {
		return Event{}, err
	}
	e := Event{
		Kind: kind, RunID: p.RunID, Repository: p.Repository, StagingID: p.StagingID,
		Push: p.Push, SHA: p.SHA, Arch: p.Arch, OccurredAt: p.OccurredAt,
	}
	fill(&e.ExecutorService, p.ExecutorService)
	fill(&e.RequestedTargets, p.RequestedTargets)
	fill(&e.SelectionDigest, p.SelectionDigest)
	fill(&e.Verdict, p.Verdict)
	fill(&e.Cause, p.Cause)
	fill(&e.FailedTargets, p.FailedTargets)
	fill(&e.FailedTargetsDigest, p.FailedTargetsDigest)
	fill(&e.Reason, p.Reason)
	fill(&e.Detail, p.Detail)
	fill(&e.FailuresSeen, p.FailuresSeen)
	fill(&e.FailuresSeenDigest, p.FailuresSeenDigest)
	fill(&e.ArtifactName, p.ArtifactName)
	fill(&e.ArtifactDigest, p.ArtifactDigest)
	fill(&e.WorkflowRunID, p.WorkflowRunID)
	if p.SourceEventID != e.SourceEventID() {
		return Event{}, fmt.Errorf("payload source_event_id %q is not the event's identity %q", p.SourceEventID, e.SourceEventID())
	}
	return e, nil
}

// fill sets *field to *value when the payload carried the value.
func fill[T any](field *T, value *T) {
	if value != nil {
		*field = *value
	}
}

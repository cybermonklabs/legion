package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

// EventKind names one of a run's events.
type EventKind string

// A run publishes started when its Bazel commands start, then exactly one of finished and
// unavailable, and published once the public listener has served its archive whole to a download
// that names its workflow run.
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

	// finished: the verdict, its cause (a RequiredChecks ID or "tests", empty when green), and
	// the failed-target file's count and digest.
	Verdict             Verdict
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

// SourceEventID is the event's identity: its source_event_id and its Nats-Msg-Id, so a repeat of
// one event stores one message. It is "<run id>:<kind>", and "<run id>:published:<workflow run
// id>" for published, so that a later upload's published is a new event. The runner still records
// one published per run (emitLocked keeps one event per kind) until t-re-outputs sends the second.
func (e Event) SourceEventID() string {
	if e.Kind == EventPublished {
		return e.RunID + ":" + string(e.Kind) + ":" + e.WorkflowRunID
	}
	return e.RunID + ":" + string(e.Kind)
}

// Publisher publishes a run's events. Publish returns nil only once the stream has stored the
// event, or holds it already under its SourceEventID; the caller retries an error with the same
// event.
type Publisher interface {
	Publish(ctx context.Context, e Event) error
}

// EventSettings are what the publisher needs from the deployment: the NATS servers, the file
// holding the runner's service token (the projected token of its Kubernetes account, read again
// at every connection), the Legion project token the subject names, and, where the deployment
// gives one, its SOCKS5 proxy, which internal/bus reads from the same environment.
type EventSettings struct {
	URLs         []string
	TokenFile    string
	ProjectToken string
	Proxy        string
}

// projectToken is a Legion project token as a subject's one token: the subject family's grant
// (natsgrant.MergeBotRunner) covers every token, so a value with a dot or a wildcard in it would
// publish on another project's subject.
var projectToken = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidProjectToken reports whether token can name a Legion project in a run event's subject.
func ValidProjectToken(token string) bool { return projectToken.MatchString(token) }

// OpenPublisher connects to the bus as the runner's own identity and answers its publisher and
// the closer of that connection. It connects in the background, so a runner starts and tests
// pushes while the bus is away, and each event waits for the connection within its own try.
func OpenPublisher(s EventSettings) (Publisher, io.Closer, error) {
	switch {
	case len(s.URLs) == 0:
		return nil, nil, errors.New("no NATS server to publish the runner's events to")
	case s.TokenFile == "":
		return nil, nil, errors.New("no token file to connect to the bus with")
	case !projectToken.MatchString(s.ProjectToken):
		return nil, nil, fmt.Errorf("the project token %q is not 1 to 64 letters, digits, '_' or '-'", s.ProjectToken)
	}
	// The environment of this connection alone: the runner's own process environment names no
	// bus setting, and a setting the deployment does not give is unset here.
	environment := map[string]string{bus.ServiceTokenFileEnvVar: s.TokenFile, "ENVOY_ALLOW_REMOTE_NATS": "1"}
	if s.Proxy != "" {
		environment["ENVOY_NATS_SOCKS5_PROXY"] = s.Proxy
	}
	return dialPublisher(s.URLs, s.ProjectToken, func(name string) (string, bool) {
		value, ok := environment[name]
		return value, ok
	})
}

// dialPublisher connects to urls with the connect environment lookup (its credential and its
// proxy), on the runner's own inbox prefix (natsgrant.MergeBotRunnerInbox), where the stream's
// acknowledgements come back, and answers the publisher of project's run events over that
// connection, and the connection's closer.
func dialPublisher(urls []string, project string, lookup func(string) (string, bool)) (Publisher, io.Closer, error) {
	conn, err := bus.Dial("envoy-merge-bot-runner", urls, lookup, bus.WithInboxPrefix(natsgrant.MergeBotRunnerInbox), bus.WithConnectInBackground())
	if err != nil {
		return nil, nil, err
	}
	stream, err := conn.JetStream()
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return &publisher{stream: stream, project: project}, closerFunc(conn.Close), nil
}

type closerFunc func()

func (c closerFunc) Close() error {
	c()
	return nil
}

// publisher publishes each event on its subject, by the runner's identity alone.
type publisher struct {
	stream  nats.JetStreamContext
	project string
}

// publishWait bounds one try's wait for the stream's acknowledgement; the runner's outbox tries
// an event again until the stream stores it.
const publishWait = 15 * time.Second

// Publish stores one event on its subject, under its own identity as the message's Nats-Msg-Id,
// so a try after a lost acknowledgement leaves the stream one message per (run, event). It
// answers nil only on the stream's acknowledgement, a duplicate's included.
func (p *publisher) Publish(ctx context.Context, e Event) error {
	body, err := e.MarshalPayload()
	if err != nil {
		return err
	}
	subject := contracts.MergeBotRunSubject(p.project, string(e.Kind))
	envelope := listenerwire.Envelope{
		EventID: e.SourceEventID(), Source: "envoy", SourceEventID: e.SourceEventID(),
		Topic: subject, DedupeKey: e.SourceEventID(), IssuedAt: e.OccurredAt.UnixMilli(),
		PayloadSummary: fmt.Sprintf("merge bot runner %s: run %s of %s push %d on %s", e.Kind, e.RunID, e.Repository, e.Push, e.Arch),
		Payload:        string(body), TraceID: e.SourceEventID(),
	}
	if err := envelope.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, publishWait)
	defer cancel()
	message := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{nats.MsgIdHdr: {e.SourceEventID()}}}
	// The grant publishes the family and nothing else: the acknowledgement comes to the runner's
	// own inbox, and the publisher asks the stream nothing else.
	_, err = p.stream.PublishMsg(message, nats.Context(ctx), nats.ExpectStream(bus.Stream))
	return err
}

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

	Verdict             *Verdict `json:"verdict,omitempty"`
	Cause               *string  `json:"cause,omitempty"`
	FailedTargets       *int     `json:"failed_targets,omitempty"`
	FailedTargetsDigest *string  `json:"failed_targets_digest,omitempty"`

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

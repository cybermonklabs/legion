package telemetrytest

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// GithubRateKind is the CI lane's kind of a program's GitHub API use message: INFRA-3663's intake
// plan, section W1-I, the contract LINUX-2194's R37 reads. No producer of it is on this tree yet,
// so the github-rate route builds each message from the section's rules (GithubRateMessage); the
// producer's own envelope function takes its place once it lands.
const GithubRateKind = "github_rate"

// GithubRateSubject is the subject I1 gives a message of scope scopeKind: an installation's on its
// account, notifications.ci.<account>._.github_rate; an App's on its id,
// notifications.ci._app.<app id>.github_rate; and a program's none scope on the program,
// notifications.ci._none.<program>.github_rate; each value one subject token
// (contracts.SanitizeSubjectSegment).
func GithubRateSubject(scopeKind, scopeID, account, program string) (string, error) {
	switch scopeKind {
	case "installation":
		return contracts.CITopicPrefix + contracts.SanitizeSubjectSegment(account) + "._." + GithubRateKind, nil
	case "app":
		return contracts.CITopicPrefix + "_app." + contracts.SanitizeSubjectSegment(scopeID) + "." + GithubRateKind, nil
	case "none":
		return contracts.CITopicPrefix + "_none." + contracts.SanitizeSubjectSegment(program) + "." + GithubRateKind, nil
	}
	return "", fmt.Errorf("github-rate: scope_kind %q is none of installation, app and none, so I1 gives it no subject", scopeKind)
}

// GithubRateID is the message id I3 gives a message, which is also its source_event_id and its
// Nats-Msg-Id: github-rate.<program>.<deployment>.<process>.<process_started_at, unix
// ns>.<scope_kind>.<scope_id>.<seq>. The start time keeps a process restarted under its old name
// with seq 1 from repeating an id.
func GithubRateID(program, deployment, process string, started time.Time, scopeKind, scopeID string, seq uint64) string {
	return fmt.Sprintf("github-rate.%s.%s.%s.%d.%s.%s.%d", program, deployment, process, started.UnixNano(), scopeKind, scopeID, seq)
}

// githubRateIdentity is what the github-rate route reads of a payload to name its message.
type githubRateIdentity struct {
	ScopeKind        string `json:"scope_kind"`
	ScopeID          string `json:"scope_id"`
	Account          string `json:"account"`
	Deployment       string `json:"deployment"`
	Program          string `json:"program"`
	Process          string `json:"process"`
	ProcessStartedAt string `json:"process_started_at"`
	Seq              uint64 `json:"seq"`
	Callers          []struct {
		Calls []struct {
			StatusClass string `json:"status_class"`
			// Count is any JSON value: a test sends a count that is no number on purpose, and the
			// route builds that message too, counting only the counts that are numbers.
			Count any `json:"count"`
		} `json:"calls"`
	} `json:"callers"`
	HoldsSet []json.RawMessage `json:"holds_set"`
}

// summary is the envelope's payload_summary of a message of identity, as the lane's example of the
// kind words it (INFRA-3663's ci-lane-examples-json, version 7): "github rate dispatch
// installation 171974194 seq 157: 57 calls, 1 hold". A call of status class refused, which the
// program refused locally under a hold, never reached GitHub, so it is no call: the example's 57
// calls leave its 3 refused out.
func (identity githubRateIdentity) summary() string {
	calls := uint64(0)
	for _, caller := range identity.Callers {
		for _, each := range caller.Calls {
			if count, ok := each.Count.(float64); ok && count > 0 && each.StatusClass != "refused" {
				calls += uint64(count)
			}
		}
	}
	plural := func(n uint64, noun string) string {
		if n == 1 {
			return fmt.Sprintf("%d %s", n, noun)
		}
		return fmt.Sprintf("%d %ss", n, noun)
	}
	return fmt.Sprintf("github rate %s %s %s seq %d: %s, %s", identity.Program, identity.ScopeKind, identity.ScopeID, identity.Seq,
		plural(calls, "call"), plural(uint64(len(identity.HoldsSet)), "hold"))
}

// GithubRateMessage is a github-rate publish's message, built anew at each call as a lane
// publisher builds its envelope (INFRA-3663's intake plan v17, the envelope rules for every
// non-GitHub producer, and its example of the kind): on the subject I1 gives its scope (or
// p.Subject), source the payload's program (or p.Source), source_event_id and dedupe_key the
// message id I3 builds from the payload (or p.ID), a new event_id and trace_id (id.New: 32
// lowercase hex), issued_at in unix milliseconds, and the payload compact. The event_id has no
// meaning for a copy: a message published again carries a new one and its own id. A payload whose
// process_started_at is not RFC 3339 needs p.ID, since I3 builds the id from that time in unix
// nanoseconds.
func (p Publish) GithubRateMessage() (Message, error) {
	payload, err := compact(p.Payload)
	if err != nil {
		return Message{}, fmt.Errorf("github-rate: the payload: %w", err)
	}
	var identity githubRateIdentity
	if err := json.Unmarshal([]byte(payload), &identity); err != nil {
		return Message{}, fmt.Errorf("github-rate: read the payload's identity: %w", err)
	}
	messageID := p.ID
	if messageID == "" {
		started, err := time.Parse(time.RFC3339Nano, identity.ProcessStartedAt)
		if err != nil {
			return Message{}, fmt.Errorf("github-rate: process_started_at %q gives no message id (%w); give the publish its id", identity.ProcessStartedAt, err)
		}
		messageID = GithubRateID(identity.Program, identity.Deployment, identity.Process, started, identity.ScopeKind, identity.ScopeID, identity.Seq)
	}
	subject := p.Subject
	if subject == "" {
		if subject, err = GithubRateSubject(identity.ScopeKind, identity.ScopeID, identity.Account, identity.Program); err != nil {
			return Message{}, err
		}
	}
	source := p.Source
	if source == "" {
		source = identity.Program
	}
	if source == "" {
		return Message{}, errors.New("github-rate: the payload names no program and the publish no source")
	}
	item := contracts.Envelope{
		EventID:        id.New(),
		Source:         source,
		SourceEventID:  messageID,
		Topic:          subject,
		DedupeKey:      messageID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: identity.summary(),
		Payload:        payload,
		TraceID:        id.New(),
	}
	data, err := json.Marshal(item)
	if err != nil {
		return Message{}, err
	}
	return Message{Subject: subject, Data: data}, nil
}

package telemetrytest

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// githubRateSubjectPrefix begins the subject of a program's GitHub API use message on the
// notification stream, notifications.envoy.github_rate.<scope>.<id>, as INFRA-3663's examples file
// gives it (ci-lane-examples-json, version 10). No producer of it is on this tree, so the
// github-rate route builds each message from the intake plan's rules (githubRateMessage).
const githubRateSubjectPrefix = "notifications.envoy.github_rate."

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

// scopeTokens are the two subject tokens of the message's scope: an installation's account and _,
// an App's _app and its id, and a program's none scope _none and the program. A user scope has
// none.
func (identity githubRateIdentity) scopeTokens() (scopeToken, idToken string, err error) {
	switch identity.ScopeKind {
	case "installation":
		return identity.Account, "_", nil
	case "app":
		return "_app", identity.ScopeID, nil
	case "none":
		return "_none", identity.Program, nil
	}
	return "", "", fmt.Errorf("github-rate: scope_kind %q is none of installation, app and none, so it has no subject", identity.ScopeKind)
}

// subject is the subject of the message's scope, notifications.envoy.github_rate.<scope>.<id>,
// each token a subject segment (contracts.SanitizeSubjectSegment).
func (identity githubRateIdentity) subject() (string, error) {
	scopeToken, idToken, err := identity.scopeTokens()
	if err != nil {
		return "", err
	}
	return githubRateSubjectPrefix + contracts.SanitizeSubjectSegment(scopeToken) + "." + contracts.SanitizeSubjectSegment(idToken), nil
}

// messageID is the message id I3 gives the message, also its source_event_id and its Nats-Msg-Id,
// with the process's start time in unix nanoseconds: a process restarted under its old name with
// seq 1 repeats no id.
func (identity githubRateIdentity) messageID(started time.Time) string {
	return fmt.Sprintf("github-rate.%s.%s.%s.%d.%s.%s.%d", identity.Program, identity.Deployment, identity.Process, started.UnixNano(),
		identity.ScopeKind, identity.ScopeID, identity.Seq)
}

// summary is the envelope's payload_summary, worded as the lane's example of the kind words it:
// "github rate dispatch installation 171974194 seq 157: 57 calls, 1 hold". A call of status class
// refused never reached GitHub, so it is no call: the example's 57 calls leave its 3 refused out.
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

// githubRateMessage is a github-rate publish's message, built anew at each call as a lane
// publisher builds its envelope: on the subject of its scope (or p.Subject), source the payload's
// program (or p.Source), source_event_id and dedupe_key the message id (or p.ID), a new event_id
// and trace_id, issued_at in unix milliseconds, and the payload compact. A payload whose
// process_started_at is not RFC 3339 needs p.ID, since the id carries that time.
func (p Publish) githubRateMessage() (Message, error) {
	payload, err := compact(p.Payload)
	if err != nil {
		return Message{}, fmt.Errorf("github-rate: the payload: %w", err)
	}
	var identity githubRateIdentity
	if err := json.Unmarshal(p.Payload, &identity); err != nil {
		return Message{}, fmt.Errorf("github-rate: read the payload's identity: %w", err)
	}
	messageID := p.ID
	if messageID == "" {
		started, err := time.Parse(time.RFC3339Nano, identity.ProcessStartedAt)
		if err != nil {
			return Message{}, fmt.Errorf("github-rate: process_started_at %q gives no message id (%w); give the publish its id", identity.ProcessStartedAt, err)
		}
		messageID = identity.messageID(started)
	}
	subject := p.Subject
	if subject == "" {
		if subject, err = identity.subject(); err != nil {
			return Message{}, err
		}
	}
	source := cmp.Or(p.Source, identity.Program)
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

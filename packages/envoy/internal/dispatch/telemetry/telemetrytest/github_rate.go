package telemetrytest

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const githubRateSubjectPrefix = "notifications.envoy.github_rate."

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
			Count       any    `json:"count"`
		} `json:"calls"`
	} `json:"callers"`
	HoldsSet []json.RawMessage `json:"holds_set"`
}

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

func (identity githubRateIdentity) subject() (string, error) {
	scopeToken, idToken, err := identity.scopeTokens()
	if err != nil {
		return "", err
	}
	return githubRateSubjectPrefix + contracts.SanitizeSubjectSegment(scopeToken) + "." + contracts.SanitizeSubjectSegment(idToken), nil
}

func (identity githubRateIdentity) messageID(started time.Time) string {
	return fmt.Sprintf("github-rate.%s.%s.%s.%d.%s.%s.%d", identity.Program, identity.Deployment, identity.Process, started.UnixNano(),
		identity.ScopeKind, identity.ScopeID, identity.Seq)
}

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
		EventID:        hexID(),
		Source:         source,
		SourceEventID:  messageID,
		Topic:          subject,
		DedupeKey:      messageID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: identity.summary(),
		Payload:        payload,
		TraceID:        hexID(),
	}
	data, err := json.Marshal(item)
	if err != nil {
		return Message{}, err
	}
	return Message{Subject: subject, Data: data}, nil
}

func hexID() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")
}

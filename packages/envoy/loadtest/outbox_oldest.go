package main

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

const (
	outboxOldestFile  = "outbox-oldest.jsonl"
	outboxSamplerFile = "outbox-sampler.json"
)

type outboxOldestDestination struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

type outboxOldestRead struct {
	ObservedAt   time.Time                `json:"observed_at"`
	State        string                   `json:"state"`
	EventID      *int64                   `json:"event_id"`
	Owner        *string                  `json:"owner"`
	Since        *time.Time               `json:"since"`
	Destinations []outboxOldestDestination `json:"destinations"`
	Error        *string                  `json:"error"`
}

type outboxSamplerReading struct {
	Schema         int       `json:"schema"`
	API            string    `json:"api"`
	Commit         string    `json:"commit"`
	ExpectedCommit string    `json:"expected_commit"`
	Image          string    `json:"image"`
	CheckedAt      time.Time `json:"checked_at"`
}

func outboxSamplerMeasure(r *outboxSamplerReading) measure {
	m := measure{ID: "outbox.sampler", State: measureUnmeasured, Reason: "no pinned standalone sampler image and binary source proof in " + outboxSamplerFile}
	if r == nil {
		return m
	}
	_, digest, hasDigest := strings.Cut(r.Image, "@sha256:")
	decoded, err := hex.DecodeString(digest)
	commit, commitErr := hex.DecodeString(r.Commit)
	if r.Schema != 1 || r.API != "outbox.OldestOwed" || r.Commit != r.ExpectedCommit || commitErr != nil || len(commit) != 20 || !hasDigest || err != nil || len(decoded) != 32 || r.CheckedAt.IsZero() {
		m.Reason = "standalone sampler schema, authoritative API, exact source commit or pinned image readback is incomplete"
		return m
	}
	m.State = measurePass
	m.Reason = fmt.Sprintf("standalone sampler %s, source %s, authoritative %s, read back at %s; installed into the existing runner volume; existing run database and NATS identity",
		r.Image, r.Commit, r.API, r.CheckedAt.UTC().Format(time.RFC3339Nano))
	return m
}

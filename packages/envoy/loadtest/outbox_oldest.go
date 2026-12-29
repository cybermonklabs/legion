package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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

type outboxOldestDurations struct {
	Total     *float64 `json:"total"`
	Postgres  *float64 `json:"postgres"`
	RoleClaim *float64 `json:"role_claim"`
	Session   *float64 `json:"session"`
}

type outboxOldestRead struct {
	ObservedAt          time.Time                 `json:"observed_at"`
	State               string                    `json:"state"`
	EventID             *int64                    `json:"event_id"`
	Owner               *string                   `json:"owner"`
	Since               *time.Time                `json:"since"`
	Destinations        []outboxOldestDestination `json:"destinations"`
	Error               *string                   `json:"error"`
	ReadDurationSeconds *outboxOldestDurations    `json:"read_duration_seconds,omitempty"`
}

type outboxSamplerReading struct {
	Schema             int                    `json:"schema"`
	API                string                 `json:"api"`
	Commit             string                 `json:"commit"`
	ExpectedCommit     string                 `json:"expected_commit"`
	ProductCommit      string                 `json:"product_commit"`
	FractionalAge      bool                   `json:"fractional_age"`
	Image              string                 `json:"image"`
	CheckedAt          time.Time              `json:"checked_at"`
	ProductEnvironment map[string]*string     `json:"product_environment"`
	ProductProcesses   []outboxProductProcess `json:"product_processes"`
	CheckedConfig      *outboxSamplerConfig   `json:"checked_config"`
	RuntimeConfig      *outboxSamplerConfig   `json:"runtime_config"`
	RunnerStart        *outboxRunnerClock     `json:"runner_start,omitempty"`
	RunnerEnd          *outboxRunnerClock     `json:"runner_end,omitempty"`
	LogCoverage        []outboxLogCoverage    `json:"log_coverage,omitempty"`
	EndProcesses       []outboxProductProcess `json:"end_processes"`
}

type outboxProductProcess struct {
	Pod                string             `json:"pod"`
	UID                string             `json:"uid"`
	ContainerID        string             `json:"container_id"`
	Image              string             `json:"image"`
	Commit             string             `json:"commit"`
	Node               string             `json:"node"`
	BootID             string             `json:"boot_id"`
	ProcessStart       string             `json:"process_start"`
	StartedAt          time.Time          `json:"started_at"`
	ShaperContainerID  string             `json:"shaper_container_id"`
	ShaperProcessStart string             `json:"shaper_process_start"`
	Clock              *outboxClockRead   `json:"clock,omitempty"`
	Environment        map[string]*string `json:"environment"`
}

type outboxLogCoverage struct {
	Pod         string `json:"pod"`
	UID         string `json:"uid"`
	ContainerID string `json:"container_id"`
	Complete    bool   `json:"complete"`
}

type outboxSamplerConfig struct {
	Schema             int                    `json:"schema"`
	API                string                 `json:"api"`
	Commit             string                 `json:"commit"`
	ProductCommit      string                 `json:"product_commit"`
	ProductEnvironment map[string]*string     `json:"product_environment"`
	EffectiveWindows   outboxEffectiveWindows `json:"effective_windows"`
}

type outboxEffectiveWindows struct {
	Live    int64 `json:"live_ns"`
	Horizon int64 `json:"horizon_ns"`
}

func outboxConfigWindows(environment map[string]*string) (outboxEffectiveWindows, error) {
	keys := []string{"ENVOY_SESSION_LIVE_WINDOW", "ENVOY_SESSION_GONE_HORIZON"}
	values := []time.Duration{5 * time.Minute, time.Hour}
	if len(environment) != 2 {
		return outboxEffectiveWindows{}, errors.New("both explicit product session-window keys are required")
	}
	for i, key := range keys {
		raw, ok := environment[key]
		if !ok {
			return outboxEffectiveWindows{}, errors.New("product session-window capture is incomplete")
		}
		if raw != nil {
			value, err := time.ParseDuration(*raw)
			if err != nil || value <= 0 {
				return outboxEffectiveWindows{}, errors.New("product session-window value is malformed or not positive")
			}
			values[i] = value
		}
	}
	return outboxEffectiveWindows{Live: int64(values[0]), Horizon: int64(values[1])}, nil
}

func outboxEnvironmentEqual(a, b map[string]*string) bool {
	if len(a) != 2 || len(b) != 2 {
		return false
	}
	for _, key := range []string{"ENVOY_SESSION_LIVE_WINDOW", "ENVOY_SESSION_GONE_HORIZON"} {
		x, xok := a[key]
		y, yok := b[key]
		if !xok || !yok || (x == nil) != (y == nil) || (x != nil && *x != *y) {
			return false
		}
	}
	return true
}

func validateOutboxProductProcesses(r *outboxSamplerReading) error {
	windows, err := outboxConfigWindows(r.ProductEnvironment)
	if err != nil || len(r.ProductProcesses) == 0 {
		return errors.New("actual product session-window process capture is missing or invalid")
	}
	seen := map[string]bool{}
	for _, p := range r.ProductProcesses {
		if p.Pod == "" || p.UID == "" || p.ContainerID == "" || !strings.Contains(p.Image, "@sha256:") || p.Commit != r.ProductCommit || !outboxEnvironmentEqual(p.Environment, r.ProductEnvironment) || seen[p.UID] {
			return errors.New("product process identity or session-window agreement is incomplete")
		}
		seen[p.UID] = true
	}
	check := r.CheckedConfig
	if check == nil || check.Schema != 1 || check.API != r.API || check.Commit != r.Commit || check.ProductCommit != r.ProductCommit || !outboxEnvironmentEqual(check.ProductEnvironment, r.ProductEnvironment) || check.EffectiveWindows != windows {
		return errors.New("sampler checked raw or effective session windows differ from product capture")
	}
	return nil
}

func sameOutboxConfig(a, b *outboxSamplerConfig) bool {
	return a != nil && b != nil && a.Schema == b.Schema && a.API == b.API && a.Commit == b.Commit && a.ProductCommit == b.ProductCommit && a.EffectiveWindows == b.EffectiveWindows && outboxEnvironmentEqual(a.ProductEnvironment, b.ProductEnvironment)
}

func runOutboxSamplerProof(args []string) error {
	fs := newCommandFlagSet("outbox-sampler-proof", "-file FILE [-runtime FILE]", "Validate captured product process configuration and sampler runtime provenance.")
	file := fs.String("file", "", "existing outbox-sampler.json path")
	runtime := fs.String("runtime", "", "first sampler runtime provenance JSON line")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *file == "" {
		return errors.New("outbox-sampler-proof needs -file")
	}
	b, err := os.ReadFile(*file)
	if err != nil {
		return errors.New("sampler proof file is unavailable")
	}
	var r outboxSamplerReading
	if err := json.Unmarshal(b, &r); err != nil {
		return errors.New("sampler proof is malformed")
	}
	if err := validateOutboxProductProcesses(&r); err != nil {
		return err
	}
	if *runtime != "" {
		b, err := os.ReadFile(*runtime)
		if err != nil {
			return errors.New("sampler runtime provenance is unavailable")
		}
		var config outboxSamplerConfig
		if err := json.Unmarshal(bytes.TrimSpace(b), &config); err != nil || !sameOutboxConfig(&config, r.CheckedConfig) {
			return errors.New("sampler runtime raw or effective windows differ from checked product configuration")
		}
		r.RuntimeConfig = &config
		return writeIndentedJSON(*file, r)
	}
	return nil
}

func outboxSamplerMeasure(r *outboxSamplerReading, productCommit string) measure {
	m := measure{ID: "outbox.sampler", State: measureUnmeasured, Reason: "no pinned standalone sampler image and binary source proof in " + outboxSamplerFile}
	if r == nil {
		return m
	}
	_, digest, hasDigest := strings.Cut(r.Image, "@sha256:")
	decoded, err := hex.DecodeString(digest)
	commit, commitErr := hex.DecodeString(r.Commit)
	if r.Schema != 1 || r.API != "outbox.OldestOwed" || r.Commit != r.ExpectedCommit || r.Commit != productCommit || r.ProductCommit != productCommit || !r.FractionalAge || commitErr != nil || len(commit) != 20 || !hasDigest || err != nil || len(decoded) != 32 || r.CheckedAt.IsZero() {
		m.Reason = "standalone sampler schema, authoritative API, exact source commit or pinned image readback is incomplete"
		return m
	}
	if validateOutboxProductProcesses(r) != nil || !sameOutboxConfig(r.CheckedConfig, r.RuntimeConfig) || len(r.EndProcesses) != len(r.ProductProcesses) {
		m.Reason = "actual product process configuration and matching sampler runtime provenance are incomplete"
		return m
	}
	for _, before := range r.ProductProcesses {
		found := false
		for _, after := range r.EndProcesses {
			if before.Pod == after.Pod && before.UID == after.UID && before.ContainerID == after.ContainerID && before.Image == after.Image && before.Commit == after.Commit && outboxEnvironmentEqual(after.Environment, r.ProductEnvironment) {
				found = true
			}
		}
		if !found {
			m.Reason = "product process identities or configuration changed during the measured run"
			return m
		}
	}
	m.State = measurePass
	m.Reason = fmt.Sprintf("standalone sampler %s, source %s, authoritative %s, read back at %s; installed into the existing runner volume; existing run database and NATS identity",
		r.Image, r.Commit, r.API, r.CheckedAt.UTC().Format(time.RFC3339Nano))
	return m
}

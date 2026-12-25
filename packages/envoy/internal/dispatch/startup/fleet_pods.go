package startup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// FleetPodChannel carries signed, short-lived document-delete flag reports on the shared listener.
const FleetPodChannel = "dispatch_fleet_pod"

const fleetPodPurpose = "dispatch fleet pod report v1"

// PodReportConfig supplies the serving process's signing keys, registration ID and flag file.
// RegistrationID is called only once the announcer is running, after the process has registered.
type PodReportConfig struct {
	SigningKeys        auth.SigningKeys
	RegistrationID     func() string
	DocumentDeleteFile string
}

// FleetPod holds one live pod's registered commit and its last fresh flag value, if reported.
type FleetPod struct {
	Pod            string  `json:"pod"`
	Commit         string  `json:"commit"`
	DocumentDelete *string `json:"document_delete"`
}

type podCensus struct {
	config PodReportConfig
	name   string

	mu         sync.Mutex
	sample     databaseTime
	validUntil time.Time
	members    map[string]podMember
}

type podMember struct {
	commit    string
	startedAt time.Time
	report    *podReport
}

type podReport struct {
	ID             string    `json:"id"`
	Pod            string    `json:"pod"`
	DocumentDelete string    `json:"document_delete"`
	At             time.Time `json:"at"`
	expiresAt      time.Time
}

type databaseTime struct {
	at     time.Time
	before time.Time
}

func (d databaseTime) earliest(at time.Time) time.Time {
	return d.before.Add(at.Sub(d.at))
}

func newPodCensus(config PodReportConfig) *podCensus {
	name := os.Getenv("HOSTNAME")
	if name == "" {
		name, _ = os.Hostname()
	}
	return &podCensus{config: config, name: name}
}

func (p *podCensus) replace(live []processes.Process, sample databaseTime) {
	p.mu.Lock()
	defer p.mu.Unlock()
	members := make(map[string]podMember, len(live))
	var earliest time.Time
	for _, row := range live {
		member := p.members[row.ID]
		if !row.StartedAt.Equal(member.startedAt) {
			member.report = nil
		}
		member.commit, member.startedAt = row.Commit, row.StartedAt
		members[row.ID] = member
		if earliest.IsZero() || row.HeartbeatAt.Before(earliest) {
			earliest = row.HeartbeatAt
		}
	}
	p.members, p.sample = members, sample
	p.validUntil = time.Time{}
	if !earliest.IsZero() {
		p.validUntil = sample.earliest(earliest.Add(processes.LiveWindow))
	}
}

func (p *podCensus) clear() {
	p.mu.Lock()
	p.members = nil
	p.mu.Unlock()
}

func (p *podCensus) observeLapse(lapsed bool, earliest *time.Time, sample databaseTime) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if lapsed || earliest == nil && len(p.members) != 0 {
		p.validUntil = sample.before
		return true
	}
	if earliest != nil {
		p.validUntil = sample.earliest(earliest.Add(processes.LiveWindow))
	}
	return false
}

// FleetPods returns the last verified live census, or nil when none is current.
// A non-nil DocumentDelete points to a read-only report value.
func (a *Announcer) FleetPods() []FleetPod {
	if a == nil || a.pods == nil {
		return nil
	}
	p := a.pods
	p.mu.Lock()
	now := a.clock.Now()
	if p.members == nil || len(p.members) != 0 && !now.Before(p.validUntil) {
		p.mu.Unlock()
		return nil
	}
	pods := make([]FleetPod, 0, len(p.members))
	byName := make(map[string]string, len(p.members))
	for id, member := range p.members {
		if member.report == nil || member.report.Pod == "" {
			pods = append(pods, member.entry(id, now))
			continue
		}
		name := member.report.Pod
		previousID, found := byName[name]
		previousStart := p.members[previousID].startedAt
		if !found || member.startedAt.After(previousStart) || member.startedAt.Equal(previousStart) && id > previousID {
			byName[name] = id
		}
	}
	for name, id := range byName {
		pods = append(pods, p.members[id].entry(name, now))
	}
	p.mu.Unlock()
	slices.SortFunc(pods, func(a, b FleetPod) int { return cmp.Compare(a.Pod, b.Pod) })
	return pods
}

func (m podMember) entry(name string, now time.Time) FleetPod {
	pod := FleetPod{Pod: name, Commit: m.commit}
	if m.report != nil && now.Before(m.report.expiresAt) {
		pod.DocumentDelete = &m.report.DocumentDelete
	}
	return pod
}

// NotifyFleetPod accepts a fresh signed report only for a member of the current registry census.
func (a *Announcer) NotifyFleetPod(notice string) {
	p := a.pods
	if p == nil {
		return
	}
	signature, body, ok := strings.Cut(notice, ".")
	if !ok || len(signature) != 64 || !p.config.SigningKeys.VerifyFor(fleetPodPurpose, body, signature) {
		return
	}
	var report podReport
	if err := json.Unmarshal([]byte(body), &report); err != nil {
		return
	}
	if flag := report.DocumentDelete; flag != "invalid" && deleteflag.Parse([]byte(flag)).String() != flag {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := a.clock.Now()
	member, live := p.members[report.ID]
	if !live || !now.Before(p.validUntil) || report.At.Before(member.startedAt) ||
		member.report != nil && !report.At.After(member.report.At) || p.sample.earliest(report.At).After(now) {
		return
	}
	report.expiresAt = p.sample.earliest(report.At.Add(processes.LiveWindow))
	if !now.Before(report.expiresAt) {
		return
	}
	member.report = &report
	p.members[report.ID] = member
}

func (a *Announcer) reportPod(ctx context.Context) error {
	p := a.pods
	ctx, cancel := context.WithTimeout(ctx, statementTimeout)
	defer cancel()
	report := podReport{ID: p.config.RegistrationID(), Pod: p.name}
	before := a.clock.Now()
	err := a.deps.Pool.QueryRow(ctx, `select clock_timestamp() from server_processes
		where instance = $1 and heartbeat_at > now() - make_interval(secs => $2)`,
		report.ID, processes.LiveWindow.Seconds()).Scan(&report.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the registry clock for the flag report: %w", err)
	}
	p.mu.Lock()
	p.sample = databaseTime{at: report.At, before: before}
	p.mu.Unlock()
	report.DocumentDelete = deleteflag.Read(p.config.DocumentDeleteFile).String()
	body, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode the flag report: %w", err)
	}
	payload := string(body)
	notice := p.config.SigningKeys.SignFor(fleetPodPurpose, payload) + "." + payload
	_, err = a.deps.Pool.Exec(ctx, `select pg_notify($1, $2)`, FleetPodChannel, notice)
	return err
}

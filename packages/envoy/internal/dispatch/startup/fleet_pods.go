package startup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// PodReportSigner signs and checks a pod report under a purpose. The server passes its
// auth.SigningKeys; the startup layer stands below auth and names no type of it.
type PodReportSigner interface {
	SignFor(purpose, payload string) string
	VerifyFor(purpose, payload, signature string) bool
}

// FleetPodChannel carries signed, short-lived document-delete flag reports on the shared listener.
const FleetPodChannel = "dispatch_fleet_pod"

const fleetPodPurpose = "dispatch fleet pod report v1"

// PodReportConfig supplies the serving process's identity, signing keys and flag file.
// RegistrationID is called only once the announcer is running, after the process has registered.
type PodReportConfig struct {
	PodName            string
	SigningKeys        PodReportSigner
	RegistrationID     func() string
	DocumentDeleteFile string
}

// FleetPod holds one live pod's registered commit and its last fresh flag mode, if reported.
type FleetPod struct {
	Pod            string  `json:"pod"`
	Commit         string  `json:"commit"`
	DocumentDelete *string `json:"document_delete"`
}

type podReports struct {
	config PodReportConfig

	mu      sync.RWMutex
	reports map[string]*podReport
	pruneAt time.Time
}

type podReport struct {
	ID             string    `json:"id"`
	Pod            string    `json:"pod"`
	DocumentDelete string    `json:"document_delete"`
	At             time.Time `json:"at"`
	receivedAt     time.Time
}

// FleetPods reads the live registry independently of the build announcement and joins each
// registration to the signed report it held before the registry query began.
func (a *Announcer) FleetPods(ctx context.Context) ([]FleetPod, error) {
	if a == nil || a.pods == nil {
		return nil, nil
	}
	p := a.pods
	p.mu.RLock()
	reports := maps.Clone(p.reports)
	p.mu.RUnlock()
	rows, err := a.deps.Pool.Query(ctx, `
		select now(), instance::text, commit, started_at from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)`, processes.LiveWindow.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type namedPod struct {
		FleetPod
		id        string
		startedAt time.Time
	}
	byName := make(map[string]namedPod)
	for rows.Next() {
		var now time.Time
		var member namedPod
		if err := rows.Scan(&now, &member.id, &member.Commit, &member.startedAt); err != nil {
			return nil, err
		}
		member.Pod = member.id
		report := reports[member.id]
		if report != nil && !report.At.Before(member.startedAt) &&
			!report.At.After(now) && report.At.After(now.Add(-processes.LiveWindow)) {
			if report.Pod != "" {
				member.Pod = report.Pod
			}
			mode := deleteflag.Parse([]byte(report.DocumentDelete)).Mode()
			member.DocumentDelete = &mode
		}
		previous, found := byName[member.Pod]
		if !found || member.startedAt.After(previous.startedAt) ||
			member.startedAt.Equal(previous.startedAt) && member.id > previous.id {
			byName[member.Pod] = member
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pods := make([]FleetPod, 0, len(byName))
	for _, member := range byName {
		pods = append(pods, member.FleetPod)
	}
	slices.SortFunc(pods, func(a, b FleetPod) int { return cmp.Compare(a.Pod, b.Pod) })
	return pods, nil
}

// NotifyFleetPod remembers signed flags even before the next health request reads membership.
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
	if flag := report.DocumentDelete; report.ID == "" || report.At.IsZero() || deleteflag.Parse([]byte(flag)).String() != flag {
		return
	}
	now := a.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !now.Before(p.pruneAt) {
		keepAfter := now.Add(-processes.LiveWindow)
		maps.DeleteFunc(p.reports, func(_ string, previous *podReport) bool {
			return !previous.receivedAt.After(keepAfter)
		})
		p.pruneAt = now.Add(processes.HeartbeatInterval)
	}
	if previous := p.reports[report.ID]; previous != nil && !report.At.After(previous.At) {
		return
	}
	if p.reports == nil {
		p.reports = make(map[string]*podReport)
	}
	report.receivedAt = now
	p.reports[report.ID] = &report
}

func (a *Announcer) reportPod(ctx context.Context) error {
	p := a.pods
	ctx, cancel := context.WithTimeout(ctx, statementTimeout)
	defer cancel()
	report := podReport{ID: p.config.RegistrationID(), Pod: p.config.PodName}
	err := a.deps.Pool.QueryRow(ctx, `select clock_timestamp() from server_processes
		where instance = $1 and heartbeat_at > now() - make_interval(secs => $2)`,
		report.ID, processes.LiveWindow.Seconds()).Scan(&report.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the registry clock for the flag report: %w", err)
	}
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

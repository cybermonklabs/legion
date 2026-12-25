package main

import (
	"fmt"
	"strings"
	"time"
)

const (
	reportFile         = "report.json"
	reportMarkdownFile = "REPORT.md"
)

const reportSchema = 1

type report struct {
	Schema             int                  `json:"schema"`
	Run                reportRun            `json:"run"`
	Measures           []measure            `json:"measures"`
	Fleet              *reportFleet         `json:"fleet,omitempty"`
	CPU                *reportCPU           `json:"cpu,omitempty"`
	Layout             *stepLayout          `json:"layout,omitempty"`
	Background         reportBackground     `json:"background"`
	Rollout            *stepRollout         `json:"rollout,omitempty"`
	Minutes            []minuteFailures     `json:"minutes,omitempty"`
	StandIns           *stepStandIns        `json:"stand_ins,omitempty"`
	DisturbedPods      *reportDisturbedPods `json:"disturbed_pods,omitempty"`
	Sizing             *reportSizing        `json:"sizing,omitempty"`
	FixturePreparation *fixturePreparation  `json:"fixture_preparation,omitempty"`
}

type reportCPU struct {
	Source   string `json:"source"`
	File     string `json:"file"`
	Instance string `json:"instance"`
	Metric   string `json:"metric"`
	Judges   string `json:"judges"`
}

type reportFleet struct {
	Peers         []fleetPeer `json:"peers"`
	MissingImages []string    `json:"missing_images"`
}

type fleetPeer struct {
	Build             string    `json:"build"`
	SchemaVersion     int       `json:"schema_version"`
	SchemaCreatable   int       `json:"schema_creatable"`
	OwnerLockProtocol int       `json:"owner_lock_protocol"`
	FileStore         bool      `json:"file_store"`
	EmbedderIdentity  string    `json:"embedder_identity"`
	FirstHeartbeat    time.Time `json:"first_heartbeat"`
	LastHeartbeat     time.Time `json:"last_heartbeat"`
	ImageDigest       string    `json:"image_digest"`
}

type reportRun struct {
	RunID              string             `json:"run_id"`
	ServerImageDigest  string             `json:"server_image_digest"`
	ServerCommit       string             `json:"server_commit"`
	ServerCommitUnread string             `json:"server_commit_unread,omitempty"`
	HarnessCommit      string             `json:"harness_commit"`
	MixSHA256          string             `json:"mix_sha256"`
	MixChanges         []string           `json:"mix_changes"`
	CopyRecordSHA256   string             `json:"copy_record_sha256"`
	Multiples          reportMultiples    `json:"multiples"`
	FamiliesVersion    int                `json:"families_version"`
	Window             reportWindow       `json:"window"`
	NamedChanges       []heldChange       `json:"named_changes,omitempty"`
	Schedule           *mixScheduleRecord `json:"schedule,omitempty"`
}

type reportMultiples struct {
	Corpus  int     `json:"corpus"`
	Rate    float64 `json:"rate"`
	Session float64 `json:"session"`
}

type reportWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type measureState string

const (
	measurePass       measureState = "pass"
	measureFail       measureState = "fail"
	measureUnmeasured measureState = "unmeasured"
)

type measureComparison string

const (
	compareAtMost  measureComparison = "<="
	compareAtLeast measureComparison = ">="
)

type measureValueKind string

const (
	valueInterpolated measureValueKind = "interpolated"
)

const (
	unitSeconds        = "s"
	unitRatio          = "ratio"
	unitCount          = "count"
	unitBytes          = "bytes"
	unitSendsPerSecond = "sends/s"
	unitGiB            = "GiB"
)

const (
	measureErrorsAll5xx          = "errors.all.5xx_rate"
	measureLiveP99Format         = "live.%s.p99"
	measureLiveUnstamped         = "live.unstamped"
	measureLiveBeforeStartFormat = "live.%s.before_start"
	measureOutboxBeforeWindow    = "outbox.oldest_unsent.before_window"
	measureOutboxBeforeWindowMax = "outbox.oldest_unsent.before_window.max"
	measureDBCPUP95              = "db.cpu.p95_1m"
	measureDBCPUMax              = "db.cpu.max_1m"
	measurePodsRestarts          = "pods.restarts"
	measureDBLockWaits           = "db.lock_waits"
	measureEffectsLost           = "effects.lost"
	measureEffectsDoubled        = "effects.doubled"
	measureEffectsGaps           = "effects.number_gaps"
	measureEffectsCycles         = "effects.cross_project_cycles"
	measureEffectsOrder          = "effects.out_of_order"
	measureEffectsMissed         = "effects.missed_frames"
	measureFamilyIDFormat        = "family.%s.%s.%s"
	measureRouteIDFormat         = "route.%s %s.%s"
	measureProbeIDFormat         = "probe.%s.leaks"
	measureAgreementFormat       = "series.agreement.%s.p95"
	measureRoomsPeak             = "rooms.sampled_peak"
	measureSocketsPeakFormat     = "sockets.%s.sampled_peak"
	measureDocumentEditorsPeak   = "document_editors.sampled_peak"
	measureRoomResidentBytesPeak = "room_resident_bytes.sampled_peak"
	measureRoomSyncSendsPeak     = "room_sync_sends.sampled_peak"
	measureRequestLinesUnread    = "request_lines.unread"
)

type measure struct {
	ID         string            `json:"id"`
	Value      *float64          `json:"value"`
	ValueKind  measureValueKind  `json:"value_kind,omitempty"`
	Unit       string            `json:"unit"`
	Limit      *float64          `json:"limit,omitempty"`
	Comparison measureComparison `json:"comparison,omitempty"`
	Gated      bool              `json:"gated"`
	State      measureState      `json:"state"`
	Basis      *measureBasis     `json:"basis,omitempty"`
	Reason     string            `json:"reason,omitempty"`
}

type measureBasis struct {
	AtOrBelow int64 `json:"at_or_below"`
	Total     int64 `json:"total"`
}

const (
	exitAllPass    = 0
	exitFailed     = 1
	exitUnmeasured = 2
)

func reportExit(measures []measure) (int, []string) {
	var failed, unmeasured []string
	for _, m := range measures {
		if !m.Gated {
			continue
		}
		switch m.State {
		case measurePass:
		case measureFail:
			failed = append(failed, m.ID)
		default:
			unmeasured = append(unmeasured, m.ID)
		}
	}
	switch {
	case len(failed) > 0:
		return exitFailed, failed
	case len(unmeasured) > 0:
		return exitUnmeasured, unmeasured
	}
	return exitAllPass, nil
}

func renderFleetMarkdown(b *strings.Builder, f *reportFleet) {
	if f == nil {
		return
	}
	fmt.Fprint(b, "\n## Fleet peers\n\n")
	fmt.Fprintln(b, "| build | image digest | schema version | schema creatable | owner lock protocol | file store | embedder | first heartbeat | last heartbeat |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, p := range f.Peers {
		digest := p.ImageDigest
		if digest == "" {
			digest = "—"
		}
		fmt.Fprintf(b, "| %s | %s | %d | %d | %d | %t | %s | %s | %s |\n",
			p.Build, digest, p.SchemaVersion, p.SchemaCreatable, p.OwnerLockProtocol, p.FileStore,
			p.EmbedderIdentity, p.FirstHeartbeat.UTC().Format(time.RFC3339), p.LastHeartbeat.UTC().Format(time.RFC3339))
	}
	if len(f.MissingImages) > 0 {
		fmt.Fprintf(b, "\nBuilds -images did not name (empty digest): %s.\n", strings.Join(f.MissingImages, ", "))
	}
}

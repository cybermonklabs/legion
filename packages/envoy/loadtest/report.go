package main

import (
	"fmt"
	"strings"
	"time"
)

// The report (K5 of dispatch://INFRA-7159's plan): report.json and its rendering REPORT.md,
// written by the judge and read by the siblings' checks and the tester. It is a run's identity and
// a list of named measures, each with its limit; a sibling adds its own measure under its own id.

// The report's file names.
const (
	reportFile         = "report.json"
	reportMarkdownFile = "REPORT.md"
)

// reportSchema is the version of report's shape.
const reportSchema = 1

// report is report.json.
type report struct {
	Schema   int       `json:"schema"`
	Run      reportRun `json:"run"`
	Measures []measure `json:"measures"`
	// Fleet is the run's fleet.peers (reportFleet), nil for a run with no fleet.json: judge-input
	// reads fleet.json into it (loadgen fleet-peers) and the report carries it ungated, beside the
	// run's identity.
	Fleet *reportFleet `json:"fleet,omitempty"`
	// CPU says where the database's CPU lines came from and what they judge; nil for a run whose
	// step holds no CPU file.
	CPU *reportCPU `json:"cpu,omitempty"`
	// Layout, Background, Rollout, Minutes, StandIns and DisturbedPods are a cluster copy's run's
	// sections (report_sections.go), and Sizing its sizing (sizing.go): each nil or empty for a run
	// that wrote none, whose REPORT.md says so in the section's place.
	Layout             *stepLayout          `json:"layout,omitempty"`
	Background         reportBackground     `json:"background"`
	Rollout            *stepRollout         `json:"rollout,omitempty"`
	Minutes            []minuteFailures     `json:"minutes,omitempty"`
	StandIns           *stepStandIns        `json:"stand_ins,omitempty"`
	DisturbedPods      *reportDisturbedPods `json:"disturbed_pods,omitempty"`
	Sizing             *reportSizing        `json:"sizing,omitempty"`
	FixturePreparation *fixturePreparation  `json:"fixture_preparation,omitempty"`
	Readings           *reportReadings      `json:"readings,omitempty"`
}

// reportCPU is the source of the report's database CPU lines: the source (pod or cloudsql), the
// file the judge read, the database it measured by name, the metric as that file names it, and
// what the lines judge.
type reportCPU struct {
	Source   string `json:"source"`
	File     string `json:"file"`
	Instance string `json:"instance"`
	Metric   string `json:"metric"`
	Judges   string `json:"judges"`
}

// reportFleet is the report's fleet.peers (P-195 items 1 and 6): one entry per Dispatch process of
// the run, read from the copy's public.server_processes (internal/dispatch/processes), each with
// the image digest of its build. loadgen fleet-peers writes it to fleet.json, judge-input reads it,
// and the report carries it. MissingImages names each build -images did not name, whose peer holds
// an empty digest.
type reportFleet struct {
	Peers         []fleetPeer `json:"peers"`
	MissingImages []string    `json:"missing_images"`
}

// fleetPeer is one Dispatch process of the run, as public.server_processes held it: its build (the
// commit, the key of the -images map), the fleet columns it registered, its first heartbeat
// (started_at) and last (heartbeat_at), and the image digest of its build.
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

// reportRun is what the report's measures were measured on.
type reportRun struct {
	RunID             string `json:"run_id"`
	ServerImageDigest string `json:"server_image_digest"`
	ServerCommit      string `json:"server_commit"`
	// ServerCommitUnread is why the run names no server commit (serverBuildOf).
	ServerCommitUnread string `json:"server_commit_unread,omitempty"`
	HarnessCommit      string `json:"harness_commit"`
	// MixSHA256 is the mix document's sha256 (mixSource.SHA256), MixChanges each -mix-change the
	// run made of it, as written.
	MixSHA256  string   `json:"mix_sha256"`
	MixChanges []string `json:"mix_changes"`
	// CopyRecordSHA256 is the sha256 of the copy's copy.json.
	CopyRecordSHA256 string          `json:"copy_record_sha256"`
	Multiples        reportMultiples `json:"multiples"`
	// FamiliesVersion is the version of the classifier's table the measures' families come from.
	FamiliesVersion int          `json:"families_version"`
	Window          reportWindow `json:"window"`
	// NamedChanges are the -named-changes the run was judged against, each with its commit, the
	// build's commit and whether the build holds it; absent for a judge given none.
	NamedChanges []heldChange `json:"named_changes,omitempty"`
}

// reportMultiples are the run's three independent multiples (P-dispatch-server-066).
type reportMultiples struct {
	// Corpus is the copy's multiple of the clone (copyRecord.Multiple).
	Corpus int `json:"corpus"`
	// Rate multiplies each route's rate, Session the live sessions, their polls and sockets.
	Rate    float64 `json:"rate"`
	Session float64 `json:"session"`
}

// reportWindow is the measured window, [From, To), warm-up and drain outside it.
type reportWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// measureState is a measure's verdict.
type measureState string

const (
	measurePass       measureState = "pass"
	measureFail       measureState = "fail"
	measureUnmeasured measureState = "unmeasured"
)

// measureComparison is how a measure's value is held to its limit, the limit included.
type measureComparison string

const (
	compareAtMost  measureComparison = "<="
	compareAtLeast measureComparison = ">="
)

// measureValueKind says how a measure's value was had.
type measureValueKind string

const (
	// valueInterpolated is a percentile interpolated inside its bucket: shown, while its verdict
	// is the count at or below the limit's bucket over the total (measureBasis).
	valueInterpolated measureValueKind = "interpolated"
)

// The units of a measure's value and limit.
const (
	unitSeconds = "s"
	unitRatio   = "ratio"
	unitCount   = "count"
	unitGiB     = "GiB"
)

// The ids of the measures whose id names no family, route or probe line. Each id is stable: a
// sibling's check reads a measure by it.
const (
	measureErrorsAll5xx  = "errors.all.5xx_rate"
	measureLiveP99Format = "live.%s.p99" // delivery path: live.socket.p99
	measureLiveUnstamped = "live.unstamped"
	// live.socket.before_start: the deliveries the server timed from their event's created_at.
	measureLiveBeforeStartFormat = "live.%s.before_start"
	// The window's oldest-unsent readings of events committed before it: their count and greatest.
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
	measureFamilyIDFormat        = "family.%s.%s.%s" // family, kind, statistic: family.issue-read.read.p95
	measureRouteIDFormat         = "route.%s %s.%s"  // method, pattern, statistic: route.GET /api/v1/issues/{key}.p99
	measureProbeIDFormat         = "probe.%s.leaks"  // family: probe.events.leaks
	measureAgreementFormat       = "series.agreement.%s.p95"
)

// measure is one named measure of the run.
type measure struct {
	ID string `json:"id"`
	// Value is nil for a measure that is unmeasured.
	Value     *float64         `json:"value"`
	ValueKind measureValueKind `json:"value_kind,omitempty"`
	Unit      string           `json:"unit"`
	// Limit and Comparison are nil and empty for a diagnostic that has no limit.
	Limit      *float64          `json:"limit,omitempty"`
	Comparison measureComparison `json:"comparison,omitempty"`
	// Gated is whether the run's verdict holds the measure to its limit (reportExit).
	Gated bool         `json:"gated"`
	State measureState `json:"state"`
	// Basis is what a verdict was decided on; nil where the value alone decides it.
	Basis *measureBasis `json:"basis,omitempty"`
	// Reason says why a measure is unmeasured, or what a diagnostic leaves out.
	Reason string `json:"reason,omitempty"`
}

// measureBasis is, for a percentile, the count of observations at or below the limit's bucket and
// the count of all of them.
type measureBasis struct {
	AtOrBelow int64 `json:"at_or_below"`
	Total     int64 `json:"total"`
}

// The judge's exit statuses over its measures (reportExit).
const (
	exitAllPass    = 0
	exitFailed     = 1
	exitUnmeasured = 2
)

// reportExit is the judge's exit status over measures and the ids it names, each on its own line:
// 1 naming every gated measure that fails when one does; else 2 naming every gated measure that is
// unmeasured when one is; else 0, every gated measure passing, naming none. A gated measure in no
// state of the three is unmeasured, never a pass. A measure that is not gated decides nothing.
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

// renderFleetMarkdown appends the fleet.peers section to b: one row per Dispatch process of the
// run, with the image digest of its build, and then the builds -images did not name. It writes
// nothing for a run with no fleet section (a nil reportFleet).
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

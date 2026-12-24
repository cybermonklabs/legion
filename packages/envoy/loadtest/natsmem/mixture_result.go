package main

import "time"

// GateReadings are the identity and version readings every run takes before it makes a store.
// ProfileBinding states that a profiling endpoint's slot is the operator's binding: pprof names
// no server, so the run cannot observe which server answers it.
type GateReadings struct {
	RequiredVersion string       `json:"required_version"`
	ProfileBinding  string       `json:"profile_binding"`
	Servers         []ServerGate `json:"servers"`
	Passed          bool         `json:"passed"`
}

// ServerGate is one slot's readings: the monitor's /varz identity and version, and the identity
// and version a client dialled to that slot's client URL alone was told by its server.
type ServerGate struct {
	Slot           int    `json:"slot"`
	MonitorName    string `json:"monitor_name"`
	MonitorID      string `json:"monitor_id"`
	MonitorVersion string `json:"monitor_version"`
	ClientName     string `json:"client_name"`
	ClientID       string `json:"client_id"`
	ClientVersion  string `json:"client_version"`
	ProfileSlot    int    `json:"profile_slot"`
	MaxPayload     int64  `json:"max_payload"`
}

// StreamGate is the measured stream's configuration and placement as the cluster read it back.
type StreamGate struct {
	Replicas        int      `json:"replicas"`
	Servers         []string `json:"servers"`
	MaxAge          string   `json:"max_age"`
	DuplicateWindow string   `json:"duplicate_window"`
	MaxMsgSize      int32    `json:"max_msg_size"`
	Passed          bool     `json:"passed"`
}

// PacketAccounting is one built packet's sizes as nats.go v1.55.0's Msg encoding counts them.
// ExtraHeaderBytes is every header byte but the header block's frame and the Nats-Msg-Id line.
type PacketAccounting struct {
	SubjectBytes     int `json:"subject_bytes"`
	IDBytes          int `json:"id_bytes"`
	BodyBytes        int `json:"body_bytes"`
	HeaderBytes      int `json:"header_bytes"`
	ExtraHeaderBytes int `json:"extra_header_bytes"`
}

// MixtureMemberResult echoes one member beside its first packet's accounting.
type MixtureMemberResult struct {
	Member MixtureMember    `json:"member"`
	Packet PacketAccounting `json:"packet"`
}

// BoundaryControl is one header-bound member's admission control: the bound packet
// acknowledged, then the same constructor and headers with an ID one byte longer refused with
// JetStream error 10097, the stream's count and last_seq unchanged by the refusal.
type BoundaryControl struct {
	MemberID           string           `json:"member_id"`
	Bound              PacketAccounting `json:"bound"`
	Longer             PacketAccounting `json:"longer"`
	MaxPayload         int64            `json:"max_payload"`
	MaxMsgSize         int32            `json:"max_msg_size"`
	HeaderIDBudget     int              `json:"header_id_budget"`
	Before             StreamState      `json:"before"`
	AfterBound         StreamState      `json:"after_bound"`
	AfterLonger        StreamState      `json:"after_longer"`
	Acknowledged       bool             `json:"acknowledged"`
	AcceptedSequence   uint64           `json:"accepted_sequence"`
	RefusalCode        int              `json:"refusal_code"`
	RefusalErrorCode   uint16           `json:"refusal_error_code"`
	RefusalDescription string           `json:"refusal_description"`
	Unchanged          bool             `json:"unchanged"`
	Passed             bool             `json:"passed"`
}

// MixtureWindowResult is one window of the continuous run: its stored (Published), ID-bearing
// (IDAcknowledged) and ID-less CAS (NoIDRecords) writes, its schedule and the times it achieved,
// its checkpoint's stream state, and its heap rise at the checkpoint and at its sampled peak.
type MixtureWindowResult struct {
	Name               string       `json:"name"`
	Published          int          `json:"published"`
	IDAcknowledged     int          `json:"id_acknowledged"`
	NoIDRecords        int          `json:"no_id_records"`
	ScheduledStart     time.Time    `json:"scheduled_start"`
	ScheduledEnd       time.Time    `json:"scheduled_end"`
	FirstPublish       time.Time    `json:"first_publish"`
	LastPublish        time.Time    `json:"last_publish"`
	AllAcknowledged    time.Time    `json:"all_acknowledged"`
	CheckpointAt       time.Time    `json:"checkpoint_at"`
	PacingPerSecond    float64      `json:"pacing_per_second"`
	State              StreamState  `json:"state"`
	FirstSequence      uint64       `json:"first_sequence"`
	EndRiseBytes       int64        `json:"end_rise_bytes"`
	PeakRiseBytes      int64        `json:"peak_rise_bytes"`
	PeakBytesPerLiveID float64      `json:"peak_bytes_per_live_id"`
	Servers            []PeakServer `json:"servers"`
}

// MixtureResult is the two-window run (-mixture). Completed is false, and Failure holds the
// refusal, for every run that stopped before its measurement ended: such a result keeps the gate
// and control evidence it took and is never a coefficient. BytesPerLiveID is the largest
// whole-heap rise sampled across the run divided by LiveIDs, with no count factor for expired
// references; the today and ten-times figures multiply it by the capture's conservative initial
// count, and the ten-times one is an extrapolation.
type MixtureResult struct {
	Completed                 bool                  `json:"completed"`
	Failure                   string                `json:"failure,omitempty"`
	InputSHA256               string                `json:"input_sha256"`
	ReviewSHA256              string                `json:"review_sha256"`
	Input                     MixtureInput          `json:"input"`
	Members                   []MixtureMemberResult `json:"members"`
	Window                    string                `json:"window"`
	OriginalWindow            string                `json:"original_window"`
	WindowShortened           bool                  `json:"window_shortened"`
	Schedule                  string                `json:"schedule"`
	SettleMargin              string                `json:"settle_margin"`
	StreamGate                StreamGate            `json:"stream_gate"`
	BoundaryControls          []BoundaryControl     `json:"boundary_controls"`
	BaselineFirst             []ServerReading       `json:"baseline_first"`
	BaselineSecond            []ServerReading       `json:"baseline_second"`
	Windows                   []MixtureWindowResult `json:"windows"`
	WholeRun                  PeakRun               `json:"whole_run"`
	WholeRunRiseBytes         int64                 `json:"whole_run_rise_bytes"`
	LiveIDs                   int                   `json:"live_ids"`
	BytesPerLiveID            float64               `json:"bytes_per_live_id"`
	CoefficientDenominator    string                `json:"coefficient_denominator"`
	LargestStoredFill         int                   `json:"largest_stored_fill"`
	LargestIDFill             int                   `json:"largest_id_fill"`
	TodayIDs                  int                   `json:"today_ids"`
	TenTimesIDs               int64                 `json:"ten_times_ids"`
	TodayNotificationBytes    float64               `json:"today_notification_bytes"`
	TenTimesNotificationBytes float64               `json:"ten_times_notification_bytes"`
	TenTimesInterpretation    string                `json:"ten_times_interpretation"`
}

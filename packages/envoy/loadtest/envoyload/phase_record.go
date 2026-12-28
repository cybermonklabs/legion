package envoyload

import (
	"maps"
	"slices"
	"time"
)

// PhaseProfile is the profile a phase ran: its version, whether that version is provisional, its
// scale, the steps and multiplied axes the run file names, and the schedule's seed.
type PhaseProfile struct {
	Version     string             `json:"version"`
	Provisional bool               `json:"provisional"`
	Scale       *string            `json:"scale"`
	Steps       []float64          `json:"steps"`
	Axes        map[string]float64 `json:"axes"`
	Seed        int64              `json:"seed"`
}

// PhaseMeasures is what a run measured in one phase or step, under the names of
// results-v1.schema.json's phase. The driver writes it, and the judge and SummarizeR3 read it.
type PhaseMeasures struct {
	Name                    string                   `json:"name"`
	Step                    *int                     `json:"step"`
	Profile                 PhaseProfile             `json:"profile"`
	PreparedAt              time.Time                `json:"prepared_at"`
	StartedAt               time.Time                `json:"started_at"`
	RampEndAt               time.Time                `json:"ramp_end_at"`
	EndedAt                 time.Time                `json:"ended_at"`
	SettledAt               *time.Time               `json:"settled_at"`
	ComparisonCutAt         time.Time                `json:"comparison_cut_at"`
	ReplayRatePerS          *float64                 `json:"replay_rate_per_s"`
	Offered                 *OfferedMeasures         `json:"offered"`
	Load                    *StepLoad                `json:"load"`
	Counts                  *StorageToReceiptSummary `json:"counts"`
	LostDeliveries          []LostDelivery           `json:"lost_deliveries"`
	UndecidedDeliveries     []LostDelivery           `json:"undecided_deliveries"`
	UnowedReceipts          []LostDelivery           `json:"unowed_receipts"`
	RoleForwards            []ForwardedRoleMessage   `json:"role_forwards"`
	UnreadableMessages      int                      `json:"unreadable_messages"`
	Answers                 *R3Answers               `json:"answers"`
	RequestAnswers          *ObservationParts        `json:"request_answers"`
	KVWritesPerS            map[string]float64       `json:"kv_writes_per_s"`
	StreamBytesRead         *uint64                  `json:"stream_bytes_read"`
	StreamBytesPerDelivered *float64                 `json:"stream_bytes_per_delivered"`
	StreamReads             map[string]StreamReads   `json:"stream_reads"`
	StreamReadsThroughAt    *time.Time               `json:"stream_reads_through_at"`
	Events                  []string                 `json:"events"`
	Fault                   *string                  `json:"fault"`
}

// PhaseRecord is a phase as the driver writes it: its measures, and the sessions, answers and
// frames they come from.
type PhaseRecord struct {
	PhaseMeasures
	Sessions         stepSessions             `json:"sessions"`
	Stops            []StopTranscript         `json:"session_stops"`
	Registrations    []RegistrationTranscript `json:"registration_transcripts"`
	Frames           []FrameTranscript        `json:"recipient_transcripts"`
	ServiceConsumers serviceConsumerPhase     `json:"service_consumers"`
	OfferedLabels    *[]OfferedLabel          `json:"offered_labels,omitempty"`
}

// ForwardedRoleMessage is a role message of a phase's measured window whose kept copy the listener
// forwarded: the message as the stream stored it, the session it was first owed to, and its forwards
// to a session that held its role by then, in the order the stream stored them. A receipt of a
// forward is a receipt of the message.
type ForwardedRoleMessage struct {
	StreamSeq uint64        `json:"stream_seq"`
	Subject   string        `json:"subject"`
	StoredAt  time.Time     `json:"stored_at"`
	SessionID string        `json:"session_id"`
	Forwards  []RoleForward `json:"forwards"`
}

// RoleForward is one forward of a role message: the session it went to, its own stream sequence, and
// whether the phase counts it as a delivery of its own too.
type RoleForward struct {
	SessionID string `json:"session_id"`
	StreamSeq uint64 `json:"stream_seq"`
	Counted   bool   `json:"counted"`
}

type phaseWindow struct {
	rampEnd, ended time.Time
	settled, cut   time.Time
	onTheWay       time.Duration
}

func (w phaseWindow) measures(storedAt time.Time) bool {
	return !storedAt.Before(w.rampEnd) && storedAt.Before(w.ended)
}

func (w phaseWindow) receiptsUntil() time.Time {
	if w.settled.IsZero() {
		return w.cut
	}
	return w.settled
}

func (w phaseWindow) received(frames []FrameTranscript) []FrameTranscript {
	until := w.receiptsUntil()
	received := make([]FrameTranscript, 0, len(frames))
	for _, frame := range frames {
		if !frame.ReceivedAt.After(until) {
			received = append(received, frame)
		}
	}
	return received
}

type phaseCounts struct {
	stored    []StoredMessage
	summary   StorageToReceiptSummary
	owed      []LostDelivery
	lost      []LostDelivery
	undecided []LostDelivery
	unowed    []LostDelivery
	forwarded []ForwardedRoleMessage
}

func countPhase(window phaseWindow, stored []StoredMessage, frames []FrameTranscript, registrations []RegistrationTranscript, away sessionAbsences, ledger *RecipientLedger) phaseCounts {
	counts := phaseCounts{stored: []StoredMessage{}, lost: []LostDelivery{}, undecided: []LostDelivery{}, unowed: []LostDelivery{}, forwarded: []ForwardedRoleMessage{}}
	bySequence := map[uint64]StoredMessage{}
	for _, message := range stored {
		if window.measures(message.StoredAt) {
			counts.stored = append(counts.stored, message)
			bySequence[message.StreamSeq] = message
		}
	}
	received := window.received(frames)
	type delivery struct {
		session string
		seq     uint64
	}
	counted, forwards := map[delivery]bool{}, map[delivery]bool{}
	accounting := DeliveryAccounting{Registrations: registrations, Away: away, OnTheWay: window.onTheWay, Until: window.receiptsUntil(),
		Each: func(outcome DeliveryOutcome, d LostDelivery) {
			counted[delivery{d.SessionID, d.StreamSeq}] = true
			switch outcome {
			case DeliveryLost:
				counts.lost, counts.owed = append(counts.lost, d), append(counts.owed, d)
			case DeliveryReceived:
				counts.owed = append(counts.owed, d)
			case DeliveryUndecided:
				counts.undecided = append(counts.undecided, d)
			}
		}}
	counts.summary = accounting.CountStorageToReceipt(counts.stored, ledger, received)
	for _, message := range counts.stored {
		if message.RecipientKind != RecipientRole {
			continue
		}
		for _, owed := range ledger.EligibleRecipients(message).owed {
			if len(owed.forwards) == 0 || !counted[delivery{owed.session, message.StreamSeq}] {
				continue
			}
			forwarded := ForwardedRoleMessage{StreamSeq: message.StreamSeq, Subject: message.Subject, StoredAt: message.StoredAt, SessionID: owed.session}
			for _, forward := range owed.forwards {
				at := delivery{forward.SessionID, forward.StreamSeq}
				forwards[at] = true
				forwarded.Forwards = append(forwarded.Forwards, RoleForward{SessionID: at.session, StreamSeq: at.seq, Counted: counted[at]})
			}
			counts.forwarded = append(counts.forwarded, forwarded)
		}
	}
	for _, frame := range received {
		message, measured := bySequence[frame.StreamSeq]
		at := delivery{frame.SessionID, frame.StreamSeq}
		if measured && !counted[at] && !forwards[at] {
			counted[at] = true
			counts.unowed = append(counts.unowed, LostDelivery{SessionID: frame.SessionID, StreamSeq: frame.StreamSeq, Subject: message.Subject, StoredAt: message.StoredAt})
		}
	}
	return counts
}

func (p PhaseMeasures) recount(registrations []RegistrationTranscript, frames []FrameTranscript) StorageToReceiptSummary {
	window := phaseWindow{rampEnd: p.RampEndAt, ended: p.EndedAt, cut: p.ComparisonCutAt}
	if p.SettledAt != nil {
		window.settled = *p.SettledAt
	}
	type delivery struct {
		session string
		seq     uint64
	}
	uncounted, had := make(map[delivery]bool, len(p.UnowedReceipts)), map[delivery]bool{}
	for _, d := range p.UnowedReceipts {
		uncounted[delivery{d.SessionID, d.StreamSeq}] = true
	}
	received := window.received(frames)
	for _, f := range received {
		had[delivery{f.SessionID, f.StreamSeq}] = true
	}
	stored, owed, counted := map[uint64]StoredMessage{}, map[uint64][]obligation{}, map[delivery]bool{}
	owe := func(session string, m StoredMessage, forwards ...RoleFrameForward) {
		if _, found := stored[m.StreamSeq]; !found {
			stored[m.StreamSeq] = m
		}
		if at := (delivery{session, m.StreamSeq}); !counted[at] {
			counted[at] = true
			owed[m.StreamSeq] = append(owed[m.StreamSeq], obligation{session: session, forwards: forwards})
		}
	}
	for _, f := range p.RoleForwards {
		reached, forwards := had[delivery{f.SessionID, f.StreamSeq}], make([]RoleFrameForward, 0, len(f.Forwards))
		for _, forward := range f.Forwards {
			at := delivery{forward.SessionID, forward.StreamSeq}
			forwards = append(forwards, RoleFrameForward{SessionID: at.session, StreamSeq: at.seq})
			reached = reached || had[at]
			if !forward.Counted {
				uncounted[at] = true
			}
		}
		if reached {
			owe(f.SessionID, StoredMessage{StreamSeq: f.StreamSeq, Subject: f.Subject, StoredAt: f.StoredAt}, forwards...)
		}
	}
	for _, f := range received {
		if window.measures(f.StoredAt) && !uncounted[delivery{f.SessionID, f.StreamSeq}] {
			owe(f.SessionID, StoredMessage{StreamSeq: f.StreamSeq, Subject: f.Subject, StoredAt: f.StoredAt})
		}
	}
	for _, missing := range [][]LostDelivery{p.LostDeliveries, p.UndecidedDeliveries} {
		for _, d := range missing {
			owe(d.SessionID, StoredMessage{StreamSeq: d.StreamSeq, Subject: d.Subject, StoredAt: d.StoredAt})
		}
	}
	return DeliveryAccounting{Registrations: registrations}.count(slices.Collect(maps.Values(stored)), func(m StoredMessage) []obligation { return owed[m.StreamSeq] }, received)
}

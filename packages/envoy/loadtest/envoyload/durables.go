package envoyload

// durables.go names the durables H9 and H10 compare through (COUNTERS.md, "The harness's own
// record (H9)"; docs/architecture.md, "Service durables" and "Recipients of a stored message"):
//
//   - a session's consumer, s-<session id> (bus.SessionConsumerName), whose creations after its
//     first are the consumer restarts and whose acknowledgements give the open receipts;
//   - a service durable, whose value of the durable label servicedurables.Label gives, counted
//     either by the acknowledgements its program sends (the listener's and Dispatch's) or by the
//     messages its floor passed (the daemon's, the OSS Verify Job's and every other);
//   - the census's own durable envoy-stream-census (bus.CensusDurable), whose consumer info gives
//     the census backlog;
//   - the machine's binding durable listener-<machine id> (bus.ListenerDurable), which the binding
//     reads take and which is also the listener's service durable, under the label listener.
//
// A role is a recipient kind (RecipientRole) with no consumer of its own: a role message counts
// its role, never the session that holds it. A consumer with no durable name, an operator's
// ephemeral consumer or the census holder's passed-over read, is none of these and counts nowhere.

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/servicedurables"
)

// DurableKind is the kind of a consumer of the notification stream, as the comparator takes it.
type DurableKind string

const (
	// DurableSession is a session's consumer.
	DurableSession DurableKind = "session"
	// DurableServiceDurable is a service durable other than a listener's machine durable.
	DurableServiceDurable DurableKind = "service_durable"
	// DurableCensus is the census's own durable.
	DurableCensus DurableKind = "census"
	// DurableBinding is a listener's machine durable, the machine's binding.
	DurableBinding DurableKind = "binding"
	// DurableNone is a consumer the comparator counts nowhere: one with no durable name, or a
	// passed-over read.
	DurableNone DurableKind = "none"
)

// Durable is one consumer of the notification stream as the comparator takes it: its name, its
// kind, the session a session's consumer names, the machine a binding durable names, and the
// durable label of a service durable or a binding durable.
type Durable struct {
	Name      string      `json:"name"`
	Kind      DurableKind `json:"kind"`
	SessionID string      `json:"session_id,omitempty"`
	MachineID string      `json:"machine_id,omitempty"`
	Label     string      `json:"label,omitempty"`
}

// sessionFreshPrefix begins a session consumer's name in the fresh naming mode, session~<random>,
// which names its session only in its metadata (consumernames.SessionIDMetadataKey).
const sessionFreshPrefix = consumernames.SessionPrefix + "~"

// ClassifyDurable is the durable a consumer of the notification stream named name is: a session's
// consumer s-<session id>, or session~<random> with no session the name gives; the census's own
// durable; a listener's machine durable listener-<machine id>, fresh names of it among them, whose
// label is listener; any other durable name a service durable under its servicedurables.Label; and
// an empty name or a passed-over read none.
func ClassifyDurable(name string) Durable {
	switch {
	case name == "" || strings.HasPrefix(name, passedOverConsumerNamePrefix):
		return Durable{Name: name, Kind: DurableNone}
	case strings.HasPrefix(name, sessionConsumerNamePrefix):
		if id := strings.TrimPrefix(name, sessionConsumerNamePrefix); id != "" {
			return Durable{Name: name, Kind: DurableSession, SessionID: id}
		}
	case strings.HasPrefix(name, sessionFreshPrefix):
		return Durable{Name: name, Kind: DurableSession}
	case name == bus.CensusDurable:
		return Durable{Name: name, Kind: DurableCensus}
	}
	logical := consumernames.LogicalOf(name)
	if machine, ok := strings.CutPrefix(logical, consumernames.ListenerDurablePrefix); ok && machine != "" {
		return Durable{Name: name, Kind: DurableBinding, MachineID: machine, Label: servicedurables.Label(logical)}
	}
	return Durable{Name: name, Kind: DurableServiceDurable, Label: servicedurables.Label(name)}
}

// DurableCount is how the program that counts a service durable counts it
// (docs/architecture.md, "Service durables", the column "Its count").
type DurableCount string

const (
	// CountAcknowledgements: each acknowledgement the durable's own program sends, counted where
	// it sends it (envoy_service_durable_acknowledgements_total).
	CountAcknowledgements DurableCount = "acknowledgements"
	// CountFloorPassed: the stored messages the durable's floor passed, counted by the census
	// holder (envoy_service_durable_floor_passed_messages_total), for a durable whose program
	// serves no metrics.
	CountFloorPassed DurableCount = "floor_passed"
)

// ackCountedLabels are the durable labels whose program counts its own acknowledgements: Dispatch's
// three and every listener's machine durable. Every other label is counted by its floor.
var ackCountedLabels = []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable, "listener"}

// CountOf is how label's durables are counted.
func CountOf(label string) DurableCount {
	if slices.Contains(ackCountedLabels, label) {
		return CountAcknowledgements
	}
	return CountFloorPassed
}

// ErrNotAServiceDurable is a durable the comparator was given as a service durable that is none:
// a session's consumer, the census's own durable or a consumer with no durable name.
var ErrNotAServiceDurable = errors.New("the consumer is no service durable")

// serviceLabel is d's durable label, or ErrNotAServiceDurable for a durable that has none.
func (d Durable) serviceLabel() (string, error) {
	if d.Kind != DurableServiceDurable && d.Kind != DurableBinding {
		return "", fmt.Errorf("%w: %s is a %s consumer", ErrNotAServiceDurable, d.Name, d.Kind)
	}
	return d.Label, nil
}

// SessionRestarts is the consumer restarts the servers' consumer advisories show: for each
// session's consumer, its creations after its first, summed, in the order the tap took them. A
// creation of a fresh-named session consumer, whose advisory names no session, is an error, as is
// an advisory the tap took on another stream: neither can be counted for a session.
func SessionRestarts(advisories []AdvisoryObservation) (int, error) {
	created := map[string]int{}
	var problems []error
	for _, a := range advisories {
		if a.Event != AdvisoryCreated {
			continue
		}
		d := ClassifyDurable(a.Consumer)
		if d.Kind != DurableSession {
			continue
		}
		switch {
		case a.Stream != bus.Stream:
			problems = append(problems, fmt.Errorf("%s: a session consumer's creation on stream %q, not %s", a.label(), a.Stream, bus.Stream))
		case d.SessionID == "":
			problems = append(problems, fmt.Errorf("%s: the fresh-named session consumer %s names no session", a.label(), a.Consumer))
		default:
			created[d.SessionID]++
		}
	}
	if len(problems) > 0 {
		return 0, errors.Join(problems...)
	}
	restarts := 0
	for _, n := range created {
		restarts += n - 1
	}
	return restarts, nil
}

// ConsumerInfoRead is one read of a consumer's info by the harness's own user: when it was sent
// and answered, the consumer's name, its acknowledgement floor's stream sequence, and its pending
// and acknowledgement-pending counts.
type ConsumerInfoRead struct {
	SentAt        time.Time `json:"sent_at"`
	AnsweredAt    time.Time `json:"answered_at"`
	Consumer      string    `json:"consumer"`
	AckFloor      uint64    `json:"ack_floor_stream_seq"`
	NumPending    uint64    `json:"num_pending"`
	NumAckPending int       `json:"num_ack_pending"`
}

// ParseConsumerInfo reads payload, the JSON answer to $JS.API.CONSUMER.INFO, sent at sentAt and
// answered at answeredAt. It refuses an error answer and an answer that names no consumer.
func ParseConsumerInfo(payload []byte, sentAt, answeredAt time.Time) (ConsumerInfoRead, error) {
	var answer struct {
		jetstream.ConsumerInfo
		Error *struct {
			Code        int    `json:"code"`
			ErrCode     int    `json:"err_code"`
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &answer); err != nil {
		return ConsumerInfoRead{}, fmt.Errorf("a consumer info answer: %w", err)
	}
	if answer.Error != nil {
		return ConsumerInfoRead{}, fmt.Errorf("a consumer info answer is the error %d (%d): %s", answer.Error.Code, answer.Error.ErrCode, answer.Error.Description)
	}
	if answer.Name == "" {
		return ConsumerInfoRead{}, errors.New("a consumer info answer names no consumer")
	}
	return ConsumerInfoRead{SentAt: sentAt, AnsweredAt: answeredAt, Consumer: answer.Name, AckFloor: answer.AckFloor.Stream,
		NumPending: answer.NumPending, NumAckPending: answer.NumAckPending}, nil
}

// CensusBacklog is the census's backlog an independent read of its durable's info gives: the
// messages the durable has not delivered (num_pending) and those it delivered and holds
// unacknowledged (num_ack_pending), as the listener sets envoy_stream_census_pending
// (cmd/listener/census_frontier.go). A read of another consumer is refused.
func CensusBacklog(read ConsumerInfoRead) (float64, error) {
	if read.Consumer != bus.CensusDurable {
		return 0, fmt.Errorf("the census backlog is read from %s, not from %s", bus.CensusDurable, read.Consumer)
	}
	if read.NumAckPending < 0 {
		return 0, fmt.Errorf("the census durable's info reads num_ack_pending %d", read.NumAckPending)
	}
	return float64(read.NumPending) + float64(read.NumAckPending), nil
}

// AckFloorPositions is the harness's value of envoy_service_durable_ack_floor{durable} from its own
// consumer-info reads at one settle point: for each label, the lowest acknowledgement floor among
// that label's durables. A read of a consumer that is no service durable is refused.
func AckFloorPositions(reads []ConsumerInfoRead) (map[string]uint64, error) {
	out := map[string]uint64{}
	for _, r := range reads {
		label, err := ClassifyDurable(r.Consumer).serviceLabel()
		if err != nil {
			return nil, err
		}
		if floor, seen := out[label]; !seen || r.AckFloor < floor {
			out[label] = r.AckFloor
		}
	}
	return out, nil
}

// FloorRead is one read of a stand-in durable's acknowledgement floor by the harness's own user.
type FloorRead struct {
	At       time.Time `json:"at"`
	AckFloor uint64    `json:"ack_floor_stream_seq"`
}

// FloorWindow is one stand-in durable between two reads of its floor: its name, its filter
// subjects (none takes every subject), and the reads before and after.
type FloorWindow struct {
	Durable string     `json:"durable"`
	Filters []string   `json:"filters"`
	Before  *FloorRead `json:"before"`
	After   *FloorRead `json:"after"`
}

// FloorEvidence is the harness's record of the floor counting (COUNTERS.md, H9, "Messages a floor
// passed"): the stored messages its independent ordered consumer read; the messages its own purges
// removed between floor reads, each with the sequence and subject its publish's acknowledgement
// gave, which the ordered consumer may never have read; and each stand-in durable it made and
// acknowledges itself, between two floor reads.
type FloorEvidence struct {
	Stored  []StoredMessage `json:"stored"`
	Purged  []StoredMessage `json:"purged"`
	Windows []FloorWindow   `json:"windows"`
}

// FloorCounts is what the floor counting must count, by durable label: the stored messages a floor
// passed, and the matching messages a purge removed before the floor passed them, which count as
// uncounted with reason unread.
type FloorCounts struct {
	Passed map[string]float64
	Unread map[string]float64
}

// FloorPassed is the harness's own count of the floor counting from ev: for each stand-in durable,
// the stored messages that match its filters with a sequence above its floor at the first read and
// at or below its floor at the second, a message its own purge removed counted as unread and not as
// passed, summed by durable label. A durable counted by its acknowledgements, a consumer that is no
// service durable, a missing read or a floor that moved back (a recreated durable) is an error:
// none of them is a count of a floor's advance.
func FloorPassed(ev FloorEvidence) (FloorCounts, error) {
	counts := FloorCounts{Passed: map[string]float64{}, Unread: map[string]float64{}}
	var problems []error
	for _, w := range ev.Windows {
		label, err := ClassifyDurable(w.Durable).serviceLabel()
		switch {
		case err != nil:
			problems = append(problems, err)
			continue
		case CountOf(label) != CountFloorPassed:
			problems = append(problems, fmt.Errorf("%s is counted by its acknowledgements (durable %q), not by its floor", w.Durable, label))
			continue
		case w.Before == nil || w.After == nil:
			problems = append(problems, fmt.Errorf("%s has no floor read before or after its window", w.Durable))
			continue
		case w.After.AckFloor < w.Before.AckFloor:
			problems = append(problems, fmt.Errorf("%s's floor moved back from %d to %d: a recreated durable is no floor advance", w.Durable, w.Before.AckFloor, w.After.AckFloor))
			continue
		case !w.After.At.After(w.Before.At):
			problems = append(problems, fmt.Errorf("%s's second floor read is not after its first", w.Durable))
			continue
		}
		if _, seen := counts.Passed[label]; !seen {
			counts.Passed[label], counts.Unread[label] = 0, 0
		}
		within := func(m StoredMessage) bool {
			return m.StreamSeq > w.Before.AckFloor && m.StreamSeq <= w.After.AckFloor &&
				(len(w.Filters) == 0 || slices.ContainsFunc(w.Filters, func(f string) bool { return subjectMatches(f, m.Subject) }))
		}
		for _, m := range ev.Purged {
			if within(m) {
				counts.Unread[label]++
			}
		}
		for _, m := range ev.Stored {
			if within(m) && !slices.ContainsFunc(ev.Purged, func(p StoredMessage) bool { return p.StreamSeq == m.StreamSeq }) {
				counts.Passed[label]++
			}
		}
	}
	if len(problems) > 0 {
		return FloorCounts{}, errors.Join(problems...)
	}
	return counts, nil
}

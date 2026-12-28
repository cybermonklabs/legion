package envoyload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/harnessdrop"
)

const storedDiscardMessage = "envoy harness discarded stored delivery"

// StoredDiscard is one tagged listener attempt, not a recipient receipt or a consumer-floor read.
// InstanceID identifies the process spool that supplied the JSON log line.
type StoredDiscard struct {
	InstanceID string    `json:"instance_id,omitempty"`
	At         time.Time `json:"time"`
	MachineID  string    `json:"machine_id"`
	ProcessID  string    `json:"process_id"`
	SessionID  string    `json:"session_id"`
	StreamID   string    `json:"stream_id"`
	StreamSeq  uint64    `json:"stream_seq"`
	Subject    string    `json:"subject"`
	StoredAt   time.Time `json:"stored_at"`
	Delivered  uint64    `json:"delivered"`
	AckSent    bool      `json:"ack_sent"`
	Error      string    `json:"error"`
}

type storedDeliveryKey struct {
	session string
	seq     uint64
}

type discardIdentity struct {
	session, stream string
	seq             uint64
}

func (d StoredDiscard) identity() discardIdentity {
	return discardIdentity{d.SessionID, d.StreamID, d.StreamSeq}
}

func parseStoredDiscards(log ProgramLog) ([]StoredDiscard, error) {
	records := []StoredDiscard{}
	for line := range bytes.Lines(log.Data) {
		if !bytes.Contains(line, []byte("envoy harness discarded")) {
			continue
		}
		if len(line) == 0 || line[len(line)-1] != '\n' {
			return records, fmt.Errorf("drop_after_storage: listener %s has a truncated discard line", log.InstanceID)
		}
		fields, err := uniqueJSONFields(line)
		if err != nil {
			return records, fmt.Errorf("drop_after_storage: listener %s discard line: %w", log.InstanceID, err)
		}
		for _, key := range []string{"time", "level", "msg", "machine_id", "process_id", "session_id", "stream_id", "stream_seq", "subject", "stored_at", "delivered", "ack_sent", "error"} {
			if raw, ok := fields[key]; !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return records, fmt.Errorf("drop_after_storage: listener %s discard line lacks %s", log.InstanceID, key)
			}
		}
		var record struct {
			Level   string `json:"level"`
			Message string `json:"msg"`
			StoredDiscard
		}
		if err := json.Unmarshal(line, &record); err != nil {
			return records, fmt.Errorf("drop_after_storage: listener %s discard line: %w", log.InstanceID, err)
		}
		d := record.StoredDiscard
		d.InstanceID = log.InstanceID
		if record.Level != "INFO" || record.Message != storedDiscardMessage || d.At.IsZero() || d.StoredAt.IsZero() || d.At.Before(d.StoredAt) ||
			strings.TrimSpace(d.MachineID) == "" || strings.TrimSpace(d.ProcessID) == "" || strings.TrimSpace(d.SessionID) == "" ||
			strings.TrimSpace(d.StreamID) == "" || strings.TrimSpace(d.Subject) == "" || d.StreamSeq == 0 || d.Delivered == 0 || d.AckSent != (d.Error == "") {
			return records, fmt.Errorf("drop_after_storage: listener %s has an invalid discard identity, time or acknowledgement result", log.InstanceID)
		}
		records = append(records, d)
	}
	return records, nil
}

func uniqueJSONFields(line []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(line))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, errors.New("expected a JSON field name")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate JSON field %s", key)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after JSON object")
	}
	return fields, nil
}

// DropProcess is one listener process of a drop_after_storage run: the window's eligible
// deliveries that it dropped or a recipient received from it, how many of those it dropped, and
// the deliveries stored outside the window that it dropped too. ProcessID is empty where it
// dropped none.
type DropProcess struct {
	InstanceID    string `json:"instance_id"`
	ProcessID     string `json:"process_id"`
	Eligible      int    `json:"eligible"`
	Dropped       int    `json:"dropped"`
	OutsideWindow int    `json:"outside_window"`
}

// DropReconciliation compares injector attempts with independent stored recipients and transcripts.
// Eligible is the window's deliveries that the listener counts for the fault (harnessdrop.Droppable).
// Processes holds each listener process that delivered or dropped one, by instance.
// ProcessesDropped is how many of them dropped a delivery stored inside the measured window.
// UnexplainedLost retains collateral loss rather than removing it from the loss band.
type DropReconciliation struct {
	Eligible          int             `json:"eligible"`
	Processes         []DropProcess   `json:"processes"`
	ProcessesDropped  int             `json:"processes_dropped"`
	Dropped           int             `json:"dropped"`
	DiscardedAttempts int             `json:"discarded_attempts"`
	MatchedLost       int             `json:"matched_lost"`
	UnexplainedLost   []LostDelivery  `json:"unexplained_lost"`
	UnmatchedDiscards []StoredDiscard `json:"unmatched_discards"`
	OutsideWindow     []StoredDiscard `json:"outside_window"`
	AfterCut          []StoredDiscard `json:"after_cut"`
	AckFailures       []StoredDiscard `json:"ack_failures"`
	ReceivedDiscards  []StoredDiscard `json:"received_discards"`
}

func reconcileStoredDiscards(cut faultCut, records []StoredDiscard) (DropReconciliation, error) {
	r := DropReconciliation{Processes: []DropProcess{}, UnexplainedLost: []LostDelivery{}, UnmatchedDiscards: []StoredDiscard{}, OutsideWindow: []StoredDiscard{}, AfterCut: []StoredDiscard{}, AckFailures: []StoredDiscard{}, ReceivedDiscards: []StoredDiscard{}}
	var problems []error
	if cut.StreamID == "" || cut.MeasuredFrom.IsZero() || !cut.WorkloadStoppedAt.After(cut.MeasuredFrom) || cut.SettledAt.IsZero() || cut.SettledAt.Before(cut.WorkloadStoppedAt) || cut.ComparisonCutAt.Before(cut.SettledAt) {
		problems = append(problems, errors.New("drop_after_storage: no settled independent window or stream identity"))
	}
	eligible := map[storedDeliveryKey]LostDelivery{}
	for _, d := range cut.Eligible {
		key := storedDeliveryKey{d.SessionID, d.StreamSeq}
		if _, exists := eligible[key]; exists {
			problems = append(problems, errors.New("drop_after_storage: duplicate eligible identity"))
		}
		eligible[key] = d
	}
	stored := map[uint64]StoredMessage{}
	for _, m := range cut.Stored {
		stored[m.StreamSeq] = m
	}
	lost := map[storedDeliveryKey]LostDelivery{}
	for _, d := range cut.Lost {
		key := storedDeliveryKey{d.SessionID, d.StreamSeq}
		if _, exists := lost[key]; exists {
			problems = append(problems, errors.New("drop_after_storage: duplicate lost identity"))
		}
		lost[key] = d
		e, eligibleHere := eligible[key]
		m, storedHere := stored[d.StreamSeq]
		if !eligibleHere || !storedHere || !sameStoredDelivery(e, d) || m.Subject != d.Subject || !m.StoredAt.Equal(d.StoredAt) {
			problems = append(problems, errors.New("drop_after_storage: lost identity is not independently stored and eligible"))
		}
	}
	if len(lost) != cut.Counts.Lost || len(eligible) != cut.Counts.Eligible-cut.Counts.Absent-cut.Counts.Undecided || len(stored) != cut.Counts.Stored ||
		cut.Counts.Delivered+cut.Counts.Lost != len(eligible) {
		problems = append(problems, errors.New("drop_after_storage: independent identities disagree with window counts"))
	}
	for key, d := range eligible {
		m, ok := stored[d.StreamSeq]
		if !ok || m.Subject != d.Subject || !m.StoredAt.Equal(d.StoredAt) ||
			d.StoredAt.Before(cut.MeasuredFrom) || !d.StoredAt.Before(cut.WorkloadStoppedAt) {
			problems = append(problems, fmt.Errorf("drop_after_storage: eligible identity %s/%d is not stored in the measured window", key.session, key.seq))
		}
	}
	received := map[storedDeliveryKey]bool{}
	handledBy := map[storedDeliveryKey]string{}
	for _, f := range cut.Frames {
		if !f.ReceivedAt.After(cut.ComparisonCutAt) {
			key := storedDeliveryKey{f.SessionID, f.StreamSeq}
			received[key], handledBy[key] = true, f.ListenerInstance
		}
	}
	for _, m := range cut.Stored {
		for forward := m.RoleForwards; forward != nil; forward = forward.Previous {
			if forwarded := (storedDeliveryKey{forward.SessionID, forward.StreamSeq}); received[forwarded] {
				key := storedDeliveryKey{forward.SessionID, m.StreamSeq}
				received[key], handledBy[key] = true, handledBy[forwarded]
			}
		}
	}
	delivered := 0
	for key := range eligible {
		_, countedLost := lost[key]
		if received[key] {
			delivered++
		}
		if countedLost == received[key] {
			problems = append(problems, fmt.Errorf("drop_after_storage: independent lost identity %s/%d disagrees with recipient transcripts", key.session, key.seq))
		}
	}
	if delivered != cut.Counts.Delivered {
		problems = append(problems, errors.New("drop_after_storage: independent delivered count disagrees with recipient transcripts"))
	}
	selected := map[discardIdentity]bool{}
	matched := map[storedDeliveryKey]bool{}
	settled := map[discardIdentity]bool{}
	outside := map[discardIdentity]bool{}
	processes := map[string]*DropProcess{}
	processOf := func(instance string) *DropProcess {
		if processes[instance] == nil {
			processes[instance] = &DropProcess{InstanceID: instance}
		}
		return processes[instance]
	}
	for _, d := range records {
		if d.InstanceID == "" || d.MachineID == "" || d.ProcessID == "" || d.SessionID == "" || d.StreamID == "" || d.StreamSeq == 0 || d.Delivered == 0 ||
			d.At.IsZero() || d.StoredAt.IsZero() || d.AckSent != (d.Error == "") {
			problems = append(problems, errors.New("drop_after_storage: selected record lacks a complete identity or ack result"))
			continue
		}
		if d.At.After(cut.ComparisonCutAt) {
			r.AfterCut = append(r.AfterCut, d)
			continue
		}
		process, identity := processOf(d.InstanceID), d.identity()
		if process.ProcessID != "" && process.ProcessID != d.ProcessID {
			problems = append(problems, fmt.Errorf("drop_after_storage: listener %s changed process identity", d.InstanceID))
		}
		process.ProcessID = d.ProcessID
		if d.StoredAt.Before(cut.MeasuredFrom) || !d.StoredAt.Before(cut.WorkloadStoppedAt) {
			r.OutsideWindow = append(r.OutsideWindow, d)
			if !outside[identity] {
				outside[identity] = true
				process.OutsideWindow++
			}
			continue
		}
		r.DiscardedAttempts++
		key := storedDeliveryKey{d.SessionID, d.StreamSeq}
		if !selected[identity] {
			selected[identity] = true
			process.Dropped++
			handledBy[key] = d.InstanceID
		}
		e, eligibleHere := eligible[key]
		m, storedHere := stored[d.StreamSeq]
		l, lostHere := lost[key]
		if received[key] {
			r.ReceivedDiscards = append(r.ReceivedDiscards, d)
			continue
		}
		if d.StreamID != cut.StreamID || !eligibleHere || !storedHere || !harnessdrop.Droppable(d.SessionID, m.Control) || e.Subject != d.Subject || !e.StoredAt.Equal(d.StoredAt) || m.Subject != d.Subject || !m.StoredAt.Equal(d.StoredAt) || !lostHere || !sameStoredDelivery(l, e) {
			r.UnmatchedDiscards = append(r.UnmatchedDiscards, d)
			continue
		}
		if !d.AckSent || d.Error != "" {
			r.AckFailures = append(r.AckFailures, d)
			continue
		}
		settled[identity], matched[key] = true, true
	}
	r.Dropped, r.MatchedLost = len(selected), len(matched)
	for key := range eligible {
		if !harnessdrop.Droppable(key.session, stored[key.seq].Control) {
			continue
		}
		r.Eligible++
		if instance, handled := handledBy[key]; handled {
			processOf(instance).Eligible++
		}
	}
	for _, instance := range slices.Sorted(maps.Keys(processes)) {
		process := *processes[instance]
		r.Processes = append(r.Processes, process)
		if process.Dropped > 0 {
			r.ProcessesDropped++
		}
	}
	for _, d := range cut.Lost {
		if !matched[storedDeliveryKey{d.SessionID, d.StreamSeq}] {
			r.UnexplainedLost = append(r.UnexplainedLost, d)
		}
	}
	if r.Dropped == 0 || r.MatchedLost == 0 || len(settled) != len(selected) || len(r.UnmatchedDiscards) != 0 || len(r.ReceivedDiscards) != 0 {
		problems = append(problems, errors.New("drop_after_storage: selected attempts do not reconcile with independently lost deliveries and successful ack sends"))
	}
	return r, errors.Join(problems...)
}

func sameStoredDelivery(a, b LostDelivery) bool {
	return a.SessionID == b.SessionID && a.StreamSeq == b.StreamSeq && a.Subject == b.Subject && a.StoredAt.Equal(b.StoredAt)
}

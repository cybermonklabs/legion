package envoyload

// listener_log.go reads a listener generation's log as side B reads it (COUNTERS.md, "The relay
// log records"): the missing-consumer line that restart_lost and repair_at_confirm wait for, the
// relay log records of H10, and the address the observation control listens on, which
// listener_control.go calls. It reads the listener's whole output, one JSON object a line, and binds
// to the names cmd/listener writes at this head. The load workload's driver reads each generation's
// log through it as MakerLog.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
)

var _ MakerLog = (*workloadSessions)(nil)

// The messages of the lines a listener's log gives.
const (
	// relayRecordMessage is every relay log record's (cmd/listener/relay_log.go, relayLogRecord).
	relayRecordMessage = "session relay record"
	// missingConsumerMessage is a relay's line where it found no consumer
	// (cmd/listener/session_relay.go, sessionRelays.restartFailed).
	missingConsumerMessage = "session relay paused: the session has no consumer; its next registration creates one"
)

// The kinds of relay log record, RelayRecord.Event (cmd/listener/relay_log.go).
const (
	relayEventBind              = "bind"
	relayEventStart             = "relay_start"
	relayEventRunReplaced       = "run_replaced"
	relayEventConsumerRecreated = "consumer_recreated"
	relayEventForget            = "forget"
	relayEventEnd               = "relay_end"
)

// relayRecordKinds is every kind of relay log record, in the order the docs list them.
var relayRecordKinds = []string{relayEventBind, relayEventStart, relayEventRunReplaced, relayEventConsumerRecreated, relayEventForget, relayEventEnd}

// relayRecordCauses is the causes each kind of record that names one takes, as cmd/listener's
// relay_log.go lists them (relayStartCauses, runReplacedCauses, relayForgetCauses and
// relayEndCause), each list ending in other, which names a cause outside it.
var relayRecordCauses = map[string][]string{
	relayEventStart:       {"binding", "registration", "cache", "other"},
	relayEventRunReplaced: {"new_epoch", "resumed_after_end", "returning", "other"},
	relayEventForget:      {"pause", "pull_end", "hand_over", "other"},
	relayEventEnd:         {"not_ours", "session_gone", "binding_lost", "listener_stopping", "other"},
}

// The values of a bind record's branch and read_at_source, and of a relay start's move_kind
// (cmd/listener/relay_moves.go and relay_log.go).
var (
	relayBindBranches  = []string{"holder", "same", "none"}
	relayReadAtSources = []string{"consumer_info", "stream_info"}
	relayMoveKinds     = []string{"machine", "binding", "none"}
)

// relayProcessID is a process id as a record names it: metrics.ProcessIdentity's lifetime, 32
// hexadecimal digits.
var relayProcessID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ListenerLog is what a listener generation's log gives side B: the machine id its logger stamps
// on every line, the process id its relay log records name, the address of its observation
// control, "" where it names none (a normal build serves none), and its missing-consumer lines and
// relay log records, each in the order written.
type ListenerLog struct {
	MachineID       string                `json:"machine_id"`
	ProcessID       string                `json:"process_id"`
	ControlAddr     string                `json:"control_addr"`
	MissingConsumer []MissingConsumerLine `json:"missing_consumer"`
	Records         []RelayRecord         `json:"records"`
	Relaying        []bool                `json:"relaying"`
}

// ParseListenerLog reads data, a listener generation's whole output. A line that is no JSON
// object, such as the NATS client's lines through the standard logger, and a line of another
// message are skipped. A missing-consumer line, a relay log record or the control's line that does
// not read, or lacks a field its kind carries, is an error naming its line, and so is a record of
// another process than the log's first.
func ParseListenerLog(data []byte) (ListenerLog, error) {
	var log ListenerLog
	for n := 1; len(data) > 0; n++ {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		if err := log.take(line); err != nil {
			return ListenerLog{}, fmt.Errorf("line %d: %w", n, err)
		}
		data = rest
	}
	return log, nil
}

// logLine is the fields of a listener's JSON line that the log reads: the logger's own, the
// control's address, and every field of a relay log record, a pointer where a record's kind tells
// a field it lacks from one it carries as zero.
type logLine struct {
	Time                 time.Time  `json:"time"`
	Msg                  string     `json:"msg"`
	MachineID            string     `json:"machine_id"`
	Instance             string     `json:"instance"`
	Addr                 string     `json:"addr"`
	Event                string     `json:"event"`
	ProcessID            string     `json:"process_id"`
	Relaying             *bool      `json:"relaying"`
	SessionID            string     `json:"session_id"`
	RelayID              string     `json:"relay_id"`
	RunID                string     `json:"run_id"`
	BindID               string     `json:"bind_id"`
	Branch               string     `json:"branch"`
	DeliverSubject       string     `json:"deliver_subject"`
	HolderPushBound      *bool      `json:"holder_push_bound"`
	HolderDeliverSubject *string    `json:"holder_deliver_subject"`
	HolderCreated        *time.Time `json:"holder_created"`
	ProcessStart         *time.Time `json:"process_start"`
	ReadAt               *time.Time `json:"read_at"`
	ReadAtSource         *string    `json:"read_at_source"`
	Cause                *string    `json:"cause"`
	LastSeq              *uint64    `json:"last_seq"`
	MoveKind             *string    `json:"move_kind"`
	ConsumerCreated      *time.Time `json:"consumer_created"`
	ConsumerDelivered    *uint64    `json:"consumer_delivered"`
	MoveCounted          *bool      `json:"move_counted"`
	Boundary             *uint64    `json:"boundary"`
	StreamSeqs           *[]uint64  `json:"stream_seqs"`
	OpenReceipts         *int       `json:"open_receipts"`
}

// The messages take reads, each as bytes a line must hold before it is decoded.
var (
	relayRecordText     = []byte(relayRecordMessage)
	missingConsumerText = []byte(missingConsumerMessage)
	controlText         = []byte(listenertest.ControlListeningLine)
	relayingText        = []byte("session relays follow the durable binding")
)

// take reads one line of the log.
func (l *ListenerLog) take(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	if !bytes.Contains(raw, relayRecordText) && !bytes.Contains(raw, missingConsumerText) && !bytes.Contains(raw, controlText) && !bytes.Contains(raw, relayingText) {
		if l.MachineID == "" {
			var line struct {
				MachineID string `json:"machine_id"`
			}
			if json.Unmarshal(raw, &line) == nil {
				l.MachineID = line.MachineID
			}
		}
		return nil
	}
	var line logLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return fmt.Errorf("a line of the listener's records that does not read: %w", err)
	}
	if l.MachineID == "" {
		l.MachineID = line.MachineID
	}
	switch line.Msg {
	case relayRecordMessage:
		record, err := line.record()
		if err != nil {
			return fmt.Errorf("a %q record: %w", line.Event, err)
		}
		if l.ProcessID == "" {
			l.ProcessID = record.ProcessID
		}
		if record.ProcessID != l.ProcessID {
			return fmt.Errorf("a record of process %s in the log of process %s", record.ProcessID, l.ProcessID)
		}
		l.Records = append(l.Records, record)
	case missingConsumerMessage:
		if line.Time.IsZero() || line.SessionID == "" {
			return errors.New("a missing-consumer line names no time or session_id")
		}
		l.MissingConsumer = append(l.MissingConsumer, MissingConsumerLine{At: line.Time, SessionID: line.SessionID, Line: string(raw)})
	case listenertest.ControlListeningLine:
		if line.Addr == "" {
			return errors.New("the observation control's line names no addr")
		}
		l.ControlAddr = line.Addr
	case "session relays follow the durable binding":
		if line.Relaying == nil {
			return errors.New("an ownership line names no relaying value")
		}
		l.Relaying = append(l.Relaying, *line.Relaying)
	}
	return nil
}

// record is the relay log record line is, refused where it lacks a field its kind carries or names
// a value outside its field's list.
func (line *logLine) record() (RelayRecord, error) {
	r := RelayRecord{
		At: line.Time, Event: line.Event, MachineID: line.MachineID, Instance: line.Instance, ProcessID: line.ProcessID,
		SessionID: line.SessionID, RelayID: line.RelayID, RunID: line.RunID, BindID: line.BindID, Branch: line.Branch,
		DeliverSubject: line.DeliverSubject, HolderPushBound: line.HolderPushBound, HolderDeliverSubject: deref(line.HolderDeliverSubject),
		HolderCreated: line.HolderCreated, ProcessStart: line.ProcessStart, ReadAt: line.ReadAt, ReadAtSource: deref(line.ReadAtSource),
		Cause: deref(line.Cause), MoveKind: deref(line.MoveKind), ConsumerCreated: line.ConsumerCreated,
		ConsumerDelivered: line.ConsumerDelivered, MoveCounted: line.MoveCounted,
	}
	if line.LastSeq != nil {
		r.LastSeq = *line.LastSeq
	}
	if line.Boundary != nil {
		r.Boundary = *line.Boundary
	}
	if line.StreamSeqs != nil {
		r.StreamSeqs = *line.StreamSeqs
	}
	if line.OpenReceipts != nil {
		r.OpenReceipts = *line.OpenReceipts
	}
	var lacks []string
	need := func(name string, present bool) {
		if !present {
			lacks = append(lacks, name)
		}
	}
	need("time", !r.At.IsZero())
	need("machine_id", r.MachineID != "")
	if !relayProcessID.MatchString(r.ProcessID) {
		return r, fmt.Errorf("process_id %q is not 32 hexadecimal digits", r.ProcessID)
	}
	if !slices.Contains(relayRecordKinds, r.Event) {
		return r, fmt.Errorf("event %q is no kind of relay log record", r.Event)
	}
	if r.Event == relayEventBind {
		need("bind_id", r.BindID != "")
		need("deliver_subject", r.DeliverSubject != "")
		need("process_start", r.ProcessStart != nil)
		holder := []bool{line.HolderPushBound != nil, line.HolderDeliverSubject != nil, line.HolderCreated != nil}
		if slices.Contains(holder, !holder[0]) {
			return r, errors.New("its holder evidence names some of holder_push_bound, holder_deliver_subject and holder_created and not the others")
		}
		if (line.ReadAt == nil) != (line.ReadAtSource == nil) {
			return r, errors.New("it names one of read_at and read_at_source without the other")
		}
		if err := listed("branch", r.Branch, relayBindBranches); err != nil {
			return r, err
		}
		if line.ReadAtSource != nil {
			if err := listed("read_at_source", r.ReadAtSource, relayReadAtSources); err != nil {
				return r, err
			}
		}
	} else {
		need("session_id", r.SessionID != "")
		need("relay_id", r.RelayID != "")
		need("run_id", r.RunID != "")
	}
	if causes, ok := relayRecordCauses[r.Event]; ok {
		if err := listed("cause", r.Cause, causes); err != nil {
			return r, err
		}
	}
	switch r.Event {
	case relayEventStart:
		need("last_seq", line.LastSeq != nil)
		if err := listed("move_kind", r.MoveKind, relayMoveKinds); err != nil {
			return r, err
		}
		gain := []bool{r.BindID != "", r.ConsumerCreated != nil, r.ConsumerDelivered != nil, r.MoveCounted != nil}
		if slices.Contains(gain, !gain[0]) {
			return r, errors.New("it names some of a gain's bind_id, consumer_created, consumer_delivered and move_counted and not the others")
		}
	case relayEventConsumerRecreated:
		need("last_seq", line.LastSeq != nil)
		need("boundary", line.Boundary != nil)
	case relayEventForget:
		need("stream_seqs", line.StreamSeqs != nil)
	case relayEventEnd:
		need("open_receipts", line.OpenReceipts != nil)
	}
	if len(lacks) > 0 {
		return r, fmt.Errorf("it lacks %v", lacks)
	}
	return r, nil
}

// listed is nil where value is one of values, and otherwise an error naming field.
func listed(field, value string, values []string) error {
	if !slices.Contains(values, value) {
		return fmt.Errorf("%s %q is none of %v", field, value, values)
	}
	return nil
}

// listenerLogFollow is one generation's log as the harness has read it so far, from each stream of
// its spool: the bytes taken and the last line not yet whole, how many lines it took, and what
// they gave. An error a line gave stays: the log reads no further.
type listenerLogFollow struct {
	mu      sync.Mutex
	streams [2]logStreamFollow
	log     ListenerLog
	failed  error
}

// logStreamFollow is one stream of a generation's output as listenerLogFollow has read it.
type logStreamFollow struct {
	name    string
	taken   int64
	partial []byte
	lines   int
}

func newListenerLogFollow() *listenerLogFollow {
	return &listenerLogFollow{streams: [2]logStreamFollow{{name: "stdout"}, {name: "stderr"}}}
}

// take takes data, the bytes of stream i after those it took, and reads each line it completes.
func (f *listenerLogFollow) take(i int, data []byte) error {
	st := &f.streams[i]
	st.taken += int64(len(data))
	rest := append(st.partial, data...)
	for {
		line, after, whole := bytes.Cut(rest, []byte{'\n'})
		if !whole {
			break
		}
		st.lines++
		if err := f.log.take(line); err != nil {
			f.failed = fmt.Errorf("%s line %d: %w", st.name, st.lines, err)
			return f.failed
		}
		rest = after
	}
	st.partial = append(st.partial[:0], rest...)
	return nil
}

// snapshot is the log as read so far, which later reads leave alone.
func (f *listenerLogFollow) snapshot() ListenerLog {
	log := f.log
	log.MissingConsumer = log.MissingConsumer[:len(log.MissingConsumer):len(log.MissingConsumer)]
	log.Records = log.Records[:len(log.Records):len(log.Records)]
	log.Relaying = log.Relaying[:len(log.Relaying):len(log.Relaying)]
	return log
}

// listenerKey is one listener generation of one run: the run's session driver and the instance.
type listenerKey struct {
	driver   *workloadSessions
	instance string
}

// listenerLogFollows is each listener generation's log as read so far, by listenerKey.
var listenerLogFollows sync.Map

// listenerLog is instance's log as it stands: the bytes each stream of the generation's spool holds
// past those already read (ProcessSpool.StreamSince), read through the attempt's store, give their
// whole lines.
func (s *workloadSessions) listenerLog(ctx context.Context, instance string) (ListenerLog, error) {
	child := s.work.children[instance]
	if child == nil {
		return ListenerLog{}, fmt.Errorf("listener log: no process of instance %s", instance)
	}
	reader, ok := s.work.oc.Recorder.Store.(ObjectReader)
	if !ok {
		return ListenerLog{}, errors.New("listener log: the attempt's store reads nothing back")
	}
	v, _ := listenerLogFollows.LoadOrStore(listenerKey{s, instance}, newListenerLogFollow())
	f := v.(*listenerLogFollow)
	return f.read(ctx, child, reader, instance)
}

func (f *listenerLogFollow) read(ctx context.Context, child *ProcessSpool, reader ObjectReader, instance string) (ListenerLog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed != nil {
		return f.snapshot(), fmt.Errorf("listener log of %s: %w", instance, f.failed)
	}
	for i := range f.streams {
		data, err := child.StreamSince(ctx, reader, f.streams[i].name, f.streams[i].taken)
		if takeErr := f.take(i, data); takeErr != nil {
			return f.snapshot(), fmt.Errorf("listener log of %s: %w", instance, takeErr)
		}
		if err != nil {
			return f.snapshot(), fmt.Errorf("listener log of %s: %w", instance, err)
		}
	}
	return f.snapshot(), nil
}

// MissingConsumerLines is MakerLog's read of instance's missing-consumer lines so far.
func (s *workloadSessions) MissingConsumerLines(ctx context.Context, instance string) ([]MissingConsumerLine, error) {
	log, err := s.listenerLog(ctx, instance)
	return log.MissingConsumer, err
}

// RelayRecords is MakerLog's read of instance's relay log records so far.
func (s *workloadSessions) RelayRecords(ctx context.Context, instance string) ([]RelayRecord, error) {
	log, err := s.listenerLog(ctx, instance)
	return log.Records, err
}

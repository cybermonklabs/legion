package causepaths

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// Event is one rollout event of a pod, as Cloud Logging keeps Kubernetes' events: the pod it is
// of, when it happened, its reason and its message, and the kind of object it was reported on.
type Event struct {
	Time      time.Time `json:"time"`
	Pod       string    `json:"pod"`
	Reason    string    `json:"reason"`
	Message   string    `json:"message,omitempty"`
	Kind      string    `json:"kind"`
	FieldPath string    `json:"field_path,omitempty"`
}

// A container's Started event proves its process ran; scheduling, pulling and creating a pod do
// not. The stop events include a ReplicaSet's SuccessfulDelete, whose message names the pod.
var (
	startReasons = map[string]bool{"Started": true}
	stopReasons  = map[string]bool{"Killing": true, "Preempting": true, "Evicted": true, "SuccessfulDelete": true}
)

// eventEntry is what ReadEvents reads of a Cloud Logging LogEntry that holds a Kubernetes event.
type eventEntry struct {
	Timestamp   string `json:"timestamp"`
	JSONPayload *struct {
		Kind           string `json:"kind"`
		Reason         string `json:"reason"`
		Message        string `json:"message"`
		InvolvedObject struct {
			Kind      string `json:"kind"`
			Name      string `json:"name"`
			FieldPath string `json:"fieldPath"`
		} `json:"involvedObject"`
		Regarding struct {
			Kind      string `json:"kind"`
			Name      string `json:"name"`
			FieldPath string `json:"fieldPath"`
		} `json:"regarding"`
		Note           string `json:"note"`
		LastTimestamp  string `json:"lastTimestamp"`
		FirstTimestamp string `json:"firstTimestamp"`
		EventTime      string `json:"eventTime"`
	} `json:"jsonPayload"`
	Resource struct {
		Labels struct {
			PodName string `json:"pod_name"`
		} `json:"labels"`
	} `json:"resource"`
}

// ReadEvents reads the Kubernetes events of one Cloud Logging export: a JSON array of LogEntry
// objects, as `gcloud logging read --format=json` prints them, or entries one after another. Each
// entry whose jsonPayload is an event (core/v1's involvedObject, or events.k8s.io's regarding and
// note) of a Pod, or of a ReplicaSet whose message names the pod it created or deleted ("Created
// pod: <name>"), is one Event. Its time is the event's lastTimestamp, eventTime or firstTimestamp,
// the first that reads, and otherwise the entry's timestamp. Every other entry is skipped. An
// export that is not valid JSON is an error.
func ReadEvents(r io.Reader) ([]Event, error) {
	reader := bufio.NewReader(r)
	var events []Event
	add := func(e eventEntry) {
		if event, ok := e.event(); ok {
			events = append(events, event)
		}
	}
	if err := decodeEntries(reader, add); err != nil {
		return nil, err
	}
	return events, nil
}

func (e eventEntry) event() (Event, bool) {
	p := e.JSONPayload
	if p == nil {
		return Event{}, false
	}
	kind, name, message, fieldPath := p.InvolvedObject.Kind, p.InvolvedObject.Name, p.Message, p.InvolvedObject.FieldPath
	if kind == "" {
		kind, name, message, fieldPath = p.Regarding.Kind, p.Regarding.Name, cmp.Or(p.Message, p.Note), p.Regarding.FieldPath
	}
	event := Event{Reason: p.Reason, Message: message, Kind: kind, FieldPath: fieldPath}
	switch kind {
	case "Pod":
		event.Pod = cmp.Or(name, e.Resource.Labels.PodName)
	case "ReplicaSet":
		for _, prefix := range []string{"Created pod: ", "Deleted pod: "} {
			if pod, ok := strings.CutPrefix(message, prefix); ok {
				event.Pod = strings.TrimSpace(pod)
			}
		}
	}
	if event.Pod == "" || event.Reason == "" {
		return Event{}, false
	}
	for _, stamp := range []string{p.LastTimestamp, p.EventTime, p.FirstTimestamp, e.Timestamp} {
		if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
			event.Time = at
			return event, true
		}
	}
	return Event{}, false
}

// ContainerEvents keeps events of the serving container, and pod-level events that have no
// fieldPath. A sidecar's lifecycle is not the serving process's. With no container it keeps all.
func ContainerEvents(events []Event, container string) []Event {
	if container == "" {
		return events
	}
	return slices.DeleteFunc(events, func(event Event) bool {
		return event.FieldPath != "" && event.FieldPath != "spec.containers{"+container+"}"
	})
}

// decodeEntries decodes the JSON entries reader holds, as an array or one after another, calling
// add with each. A value of another shape (null, a number) is skipped.
func decodeEntries[T any](reader *bufio.Reader, add func(T)) error {
	first, err := firstByte(reader)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(reader)
	invalid := func(err error) error { return fmt.Errorf("the export is not valid JSON: %w", err) }
	next := func() error {
		var value T
		err := decoder.Decode(&value)
		if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); mistyped {
			return nil
		}
		if err != nil {
			return err
		}
		add(value)
		return nil
	}
	if first != '[' {
		for {
			err := next()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return invalid(err)
			}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return invalid(err)
	}
	for decoder.More() {
		if err := next(); err != nil {
			return invalid(err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return invalid(err)
	}
	return nil
}

// firstByte answers the first byte of reader that is not white space, which it leaves unread.
func firstByte(reader *bufio.Reader) (byte, error) {
	for {
		b, err := reader.ReadByte()
		if err != nil {
			return 0, err
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return b, reader.UnreadByte()
		}
	}
}

// Process is one process that served or stopped in a span, and the evidence of it.
type Process struct {
	// Source is the process's name as its log entries carry it: its pod.
	Source string `json:"source"`
	// Lines is how many lines it wrote in the span, and FirstLine and LastLine the first and
	// the last of them.
	Lines     int       `json:"lines"`
	FirstLine time.Time `json:"first_line,omitzero"`
	LastLine  time.Time `json:"last_line,omitzero"`
	// Lifecycle is how many of the transaction observer's lifecycle records it wrote from
	// longtx.After before the span to longtx.After after it: the records the reader's coverage
	// of the span is read from.
	Lifecycle int `json:"lifecycle"`
	// Logger is whether it writes the transaction log: Lifecycle is above zero.
	Logger bool `json:"logger"`
	// Running is whether the rollout events say it was running at the span's start: an event
	// that starts its life before then, and none that ends it before then.
	Running bool `json:"running"`
	// Events are its rollout events from the span's start to its end.
	Events []Event `json:"events"`
	// Evidence says why it is in the list.
	Evidence []string `json:"evidence"`
}

// Enumeration is every process that served or stopped in [From, To].
type Enumeration struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Prefix is the pod prefix the enumeration kept, "" for every pod.
	Prefix    string    `json:"prefix,omitempty"`
	Processes []Process `json:"processes"`
	// Logger is whether there is a process and every one writes the transaction log.
	Logger bool `json:"logger"`
}

// Sources answers the name of each process of e.
func (e Enumeration) Sources() []string {
	sources := make([]string, 0, len(e.Processes))
	for _, process := range e.Processes {
		sources = append(sources, process.Source)
	}
	return sources
}

// lifecycleMessages are the messages of the observer's lifecycle records.
var lifecycleMessages = map[string]bool{longtx.StartedMessage: true, longtx.CoveredMessage: true, longtx.StoppedMessage: true}

// Enumerate lists every process that served or stopped in [from, to]: each that wrote a line of
// logs then (lifecycle evidence), each a rollout event names then, and each the rollout events say
// was running at from. A process is named by its pod, and where prefix is set only a pod whose name
// starts with it is listed. logs are read whole (longtx.Each).
func Enumerate(from, to time.Time, prefix string, events []Event, logs []longtx.Log) (Enumeration, error) {
	reading, err := readSpan(logs, from, to)
	if err != nil {
		return Enumeration{}, err
	}
	return reading.enumerate(prefix, events), nil
}

// spanReading is what one read of a span's logs keeps: each process's lines and lifecycle
// records, and the access log's lines by source.
type spanReading struct {
	from, to  time.Time
	processes map[string]*Process
	requests  map[string]int64
}

// readSpan reads logs whole for [from, to]: the lines each source wrote in [from, to], the
// observer's lifecycle records it wrote from longtx.After before from to longtx.After after to, and
// the access log's lines whose time is in [from, to).
func readSpan(logs []longtx.Log, from, to time.Time) (spanReading, error) {
	reading := spanReading{from: from, to: to, processes: map[string]*Process{}, requests: map[string]int64{}}
	lifecycleFrom, lifecycleTo := from.Add(-longtx.After), to.Add(longtx.After)
	for _, log := range logs {
		err := longtx.Each(log.Reader, log.Source, func(line longtx.Entry) {
			if lifecycleMessages[line.Message] && !line.Time.Before(lifecycleFrom) && !line.Time.After(lifecycleTo) {
				reading.of(line.Source).Lifecycle++
			}
			if line.Time.Before(from) || line.Time.After(to) {
				return
			}
			if line.Message == RequestMessage && line.Time.Before(to) {
				reading.requests[line.Source]++
			}
			process := reading.of(line.Source)
			process.Lines++
			if process.FirstLine.IsZero() || line.Time.Before(process.FirstLine) {
				process.FirstLine = line.Time
			}
			if line.Time.After(process.LastLine) {
				process.LastLine = line.Time
			}
		})
		if err != nil {
			return spanReading{}, fmt.Errorf("%s: %w", log.Source, err)
		}
	}
	return reading, nil
}

func (r spanReading) of(pod string) *Process {
	process, ok := r.processes[pod]
	if !ok {
		process = &Process{Source: pod}
		r.processes[pod] = process
	}
	return process
}

// enumerate is Enumerate of a reading.
func (r spanReading) enumerate(prefix string, events []Event) Enumeration {
	from, to := r.from, r.to
	byPod := map[string]*Process{}
	for pod, process := range r.processes {
		if strings.HasPrefix(pod, prefix) {
			copied := *process
			byPod[pod] = &copied
		}
	}
	of := func(pod string) *Process {
		process, ok := byPod[pod]
		if !ok {
			process = &Process{Source: pod}
			byPod[pod] = process
		}
		return process
	}
	ordered := slices.Clone(events)
	slices.SortStableFunc(ordered, func(a, b Event) int { return a.Time.Compare(b.Time) })
	started := map[string]bool{}
	for _, event := range ordered {
		if !strings.HasPrefix(event.Pod, prefix) || !startReasons[event.Reason] && !stopReasons[event.Reason] {
			continue
		}
		switch {
		case event.Time.Before(from):
			if startReasons[event.Reason] {
				started[event.Pod] = true
			} else if stopReasons[event.Reason] {
				started[event.Pod] = false
			}
		case !event.Time.After(to):
			process := of(event.Pod)
			process.Events = append(process.Events, event)
		}
	}
	for pod, running := range started {
		if running {
			of(pod).Running = true
		}
	}
	enumeration := Enumeration{From: from, To: to, Prefix: prefix, Logger: true}
	for _, pod := range slices.Sorted(maps.Keys(byPod)) {
		process := byPod[pod]
		// A ReplicaSet deletes a Pending pod as well as a serving one: its delete alone proves no
		// process ran. A container start or kill does, as do lines and a start before the span.
		ran := process.Lines > 0 || process.Running || slices.ContainsFunc(process.Events, func(event Event) bool {
			return event.Reason != "SuccessfulDelete"
		})
		if !ran {
			continue
		}
		process.Logger = process.Lifecycle > 0
		if process.Lines > 0 {
			process.Evidence = append(process.Evidence, fmt.Sprintf("wrote %d lines from %s to %s", process.Lines, stamp(process.FirstLine), stamp(process.LastLine)))
		}
		for _, event := range process.Events {
			process.Evidence = append(process.Evidence, fmt.Sprintf("%s %s at %s", strings.ToLower(event.Kind), event.Reason, stamp(event.Time)))
		}
		if process.Running {
			process.Evidence = append(process.Evidence, "running at the span's start by its rollout events")
		}
		if process.Events == nil {
			process.Events = []Event{}
		}
		enumeration.Logger = enumeration.Logger && process.Logger
		enumeration.Processes = append(enumeration.Processes, *process)
	}
	if len(enumeration.Processes) == 0 {
		enumeration.Logger = false
		enumeration.Processes = []Process{}
	}
	return enumeration
}

// stamp is a time as the reports print it.
func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

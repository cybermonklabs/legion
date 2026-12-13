//go:build unix

package wirerecord

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	natsgo "github.com/nats-io/nats.go"
)

// approvedClockPaths are the only stored-message paths whose values may explain a size difference:
// times in the decoded envelope payload of the fixture's project.created and issue.created events,
// which PostgreSQL writes with as many fractional digits as the time needs. Each path names a key
// of the decoded payload, then optionally a key of its nested payload object.
var approvedClockPaths = map[string][][]string{
	"notifications.dispatch.project.WIRE.project.created": {{"created_at"}, {"payload", "created_at"}},
	"notifications.dispatch.issue.WIRE-1.issue.created":   {{"created_at"}, {"payload", "created_at"}, {"payload", "updated_at"}},
}

// clockToken stands for an approved clock value when a canonical size is counted.
const clockToken = "<clock>"

var stateBytesPattern = regexp.MustCompile(`"bytes":(\d+)`)

// ReadStoredMessages asks the stream leader for every sequence ENVOY_NOTIFICATIONS still holds after
// the programs stopped. A sequence the stream no longer holds is answered with an error, which the
// reconciliation then refuses rather than skips.
func ReadStoredMessages(ctx context.Context, conn *natsgo.Conn) (LeaderReads, error) {
	reads := LeaderReads{ServerVersion: conn.ConnectedServerVersion(), Stream: announcementStream, Reads: []LeaderRead{}}
	info, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+announcementStream, nil)
	if err != nil {
		return LeaderReads{}, fmt.Errorf("read %s's state: %w", announcementStream, err)
	}
	var response struct {
		State struct {
			LastSeq uint64 `json:"last_seq"`
		} `json:"state"`
	}
	if err := json.Unmarshal(info.Data, &response); err != nil {
		return LeaderReads{}, fmt.Errorf("decode %s's state: %w", announcementStream, err)
	}
	for seq := uint64(1); seq <= response.State.LastSeq; seq++ {
		request := fmt.Appendf(nil, `{"seq":%d}`, seq)
		answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+announcementStream, request)
		if err != nil {
			return LeaderReads{}, fmt.Errorf("read message %d of %s: %w", seq, announcementStream, err)
		}
		reads.Reads = append(reads.Reads, LeaderRead{Request: request, Response: answer.Data})
	}
	return reads, nil
}

// StoredSequence is one stored message as the reconciliation counted it: its whole size, its size
// with each approved clock value counted as clockToken, and the evidence each copy came from.
type StoredSequence struct {
	Seq           uint64   `json:"seq"`
	Subject       string   `json:"subject"`
	Size          uint64   `json:"size"`
	CanonicalSize uint64   `json:"canonical_size"`
	ClockValues   []string `json:"clock_values,omitempty"`
	Sources       []string `json:"sources"`
}

// StreamBytes is one STREAM.INFO answer of ENVOY_NOTIFICATIONS and its reconciliation: the
// sequences 1 through its last sequence, the canonical total compared in its place, or why it is
// refused and its reported bytes compared as they are.
type StreamBytes struct {
	Program       string           `json:"program"`
	Index         int              `json:"index"`
	ReportedBytes uint64           `json:"reported_bytes"`
	Messages      uint64           `json:"messages"`
	LastSeq       uint64           `json:"last_seq"`
	Sequences     []StoredSequence `json:"sequences,omitempty"`
	Canonical     uint64           `json:"canonical,omitempty"`
	Refused       string           `json:"refused,omitempty"`
}

type storedCopy struct {
	subject      string
	header, data []byte
	sources      []string
	conflict     string
}

// storedCopies are the stored messages of the envoy store as capture shows them, by sequence: each
// leader read (the harness's after-stop reads and the programs' own) and each publication the
// stream acknowledged without a duplicate flag. The catch-up service's reads are of its cluster's
// own store. Two copies of one sequence that differ make that sequence a conflict.
func storedCopies(capture Capture) map[uint64]*storedCopy {
	copies := map[uint64]*storedCopy{}
	add := func(seq uint64, subject string, header, data []byte, source string) {
		existing := copies[seq]
		if existing == nil {
			copies[seq] = &storedCopy{subject: subject, header: header, data: data, sources: []string{source}}
			return
		}
		existing.sources = append(existing.sources, source)
		if existing.subject != subject || !bytes.Equal(existing.header, header) || !bytes.Equal(existing.data, data) {
			existing.conflict = "two copies of the sequence differ: " + strings.Join(existing.sources, ", ")
		}
	}
	if capture.StoredMessages != nil && capture.StoredMessages.Stream == announcementStream {
		for i, read := range capture.StoredMessages.Reads {
			if message, ok := readMessage(read.Response); ok {
				add(message.Sequence, message.Subject, message.Header, message.Data, fmt.Sprintf("stored read %d", i))
			}
		}
	}
	for _, program := range programNames(capture.Programs) {
		if program == "envoy-catchup" {
			continue
		}
		operations := capture.Programs[program]
		requests := map[string]int{}
		for i, operation := range operations {
			key := operationKey(operation.Connection, operation.Subject)
			if operation.Direction == "client" && (operation.Verb == "PUB" || operation.Verb == "HPUB") && operation.Reply != "" {
				requests[operationKey(operation.Connection, operation.Reply)] = i
				continue
			}
			index, answered := requests[key]
			if operation.Direction != "server" || !answered {
				continue
			}
			request := operations[index]
			source := fmt.Sprintf("%s operation %d", program, index)
			if request.Subject == "$JS.API.STREAM.MSG.GET."+announcementStream {
				if message, ok := readMessage(json.RawMessage(operation.payload())); ok {
					add(message.Sequence, message.Subject, message.Header, message.Data, source)
				}
				continue
			}
			var ack struct {
				Stream    string `json:"stream"`
				Seq       uint64 `json:"seq"`
				Duplicate bool   `json:"duplicate"`
			}
			if json.Unmarshal(operation.payload(), &ack) == nil && ack.Stream == announcementStream && ack.Seq != 0 && !ack.Duplicate {
				add(ack.Seq, request.Subject, request.headerBlock(), request.payload(), source)
			}
		}
	}
	return copies
}

func readMessage(response json.RawMessage) (storedMessage, bool) {
	var answer struct {
		Type    string         `json:"type"`
		Message *storedMessage `json:"message"`
	}
	if json.Unmarshal(response, &answer) != nil || answer.Type != "io.nats.jetstream.api.v1.stream_msg_get_response" || answer.Message == nil || answer.Message.Sequence == 0 {
		return storedMessage{}, false
	}
	return *answer.Message, true
}

// TimePath is one RFC 3339 time a stored message holds, by its path in the decoded envelope.
type TimePath struct {
	Seq     uint64 `json:"seq"`
	Subject string `json:"subject"`
	Path    string `json:"path"`
	Value   string `json:"value"`
}

// StoredTimePaths lists every time-valued path of every stored message reads holds, decoding a
// "payload" field that holds JSON text, as the evidence that the approved clock paths are the only
// paths whose length can vary between runs.
func StoredTimePaths(reads LeaderReads) []TimePath {
	var paths []TimePath
	for _, read := range reads.Reads {
		message, ok := readMessage(read.Response)
		if !ok {
			continue
		}
		var envelope any
		if json.Unmarshal(message.Data, &envelope) != nil {
			continue
		}
		var walk func(path string, node any)
		walk = func(path string, node any) {
			switch value := node.(type) {
			case map[string]any:
				for _, key := range slices.Sorted(maps.Keys(value)) {
					child := value[key]
					if text, isText := child.(string); isText && key == "payload" {
						var decoded any
						if json.Unmarshal([]byte(text), &decoded) == nil {
							child = decoded
						}
					}
					walk(path+"."+key, child)
				}
			case []any:
				for i, item := range value {
					walk(path+"["+strconv.Itoa(i)+"]", item)
				}
			case string:
				if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
					paths = append(paths, TimePath{Seq: message.Sequence, Subject: message.Subject, Path: path, Value: value})
				}
			}
		}
		walk("$", envelope)
	}
	return paths
}

// approvedClocks are the values of the approved clock paths of a stored message (approvedClockPaths),
// each an RFC 3339 time, which JSON writes with no escape, so its length in the stored bytes is its
// own.
func approvedClocks(subject string, data []byte) ([]string, error) {
	paths, approved := approvedClockPaths[subject]
	if !approved {
		return nil, nil
	}
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("the %s envelope does not decode: %w", subject, err)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		return nil, fmt.Errorf("the %s payload does not decode: %w", subject, err)
	}
	values := make([]string, 0, len(paths))
	for _, path := range paths {
		var node any = event
		for _, key := range path {
			object, _ := node.(map[string]any)
			node = object[key]
		}
		value, _ := node.(string)
		if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
			return nil, fmt.Errorf("the approved clock path $.%s of %s holds %q, no RFC 3339 time", strings.Join(path, "."), subject, value)
		}
		if !bytes.Contains(data, []byte(value)) {
			return nil, fmt.Errorf("the approved clock value %q is not written as itself in the stored bytes", value)
		}
		values = append(values, value)
	}
	return values, nil
}

func (c *storedCopy) sequence(seq uint64) (StoredSequence, error) {
	if c.conflict != "" {
		return StoredSequence{}, fmt.Errorf("sequence %d: %s", seq, c.conflict)
	}
	clocks, err := approvedClocks(c.subject, c.data)
	if err != nil {
		return StoredSequence{}, fmt.Errorf("sequence %d: %w", seq, err)
	}
	size := storedSize(c.subject, c.header, c.data)
	canonical := size
	for _, value := range clocks {
		canonical = canonical - uint64(len(value)) + uint64(len(clockToken))
	}
	return StoredSequence{Seq: seq, Subject: c.subject, Size: size, CanonicalSize: canonical, ClockValues: clocks, Sources: slices.Clone(c.sources)}, nil
}

// ReconcileStreamBytes reconciles each STREAM.INFO answer of ENVOY_NOTIFICATIONS that a program of
// the envoy store received: sequences 1 through its last sequence must each have a stored copy, and
// their sizes must sum to its reported bytes exactly.
func ReconcileStreamBytes(capture Capture) []StreamBytes {
	copies := storedCopies(capture)
	var reconciled []StreamBytes
	for _, program := range programNames(capture.Programs) {
		if program == "envoy-catchup" {
			continue
		}
		for i, operation := range capture.Programs[program] {
			state, ok := streamInfoState(operation)
			if !ok {
				continue
			}
			result := StreamBytes{Program: program, Index: i, ReportedBytes: state.Bytes, Messages: state.Messages, LastSeq: state.LastSeq}
			result.Refused = reconcile(&result, state, copies)
			reconciled = append(reconciled, result)
		}
	}
	return reconciled
}

type streamState struct {
	Messages   uint64 `json:"messages"`
	Bytes      uint64 `json:"bytes"`
	FirstSeq   uint64 `json:"first_seq"`
	LastSeq    uint64 `json:"last_seq"`
	NumDeleted uint64 `json:"num_deleted"`
}

func streamInfoState(operation Operation) (streamState, bool) {
	if operation.Direction != "server" {
		return streamState{}, false
	}
	var info struct {
		Type   string `json:"type"`
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
		State *streamState `json:"state"`
	}
	if json.Unmarshal(operation.payload(), &info) != nil || info.Type != "io.nats.jetstream.api.v1.stream_info_response" || info.Config.Name != announcementStream || info.State == nil {
		return streamState{}, false
	}
	return *info.State, true
}

func reconcile(result *StreamBytes, state streamState, copies map[uint64]*storedCopy) string {
	if state.NumDeleted != 0 || state.Messages != state.LastSeq || state.LastSeq != 0 && state.FirstSeq != 1 {
		return fmt.Sprintf("the stream reports %d messages, sequences %d to %d and %d deleted, not every sequence from 1", state.Messages, state.FirstSeq, state.LastSeq, state.NumDeleted)
	}
	var total, canonical uint64
	var gaps []string
	for seq := uint64(1); seq <= state.LastSeq; seq++ {
		stored, ok := copies[seq]
		if !ok {
			gaps = append(gaps, strconv.FormatUint(seq, 10))
			continue
		}
		sequence, err := stored.sequence(seq)
		if err != nil {
			return err.Error()
		}
		result.Sequences = append(result.Sequences, sequence)
		total += sequence.Size
		canonical += sequence.CanonicalSize
	}
	switch {
	case len(gaps) != 0:
		return "no leader read or acknowledged publication of retained sequence " + strings.Join(gaps, ", ")
	case total != state.Bytes:
		return fmt.Sprintf("the stored sizes sum to %d, not the reported %d", total, state.Bytes)
	}
	result.Canonical = canonical
	return ""
}

// canonicalStreamBytes is capture with each reconciled STREAM.INFO answer's bytes written as its
// canonical total. An answer that does not reconcile keeps its reported bytes.
func canonicalStreamBytes(capture Capture) Capture {
	reconciled := ReconcileStreamBytes(capture)
	if len(reconciled) == 0 {
		return capture
	}
	programs := make(map[string][]Operation, len(capture.Programs))
	for program, operations := range capture.Programs {
		programs[program] = operations
	}
	for _, result := range reconciled {
		if result.Refused != "" {
			continue
		}
		operations := slices.Clone(programs[result.Program])
		operation := operations[result.Index]
		payload := operation.payload()
		state := bytes.Index(payload, []byte(`"state":{`))
		if state < 0 {
			continue
		}
		location := stateBytesPattern.FindSubmatchIndex(payload[state:])
		if location == nil || string(payload[state+location[2]:state+location[3]]) != strconv.FormatUint(result.ReportedBytes, 10) {
			continue
		}
		rewritten := slices.Concat(payload[:state+location[0]], fmt.Appendf(nil, `"bytes":"<reconciled clock-canonical %d>"`, result.Canonical), payload[state+location[1]:])
		if utf8.Valid(rewritten) {
			operation.Payload, operation.PayloadBase64 = string(rewritten), ""
		}
		operations[result.Index] = operation
		programs[result.Program] = operations
	}
	capture.Programs = programs
	return capture
}

// compareStoredSequences holds each sequence both runs stored to one content: equal after the
// approved clock values are counted as clockToken and the run-local values are renamed as the
// capture's own Normalize renames them, and of one canonical size.
func compareStoredSequences(base, head Capture) []Difference {
	baseCopies, headCopies := storedCopies(base), storedCopies(head)
	baseConnects, headConnects := connects(base), connects(head)
	var differences []Difference
	for _, seq := range slices.Sorted(func(yield func(uint64) bool) {
		for seq := range baseCopies {
			if headCopies[seq] != nil && !yield(seq) {
				return
			}
		}
	}) {
		baseSequence, baseErr := baseCopies[seq].sequence(seq)
		headSequence, headErr := headCopies[seq].sequence(seq)
		where := announcementStream + " stored sequence " + strconv.FormatUint(seq, 10)
		switch {
		case baseErr != nil || headErr != nil:
			differences = append(differences, Difference{Where: where, What: fmt.Sprintf("refused: base %v, head %v", baseErr, headErr)})
		case baseSequence.CanonicalSize != headSequence.CanonicalSize:
			differences = append(differences, Difference{Where: where, What: fmt.Sprintf("canonical size base %d, head %d", baseSequence.CanonicalSize, headSequence.CanonicalSize)})
		case canonicalStoredForm(baseCopies[seq], baseSequence, baseConnects, base.FixedValues) != canonicalStoredForm(headCopies[seq], headSequence, headConnects, head.FixedValues):
			differences = append(differences, Difference{Where: where, What: "the stored subject, header or data differs beyond its approved clock values"})
		}
	}
	return differences
}

// connects are the capture's CONNECTs, from which Normalize learns each build stamp's commit.
func connects(capture Capture) []Operation {
	var found []Operation
	for _, program := range programNames(capture.Programs) {
		for _, operation := range capture.Programs[program] {
			if operation.Verb == "CONNECT" {
				found = append(found, operation)
			}
		}
	}
	return found
}

func canonicalStoredForm(stored *storedCopy, sequence StoredSequence, connects []Operation, fixed []string) string {
	data := stored.data
	for _, value := range sequence.ClockValues {
		data = bytes.ReplaceAll(data, []byte(value), []byte(clockToken))
	}
	operation := Operation{Direction: "server", Verb: "MSG", Subject: stored.subject, Payload: string(data)}
	if !utf8.Valid(data) {
		operation.Payload = ""
		operation.PayloadBase64 = base64.StdEncoding.EncodeToString(data)
	}
	if len(stored.header) != 0 {
		operation.Verb = "HMSG"
		operation.Header = strings.Split(strings.TrimRight(string(stored.header), "\r\n"), "\r\n")
	}
	normalized := Normalize(Capture{Programs: map[string][]Operation{"connects": connects, "stored": {operation}}, FixedValues: fixed})
	return form(normalized.Programs["stored"][0])
}

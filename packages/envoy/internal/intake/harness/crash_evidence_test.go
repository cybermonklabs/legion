//go:build intake_harness && unix

package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// crashRecorder serializes verdict assertions and writes sanitized evidence
// artifacts incrementally under $RUN/crash-artifacts.
type crashRecorder struct {
	mu           sync.Mutex
	verdict      *Verdict
	artifactsDir string
}

func crashNewRecorder(t testing.TB, verdict *Verdict, outDir string) *crashRecorder {
	t.Helper()
	artifactsDir := filepath.Join(outDir, "crash-artifacts")
	if err := os.MkdirAll(artifactsDir, 0o700); err != nil {
		t.Fatalf("create crash artifacts directory: %v", err)
	}
	return &crashRecorder{
		verdict:      verdict,
		artifactsDir: artifactsDir,
	}
}

func (r *crashRecorder) assert(t testing.TB, id string, pass bool, observed any) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.verdict.Assert(t, id, pass, observed)
}

func (r *crashRecorder) appendJSONL(t testing.TB, filename string, record any) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal %s entry: %v", filename, err)
	}
	data = append(data, '\n')
	path := filepath.Join(r.artifactsDir, filename)
	r.mu.Lock()
	defer r.mu.Unlock()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		t.Fatalf("append %s: write=%v sync=%v close=%v", path, writeErr, syncErr, closeErr)
	}
}

func (r *crashRecorder) writeJSON(t testing.TB, filename string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", filename, err)
	}
	data = append(data, '\n')
	path := filepath.Join(r.artifactsDir, filename)
	r.mu.Lock()
	defer r.mu.Unlock()
	tmp, err := os.CreateTemp(r.artifactsDir, ".crash-*.tmp")
	if err != nil {
		t.Fatalf("create temp for %s: %v", filename, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	_, writeErr := tmp.Write(data)
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		t.Fatalf("write %s: write=%v sync=%v close=%v", filename, writeErr, syncErr, closeErr)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		t.Fatalf("rename %s: %v", filename, err)
	}
}

// exportSanitizedFaultLogs copies only the explicit receiver and processor log
// files from Stack.Dir/logs into crash-artifacts/fault-logs, scrubbing every
// credential or secret through stack.clean. Seeds, keys, and broker files are
// never exported.
func (r *crashRecorder) exportSanitizedFaultLogs(t testing.TB, stack *Stack) {
	t.Helper()
	if stack == nil || stack.Dir == "" {
		return
	}
	logsDir := filepath.Join(stack.Dir, "logs")
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		t.Errorf("read fault log directory: %v", err)
		return
	}
	dstDir := filepath.Join(r.artifactsDir, "fault-logs")
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		t.Errorf("create sanitized fault-logs dir: %v", err)
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".log") {
			continue
		}
		if !strings.HasPrefix(name, "receiver-") && !strings.HasPrefix(name, "processor-") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(logsDir, name))
		if err != nil {
			t.Errorf("read fault log %s: %v", name, err)
			continue
		}
		cleaned := stack.clean(string(raw))
		if err := os.WriteFile(filepath.Join(dstDir, name), []byte(cleaned), 0o600); err != nil {
			t.Errorf("write sanitized fault log %s: %v", name, err)
		}
	}
}

// crashEnvelopeKey identifies one expected notification publication by topic
// and dedupe key.
type crashEnvelopeKey struct {
	Topic     string
	DedupeKey string
}

// crashStoredEnvelope is one decoded message read from ENVOY_NOTIFICATIONS.
type crashStoredEnvelope struct {
	Sequence uint64             `json:"sequence"`
	Subject  string             `json:"subject"`
	MsgID    string             `json:"msg_id"`
	Envelope contracts.Envelope `json:"envelope"`
}

// crashStreamSnapshot summarizes every stored message in ENVOY_NOTIFICATIONS.
type crashStreamSnapshot struct {
	FirstSeq          uint64
	LastSeq           uint64
	Msgs              uint64
	ByTopicDedupe     map[crashEnvelopeKey][]crashStoredEnvelope
	BySourceEventID   map[string][]crashStoredEnvelope
	SettlementsByHead map[string][]crashStoredEnvelope
	All               []crashStoredEnvelope
}

func crashScanNotifications(t testing.TB, js nats.JetStreamContext) *crashStreamSnapshot {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s stream info: %v", bus.Stream, err)
	}
	snap := &crashStreamSnapshot{
		FirstSeq:          info.State.FirstSeq,
		LastSeq:           info.State.LastSeq,
		Msgs:              info.State.Msgs,
		ByTopicDedupe:     map[crashEnvelopeKey][]crashStoredEnvelope{},
		BySourceEventID:   map[string][]crashStoredEnvelope{},
		SettlementsByHead: map[string][]crashStoredEnvelope{},
	}
	if info.State.Msgs == 0 || info.State.LastSeq == 0 {
		return snap
	}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		raw, err := js.GetMsg(bus.Stream, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read %s seq %d: %v", bus.Stream, seq, err)
		}
		var env contracts.Envelope
		if err := json.Unmarshal(raw.Data, &env); err != nil {
			t.Fatalf("decode %s seq %d: %v", bus.Stream, seq, err)
		}
		entry := crashStoredEnvelope{
			Sequence: raw.Sequence,
			Subject:  raw.Subject,
			MsgID:    raw.Header.Get(nats.MsgIdHdr),
			Envelope: env,
		}
		snap.All = append(snap.All, entry)
		key := crashEnvelopeKey{Topic: env.Topic, DedupeKey: env.DedupeKey}
		snap.ByTopicDedupe[key] = append(snap.ByTopicDedupe[key], entry)
		if env.SourceEventID != "" {
			snap.BySourceEventID[env.SourceEventID] = append(snap.BySourceEventID[env.SourceEventID], entry)
		}
		if strings.HasSuffix(env.Topic, ".checks") && env.Payload != "" {
			var sum cistore.Summary
			if json.Unmarshal([]byte(env.Payload), &sum) == nil && sum.Repo != "" && sum.Number != "" && sum.SHA != "" {
				headKey := strings.ToLower(sum.Repo) + "#" + sum.Number + "@" + strings.ToLower(sum.SHA)
				snap.SettlementsByHead[headKey] = append(snap.SettlementsByHead[headKey], entry)
			}
		}
	}
	return snap
}

func crashHeadKey(repo string, number int, sha string) string {
	return fmt.Sprintf("%s#%d@%s", strings.ToLower(repo), number, strings.ToLower(sha))
}

func crashCIHeadKey(head contracts.CIHead) (string, error) {
	number, err := strconv.Atoi(head.Number)
	if err != nil || number <= 0 || strconv.Itoa(number) != head.Number {
		return "", fmt.Errorf("invalid CI head number %q", head.Number)
	}
	for _, value := range []string{head.Owner, head.Repo, head.SHA} {
		if value == "" || strings.ContainsAny(value, "/#@*> \t\r\n") {
			return "", fmt.Errorf("invalid CI head identity %+v", head)
		}
	}
	return crashHeadKey(head.Owner+"/"+head.Repo, number, head.SHA), nil
}

// crashExpectedCIHeads keeps the canonical evidence key and the original spelling
// required by Reader.Head's exact persisted-identity check.
func crashExpectedCIHeads(owner, repoName string, heads []ReadersHead, entries []crashDeliveryEntry) (map[string]contracts.CIHead, error) {
	out := make(map[string]contracts.CIHead, len(heads))
	for _, head := range heads {
		identity := contracts.CIHead{Owner: owner, Repo: repoName, Number: strconv.Itoa(head.Number), SHA: head.SHA}
		key, err := crashCIHeadKey(identity)
		if err != nil {
			return nil, err
		}
		out[key] = identity
	}
	for _, entry := range entries {
		if len(entry.ExpectedCIHeads) != len(entry.ciHeads) {
			return nil, fmt.Errorf("delivery %s has %d expected CI keys but %d identities", entry.DeliveryID, len(entry.ExpectedCIHeads), len(entry.ciHeads))
		}
		for i, head := range entry.ciHeads {
			key, err := crashCIHeadKey(head)
			if err != nil {
				return nil, fmt.Errorf("delivery %s: %w", entry.DeliveryID, err)
			}
			if key != entry.ExpectedCIHeads[i] {
				return nil, fmt.Errorf("delivery %s expected CI key %q does not match identity %+v (%s)", entry.DeliveryID, entry.ExpectedCIHeads[i], head, key)
			}
			if previous, ok := out[key]; ok && previous != head {
				return nil, fmt.Errorf("expected CI key %s has conflicting exact identities %+v and %+v", key, previous, head)
			}
			out[key] = head
		}
	}
	return out, nil
}

func crashTopicsExactlyOnce(expected []string, counts map[string]int) bool {
	want := make(map[string]bool, len(expected))
	for _, topic := range expected {
		want[topic] = true
		if counts[topic] != 1 {
			return false
		}
	}
	return len(counts) == len(want)
}

func crashListObjects(t testing.TB, js nats.JetStreamContext, bucket string) []*nats.ObjectInfo {
	t.Helper()
	store, err := js.ObjectStore(bucket)
	if err != nil {
		t.Fatalf("open object store %s: %v", bucket, err)
	}
	objs, err := store.List(nats.ListObjectsShowDeleted(), nats.Context(testwait.Context(t)))
	if errors.Is(err, nats.ErrNoObjectsFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("list object store %s: %v", bucket, err)
	}
	sort.Slice(objs, func(i, j int) bool { return objs[i].Name < objs[j].Name })
	return objs
}

func crashListHeldKeys(t testing.TB, nc *nats.Conn, js nats.JetStreamContext) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	kv, err := bus.OpenKeyValue(ctx, nc, js, bus.IntakeHeldBucket)
	if err != nil {
		t.Fatalf("open held bucket: %v", err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		t.Fatalf("read held stream state: %v", err)
	}
	var keys []string
	for _, prefix := range []string{"github.>", "slack.>"} {
		found, err := kv.StoredKeys(ctx, prefix, state.LastSeq)
		if err != nil {
			t.Fatalf("list held keys %s: %v", prefix, err)
		}
		keys = append(keys, found...)
	}
	sort.Strings(keys)
	return keys
}

func crashCountPending(t testing.TB, js nats.JetStreamContext) uint64 {
	t.Helper()
	info, err := js.StreamInfo(bus.IntakeCIPendingStream)
	if err != nil {
		t.Fatalf("read %s stream info: %v", bus.IntakeCIPendingStream, err)
	}
	return info.State.Msgs
}

// crashMetricSample represents one Prometheus exposition metric line.
type crashMetricSample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

func crashScrapeMetrics(t testing.TB, metricsAddr string) (string, []crashMetricSample) {
	t.Helper()
	resp, err := localHTTP.Get("http://" + metricsAddr + "/metrics")
	if err != nil {
		t.Fatalf("scrape metrics %s: %v", metricsAddr, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		t.Fatalf("read metrics %s: %v", metricsAddr, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics %s answered %d", metricsAddr, resp.StatusCode)
	}
	text := string(body)
	return text, crashParseMetrics(text)
}

func crashParseMetrics(text string) []crashMetricSample {
	var samples []crashMetricSample
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var namePart, labelsPart, valPart string
		if open := strings.IndexByte(line, '{'); open >= 0 {
			closeIdx := strings.LastIndexByte(line, '}')
			if closeIdx <= open {
				continue
			}
			namePart = line[:open]
			labelsPart = line[open+1 : closeIdx]
			valPart = strings.TrimSpace(line[closeIdx+1:])
		} else {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			namePart = fields[0]
			valPart = fields[1]
		}
		fields := strings.Fields(valPart)
		if len(fields) == 0 {
			continue
		}
		val, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		labels := map[string]string{}
		if labelsPart != "" {
			for _, pair := range crashSplitPromLabels(labelsPart) {
				k, v, ok := strings.Cut(pair, "=")
				if !ok {
					continue
				}
				k = strings.TrimSpace(k)
				v = strings.TrimSpace(v)
				if unquoted, err := strconv.Unquote(v); err == nil {
					v = unquoted
				}
				labels[k] = v
			}
		}
		samples = append(samples, crashMetricSample{Name: namePart, Labels: labels, Value: val})
	}
	return samples
}

func crashSplitPromLabels(s string) []string {
	var parts []string
	var cur strings.Builder
	inQuotes := false
	escaped := false
	for i := range len(s) {
		c := s[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && inQuotes {
			cur.WriteByte(c)
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
			cur.WriteByte(c)
			continue
		}
		if c == ',' && !inQuotes {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func crashMetricSum(samples []crashMetricSample, name string, wantLabels map[string]string) float64 {
	var sum float64
	for _, sample := range samples {
		if sample.Name != name {
			continue
		}
		matched := true
		for k, v := range wantLabels {
			if sample.Labels[k] != v {
				matched = false
				break
			}
		}
		if matched {
			sum += sample.Value
		}
	}
	return sum
}

// crashReadProgramJSONLogs parses JSON slog lines from all generation logs of
// programName under Stack.Dir/logs. Partial rows never establish a complete inspection.
func crashReadProgramJSONLogs(stack *Stack, programName string) ([]map[string]any, error) {
	logsDir := filepath.Join(stack.Dir, "logs")
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return nil, fmt.Errorf("read log directory %s: %w", logsDir, err)
	}
	var names []string
	prefix := programName + "-"
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), prefix) && strings.HasSuffix(entry.Name(), ".log") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no %s generation logs in %s", programName, logsDir)
	}
	var lines []map[string]any
	var inspectionErr error
	for _, name := range names {
		rows, err := crashReadFileJSONLogs(filepath.Join(logsDir, name))
		lines = append(lines, rows...)
		inspectionErr = errors.Join(inspectionErr, err)
	}
	return lines, inspectionErr
}

// crashReadFileJSONLogs parses JSON slog lines from a single log path.
func crashReadFileJSONLogs(path string) ([]map[string]any, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open log %s: %w", path, err)
	}
	lines, scanErr := crashScanJSONLogs(file, filepath.Base(path))
	closeErr := file.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("close log %s: %w", path, closeErr)
	}
	return lines, errors.Join(scanErr, closeErr)
}

func crashScanJSONLogs(reader io.Reader, name string) ([]map[string]any, error) {
	var lines []map[string]any
	var inspectionErr error
	lineNumber := 0
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for scanner.Scan() {
		lineNumber++
		text := bytes.TrimSpace(scanner.Bytes())
		if !bytes.HasPrefix(text, []byte("{")) {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal(text, &row); err != nil {
			inspectionErr = errors.Join(inspectionErr, fmt.Errorf("decode JSON log %s line %d: %w", name, lineNumber, err))
			continue
		}
		row["_log_file"] = name
		lines = append(lines, row)
	}
	if err := scanner.Err(); err != nil {
		inspectionErr = errors.Join(inspectionErr, fmt.Errorf("scan log %s: %w", name, err))
	}
	return lines, inspectionErr
}

// The same-package companion of a verified compact-encoder candidate. It is compiled only in a
// fresh private directory beside the candidate's unchanged reference_encoder.go, with
//
//	GOWORK=off GO111MODULE=off GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOMAXPROCS=1 \
//	  go test -c -o <tool-dir>/compact-candidate-driver reference_encoder.go candidate_driver_test.go
//
// and never by this repository's test walk, which skips testdata. It calls the candidate's own
// roster, project, topic, oneLineSummary, digest, object and envelope; it restates only the
// payload and Envelope assembly the format states, with the standard json.Marshal, so the payload
// is an escaped JSON string inside the Envelope. It reads no root the candidate hard-codes: the
// pinned rows come from CI_ENCODER_BUNDLE_ROOT and the encoder's input from CI_ENCODER_INPUT.
package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// driverFrame is the Envelope framing a message is encoded with: its delivery GUID, event and
// trace ids and issued time. Source, source_event_id and dedupe_key follow from the GUID.
type driverFrame struct {
	guid, eventID, traceID string
	issuedAt               int64
}

var errDriverUnsupported = errors.New("the candidate's roster has no entry for this kind")

// driverEncoded is one encoded message: the payload JSON, the final Envelope JSON and the subject.
type driverEncoded struct {
	payload, envelope, selected []byte
	subject                     string
	routing                     int64
	states                      map[string]string
}

// driverEncode encodes one record of kind at action for the repository named, as the format's
// writer does: the candidate's projection of the record, then the payload, then the Envelope.
func driverEncode(kind, action, repo string, repoID int64, record json.RawMessage, f driverFrame) (driverEncoded, error) {
	var out driverEncoded
	if _, ok := roster[kind]; !ok {
		return out, errDriverUnsupported
	}
	if repo == "" || repoID <= 0 || f.guid == "" || action == "" {
		return out, errors.New("a common identity (repository name, repository id, action or delivery GUID) is missing")
	}
	obj, routing, states, err := project(sample{kind: kind, action: action, object: record})
	if err != nil {
		return out, err
	}
	subject, err := topic(repo, kind, routing, action)
	if err != nil {
		return out, err
	}
	payload, err := json.Marshal(map[string]any{"schema_version": int64(1), "kind": kind, "action": action, "repo": repo, "repository_id": repoID, "delivery_guid": f.guid, kind: obj})
	if err != nil {
		return out, err
	}
	env, err := json.Marshal(envelope{EventID: f.eventID, Source: "github", SourceEventID: f.guid, Topic: subject, DedupeKey: "github." + f.guid, IssuedAt: f.issuedAt, PayloadSummary: oneLineSummary("CI " + kind + " " + action), Payload: string(payload), TraceID: f.traceID})
	if err != nil {
		return out, err
	}
	selected, err := json.Marshal(obj)
	if err != nil {
		return out, err
	}
	return driverEncoded{payload: payload, envelope: env, selected: selected, subject: subject, routing: routing, states: states}, nil
}

// driverResult is one line of the driver's output: an input line's or a pinned row's outcome.
type driverResult struct {
	Line           int64    `json:"line,omitempty"`
	SampleID       string   `json:"sample_id,omitempty"`
	Corpus         string   `json:"corpus,omitempty"`
	Pinned         bool     `json:"pinned,omitempty"`
	Kind           string   `json:"kind"`
	Action         string   `json:"action"`
	Status         string   `json:"status"`
	Error          string   `json:"error,omitempty"`
	Mismatches     []string `json:"mismatches,omitempty"`
	PayloadBytes   int      `json:"payload_json_bytes,omitempty"`
	EnvelopeBytes  int      `json:"envelope_json_bytes,omitempty"`
	SubjectBytes   int      `json:"subject_utf8_bytes,omitempty"`
	PayloadSHA256  string   `json:"payload_sha256,omitempty"`
	EnvelopeSHA256 string   `json:"envelope_sha256,omitempty"`
}

func driverOutput(t *testing.T) (*bufio.Writer, func()) {
	t.Helper()
	path := os.Getenv("CI_ENCODER_OUTPUT")
	if path == "" {
		t.Fatal("set CI_ENCODER_OUTPUT to the private output file")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	return w, func() {
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func driverWrite(t *testing.T, w io.Writer, r driverResult) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func driverResultOf(e driverEncoded, err error, r driverResult) driverResult {
	switch {
	case errors.Is(err, errDriverUnsupported):
		r.Status, r.Error = "unsupported", err.Error()
	case err != nil:
		r.Status, r.Error = "failed", err.Error()
	default:
		r.Status = "encoded"
		r.PayloadBytes, r.EnvelopeBytes, r.SubjectBytes = len(e.payload), len(e.envelope), len(e.subject)
		r.PayloadSHA256, r.EnvelopeSHA256 = digest(e.payload), digest(e.envelope)
	}
	return r
}

// driverLocal resolves a bundle-relative path, refusing one that leaves the bundle root.
func driverLocal(root, rel string) (string, error) {
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%q is not a path inside the bundle", rel)
	}
	return filepath.Join(root, rel), nil
}

// TestReferenceEncoderDriverMatchesPinnedRows encodes every pinned sample of the bundle's
// rows.csv from the input file and row that row names, with framing.json's framing, and requires
// the row's payload and Envelope digests and byte counts and its subject byte count. It then
// encodes derived cases the pinned corpus lacks and checks what the format says of them.
func TestReferenceEncoderDriverMatchesPinnedRows(t *testing.T) {
	root := os.Getenv("CI_ENCODER_BUNDLE_ROOT")
	if root == "" {
		t.Fatal("set CI_ENCODER_BUNDLE_ROOT to the fresh verified bundle directory")
	}
	out, done := driverOutput(t)
	defer done()
	var manifest struct {
		SampleCount int `json:"sample_count"`
	}
	if raw, err := os.ReadFile(filepath.Join(root, "compact-size-probe", "manifest.json")); err != nil || json.Unmarshal(raw, &manifest) != nil || manifest.SampleCount <= 0 {
		t.Fatalf("read the bundle manifest's sample count: %v", err)
	}
	var framing struct {
		Samples []map[string]json.RawMessage `json:"framing_samples"`
	}
	raw, err := os.ReadFile(filepath.Join(root, "compact-size-probe", "framing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &framing); err != nil {
		t.Fatal(err)
	}
	frames := map[string]map[string]json.RawMessage{}
	for _, f := range framing.Samples {
		var id string
		if json.Unmarshal(f["sample_id"], &id) != nil || id == "" || frames[id] != nil {
			t.Fatal("framing.json holds a sample with no id or a repeated id")
		}
		frames[id] = f
	}
	file, err := os.Open(filepath.Join(root, "compact-size-probe", "rows.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil || len(rows) < 2 {
		t.Fatalf("read rows.csv: %v", err)
	}
	col := map[string]int{}
	for i, name := range rows[0] {
		col[name] = i
	}
	for _, name := range []string{"sample_id", "corpus", "kind", "action", "input_path", "input_sha256", "native_row_1based", "source_routing_id", "source_object_sha256", "source_object_slice_bytes", "selected_object_sha256", "payload_json_bytes", "envelope_json_bytes", "subject_utf8_bytes", "payload_sha256", "envelope_sha256", "retained_presence_json"} {
		if _, ok := col[name]; !ok {
			t.Fatalf("rows.csv has no %s column", name)
		}
	}
	seen := map[string]bool{}
	matched := 0
	for _, row := range rows[1:] {
		get := func(name string) string { return row[col[name]] }
		id := get("sample_id")
		result := driverResult{SampleID: id, Corpus: get("corpus"), Pinned: true, Kind: get("kind"), Action: get("action")}
		var mismatches []string
		want := func(name, got string) {
			if get(name) != got {
				mismatches = append(mismatches, fmt.Sprintf("%s: pinned %q, driver %q", name, get(name), got))
			}
		}
		e, err := driverPinnedRow(root, get, frames[id], &mismatches)
		result = driverResultOf(e, err, result)
		if err == nil {
			want("source_routing_id", strconv.FormatInt(e.routing, 10))
			want("selected_object_sha256", digest(e.selected))
			states, _ := json.Marshal(e.states)
			want("retained_presence_json", string(states))
			want("payload_json_bytes", strconv.Itoa(result.PayloadBytes))
			want("envelope_json_bytes", strconv.Itoa(result.EnvelopeBytes))
			want("subject_utf8_bytes", strconv.Itoa(result.SubjectBytes))
			want("payload_sha256", result.PayloadSHA256)
			want("envelope_sha256", result.EnvelopeSHA256)
		}
		if seen[id] {
			mismatches = append(mismatches, "sample id repeated")
		}
		seen[id] = true
		result.Mismatches = mismatches
		if result.Status == "encoded" && len(mismatches) == 0 {
			matched++
		} else {
			t.Errorf("%s does not reproduce its pinned row: %s %v", id, result.Error, mismatches)
		}
		driverWrite(t, out, result)
	}
	if len(rows)-1 != manifest.SampleCount || matched != manifest.SampleCount || len(frames) != manifest.SampleCount {
		t.Errorf("reproduced %d of %d rows (framing samples %d); the manifest pins %d", matched, len(rows)-1, len(frames), manifest.SampleCount)
	}
	for _, c := range driverDerivedCases() {
		t.Run("derived/"+c.name, func(t *testing.T) {
			e, err := driverEncode(c.kind, c.action, "owner-x/repo.x", 9007199254740993, json.RawMessage(c.record), driverFrame{"00000000-0000-4000-8000-000000000001", strings.Repeat("a", 32), strings.Repeat("b", 32), 1796688000000})
			result := driverResultOf(e, err, driverResult{SampleID: "derived-" + c.name, Corpus: "derived: " + c.label, Kind: c.kind, Action: c.action})
			if problem := c.check(e, err); problem != "" {
				result.Mismatches = []string{problem}
				t.Error(problem)
			}
			driverWrite(t, out, result)
		})
	}
}

// driverPinnedRow reads a pinned row's own input file and object, checks them against the row,
// and encodes the object with that row's framing.
func driverPinnedRow(root string, get func(string) string, f map[string]json.RawMessage, mismatches *[]string) (driverEncoded, error) {
	if f == nil {
		return driverEncoded{}, errors.New("framing.json has no framing for this sample")
	}
	path, err := driverLocal(root, get("input_path"))
	if err != nil {
		return driverEncoded{}, err
	}
	input, err := os.ReadFile(path)
	if err != nil {
		return driverEncoded{}, err
	}
	if digest(input) != get("input_sha256") {
		return driverEncoded{}, errors.New("the input file's sha256 differs from the row's")
	}
	var obj json.RawMessage
	if n := get("native_row_1based"); n != "" {
		row, err := strconv.Atoi(n)
		var page struct {
			Jobs []json.RawMessage `json:"jobs"`
		}
		if err != nil || json.Unmarshal(input, &page) != nil || row < 1 || row > len(page.Jobs) {
			return driverEncoded{}, fmt.Errorf("native row %s is not a job of its page", n)
		}
		obj = page.Jobs[row-1]
	} else {
		body, err := object(input)
		if err != nil {
			return driverEncoded{}, err
		}
		obj = body[get("kind")]
	}
	if digest(obj) != get("source_object_sha256") || strconv.Itoa(len(obj)) != get("source_object_slice_bytes") {
		return driverEncoded{}, errors.New("the retained object's bytes differ from the row's source object")
	}
	var fr struct {
		GUID          string      `json:"delivery_guid"`
		EventID       string      `json:"event_id"`
		TraceID       string      `json:"trace_id"`
		IssuedAt      json.Number `json:"issued_at"`
		Source        string      `json:"source"`
		SourceEventID string      `json:"source_event_id"`
		DedupeKey     string      `json:"dedupe_key"`
		Topic         string      `json:"topic"`
		Summary       string      `json:"payload_summary"`
		Repository    string      `json:"wrapper_repository"`
		RepositoryID  json.Number `json:"wrapper_repository_id"`
		Action        string      `json:"wrapper_action"`
	}
	b, _ := json.Marshal(f)
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&fr); err != nil {
		return driverEncoded{}, err
	}
	issued, err1 := fr.IssuedAt.Int64()
	repoID, err2 := fr.RepositoryID.Int64()
	if err1 != nil || err2 != nil {
		return driverEncoded{}, errors.New("framing.json's issued_at or repository id is not an integer")
	}
	if fr.Action != get("action") {
		*mismatches = append(*mismatches, "framing wrapper_action differs from the row's action")
	}
	e, err := driverEncode(get("kind"), get("action"), fr.Repository, repoID, obj, driverFrame{fr.GUID, fr.EventID, fr.TraceID, issued})
	if err != nil {
		return e, err
	}
	for _, c := range []struct{ name, pinned, driver string }{
		{"topic", fr.Topic, e.subject},
		{"source", fr.Source, "github"},
		{"source_event_id", fr.SourceEventID, fr.GUID},
		{"dedupe_key", fr.DedupeKey, "github." + fr.GUID},
		{"payload_summary", fr.Summary, oneLineSummary("CI " + get("kind") + " " + get("action"))},
	} {
		if c.pinned != c.driver {
			*mismatches = append(*mismatches, fmt.Sprintf("framing %s: pinned %q, driver %q", c.name, c.pinned, c.driver))
		}
	}
	return e, nil
}

type driverCase struct {
	name, label, kind, action, record string
	check                             func(driverEncoded, error) string
}

func driverPayload(e driverEncoded, kind string) map[string]json.RawMessage {
	var p map[string]json.RawMessage
	if json.Unmarshal(e.payload, &p) != nil {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(p[kind], &obj) != nil {
		return nil
	}
	return obj
}

// driverDerivedCases are explicitly derived records, not captures: the actions, absences and
// strings the pinned corpus does not hold, each with the property the format states for it.
func driverDerivedCases() []driverCase {
	return []driverCase{
		{"non-completed-queued", "a queued job record, derived", "workflow_job", "queued", `{"id":9007199254740993,"run_id":9007199254740995,"status":"queued","created_at":"2026-12-02T10:00:00Z"}`,
			func(e driverEncoded, err error) string {
				obj := driverPayload(e, "workflow_job")
				if err != nil || !strings.HasSuffix(e.subject, ".workflow_job.9007199254740993.queued") || string(obj["job_id"]) != "9007199254740993" || string(obj["run_id"]) != "9007199254740995" || string(obj["status"]) != `"queued"` {
					return fmt.Sprintf("a queued job lost its action, status or exact integer ids: %v %s %s", err, e.subject, e.payload)
				}
				return ""
			}},
		{"unknown-action", "an action string GitHub may add, derived", "check_run", "requested.action x", `{"id":3101,"status":"queued","app":{"id":15368}}`,
			func(e driverEncoded, err error) string {
				if err != nil || !strings.HasSuffix(e.subject, ".check_run.3101.requested_action_x") || !bytes.Contains(e.payload, []byte(`"action":"requested.action x"`)) {
					return fmt.Sprintf("an unknown action was not kept as an observation: %v %s %s", err, e.subject, e.payload)
				}
				return ""
			}},
		{"null-absent-empty", "explicit nulls, absent members and empty labels, derived", "workflow_job", "completed", `{"id":11,"conclusion":null,"runner_name":"","labels":[]}`,
			func(e driverEncoded, err error) string {
				obj := driverPayload(e, "workflow_job")
				_, completed := obj["completed_at"]
				if err != nil || string(obj["conclusion"]) != "null" || string(obj["runner_name"]) != `""` || string(obj["labels"]) != "[]" || completed {
					return fmt.Sprintf("null, empty or absent members were not preserved: %v %s", err, e.payload)
				}
				return ""
			}},
		{"nullable-label", "a label list with a null entry, derived", "workflow_job", "in_progress", `{"id":12,"labels":["b","a",null]}`,
			func(e driverEncoded, err error) string {
				if obj := driverPayload(e, "workflow_job"); err != nil || string(obj["labels"]) != `["b","a",null]` {
					return fmt.Sprintf("labels lost their order or null entry: %v %s", err, e.payload)
				}
				return ""
			}},
		{"escaping", "strings json.Marshal escapes, derived", "workflow_job", "completed", `{"id":13,"runner_name":"<x> & \"y\"\n"}`,
			func(e driverEncoded, err error) string {
				var env struct {
					Payload string `json:"payload"`
				}
				if err != nil || json.Unmarshal(e.envelope, &env) != nil || env.Payload != string(e.payload) || !bytes.Contains(e.payload, []byte(`"runner_name":"\u003cx\u003e \u0026 \"y\"\n"`)) {
					return fmt.Sprintf("the payload is not json.Marshal's escaped string inside the Envelope: %v %s", err, e.envelope)
				}
				return ""
			}},
		{"unknown-kind", "a kind the roster lacks, derived", "pull_request", "opened", `{"id":14}`,
			func(_ driverEncoded, err error) string {
				if !errors.Is(err, errDriverUnsupported) {
					return fmt.Sprintf("a kind outside the roster was not refused as unsupported: %v", err)
				}
				return ""
			}},
		{"missing-routing-id", "a record with no id, derived", "workflow_run", "completed", `{"status":"completed"}`,
			func(_ driverEncoded, err error) string {
				if err == nil || errors.Is(err, errDriverUnsupported) {
					return "a record with no routing id was encoded rather than failed"
				}
				return ""
			}},
	}
}

// TestEncodeInputs encodes each line of CI_ENCODER_INPUT and writes one outcome line for it, in
// order, to CI_ENCODER_OUTPUT: encoded with its sizes and digests, unsupported for a kind the
// roster lacks, or failed with the error. No line is dropped; a malformed stream fails the test.
func TestEncodeInputs(t *testing.T) {
	in := os.Getenv("CI_ENCODER_INPUT")
	if in == "" {
		t.Fatal("set CI_ENCODER_INPUT to the private input stream")
	}
	file, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	out, done := driverOutput(t)
	defer done()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<16), 32<<20)
	var previous int64
	for scanner.Scan() {
		var line struct {
			Line       int64           `json:"line"`
			Kind       string          `json:"kind"`
			Action     string          `json:"action"`
			Record     json.RawMessage `json:"record"`
			Repository struct {
				Name string          `json:"name"`
				ID   json.RawMessage `json:"id"`
			} `json:"repository"`
			Framing struct {
				GUID     string `json:"delivery_guid"`
				EventID  string `json:"event_id"`
				TraceID  string `json:"trace_id"`
				IssuedAt int64  `json:"issued_at"`
			} `json:"framing"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil || line.Line <= previous {
			t.Fatalf("input line after %d is not a stream line in order: %v", previous, err)
		}
		previous = line.Line
		result := driverResult{Line: line.Line, Kind: line.Kind, Action: line.Action}
		var repoID int64
		var e driverEncoded
		if err = json.Unmarshal(line.Repository.ID, &repoID); err != nil || len(line.Record) == 0 {
			err = errors.New("the line holds no integer repository id or no record")
		} else {
			e, err = driverEncode(line.Kind, line.Action, line.Repository.Name, repoID, line.Record, driverFrame{line.Framing.GUID, line.Framing.EventID, line.Framing.TraceID, line.Framing.IssuedAt})
		}
		driverWrite(t, out, driverResultOf(e, err, result))
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}

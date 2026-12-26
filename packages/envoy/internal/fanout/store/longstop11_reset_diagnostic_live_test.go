//go:build natslive

package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestLongStop11ResetDiagnosticRetainsBaseline(t *testing.T) {
	at := time.Date(2026, 12, 26, 8, 0, 0, 123456789, time.UTC)
	captured := ls11ReplayBaseline{Created: at, Config: []byte(`{"metadata":{"_nats.ver":"2.15.4","keep":"yes"}}`), State: ls11ReplayState{Messages: 1, Last: 7}, Subjects: map[string]uint64{"owner": 1}, Messages: []ls11ReplayStored{{Subject: "owner", Sequence: 7, Header: []byte("NATS/1.0\r\nFuture: retained\r\n\r\n"), Data: []byte{0, 255}, Time: at}}}
	actual := captured
	actual.Config = []byte(`{"metadata":{"keep":"yes"}}`)
	actual.RawInfo = []byte("original server response\n")
	actual.Subjects = map[string]uint64{"owner": 2}
	actual.Messages = []ls11ReplayStored{{Subject: "owner", Sequence: 7, Header: []byte("NATS/1.0\r\nFuture: actual\r\n\r\n"), Data: []byte{1, 255}, Time: at.Add(time.Nanosecond)}}
	equalFields := map[string]bool{
		"Config": true, "Config.metadata": true, "Config.metadata._nats.ver": true, "Config.metadata.keep": true,
		"Created": true, "State.messages": true, "State.bytes": true, "State.first_seq": true, "State.last_seq": true,
		"State.first_ts": true, "State.last_ts": true, "State.deleted": true, "State.num_deleted": true, "State.num_subjects": true, "State.lost": true,
		"Subjects": true, `Subjects["owner"]`: true, "Messages": true,
	}
	mismatchFields := map[string]bool{
		"Config": false, "Config.metadata": false, "Config.metadata._nats.ver": false, "Config.metadata.keep": true,
		"Created": true, "State.messages": true, "State.bytes": true, "State.first_seq": true, "State.last_seq": true,
		"State.first_ts": true, "State.last_ts": true, "State.deleted": true, "State.num_deleted": true, "State.num_subjects": true, "State.lost": true,
		"Subjects": false, `Subjects["owner"]`: false, "Messages": false,
		"Messages[7].subject": true, "Messages[7].seq": true, "Messages[7].hdrs": false, "Messages[7].data": false, "Messages[7].time": false,
	}
	for _, row := range []struct {
		name                     string
		baseline                 ls11ReplayBaseline
		readError                string
		writeFailure             bool
		wantAttempted, wantEqual bool
		wantFields               map[string]bool
		wantOwner                float64
		wantVersion              any
	}{
		{name: "complete mismatch", baseline: actual, wantAttempted: true, wantFields: mismatchFields, wantOwner: 2},
		{name: "partial read", baseline: actual, readError: "inventory interrupted", wantFields: mismatchFields, wantOwner: 2},
		{name: "difference write failure", baseline: actual, writeFailure: true},
		{name: "equal baseline", baseline: captured, wantAttempted: true, wantEqual: true, wantFields: equalFields, wantOwner: 1, wantVersion: "2.15.4"},
		{name: "equal baseline with read error", baseline: captured, readError: "inventory interrupted", wantFields: equalFields, wantOwner: 1, wantVersion: "2.15.4"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			var readErr error
			if row.readError != "" {
				readErr = errors.New(row.readError)
			}
			if row.writeFailure {
				if err := os.Mkdir(filepath.Join(dir, "comparison.json"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			_, err := ls11ResetRecordBaseline(dir, captured, row.baseline, readErr)
			if (err != nil) != row.writeFailure {
				t.Fatalf("record baseline: %v", err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "restored-baseline.json"))
			if err != nil {
				t.Fatal(err)
			}
			var retained ls11ResetBaselineArtifact
			if err := json.Unmarshal(raw, &retained); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(retained.Baseline, row.baseline) || retained.Complete != (readErr == nil) || retained.ReadError != row.readError {
				t.Fatalf("discarded or changed the actual baseline: %+v", retained)
			}
			if row.writeFailure {
				return
			}
			raw, err = os.ReadFile(filepath.Join(dir, "comparison.json"))
			if err != nil {
				t.Fatal(err)
			}
			var comparison ls11ResetComparison
			if err := json.Unmarshal(raw, &comparison); err != nil {
				t.Fatal(err)
			}
			if comparison.Version != 1 || comparison.Attempted != row.wantAttempted || comparison.Equal != row.wantEqual || comparison.ReadError != row.readError {
				t.Fatalf("serialized comparison disposition = %+v", comparison)
			}
			fields := map[string]ls11ResetField{}
			for _, field := range comparison.Fields {
				want, ok := row.wantFields[field.Path]
				if !ok || field.Equal != want {
					t.Errorf("serialized field %s Equal = %t; expected field=%t, Equal=%t", field.Path, field.Equal, ok, want)
				}
				if _, duplicate := fields[field.Path]; duplicate {
					t.Errorf("duplicate serialized field %s", field.Path)
				}
				fields[field.Path] = field
			}
			for path := range row.wantFields {
				if _, ok := fields[path]; !ok {
					t.Errorf("missing serialized field %s", path)
				}
			}
			for _, want := range []struct {
				path               string
				captured, restored any
			}{
				{"Config", string(captured.Config), string(row.baseline.Config)},
				{"Config.metadata._nats.ver", "2.15.4", row.wantVersion},
				{"Config.metadata.keep", "yes", "yes"},
				{"Created", "2026-12-26T08:00:00.123456789Z", "2026-12-26T08:00:00.123456789Z"},
				{"State.messages", float64(1), float64(1)},
				{"State.last_seq", float64(7), float64(7)},
				{`Subjects["owner"]`, float64(1), row.wantOwner},
				{"Messages", []any{float64(7)}, []any{float64(7)}},
			} {
				field := fields[want.path]
				if !reflect.DeepEqual(field.Captured, want.captured) || !reflect.DeepEqual(field.Restored, want.restored) {
					t.Errorf("serialized field %s = %+v; want captured=%v, restored=%v", want.path, field, want.captured, want.restored)
				}
			}
			if row.wantVersion != nil {
				if len(comparison.Messages) != 0 {
					t.Fatalf("equal baselines have serialized message differences: %+v", comparison.Messages)
				}
			} else {
				if len(comparison.Messages) != 1 || !reflect.DeepEqual(comparison.Messages[7].Captured, captured.Messages) || !reflect.DeepEqual(comparison.Messages[7].Restored, actual.Messages) {
					t.Fatalf("serialized sequence-addressed differences changed original records: %+v", comparison.Messages)
				}
				if fields["Messages[7].subject"].Captured != "owner" || fields["Messages[7].subject"].Restored != "owner" || fields["Messages[7].seq"].Captured != float64(7) || fields["Messages[7].seq"].Restored != float64(7) {
					t.Fatal("serialized message fields changed the subject or sequence")
				}
			}
		})
	}
}

func TestLongStop11ResetDiagnosticRequiresPinnedInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "capture.json")
	pin := ls11ResetInputHash{Bytes: 3, SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}
	for _, row := range []struct {
		data string
		want bool
	}{{"abc", true}, {"abd", false}, {"abc\n", false}} {
		if err := os.WriteFile(path, []byte(row.data), 0o600); err != nil {
			t.Fatal(err)
		}
		got, observed, err := ls11ResetReadInput(dir, "capture.json", pin)
		if (err == nil) != row.want || observed.Bytes != int64(len(row.data)) || row.want && string(got) != "abc" {
			t.Fatalf("read pinned input %q = %q, %+v, %v", row.data, got, observed, err)
		}
	}
}

func TestLongStop11ResetDiagnosticSeparatesOutput(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "input")
	if err := os.Mkdir(input, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{input, filepath.Join(input, "diagnostic")} {
		if err := ls11ResetMakeOutput(input, output); err == nil {
			t.Fatalf("accepted output inside input: %s", output)
		}
	}
	output := filepath.Join(root, "diagnostic")
	if err := ls11ResetMakeOutput(input, output); err != nil {
		t.Fatal(err)
	}
	if err := ls11ResetMakeOutput(input, output); err == nil {
		t.Fatal("accepted an existing diagnostic output directory")
	}
}

func TestLongStop11ResetDiagnosticRetainsRejectedStreamInfo(t *testing.T) {
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.AddStream(&natsgo.StreamConfig{Name: stateStream, Subjects: []string{stateSubject(">")}, MaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := ls11ReplayReadBaseline(testnats.Context(t), conn)
	if err == nil {
		t.Fatal("accepted a stream outside the age-free baseline requirement")
	}
	var observed struct {
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(baseline.RawInfo, &observed); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(baseline.Config, observed.Config) || len(baseline.Config) == 0 || !baseline.Created.Equal(info.Created) || baseline.ServerTime.IsZero() {
		t.Fatalf("rejected stream info was discarded: %+v", baseline)
	}
}

const ls11ResetCaptureSource = "0b47d8be42c96a4161c352835611b0ccc82bfbaa"

type ls11ResetInputHash struct {
	Bytes  int64
	SHA256 string
}

func ls11ResetInputPins() map[string]ls11ResetInputHash {
	return map[string]ls11ResetInputHash{
		"capture.json":         {Bytes: 2642047, SHA256: "b2dc762bcf5f246bfdccd07ed2d10fe1ad99576ee0f34b5b314593ef770166fe"},
		"fanout.snapshot.json": {Bytes: 10315, SHA256: "acb32e6c2bd9efabf917bee6d710467f4b834cd5aa722b313a63237b70db390e"},
		"admission.json":       {Bytes: 17270, SHA256: "0cd9ef3d23f05221f5e5fadcc2d46178db3f40322aadd9b88d50b260eac10c94"},
		"execution.json":       {Bytes: 686, SHA256: "45337be557b786297254830829da95ab2d10eb7e823969fe5e74f25b8d918721"},
	}
}

type ls11ResetBaselineArtifact struct {
	Version   int
	Complete  bool
	ReadError string
	Baseline  ls11ReplayBaseline
}

type ls11ResetField struct {
	Path               string
	Equal              bool
	Captured, Restored any
}

type ls11ResetMessageDifference struct {
	Captured, Restored []ls11ReplayStored
}

type ls11ResetComparison struct {
	Version   int
	Attempted bool
	Equal     bool
	ReadError string
	Fields    []ls11ResetField
	Messages  map[uint64]ls11ResetMessageDifference
}

type ls11ResetServerBuild struct {
	Name, Version, Commit string
	ObservedAt            time.Time
}

type ls11ResetFreshness struct {
	ObservedAt                       time.Time
	CaptureAge, SnapshotAge          time.Duration
	CapturedDeadline, ActualDeadline time.Time
	CapturedError, ActualError       string
	CapturedExpired, ActualExpired   bool
	CandidateTTLs                    []string
	CandidateHeaderError             string
}

type ls11ResetReport struct {
	Version                int
	CaptureSource          string
	DiagnosticSource       string
	DiagnosticBuild        string
	DiagnosticVCSRevision  string
	DiagnosticVCSModified  string
	DiagnosticExecutable   ls11ResetInputHash
	InputDirectory         string
	OutputDirectory        string
	ExpectedInputs         map[string]ls11ResetInputHash
	Inputs                 map[string]ls11ResetInputHash
	InputsAfter            map[string]ls11ResetInputHash
	CapturedDrainError     string
	CapturedServerVersions []string
	CapturedServerCommits  []string
	Servers                []ls11ResetServerBuild
	Started                time.Time
	Ended                  time.Time
	RestoreStarted         time.Time
	RestoreEnded           time.Time
	RestoreError           string
	BaselineReadEnded      time.Time
	BaselineComplete       bool
	BaselineReadError      string
	ComparisonAttempted    bool
	Equal                  bool
	Freshness              ls11ResetFreshness
	Status                 string
	Stage                  string
	Error                  string
	Admission              string
}

func TestLongStop11CapturedResetDiagnostic(t *testing.T) {
	input := os.Getenv("LONGSTOP11_RESET_INPUT_DIR")
	if input == "" {
		t.Skip("requires the pinned LongStop11 capture and separate diagnostic output")
	}
	output := os.Getenv("LONGSTOP11_RESET_DIAGNOSTIC_DIR")
	if err := ls11ResetMakeOutput(input, output); err != nil {
		t.Fatal(err)
	}
	report := ls11ResetReport{Version: 1, CaptureSource: ls11ResetCaptureSource, DiagnosticSource: os.Getenv("LONGSTOP11_SOURCE_COMMIT"), InputDirectory: input, OutputDirectory: output, ExpectedInputs: ls11ResetInputPins(), Inputs: map[string]ls11ResetInputHash{}, Started: time.Now(), Status: "incomplete", Stage: "diagnostic provenance", Admission: "not run; reset comparison only"}
	defer func() {
		report.Ended = time.Now()
		if t.Failed() && report.Error == "" {
			report.Error = "test failed; see the native log at the recorded stage"
		}
		if err := ls11ResetWriteJSON(filepath.Join(output, "diagnostic.json"), report); err != nil {
			t.Errorf("write reset diagnostic report: %v", err)
		}
	}()
	fail := func(err error) {
		report.Status, report.Error = "unresolved", err.Error()
		t.Fatalf("reset diagnostic unresolved: %v", err)
	}
	source, err := hex.DecodeString(report.DiagnosticSource)
	if err != nil || len(source) != 20 || hex.EncodeToString(source) != report.DiagnosticSource || report.DiagnosticSource == ls11ResetCaptureSource {
		fail(errors.New("LONGSTOP11_SOURCE_COMMIT must identify the full diagnostic source, not the captured source"))
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		report.DiagnosticBuild = build.String()
		for _, setting := range build.Settings {
			switch setting.Key {
			case "vcs.revision":
				report.DiagnosticVCSRevision = setting.Value
			case "vcs.modified":
				report.DiagnosticVCSModified = setting.Value
			}
		}
	}
	if report.DiagnosticBuild == "" {
		fail(errors.New("diagnostic executable has no Go build information"))
	}
	if report.DiagnosticVCSRevision != "" && report.DiagnosticVCSRevision != report.DiagnosticSource || report.DiagnosticVCSModified == "true" {
		fail(errors.New("diagnostic source marker disagrees with executable VCS build information"))
	}
	executable, err := os.Executable()
	if err != nil {
		fail(err)
	}
	report.DiagnosticExecutable, err = ls11ResetHashFile(executable)
	if err != nil {
		fail(err)
	}
	report.Stage = "pinned input"
	contents := map[string][]byte{}
	for _, name := range []string{"capture.json", "fanout.snapshot.json", "admission.json", "execution.json"} {
		data, observed, err := ls11ResetReadInput(input, name, report.ExpectedInputs[name])
		report.Inputs[name] = observed
		if err != nil {
			fail(err)
		}
		contents[name] = data
	}
	defer func() {
		report.InputsAfter = map[string]ls11ResetInputHash{}
		for _, name := range []string{"capture.json", "fanout.snapshot.json", "admission.json", "execution.json"} {
			observed, err := ls11ResetHashFile(filepath.Join(input, name))
			report.InputsAfter[name] = observed
			if err != nil || observed != report.ExpectedInputs[name] {
				message := fmt.Sprintf("input %s changed or could not be read after reset: %v", name, err)
				report.Status = "unresolved"
				if report.Error != "" {
					report.Error += "\n"
				}
				report.Error += message
				t.Error(message)
			}
		}
	}()
	var manifest ls11ReplayManifest
	if err := json.Unmarshal(contents["capture.json"], &manifest); err != nil {
		fail(err)
	}
	var historical struct{ DrainError string }
	if err := json.Unmarshal(contents["capture.json"], &historical); err != nil {
		fail(err)
	}
	report.CapturedDrainError = historical.DrainError
	report.CapturedServerVersions, report.CapturedServerCommits = manifest.ServerVersions, manifest.ServerCommits
	if manifest.Version != 1 || manifest.Source != ls11ResetCaptureSource || !manifest.Resolved || manifest.Unresolved != "" || manifest.SnapshotFile != "fanout.snapshot.json" || len(manifest.ServerVersions) != 3 || len(manifest.ServerCommits) != 3 {
		fail(errors.New("pinned capture has an unqualified source, snapshot, disposition or server count"))
	}
	if !ls11ReplaySameBaseline(manifest.Before, manifest.After, true) {
		fail(errors.New("capture snapshot bracket does not match"))
	}
	snapshot, err := testnats.ReadStreamSnapshot(bytes.NewReader(contents["fanout.snapshot.json"]))
	if err != nil {
		fail(err)
	}
	report.Stage = "isolated three-server builds"
	cluster := testnats.StartCluster(t, 3)
	for i, server := range cluster.Servers {
		version, commit := testnats.ReadServerInfo(t, server.URL())
		report.Servers = append(report.Servers, ls11ResetServerBuild{Name: server.Name(), Version: version, Commit: commit, ObservedAt: time.Now()})
		if version != manifest.ServerVersions[i] || commit != manifest.ServerCommits[i] {
			fail(errors.New("captured and diagnostic server versions or commits differ"))
		}
	}
	admin := testnats.Connect(t, cluster.URL())
	defer admin.Close()
	report.Stage, report.RestoreStarted = "restore", time.Now()
	restoreErr := testnats.RestoreStream(testnats.Context(t), admin, stateStream, snapshot)
	report.RestoreEnded = time.Now()
	if restoreErr != nil {
		report.RestoreError = restoreErr.Error()
	}
	report.Stage = "read and retain actual baseline"
	actual, readErr := ls11ReplayReadBaseline(testnats.Context(t), admin)
	report.BaselineReadEnded, report.BaselineComplete = time.Now(), readErr == nil
	if readErr != nil {
		report.BaselineReadError = readErr.Error()
	}
	comparison, recordErr := ls11ResetRecordBaseline(output, manifest.Before, actual, readErr)
	report.ComparisonAttempted, report.Equal = comparison.Attempted, comparison.Equal
	report.Freshness = ls11ResetObserveFreshness(manifest, actual)
	if err := errors.Join(restoreErr, readErr, recordErr); err != nil {
		fail(err)
	}
	report.Stage = "reset comparison; stopped without admission"
	if !comparison.Equal {
		fail(errors.New("restored baseline differs from the capture; see restored-baseline.json and comparison.json"))
	}
	report.Status = "equal; diagnostic stopped without admission"
	t.Logf("reset baseline equals the pinned capture; stopped without admission; diagnostic artifacts: %s", output)
}

func ls11ResetMakeOutput(input, output string) error {
	if !filepath.IsAbs(input) || !filepath.IsAbs(output) {
		return errors.New("reset input and diagnostic output must be absolute directories")
	}
	resolvedInput, err := filepath.EvalSymlinks(input)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(output))
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(resolvedInput, filepath.Join(parent, filepath.Base(output)))
	if err != nil {
		return err
	}
	if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("reset diagnostic output must be outside the input directory")
	}
	if err := os.Mkdir(output, 0o700); err != nil {
		return fmt.Errorf("create a new reset diagnostic directory: %w", err)
	}
	return nil
}

func ls11ResetReadInput(dir, name string, expected ls11ResetInputHash) ([]byte, ls11ResetInputHash, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, ls11ResetInputHash{}, err
	}
	digest := sha256.Sum256(data)
	observed := ls11ResetInputHash{Bytes: int64(len(data)), SHA256: fmt.Sprintf("%x", digest)}
	if observed != expected {
		return nil, observed, fmt.Errorf("input %s does not match its exact pinned size and SHA-256: %+v", name, observed)
	}
	return data, observed, nil
}

func ls11ResetHashFile(path string) (ls11ResetInputHash, error) {
	file, err := os.Open(path)
	if err != nil {
		return ls11ResetInputHash{}, err
	}
	digest := sha256.New()
	size, readErr := io.Copy(digest, file)
	return ls11ResetInputHash{Bytes: size, SHA256: fmt.Sprintf("%x", digest.Sum(nil))}, errors.Join(readErr, file.Close())
}

func ls11ResetWriteJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func ls11ResetRecordBaseline(dir string, captured, actual ls11ReplayBaseline, readErr error) (ls11ResetComparison, error) {
	artifact := ls11ResetBaselineArtifact{Version: 1, Complete: readErr == nil, Baseline: actual}
	if readErr != nil {
		artifact.ReadError = readErr.Error()
	}
	if err := ls11ResetWriteJSON(filepath.Join(dir, "restored-baseline.json"), artifact); err != nil {
		return ls11ResetComparison{}, err
	}
	comparison := ls11ResetCompare(captured, actual)
	comparison.Attempted, comparison.ReadError = readErr == nil, artifact.ReadError
	comparison.Equal = comparison.Attempted && ls11ReplaySameBaseline(captured, actual, false)
	return comparison, ls11ResetWriteJSON(filepath.Join(dir, "comparison.json"), comparison)
}

type ls11ResetMetadata struct {
	Present bool
	Raw     json.RawMessage
	Members map[string]json.RawMessage
	Error   string
}

func ls11ResetReadMetadata(config []byte) ls11ResetMetadata {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(config, &object); err != nil {
		return ls11ResetMetadata{Error: err.Error()}
	}
	raw, present := object["metadata"]
	out := ls11ResetMetadata{Present: present, Raw: raw}
	if present {
		if err := json.Unmarshal(raw, &out.Members); err != nil {
			out.Error = err.Error()
		}
	}
	return out
}

func ls11ResetCompare(captured, actual ls11ReplayBaseline) ls11ResetComparison {
	out := ls11ResetComparison{Version: 1, Messages: map[uint64]ls11ResetMessageDifference{}}
	add := func(path string, captured, actual any) {
		out.Fields = append(out.Fields, ls11ResetField{Path: path, Equal: reflect.DeepEqual(captured, actual), Captured: captured, Restored: actual})
	}
	add("Config", string(captured.Config), string(actual.Config))
	aMetadata, bMetadata := ls11ResetReadMetadata(captured.Config), ls11ResetReadMetadata(actual.Config)
	add("Config.metadata", aMetadata, bMetadata)
	keys := map[string]bool{}
	for key := range aMetadata.Members {
		keys[key] = true
	}
	for key := range bMetadata.Members {
		keys[key] = true
	}
	sortedKeys := make([]string, 0, len(keys))
	for key := range keys {
		sortedKeys = append(sortedKeys, key)
	}
	slices.Sort(sortedKeys)
	for _, key := range sortedKeys {
		var a, b any
		if value, ok := aMetadata.Members[key]; ok {
			a = value
		}
		if value, ok := bMetadata.Members[key]; ok {
			b = value
		}
		add("Config.metadata."+key, a, b)
	}
	add("Created", captured.Created, actual.Created)
	out.Fields[len(out.Fields)-1].Equal = captured.Created.Equal(actual.Created)
	for _, field := range []struct {
		name string
		a, b any
	}{
		{"messages", captured.State.Messages, actual.State.Messages},
		{"bytes", captured.State.Bytes, actual.State.Bytes},
		{"first_seq", captured.State.First, actual.State.First},
		{"last_seq", captured.State.Last, actual.State.Last},
		{"first_ts", captured.State.FirstTime, actual.State.FirstTime},
		{"last_ts", captured.State.LastTime, actual.State.LastTime},
		{"deleted", captured.State.Deleted, actual.State.Deleted},
		{"num_deleted", captured.State.NumDeleted, actual.State.NumDeleted},
		{"num_subjects", captured.State.NumSubjects, actual.State.NumSubjects},
		{"lost", captured.State.Lost, actual.State.Lost},
	} {
		add("State."+field.name, field.a, field.b)
	}
	add("Subjects", captured.Subjects, actual.Subjects)
	subjects := make(map[string]bool, len(captured.Subjects)+len(actual.Subjects))
	for subject := range captured.Subjects {
		subjects[subject] = true
	}
	for subject := range actual.Subjects {
		subjects[subject] = true
	}
	sortedSubjects := make([]string, 0, len(subjects))
	for subject := range subjects {
		sortedSubjects = append(sortedSubjects, subject)
	}
	slices.Sort(sortedSubjects)
	for _, subject := range sortedSubjects {
		var a, b any
		if value, ok := captured.Subjects[subject]; ok {
			a = value
		}
		if value, ok := actual.Subjects[subject]; ok {
			b = value
		}
		add("Subjects["+strconv.Quote(subject)+"]", a, b)
	}
	aMessages, bMessages := map[uint64][]ls11ReplayStored{}, map[uint64][]ls11ReplayStored{}
	var aOrder, bOrder []uint64
	if captured.Messages != nil {
		aOrder = make([]uint64, 0, len(captured.Messages))
	}
	if actual.Messages != nil {
		bOrder = make([]uint64, 0, len(actual.Messages))
	}
	sequences := map[uint64]bool{}
	for _, message := range captured.Messages {
		sequences[message.Sequence] = true
		aMessages[message.Sequence] = append(aMessages[message.Sequence], message)
		aOrder = append(aOrder, message.Sequence)
	}
	for _, message := range actual.Messages {
		sequences[message.Sequence] = true
		bMessages[message.Sequence] = append(bMessages[message.Sequence], message)
		bOrder = append(bOrder, message.Sequence)
	}
	add("Messages", aOrder, bOrder)
	out.Fields[len(out.Fields)-1].Equal = reflect.DeepEqual(captured.Messages, actual.Messages)
	sortedSequences := make([]uint64, 0, len(sequences))
	for sequence := range sequences {
		sortedSequences = append(sortedSequences, sequence)
	}
	slices.Sort(sortedSequences)
	for _, sequence := range sortedSequences {
		a, b := aMessages[sequence], bMessages[sequence]
		if reflect.DeepEqual(a, b) {
			continue
		}
		out.Messages[sequence] = ls11ResetMessageDifference{Captured: a, Restored: b}
		path := "Messages[" + strconv.FormatUint(sequence, 10) + "]"
		if len(a) != 1 || len(b) != 1 {
			add(path, a, b)
			continue
		}
		add(path+".subject", a[0].Subject, b[0].Subject)
		add(path+".seq", a[0].Sequence, b[0].Sequence)
		add(path+".hdrs", a[0].Header, b[0].Header)
		add(path+".data", a[0].Data, b[0].Data)
		add(path+".time", a[0].Time, b[0].Time)
	}
	return out
}

func ls11ResetObserveFreshness(manifest ls11ReplayManifest, actual ls11ReplayBaseline) ls11ResetFreshness {
	now := time.Now()
	out := ls11ResetFreshness{ObservedAt: now, CaptureAge: now.Sub(manifest.After.At), SnapshotAge: now.Sub(manifest.SnapshotEnded)}
	var err error
	out.CapturedDeadline, err = ls11ReplayFreshUntil(manifest.Before, nil)
	if err != nil {
		out.CapturedError = err.Error()
	}
	out.ActualDeadline, err = ls11ReplayFreshUntil(actual, nil)
	if err != nil {
		out.ActualError = err.Error()
	}
	out.CapturedExpired = !out.CapturedDeadline.IsZero() && !now.Before(out.CapturedDeadline)
	out.ActualExpired = !out.ActualDeadline.IsZero() && !now.Before(out.ActualDeadline)
	for _, entry := range manifest.Candidate.Entries {
		header, err := natsgo.DecodeHeadersMsg(entry.Header)
		if err != nil {
			out.CandidateHeaderError = err.Error()
			break
		}
		out.CandidateTTLs = append(out.CandidateTTLs, header.Get("Nats-TTL"))
	}
	return out
}

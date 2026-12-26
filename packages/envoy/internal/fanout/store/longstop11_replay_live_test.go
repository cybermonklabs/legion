//go:build natslive

package store

import (
	"bytes"
	"context"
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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

type ls11ReplayStored struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Header   []byte    `json:"hdrs"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

type ls11ReplayState struct {
	Messages    uint64          `json:"messages"`
	Bytes       uint64          `json:"bytes"`
	First       uint64          `json:"first_seq"`
	Last        uint64          `json:"last_seq"`
	FirstTime   time.Time       `json:"first_ts"`
	LastTime    time.Time       `json:"last_ts"`
	Deleted     []uint64        `json:"deleted"`
	NumDeleted  uint64          `json:"num_deleted"`
	NumSubjects uint64          `json:"num_subjects"`
	Lost        json.RawMessage `json:"lost,omitempty"`
}

func (s *ls11ReplayState) UnmarshalJSON(data []byte) error {
	type state ls11ReplayState
	var decoded state
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if len(decoded.Lost) != 0 {
		lost, err := json.Marshal(decoded.Lost)
		if err != nil {
			return err
		}
		if bytes.Equal(lost, []byte("null")) {
			decoded.Lost = nil
		} else {
			decoded.Lost = lost
		}
	}
	*s = ls11ReplayState(decoded)
	return nil
}

type ls11ReplayBaseline struct {
	At         time.Time
	ServerTime time.Time
	Leader     string
	Created    time.Time
	Config     []byte
	RawInfo    []byte
	State      ls11ReplayState
	Subjects   map[string]uint64
	Messages   []ls11ReplayStored
}

type ls11ReplayEntry struct {
	Batch    string
	Ordinal  int
	Subject  string
	Header   []byte
	Data     []byte
	Server   string
	Client   uint64
	At       time.Time
	Exchange *ls11ReplayExchange
}

type ls11ReplayReply struct {
	Status       string
	Header, Data []byte
	Read         int
	ReadAt       time.Time
}

type ls11ReplayExchange struct {
	Subject      string
	Header, Data []byte
	Wrote        int
	WroteAt      time.Time
	Replies      []ls11ReplayReply
}

type ls11ReplayBatch struct {
	ID            string
	Entries       []ls11ReplayEntry
	FirstAnswers  []testnats.Answer
	CommitAnswers []testnats.Answer
	Disposition   string
}

type ls11ReplayManifest struct {
	Version         int
	Source          string
	ServerVersions  []string
	ServerCommits   []string
	Candidate       ls11ReplayBatch
	Room            int64
	Before          ls11ReplayBaseline
	After           ls11ReplayBaseline
	OwnerSubject    string
	OwnerRevision   uint64
	Owner           ls11ReplayStored
	Checkpoint      ls11ReplayStored
	SnapshotStarted time.Time
	SnapshotEnded   time.Time
	SnapshotFile    string
	Resolved        bool
	Unresolved      string
	Acquisition     string
}

type ls11ReplayHeader struct {
	Ordinal             int
	OriginalHeaderBytes int
	ReplayHeaderBytes   int
	OriginalBodyBytes   int
	ReplayBodyBytes     int
	FreshID             string
	MapOrderDiffers     bool
	RawHeader           []byte
	Ingress             testnats.IngressPublish
}

type ls11ReplayTrial struct {
	Variant        string
	Purpose        string
	Room           int64
	MaxBytes       int64
	Started        time.Time
	Ended          time.Time
	Classification string
	CaptureAge     time.Duration
	SnapshotAge    time.Duration
	FreshUntil     time.Time
	Reset          *ls11ReplayBaseline `json:",omitempty"`
	ResetComplete  bool
	RestoreError   string
	ResetReadError string
	Before         ls11ReplayBaseline
	After          ls11ReplayBaseline
	RawPublishes   []testnats.Publish
	Ingress        []testnats.IngressPublish
	OpeningAnswers []testnats.Answer
	CommitAnswers  []testnats.Answer
	Headers        []ls11ReplayHeader
	Outcome        string
	Error          string
	Sequence       uint64
}

type ls11ReplayBoundary struct {
	Variant      string
	RefusedRoom  int64
	AdmittedRoom int64
	HasRefused   bool
	HasAdmitted  bool
}

type ls11ReplayReport struct {
	Version                     int
	CaptureSource               string
	ReplaySource                string
	ReplayBuild                 string
	ReplayVCSRevision           string
	ReplayVCSModified           string
	ReplayExecutable            ls11ResetInputHash
	InputDirectory              string
	OutputDirectory             string
	ExpectedInputs              map[string]ls11ResetInputHash
	Inputs                      map[string]ls11ResetInputHash
	InputsAfter                 map[string]ls11ResetInputHash
	Started                     time.Time
	Ended                       time.Time
	CapturedBaseline            ls11ReplayBaseline
	ServerVersions              []string
	ServerCommits               []string
	CapturedAt                  time.Time
	CapturedMaxBytes            int64
	CapturedBytes               uint64
	CapturedFreeRoom            int64
	SetupRoom                   int64
	SnapshotFullOutcome         string
	SnapshotFrontierFreeOutcome string
	OriginalRefusalReproduction string
	CaptureManifest             string
	Trials                      []ls11ReplayTrial
	Boundaries                  []ls11ReplayBoundary
	Resolved                    bool
	Unresolved                  string
	Acquisition                 string
}

func TestLongStop11CapturedAdmissionReplay(t *testing.T) {
	input, output := os.Getenv("LONGSTOP11_ARTIFACT_DIR"), os.Getenv("LONGSTOP11_REPLAY_OUTPUT_DIR")
	if input == "" && output == "" {
		t.Skip("requires the pinned LongStop11 capture and separate replay output")
	}
	if err := ls11ResetMakeOutput(input, output); err != nil {
		t.Fatalf("LONGSTOP11_ARTIFACT_DIR must name the pinned input; LONGSTOP11_REPLAY_OUTPUT_DIR must name a new directory outside it: %v", err)
	}
	report := ls11ReplayReport{Version: 2, ReplaySource: os.Getenv("LONGSTOP11_SOURCE_COMMIT"), InputDirectory: input, OutputDirectory: output, ExpectedInputs: ls11ResetInputPins(), Inputs: map[string]ls11ResetInputHash{}, Started: time.Now(), SnapshotFullOutcome: "unresolved", SnapshotFrontierFreeOutcome: "unresolved", OriginalRefusalReproduction: "unestablished", CaptureManifest: "capture.json", Acquisition: "remaining: independent stored-checkpoint acquisition with notification/mailbox/control/fanout fences, liveness and source-progress disposition"}
	defer func() {
		report.Ended = time.Now()
		if t.Failed() && report.Unresolved == "" {
			report.Resolved = false
			report.Unresolved = "test failed; see the native log"
		}
		if err := ls11ResetWriteJSON(filepath.Join(output, "admission.json"), report); err != nil {
			t.Errorf("write admission report: %v", err)
		}
	}()
	unresolved := func(err error) {
		report.Resolved, report.Unresolved = false, err.Error()
		t.Fatalf("unresolved admission replay: %v", err)
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		report.ReplayBuild = build.String()
		for _, setting := range build.Settings {
			switch setting.Key {
			case "vcs.revision":
				report.ReplayVCSRevision = setting.Value
			case "vcs.modified":
				report.ReplayVCSModified = setting.Value
			}
		}
	}
	executable, err := os.Executable()
	if err != nil {
		unresolved(err)
	}
	report.ReplayExecutable, err = ls11ResetHashFile(executable)
	if err != nil {
		unresolved(err)
	}
	defer func() {
		report.InputsAfter = map[string]ls11ResetInputHash{}
		for _, name := range []string{"capture.json", "fanout.snapshot.json", "admission.json", "execution.json"} {
			observed, err := ls11ResetHashFile(filepath.Join(input, name))
			report.InputsAfter[name] = observed
			if err != nil || observed != report.ExpectedInputs[name] {
				message := fmt.Sprintf("input %s changed or could not be read after replay: %v", name, err)
				report.Resolved = false
				if report.Unresolved != "" {
					report.Unresolved += "\n"
				}
				report.Unresolved += message
				t.Error(message)
			}
		}
	}()
	contents := map[string][]byte{}
	for _, name := range []string{"capture.json", "fanout.snapshot.json", "admission.json", "execution.json"} {
		data, observed, err := ls11ResetReadInput(input, name, report.ExpectedInputs[name])
		report.Inputs[name] = observed
		if err != nil {
			unresolved(err)
		}
		contents[name] = data
	}
	var manifest ls11ReplayManifest
	if err := json.Unmarshal(contents["capture.json"], &manifest); err != nil {
		unresolved(err)
	}
	report.CapturedBaseline = manifest.Before
	if err := ls11ReplayValidateProvenance(manifest, report); err != nil {
		unresolved(err)
	}
	report.CaptureSource = manifest.Source
	if !ls11ReplaySameBaseline(manifest.Before, manifest.After, true) {
		unresolved(errors.New("capture snapshot bracket does not match"))
	}
	report.CapturedAt = manifest.SnapshotEnded
	snapshot, err := testnats.ReadStreamSnapshot(bytes.NewReader(contents[manifest.SnapshotFile]))
	if err != nil {
		unresolved(err)
	}
	original, alternate, err := ls11ReplayEntries(manifest)
	if err != nil {
		unresolved(err)
	}
	cluster := testnats.StartCluster(t, 3)
	var ingress []*testnats.ClientIngress
	for i, server := range cluster.Servers {
		version, commit := testnats.ReadServerInfo(t, server.URL())
		report.ServerVersions = append(report.ServerVersions, version)
		report.ServerCommits = append(report.ServerCommits, commit)
		if i >= len(manifest.ServerVersions) || i >= len(manifest.ServerCommits) || version != manifest.ServerVersions[i] || commit != manifest.ServerCommits[i] {
			unresolved(errors.New("capture and replay server builds differ"))
		}
		ingress = append(ingress, server.RecordClientPublishes(t, stateSubject("")))
	}
	admin := testnats.Connect(t, cluster.URL())
	adminJS, err := jetstream.New(admin)
	if err != nil {
		unresolved(err)
	}
	defer func() { _ = adminJS.DeleteStream(testnats.Context(t), stateStream) }()
	trial := func(variant, purpose string, room int64, entries []batchEntry) string {
		result := ls11ReplayTrial{Variant: variant, Purpose: purpose, Room: room, Started: time.Now(), CaptureAge: time.Since(manifest.After.At), SnapshotAge: time.Since(manifest.SnapshotEnded)}
		defer func() { result.Ended = time.Now(); report.Trials = append(report.Trials, result) }()
		fail := func(err error) string {
			if result.Classification == "" {
				result.Classification = "baseline/reset/freshness unresolved"
			}
			result.Outcome, result.Error = "unresolved", err.Error()
			return "unresolved"
		}
		if room < 0 {
			return fail(errors.New("negative room"))
		}
		if _, err := adminJS.Stream(testnats.Context(t), stateStream); err == nil {
			if err := adminJS.DeleteStream(testnats.Context(t), stateStream); err != nil {
				return fail(err)
			}
		} else if !errors.Is(err, jetstream.ErrStreamNotFound) {
			return fail(err)
		}
		restoreErr := testnats.RestoreStream(testnats.Context(t), admin, stateStream, snapshot)
		reset, readErr := ls11ReplayReadBaseline(testnats.Context(t), admin)
		if err := ls11ReplayCheckReset(&result, manifest.Before, reset, restoreErr, readErr); err != nil {
			return fail(err)
		}
		if reset.State.Bytes > uint64(^uint64(0)>>1)-uint64(room) {
			return fail(errors.New("trial byte limit overflows int64"))
		}
		limit := int64(reset.State.Bytes) + room
		if limit <= 0 {
			return fail(errors.New("trial has no positive byte limit"))
		}
		result.MaxBytes = limit
		if purpose == "captured-free-room" && limit != report.CapturedMaxBytes {
			return fail(errors.New("captured-free-room trial changed the captured max_bytes limit"))
		}
		config, err := ls11ReplayReplaceTopLevel(reset.Config, "max_bytes", []byte(strconv.FormatInt(limit, 10)))
		if err != nil {
			return fail(err)
		}
		if err := ls11ReplayUpdateConfig(testnats.Context(t), admin, config); err != nil {
			return fail(err)
		}
		result.Before, err = ls11ReplayReadBaseline(testnats.Context(t), admin)
		if err != nil {
			return fail(err)
		}
		if !ls11ReplaySameStored(reset, result.Before) || !ls11ReplayConfigOnlyRoom(reset.Config, result.Before.Config, limit) {
			return fail(errors.New("room update changed something other than max_bytes"))
		}
		if purpose == "captured-free-room" && !ls11ReplayAcrossRestore(manifest.Before, result.Before) {
			return fail(errors.New("captured-free-room trial is not admission-equivalent to the capture across restore"))
		}
		result.FreshUntil, err = ls11ReplayFreshUntil(result.Before, entries)
		if err != nil {
			return fail(err)
		}
		if !result.FreshUntil.IsZero() && !time.Now().Before(result.FreshUntil) {
			return fail(errors.New("baseline has reached its actual per-message TTL deadline"))
		}
		proxy := testnats.StartProxy(t, cluster.Servers[0].URL())
		raw := proxy.RecordPublishes(stateSubject(""))
		opening := proxy.RecordAnswers(manifest.Candidate.Entries[0].Subject, "Nats-Batch-Sequence: 1\r\n")
		terminal := proxy.RecordAnswers(manifest.Candidate.Entries[len(manifest.Candidate.Entries)-1].Subject, "Nats-Batch-Commit: 1\r\n")
		conn, err := natsgo.Connect(proxy.URL(), natsgo.NoReconnect(), natsgo.Timeout(5*time.Second))
		if err != nil {
			return fail(err)
		}
		defer conn.Close()
		js, err := jetstream.New(conn)
		if err != nil {
			return fail(err)
		}
		starts := make([]int, len(ingress))
		for i, recorder := range ingress {
			starts[i] = len(recorder.Publishes(t))
		}
		ctx, cancel := context.WithTimeout(testnats.Context(t), 5*time.Second)
		sequence, commitErr := commitBatchSequence(ctx, js, manifest.OwnerSubject, manifest.OwnerRevision, entries)
		cancel()
		result.Sequence = sequence
		result.Classification = ls11ReplayOutcome(commitErr, sequence, terminal.Answers(), manifest.Candidate.ID, len(entries), raw.Publishes())
		result.RawPublishes, result.OpeningAnswers, result.CommitAnswers = raw.Publishes(), opening.Answers(), terminal.Answers()
		for i, recorder := range ingress {
			result.Ingress = append(result.Ingress, recorder.Publishes(t)[starts[i]:]...)
		}
		if len(result.OpeningAnswers) != 1 || len(entries) > 1 && (len(result.OpeningAnswers[0].Data) != 0 || len(result.OpeningAnswers[0].Header) != 0) {
			return fail(errors.New("opening acknowledgement is missing, refused or ambiguous"))
		}
		slices.SortStableFunc(result.Ingress, func(a, b testnats.IngressPublish) int { return a.At.Compare(b.At) })
		result.Headers, err = ls11ReplayCompareWire(manifest.Candidate.Entries, entries, result.RawPublishes, result.Ingress)
		if err != nil {
			return fail(err)
		}
		if !conn.IsConnected() || conn.Stats().Reconnects != 0 {
			return fail(errors.New("replay writer disconnected or reconnected"))
		}
		result.Outcome = ls11ReplayOutcome(commitErr, sequence, result.CommitAnswers, manifest.Candidate.ID, len(entries), result.RawPublishes)
		result.Classification = result.Outcome
		if commitErr != nil {
			result.Error = commitErr.Error()
		}
		result.After, err = ls11ReplayReadBaseline(testnats.Context(t), admin)
		if err != nil {
			return fail(err)
		}
		if !result.FreshUntil.IsZero() && !time.Now().Before(result.FreshUntil) {
			return fail(errors.New("a baseline or candidate TTL reached its deadline during the trial"))
		}
		if result.Outcome == "maximum-bytes refusal" {
			if !ls11ReplaySameBaseline(result.Before, result.After, true) {
				return fail(errors.New("refused batch changed the baseline"))
			}
		} else if result.Outcome == "admitted" {
			if err := ls11ReplayReadback(result.Before, result.After, entries, sequence, result.RawPublishes); err != nil {
				return fail(err)
			}
		} else {
			return fail(fmt.Errorf("non-capacity outcome %s: %v", result.Outcome, commitErr))
		}
		return result.Outcome
	}
	if err := ls11ReplayAdmissionBoundaries(manifest, &report, original, alternate, trial); err != nil {
		unresolved(err)
	}
	t.Logf("captured max_bytes=%d stored bytes=%d actual free room=%d setup Room=%d", report.CapturedMaxBytes, report.CapturedBytes, report.CapturedFreeRoom, report.SetupRoom)
	t.Logf("actual independently reset admission boundaries: %+v; snapshot full=%s frontier-free=%s; original refusal reproduction=%s (see %s); acquisition remains separate", report.Boundaries, report.SnapshotFullOutcome, report.SnapshotFrontierFreeOutcome, report.OriginalRefusalReproduction, report.CaptureManifest)
}

func ls11ReplayValidateProvenance(manifest ls11ReplayManifest, report ls11ReplayReport) error {
	if manifest.Version != 1 || !manifest.Resolved || manifest.Unresolved != "" || manifest.Source != ls11ResetCaptureSource || manifest.SnapshotFile != "fanout.snapshot.json" || len(manifest.ServerVersions) != 3 || len(manifest.ServerCommits) != 3 {
		return errors.New("pinned capture has an unqualified source, snapshot, disposition or server count")
	}
	source, err := hex.DecodeString(report.ReplaySource)
	if err != nil || len(source) != 20 || hex.EncodeToString(source) != report.ReplaySource || report.ReplaySource == manifest.Source {
		return errors.New("LONGSTOP11_SOURCE_COMMIT must identify the full replay source, not the captured source")
	}
	if report.ReplayBuild == "" {
		return errors.New("replay executable has no Go build information")
	}
	if report.ReplayVCSRevision != "" && report.ReplayVCSRevision != report.ReplaySource || report.ReplayVCSModified == "true" {
		return errors.New("replay source marker disagrees with executable VCS build information")
	}
	digest, err := hex.DecodeString(report.ReplayExecutable.SHA256)
	if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != report.ReplayExecutable.SHA256 || report.ReplayExecutable.Bytes <= 0 {
		return errors.New("replay executable has no valid size and SHA-256")
	}
	return nil
}

func ls11ReplayCheckReset(result *ls11ReplayTrial, captured, actual ls11ReplayBaseline, restoreErr, readErr error) error {
	result.Reset, result.ResetComplete = &actual, readErr == nil
	if restoreErr != nil {
		result.RestoreError = restoreErr.Error()
	}
	if readErr != nil {
		result.ResetReadError = readErr.Error()
	}
	if err := errors.Join(restoreErr, readErr); err != nil {
		return err
	}
	if !ls11ReplayAcrossRestore(captured, actual) {
		return errors.New("restored config bytes, state, subject inventory or stored messages differ from the capture")
	}
	return nil
}

func ls11ReplayAdmissionBoundaries(manifest ls11ReplayManifest, report *ls11ReplayReport, original, alternate []batchEntry, trial func(string, string, int64, []batchEntry) string) error {
	if err := ls11ReplayAtCapturedRoom(manifest, report, original, alternate, trial); err != nil {
		return err
	}
	for _, variant := range []struct {
		name    string
		entries []batchEntry
	}{{"captured", original}, {"without-only-ends-frontier", alternate}} {
		boundary := ls11ReplayBoundary{Variant: variant.name}
		outcome := trial(variant.name, "adjacent-boundary-search", 0, variant.entries)
		if outcome != "admitted" && outcome != "maximum-bytes refusal" {
			return errors.New("zero-room trial is unresolved; see admission.json")
		}
		if outcome == "admitted" {
			boundary.HasAdmitted = true
			report.Boundaries = append(report.Boundaries, boundary)
			return errors.New("zero room admitted the candidate; no maximum-bytes refusal boundary was observed")
		}
		boundary.HasRefused = true
		room := int64(1)
		for {
			outcome = trial(variant.name, "adjacent-boundary-search", room, variant.entries)
			if outcome != "admitted" && outcome != "maximum-bytes refusal" {
				return errors.New("expanding-room trial is unresolved; see admission.json")
			}
			if outcome == "admitted" {
				boundary.AdmittedRoom, boundary.HasAdmitted = room, true
				break
			}
			boundary.RefusedRoom = room
			if room > (1<<62)-1 {
				return errors.New("no admitted room before int64 search bound")
			}
			room *= 2
		}
		for boundary.AdmittedRoom-boundary.RefusedRoom > 1 {
			room = boundary.RefusedRoom + (boundary.AdmittedRoom-boundary.RefusedRoom)/2
			outcome = trial(variant.name, "adjacent-boundary-search", room, variant.entries)
			if outcome != "admitted" && outcome != "maximum-bytes refusal" {
				return errors.New("boundary trial is unresolved; see admission.json")
			}
			if outcome == "admitted" {
				boundary.AdmittedRoom = room
			} else {
				boundary.RefusedRoom = room
			}
		}
		report.Boundaries = append(report.Boundaries, boundary)
	}
	report.Resolved = true
	return nil
}

func ls11ReplayAtCapturedRoom(manifest ls11ReplayManifest, report *ls11ReplayReport, original, alternate []batchEntry, trial func(string, string, int64, []batchEntry) string) error {
	report.OriginalRefusalReproduction, report.CaptureManifest = "unestablished", "capture.json"
	report.SnapshotFullOutcome, report.SnapshotFrontierFreeOutcome = "unresolved", "unresolved"
	var capturedCfg struct {
		MaxBytes int64 `json:"max_bytes"`
	}
	if err := json.Unmarshal(manifest.Before.Config, &capturedCfg); err != nil || capturedCfg.MaxBytes <= 0 || uint64(capturedCfg.MaxBytes) < manifest.Before.State.Bytes {
		return errors.New("captured baseline configuration has no positive max_bytes covering its stored bytes")
	}
	report.CapturedMaxBytes = capturedCfg.MaxBytes
	report.CapturedBytes = manifest.Before.State.Bytes
	report.CapturedFreeRoom = capturedCfg.MaxBytes - int64(manifest.Before.State.Bytes)
	report.SetupRoom = manifest.Room
	fullOutcome := trial("captured", "captured-free-room", report.CapturedFreeRoom, original)
	alternateOutcome := trial("without-only-ends-frontier", "captured-free-room", report.CapturedFreeRoom, alternate)
	report.SnapshotFullOutcome, report.SnapshotFrontierFreeOutcome = fullOutcome, alternateOutcome
	if fullOutcome != "admitted" && fullOutcome != "maximum-bytes refusal" {
		return fmt.Errorf("full candidate at captured free room %d returned non-capacity outcome %s", report.CapturedFreeRoom, fullOutcome)
	}
	if alternateOutcome != "admitted" && alternateOutcome != "maximum-bytes refusal" {
		return fmt.Errorf("frontier-free candidate at captured free room %d returned non-capacity outcome %s", report.CapturedFreeRoom, alternateOutcome)
	}
	return nil
}

func ls11ReplayEntries(m ls11ReplayManifest) ([]batchEntry, []batchEntry, error) {
	if err := ls11ReplayCapturedExchanges(m.Candidate); err != nil {
		return nil, nil, err
	}
	if len(m.Candidate.Entries) == 0 || m.OwnerRevision == 0 || m.Owner.Sequence != m.OwnerRevision || m.Owner.Subject != m.OwnerSubject {
		return nil, nil, errors.New("manifest lacks a correlated actual owner and candidate")
	}
	ownerFound, checkpointFound := false, false
	for _, message := range m.Before.Messages {
		if message.Subject == m.OwnerSubject && reflect.DeepEqual(message, m.Owner) {
			ownerFound = true
		}
		if message.Subject == stateSubject(listenerwire.CheckpointKey(0)) && reflect.DeepEqual(message, m.Checkpoint) {
			checkpointFound = true
		}
	}
	if !ownerFound || !checkpointFound {
		return nil, nil, errors.New("manifest owner/checkpoint does not match the complete baseline inventory")
	}
	if _, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](m.Owner.Data); err != nil {
		return nil, nil, err
	}
	if len(m.Candidate.CommitAnswers) != 1 {
		return nil, nil, errors.New("captured candidate has no unique terminal response")
	}
	var terminal struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(m.Candidate.CommitAnswers[0].Data, &terminal); err != nil || terminal.Error == nil || terminal.Error.ErrorCode != 10077 || terminal.Error.Description != "maximum bytes exceeded" {
		return nil, nil, errors.New("captured candidate has no actual maximum-bytes refusal")
	}
	var full, alternate []batchEntry
	for i, captured := range m.Candidate.Entries {
		if captured.Ordinal != i+1 || captured.Batch != m.Candidate.ID || !strings.HasPrefix(captured.Subject, stateSubject("")) || len(captured.Subject) <= len(stateSubject("")) {
			return nil, nil, errors.New("candidate order/subject/batch identity is invalid")
		}
		header, err := natsgo.DecodeHeadersMsg(captured.Header)
		if err != nil {
			return nil, nil, err
		}
		if header.Get(batchIDHeader) != m.Candidate.ID || header.Get(batchSequenceHeader) != strconv.Itoa(i+1) || header.Get(jetstream.ExpectedStreamHeader) != stateStream {
			return nil, nil, errors.New("candidate raw headers disagree with its manifest")
		}
		if (header.Get(batchCommitHeader) != "") != (i == len(m.Candidate.Entries)-1) {
			return nil, nil, errors.New("candidate commit is not its final member")
		}
		entry := batchEntry{key: strings.TrimPrefix(captured.Subject, stateSubject("")), value: bytes.Clone(captured.Data), header: header}
		condition := header.Get(jetstream.ExpectedLastSubjSeqSubjHeader)
		revision, err := strconv.ParseUint(header.Get(jetstream.ExpectedLastSubjSeqHeader), 10, 64)
		if err != nil {
			return nil, nil, err
		}
		if condition == "" {
			entry.last = &revision
		} else if condition != m.OwnerSubject || revision != m.OwnerRevision {
			return nil, nil, errors.New("candidate condition differs from the captured owner")
		}
		for _, managed := range []string{batchIDHeader, batchSequenceHeader, batchCommitHeader, jetstream.ExpectedStreamHeader, jetstream.ExpectedLastSubjSeqHeader, jetstream.ExpectedLastSubjSeqSubjHeader} {
			header.Del(managed)
		}
		full = append(full, entry)
		changed := entry
		if i == len(m.Candidate.Entries)-1 {
			if captured.Subject != stateSubject(listenerwire.CheckpointKey(0)) {
				return nil, nil, errors.New("candidate ends in no partition-zero checkpoint")
			}
			changed.value, err = ls11ReplayRemoveFrontier(captured.Data)
			if err != nil {
				return nil, nil, err
			}
		}
		alternate = append(alternate, changed)
		if i < len(m.Candidate.Entries)-1 && !bytes.Equal(full[i].value, alternate[i].value) {
			return nil, nil, errors.New("alternative changed a non-checkpoint body")
		}
	}
	return full, alternate, nil
}

func ls11ReplayCapturedExchanges(batch ls11ReplayBatch) error {
	if len(batch.Entries) == 0 || len(batch.FirstAnswers) != 1 || len(batch.CommitAnswers) != 1 {
		return errors.New("captured batch lacks unique opening and terminal exchange summaries")
	}
	for i, entry := range batch.Entries {
		exchange := entry.Exchange
		if i != 0 && i != len(batch.Entries)-1 {
			if exchange != nil {
				return errors.New("captured replyless member has a request exchange")
			}
			continue
		}
		if exchange == nil || exchange.Subject != entry.Subject || !bytes.Equal(exchange.Header, entry.Header) || !bytes.Equal(exchange.Data, entry.Data) || len(exchange.Replies) != 1 {
			return errors.New("captured opening or terminal request is missing, ambiguous or differs from its entry")
		}
		reply := exchange.Replies[0]
		if exchange.Wrote < 0 || reply.Read <= exchange.Wrote || reply.Status != "" && reply.Status != "NATS/1.0" {
			return errors.New("captured exchange has an unordered or transport-status reply")
		}
		if len(reply.Header) != 0 {
			header, err := natsgo.DecodeHeadersMsg(reply.Header)
			if err != nil || header.Get("Status") != "" {
				return errors.New("captured exchange has an unreadable or transport-status reply header")
			}
		}
		summary := batch.FirstAnswers[0]
		if i == len(batch.Entries)-1 {
			summary = batch.CommitAnswers[0]
		}
		if !bytes.Equal(reply.Header, summary.Header) || !bytes.Equal(reply.Data, summary.Data) {
			return errors.New("captured reply summary differs from its exact request exchange")
		}
		if len(batch.Entries) == 1 && (!bytes.Equal(reply.Header, batch.FirstAnswers[0].Header) || !bytes.Equal(reply.Data, batch.FirstAnswers[0].Data)) {
			return errors.New("captured single-member batch has different opening and terminal reply summaries")
		}
	}
	if len(batch.Entries) > 1 {
		first := batch.Entries[0].Exchange
		last := batch.Entries[len(batch.Entries)-1].Exchange
		if len(first.Replies[0].Header) != 0 || len(first.Replies[0].Data) != 0 || first.Replies[0].Read >= last.Wrote {
			return errors.New("captured batch did not receive an empty opening acknowledgement before its commit")
		}
	}
	return nil
}

func ls11ReplayOutcome(err error, sequence uint64, replies []testnats.Answer, oldID string, count int, raw []testnats.Publish) string {
	if len(replies) != 1 {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, natsgo.ErrTimeout) {
			return "timeout"
		}
		if errors.Is(err, bus.ErrReconnecting) || errors.Is(err, natsgo.ErrNoResponders) || errors.Is(err, natsgo.ErrConnectionClosed) {
			return "disconnect/reconnecting/no responders"
		}
		return "unanswered or ambiguous terminal response"
	}
	if len(raw) != count {
		return "incomplete send"
	}
	header, decodeErr := natsgo.DecodeHeadersMsg(raw[len(raw)-1].Header)
	if decodeErr != nil {
		return "unreadable header"
	}
	batch := header.Get(batchIDHeader)
	if batch == oldID || len(batch) != len(oldID) {
		return "batch id not fresh and equal-length"
	}
	if len(replies[0].Header) != 0 {
		h, e := natsgo.DecodeHeadersMsg(replies[0].Header)
		if e != nil || h.Get("Status") != "" {
			return "transport/status response"
		}
	}
	actual, answerErr := batchAnswer(replies[0].Data, batch, count)
	if err == nil && answerErr == nil && actual == sequence && sequence != 0 {
		return "admitted"
	}
	var api *jetstream.APIError
	if errors.As(answerErr, &api) {
		switch int(api.ErrorCode) {
		case 10077:
			var returned *jetstream.APIError
			if api.Description == "maximum bytes exceeded" && errors.As(err, &returned) && returned.ErrorCode == api.ErrorCode && returned.Description == api.Description {
				return "maximum-bytes refusal"
			}
			return "other storage refusal"
		case 10071, 10164:
			return "wrong revision"
		case 10176:
			return "incomplete batch"
		default:
			return "other server refusal"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, natsgo.ErrTimeout) {
		return "timeout"
	}
	if errors.Is(err, bus.ErrReconnecting) || errors.Is(err, natsgo.ErrNoResponders) || errors.Is(err, natsgo.ErrConnectionClosed) {
		return "disconnect/reconnecting/no responders"
	}
	return "unreadable or mismatched acknowledgement"
}

func ls11ReplayCompareWire(captured []ls11ReplayEntry, entries []batchEntry, raw []testnats.Publish, ingress []testnats.IngressPublish) ([]ls11ReplayHeader, error) {
	if len(raw) != len(entries) || len(ingress) != len(entries) {
		return nil, errors.New("replay proxy and complete ingress counts differ from the actual candidate")
	}
	var out []ls11ReplayHeader
	batch := ""
	for i := range entries {
		old, err := natsgo.DecodeHeadersMsg(captured[i].Header)
		if err != nil {
			return nil, err
		}
		got, err := natsgo.DecodeHeadersMsg(raw[i].Header)
		if err != nil {
			return nil, err
		}
		fresh := got.Get(batchIDHeader)
		if batch == "" {
			batch = fresh
		}
		if fresh != batch || fresh == captured[i].Batch || len(fresh) != len(captured[i].Batch) || got.Get(batchSequenceHeader) != strconv.Itoa(i+1) {
			return nil, errors.New("replay did not preserve batch order with a fresh equal-length id")
		}
		old.Set(batchIDHeader, fresh)
		if !reflect.DeepEqual(old, got) || len(raw[i].Header) != len(captured[i].Header) {
			return nil, fmt.Errorf("replay entry %d changed header content or byte length", i+1)
		}
		if raw[i].Subject != captured[i].Subject || ingress[i].Subject != captured[i].Subject || !reflect.DeepEqual(ingress[i].Header, got) || !bytes.Equal(ingress[i].Data, entries[i].value) {
			return nil, fmt.Errorf("replay entry %d differs between encoder, proxy and complete ingress", i+1)
		}
		normalized := bytes.Replace(captured[i].Header, []byte(captured[i].Batch), []byte(fresh), 1)
		out = append(out, ls11ReplayHeader{Ordinal: i + 1, OriginalHeaderBytes: len(captured[i].Header), ReplayHeaderBytes: len(raw[i].Header), OriginalBodyBytes: len(captured[i].Data), ReplayBodyBytes: len(ingress[i].Data), FreshID: fresh, MapOrderDiffers: !bytes.Equal(normalized, raw[i].Header), RawHeader: raw[i].Header, Ingress: ingress[i]})
	}
	return out, nil
}

func ls11ReplayReadBaseline(ctx context.Context, conn *natsgo.Conn) (ls11ReplayBaseline, error) {
	out := ls11ReplayBaseline{At: time.Now()}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+stateStream, []byte(`{"deleted_details":true}`))
	if err != nil {
		return out, err
	}
	out.RawInfo = bytes.Clone(answer.Data)
	var info struct {
		Config  json.RawMessage `json:"config"`
		Created time.Time       `json:"created"`
		State   ls11ReplayState `json:"state"`
		Time    time.Time       `json:"ts"`
		Cluster struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
		Error *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &info); err != nil {
		return out, err
	}
	if info.Error != nil {
		return out, info.Error
	}
	out.Config, out.Created, out.State, out.Leader, out.ServerTime = bytes.Clone(info.Config), info.Created, info.State, info.Cluster.Leader, info.Time
	var cfg struct {
		MaxAge    int64             `json:"max_age"`
		Sources   []json.RawMessage `json:"sources"`
		Mirror    json.RawMessage   `json:"mirror"`
		Retention string            `json:"retention"`
	}
	if err := json.Unmarshal(info.Config, &cfg); err != nil {
		return out, err
	}
	if cfg.MaxAge != 0 || len(cfg.Sources) != 0 || len(cfg.Mirror) != 0 && string(cfg.Mirror) != "null" || cfg.Retention != "limits" || info.Cluster.Leader == "" {
		return out, errors.New("replay stream is not an unsourced, age-free limits stream with a leader")
	}
	client := &bus.Client{Conn: conn}
	status, err := client.StreamStatus(ctx, stateStream, stateSubject(">"))
	if err != nil {
		return out, err
	}
	out.Subjects = status.Subjects
	if status.Bytes != out.State.Bytes || status.FirstSequence != out.State.First || status.LastSequence != out.State.Last || status.LostMessages != 0 {
		return out, errors.New("stream status and raw info disagree")
	}
	for next := out.State.First; next != 0 && next <= out.State.Last; {
		message, err := client.NextBySubject(ctx, stateStream, stateSubject(">"), next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return out, err
		}
		if message.Sequence < next || message.Sequence > out.State.Last {
			return out, errors.New("message read moved outside the replay baseline range")
		}
		request := []byte(fmt.Sprintf(`{"seq":%d}`, message.Sequence))
		answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+stateStream, request)
		if err != nil {
			return out, err
		}
		var stored struct {
			Message ls11ReplayStored `json:"message"`
			Error   *natsgo.APIError `json:"error"`
		}
		if err := json.Unmarshal(answer.Data, &stored); err != nil {
			return out, err
		}
		if stored.Error != nil {
			return out, stored.Error
		}
		out.Messages = append(out.Messages, stored.Message)
		if stored.Message.Sequence != message.Sequence || stored.Message.Subject != message.Subject || !bytes.Equal(stored.Message.Data, message.Data) || !stored.Message.Time.Equal(message.Time) {
			return out, errors.New("raw stored message and guarded leader read disagree")
		}
		next = message.Sequence + 1
	}
	if uint64(len(out.Messages)) != out.State.Messages {
		return out, errors.New("restored inventory does not cover all stored messages")
	}
	var storedBytes uint64
	counts := map[string]uint64{}
	for _, message := range out.Messages {
		counts[message.Subject]++
		storedBytes += uint64(topology.StoredRecordBytes(len(message.Subject), len(message.Header), len(message.Data)))
	}
	if storedBytes != out.State.Bytes || !reflect.DeepEqual(counts, out.Subjects) {
		return out, errors.New("replay inventory does not account for the leader's bytes and subject counts")
	}
	return out, nil
}

func ls11ReplaySameStored(a, b ls11ReplayBaseline) bool {
	return a.Created.Equal(b.Created) && reflect.DeepEqual(a.State, b.State) && reflect.DeepEqual(a.Subjects, b.Subjects) && reflect.DeepEqual(a.Messages, b.Messages)
}

func ls11ReplaySameBaseline(a, b ls11ReplayBaseline, sameLeader bool) bool {
	return (!sameLeader || a.Leader == b.Leader) && ls11ReplaySameStored(a, b) && bytes.Equal(a.Config, b.Config)
}

func ls11ReplayAcrossRestore(a, b ls11ReplayBaseline) bool {
	return bytes.Equal(a.Config, b.Config) && reflect.DeepEqual(a.State, b.State) && reflect.DeepEqual(a.Subjects, b.Subjects) && reflect.DeepEqual(a.Messages, b.Messages)
}

func ls11ReplayUpdateConfig(ctx context.Context, conn *natsgo.Conn, cfg []byte) error {
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.UPDATE."+stateStream, cfg)
	if err != nil {
		return err
	}
	var decoded struct {
		Error *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &decoded); err != nil {
		return err
	}
	if decoded.Error != nil {
		return decoded.Error
	}
	return nil
}

func ls11ReplayConfigOnlyRoom(before, after []byte, limit int64) bool {
	var a, b map[string]json.RawMessage
	if json.Unmarshal(before, &a) != nil || json.Unmarshal(after, &b) != nil {
		return false
	}
	var got int64
	if json.Unmarshal(b["max_bytes"], &got) != nil || got != limit {
		return false
	}
	delete(a, "max_bytes")
	delete(b, "max_bytes")
	return reflect.DeepEqual(a, b)
}

func ls11ReplayFreshUntil(b ls11ReplayBaseline, entries []batchEntry) (time.Time, error) {
	var earliest time.Time
	for _, message := range b.Messages {
		if len(message.Header) == 0 {
			continue
		}
		header, err := natsgo.DecodeHeadersMsg(message.Header)
		if err != nil {
			return earliest, err
		}
		raw := header.Get(jetstream.MsgTTLHeader)
		if raw == "" || raw == "never" {
			continue
		}
		ttl, err := time.ParseDuration(raw)
		if err != nil || ttl <= 0 {
			return earliest, fmt.Errorf("unreadable baseline TTL %q", raw)
		}
		deadline := message.Time.Add(ttl)
		if earliest.IsZero() || deadline.Before(earliest) {
			earliest = deadline
		}
	}
	for _, entry := range entries {
		raw := natsgo.Header(entry.header).Get(jetstream.MsgTTLHeader)
		if raw == "" || raw == "never" {
			continue
		}
		ttl, err := time.ParseDuration(raw)
		if err != nil || ttl <= 0 {
			return earliest, fmt.Errorf("unreadable candidate TTL %q", raw)
		}
		deadline := time.Now().Add(ttl)
		if earliest.IsZero() || deadline.Before(earliest) {
			earliest = deadline
		}
	}
	return earliest, nil
}

func ls11ReplayReadback(before, after ls11ReplayBaseline, entries []batchEntry, sequence uint64, sent []testnats.Publish) error {
	if !bytes.Equal(before.Config, after.Config) || before.Leader != after.Leader || !before.Created.Equal(after.Created) || sequence != before.State.Last+uint64(len(entries)) || after.State.Last != sequence {
		return errors.New("admitted readback changed identity/configuration/leader or has the wrong committed sequence")
	}
	changed := map[string]bool{}
	for _, entry := range entries {
		changed[stateSubject(entry.key)] = true
	}
	for i, entry := range entries {
		subject := stateSubject(entry.key)
		if slices.ContainsFunc(entries[i+1:], func(later batchEntry) bool { return later.key == entry.key }) {
			continue
		}
		wantSeq := before.State.Last + uint64(i) + 1
		found := false
		for _, message := range after.Messages {
			if message.Sequence != wantSeq {
				continue
			}
			if message.Subject != subject || !bytes.Equal(message.Data, entry.value) {
				return fmt.Errorf("admitted entry %d has the wrong stored subject/body", i+1)
			}
			header, err := natsgo.DecodeHeadersMsg(message.Header)
			if err != nil {
				return err
			}
			expected, err := natsgo.DecodeHeadersMsg(sent[i].Header)
			if err != nil || !reflect.DeepEqual(header, expected) {
				return fmt.Errorf("admitted entry %d stored different headers: %v", i+1, err)
			}
			found = true
		}
		if !found {
			return fmt.Errorf("admitted sequence %d cannot be read back", wantSeq)
		}
	}
	for _, old := range before.Messages {
		if changed[old.Subject] {
			continue
		}
		found := false
		for _, current := range after.Messages {
			if current.Sequence == old.Sequence && reflect.DeepEqual(current, old) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unrelated baseline sequence %d changed in the admitted trial", old.Sequence)
		}
	}
	var cfg struct {
		MaxMsgsPerSubject int64 `json:"max_msgs_per_subject"`
	}
	if err := json.Unmarshal(before.Config, &cfg); err != nil || cfg.MaxMsgsPerSubject != 1 {
		return errors.New("admission readback requires the captured one-version KV history")
	}
	var wantBytes, wantMessages uint64
	for _, message := range before.Messages {
		if changed[message.Subject] {
			continue
		}
		wantMessages++
		wantBytes += uint64(topology.StoredRecordBytes(len(message.Subject), len(message.Header), len(message.Data)))
	}
	for i, entry := range entries {
		if slices.ContainsFunc(entries[i+1:], func(later batchEntry) bool { return later.key == entry.key }) {
			continue
		}
		wantMessages++
		wantBytes += uint64(topology.StoredRecordBytes(len(stateSubject(entry.key)), len(sent[i].Header), len(entry.value)))
	}
	if after.State.Messages != wantMessages || after.State.Bytes != wantBytes {
		return errors.New("admitted message/byte totals differ from the exact intended batch effect")
	}
	for _, message := range after.Messages {
		if message.Sequence > before.State.Last && (message.Sequence > sequence || !changed[message.Subject]) {
			return errors.New("unaccounted message appeared during admission")
		}
	}
	return nil
}

type ls11JSONMember struct {
	key               string
	start, value, end int
}

func ls11ReplayMembers(raw []byte) ([]ls11JSONMember, error) {
	if !json.Valid(raw) {
		return nil, errors.New("malformed JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a top-level JSON object")
	}
	var members []ls11JSONMember
	seen := map[string]bool{}
	for decoder.More() {
		start := int(decoder.InputOffset())
		for start < len(raw) && (raw[start] == ',' || raw[start] == ' ' || raw[start] == '\n' || raw[start] == '\r' || raw[start] == '\t') {
			start++
		}
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return nil, errors.New("duplicate or unreadable top-level key")
		}
		seen[key] = true
		value := int(decoder.InputOffset())
		for value < len(raw) && (raw[value] == ':' || raw[value] == ' ' || raw[value] == '\n' || raw[value] == '\r' || raw[value] == '\t') {
			value++
		}
		var body json.RawMessage
		if err := decoder.Decode(&body); err != nil {
			return nil, err
		}
		members = append(members, ls11JSONMember{key: key, start: start, value: value, end: int(decoder.InputOffset())})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("trailing JSON input")
	}
	return members, nil
}

func ls11ReplayRemoveFrontier(raw []byte) ([]byte, error) {
	members, err := ls11ReplayMembers(raw)
	if err != nil {
		return nil, err
	}
	for i, member := range members {
		if member.key != "ends_frontier_at" {
			continue
		}
		start, end := member.start, member.end
		if i+1 < len(members) {
			comma := bytes.IndexByte(raw[end:members[i+1].start], ',')
			if comma < 0 {
				return nil, errors.New("missing next-member separator")
			}
			end += comma + 1
		} else if i > 0 {
			comma := bytes.IndexByte(raw[members[i-1].end:start], ',')
			if comma < 0 {
				return nil, errors.New("missing previous-member separator")
			}
			start = members[i-1].end + comma
		}
		out := append(bytes.Clone(raw[:start]), raw[end:]...)
		if !json.Valid(out) {
			return nil, errors.New("frontier splice is not JSON")
		}
		kept, err := ls11ReplayMembers(out)
		if err != nil || len(kept) != len(members)-1 {
			return nil, errors.New("frontier splice changed another member")
		}
		j := 0
		for _, original := range members {
			if original.key == "ends_frontier_at" {
				continue
			}
			if kept[j].key != original.key || !bytes.Equal(raw[original.start:original.end], out[kept[j].start:kept[j].end]) {
				return nil, errors.New("frontier splice changed non-frontier bytes or member order")
			}
			j++
		}
		return out, nil
	}
	return nil, errors.New("checkpoint has no top-level ends_frontier_at")
}

func ls11ReplayReplaceTopLevel(raw []byte, key string, value []byte) ([]byte, error) {
	members, err := ls11ReplayMembers(raw)
	if err != nil || !json.Valid(value) {
		return nil, errors.New("invalid top-level replacement")
	}
	for _, member := range members {
		if member.key != key {
			continue
		}
		out := append(bytes.Clone(raw[:member.value]), value...)
		out = append(out, raw[member.end:]...)
		if !json.Valid(out) {
			return nil, errors.New("replacement is invalid JSON")
		}
		return out, nil
	}
	return nil, fmt.Errorf("configuration has no %s member", key)
}

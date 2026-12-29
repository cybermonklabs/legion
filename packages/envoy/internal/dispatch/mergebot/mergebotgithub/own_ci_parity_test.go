package mergebotgithub

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const parityTable = "scripts/e2e/merger-role/parity.json"

type parityStream struct {
	Command  string  `json:"command"`
	NoStart  bool    `json:"no_start"`
	Twice    bool    `json:"finished_twice"`
	Kind     *string `json:"kind"`
	Base     *string `json:"base"`
	Finished *struct {
		Name string `json:"name"`
		Code int    `json:"code"`
	} `json:"finished"`
	Aborted       []string `json:"aborted"`
	FailedTargets []string `json:"failed_targets"`
	FailedActions int      `json:"failed_actions"`
	TestSummaries []string `json:"test_summaries"`
	Started       []string `json:"started"`
}

type parityCase struct {
	Name        string          `json:"name"`
	Verdict     string          `json:"verdict"`
	GoOnly      string          `json:"go_only"`
	Event       json.RawMessage `json:"event"`
	Record      json.RawMessage `json:"record"`
	BuildRecord json.RawMessage `json:"build_record"`
	OtherFiles  []string        `json:"other_files"`
	Stream      *parityStream   `json:"stream"`
}

type parityTableFile struct {
	Number       int          `json:"number"`
	BaseRef      string       `json:"base_ref"`
	Repo         string       `json:"repo"`
	Run          int          `json:"run"`
	Attempt      int          `json:"attempt"`
	Base         string       `json:"base"`
	EventBaseSHA string       `json:"event_base_sha"`
	Cases        []parityCase `json:"cases"`
}

func parityTablePath(t *testing.T) string {
	t.Helper()
	for _, name := range []string{parityTable, filepath.Join("..", "..", "..", "..", "..", "..", parityTable)} {
		if _, err := os.Stat(name); err == nil {
			return name
		}
	}
	t.Fatalf("%s is not beside this test: Bazel serves it through the data of this target, and go test finds it in the checkout", parityTable)
	return ""
}

func parityStreamLines(table parityTableFile, stream parityStream) []byte {
	kind, base := ownCIBaseKind, table.Base
	if stream.Kind != nil {
		kind = *stream.Kind
	}
	if stream.Base != nil {
		base = *stream.Base
	}
	started := fmt.Sprintf(`{"id":{"started":{}},"started":{"uuid":"parity","command":%q,"startTimeMillis":"1798158600000"}}`, stream.Command)
	if stream.NoStart {
		started = fmt.Sprintf(`{"id":{"started":{}},"started":{"uuid":"parity","command":%q}}`, stream.Command)
	}
	lines := []string{
		started,
		fmt.Sprintf(`{"id":{"optionsParsed":{}},"optionsParsed":{"cmdLine":["%s%s","%s%s"]}}`,
			ownCIBaseKindOption, kind, ownCIBaseSHAOption, base),
	}
	lines = append(lines, stream.Started...)
	for _, label := range stream.FailedTargets {
		lines = append(lines, fmt.Sprintf(
			`{"id":{"targetCompleted":{"label":%q}},"completed":{"failureDetail":{"message":"compile error"}}}`, label))
	}
	for range stream.FailedActions {
		lines = append(lines, `{"id":{"actionCompleted":{"label":"//packages/example:example"}},"action":{"success":false}}`)
	}
	for _, status := range stream.TestSummaries {
		lines = append(lines, fmt.Sprintf(
			`{"id":{"testSummary":{"label":"//packages/example:example_test"}},"testSummary":{"overallStatus":%q}}`, status))
	}
	for _, reason := range stream.Aborted {
		lines = append(lines, fmt.Sprintf(`{"id":{"targetCompleted":{"label":"//packages/example:late"}},"aborted":{"reason":%q}}`, reason))
	}
	if stream.Finished != nil {
		finished := fmt.Sprintf(`{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":%q,"code":%d}}}`,
			stream.Finished.Name, stream.Finished.Code)
		lines = append(lines, finished)
		if stream.Twice {
			lines = append(lines, finished)
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func parityRecord(raw json.RawMessage, bound int) []byte {
	if len(raw) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return raw
	}
	if stated, held := fields["stopped_at"]; held && string(stated) == "-1" {
		fields["stopped_at"] = json.RawMessage(strconv.Itoa(bound))
	}
	written, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return written
}

func parityArchive(t *testing.T, table parityTableFile, row parityCase) *zip.Reader {
	t.Helper()
	event := row.Event
	if len(event) == 0 {
		event = json.RawMessage(fmt.Sprintf(`{"pull_request":%d,"base_ref":%q}`, table.Number, table.BaseRef))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(event, &fields); err != nil {
		t.Fatalf("%s: the case's event is no object: %v", row.Name, err)
	}
	if _, held := fields["base_sha"]; !held {
		fields["base_sha"] = json.RawMessage(strconv.Quote(table.EventBaseSHA))
	}
	if _, held := fields["base"]; !held {
		fields["base"] = json.RawMessage(strconv.Quote(table.Base))
	}
	files := map[string][]byte{}
	if written, err := json.Marshal(fields); err == nil {
		files[ownCIEventFile] = written
	}
	var stream []byte
	if row.Stream != nil {
		stream = parityStreamLines(table, *row.Stream)
		files[runner.BazelBEPFile] = stream
	}
	if record := parityRecord(row.Record, len(stream)); record != nil {
		files[ownCIRecordFile] = record
	}
	if record := parityRecord(row.BuildRecord, len(stream)); record != nil {
		files[ownCIBuildRecord] = record
	}
	for _, name := range row.OtherFiles {
		files[name] = []byte("{}\n")
	}
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for name, data := range files {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatalf("%s: %v", row.Name, err)
	}
	reader, err := zip.NewReader(bytes.NewReader(buffer.Bytes()), int64(buffer.Len()))
	if err != nil {
		t.Fatalf("%s: %v", row.Name, err)
	}
	return reader
}

// TestOwnCIParityTable reads each case of the table the merger probe's oracle reads, so a rule that
// one reader takes and the other does not fails here. The probe's own test reads the same file.
func TestOwnCIParityTable(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(parityTablePath(t))
	if err != nil {
		t.Fatal(err)
	}
	var table parityTableFile
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Cases) == 0 {
		t.Fatal("the parity table states no case, so this test read nothing")
	}
	owner, name, _ := strings.Cut(table.Repo, "/")
	prefix := fmt.Sprintf("%s/%s/%d/%d/", owner, name, table.Run, table.Attempt)
	for _, row := range table.Cases {
		t.Run(row.Name, func(t *testing.T) {
			var records ownCIRecords
			if err := records.read(parityArchive(t, table, row)); err != nil {
				t.Fatalf("the archive did not read: %v", err)
			}
			verdict := "stop"
			if why := records.unreadEvent(table.Number, table.BaseRef); why != "" {
				verdict = "unread"
			} else {
				switch state, _ := records.judge(prefix); state {
				case mergebot.OwnCIUnread:
					verdict = "unread"
				case mergebot.OwnCINotPassed:
					verdict = "failure"
				}
			}
			if verdict != row.Verdict {
				t.Fatalf("the reader answered %q; the table states %q", verdict, row.Verdict)
			}
		})
	}
}

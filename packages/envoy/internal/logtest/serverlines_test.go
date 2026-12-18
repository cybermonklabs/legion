package logtest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// readFixture is one captured stderr of the server under testdata: text.stderr from a build whose
// default handler is slog's text handler, json.stderr from one whose default is
// logging.NewCloudHandler. Each holds a line of neither form, a JSON line in slog's own keys (level
// and msg) that a writer with a handler of its own writes.
func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// wantLine is what a read of one fixture line must give: its level and message as its form writes
// them, and attributes as Field gives them.
type wantLine struct {
	level, message string
	fields         map[string]string
}

func TestServerLinesReadsTheFormItsReaderTakes(t *testing.T) {
	t.Parallel()
	text, cloud := readFixture(t, "text.stderr"), readFixture(t, "json.stderr")
	textLines := []wantLine{
		{"WARN", "dispatch: meaning search unavailable", map[string]string{
			"error": "embed: needs an AWS region: set AWS_REGION, or a region in the shared AWS config",
		}},
		{"INFO", "dispatch: HNSW freeze inventory", map[string]string{
			"threshold": "150000000", "tables": `[{"table":"public.embeddings","age":861}]`,
		}},
		{"INFO", "dispatch: listening", map[string]string{
			"time": "2026-12-18T17:50:20.860Z", "addr": "127.0.0.1:17431", "since_start_ms": "40795",
		}},
		{"INFO", "dispatch: the keyword fill took its hold; this process fills the keyword table", map[string]string{
			"holder": "683a4878-57ce-4522-872a-8d3aa79cafa4",
		}},
		{"INFO", "dispatch: every live server process serves one build; announced it", map[string]string{
			"commit": "cce63f5f161438d541dcc055745477313dd96551", "processes": "1",
		}},
		{"INFO", "dispatch: request", map[string]string{
			"method": "GET", "path": "/api/v1/whoami", "caller": "", "host": "127.0.0.1:17431",
			"user_agent": "curl/8.14.1", "status": "200", "elapsed_ms": "0", "bytes": "123",
		}},
		{"WARN", "dispatch: request authenticated with a previous shared agent token", map[string]string{
			"entry": "2", "address": "127.0.0.1", "path": "/api/v1/whoami",
		}},
	}
	cloudLines := []wantLine{
		{"WARNING", "dispatch: meaning search unavailable", map[string]string{
			"error": "embed: needs an AWS region: set AWS_REGION, or a region in the shared AWS config",
		}},
		{"INFO", "dispatch: HNSW freeze inventory", map[string]string{
			"threshold": "150000000", "tables": `[{"table":"public.embeddings","age":865}]`,
		}},
		{"INFO", "dispatch: listening", map[string]string{
			"time": "2026-12-18T17:51:17.021222846Z", "addr": "127.0.0.1:17432", "since_start_ms": "15836",
		}},
		{"INFO", "dispatch: the keyword fill took its hold; this process fills the keyword table", map[string]string{
			"holder": "7595b2ac-b2af-4060-9058-c6e1673ce2d5",
		}},
		{"INFO", "dispatch: every live server process serves one build; announced it", map[string]string{
			"commit": "cce63f5f161438d541dcc055745477313dd96551", "processes": "1",
		}},
		{"INFO", "dispatch: request", map[string]string{
			"method": "GET", "path": "/api/v1/whoami", "caller": "", "host": "127.0.0.1:17432",
			"user_agent": "curl/8.14.1", "status": "200", "elapsed_ms": "0", "bytes": "123",
		}},
		{"WARNING", "dispatch: request authenticated with a previous shared agent token", map[string]string{
			"entry": "2", "address": "127.0.0.1", "path": "/api/v1/whoami",
		}},
	}
	// cut is output with its last line left without its newline, and that line's second half
	// with it: what a read finds while the process is still writing that line.
	cut := func(output string) string {
		body := strings.TrimSuffix(output, "\n")
		last := strings.LastIndexByte(body, '\n') + 1
		return body[:last+(len(body)-last)/2]
	}
	for _, row := range []struct {
		name   string
		read   func(string) []logtest.Line
		output string
		want   []wantLine
	}{
		{"the JSON entry reads each line of logging.NewCloudHandler and passes over the line in slog's own JSON keys", logtest.ServerLines, cloud, cloudLines},
		{"the JSON entry passes over each line of slog's text handler and the line in slog's own JSON keys", logtest.ServerLines, text, nil},
		{"the JSON entry skips a last line with no newline", logtest.ServerLines, cut(cloud), cloudLines[:len(cloudLines)-1]},
		{"the either-form entry reads each line of slog's text handler and passes over the line in slog's own JSON keys", logtest.ServerLinesEitherForm, text, textLines},
		{"the either-form entry reads each line of logging.NewCloudHandler", logtest.ServerLinesEitherForm, cloud, cloudLines},
		{"the either-form entry skips a last text line with no newline", logtest.ServerLinesEitherForm, cut(text), textLines[:len(textLines)-1]},
		{"the either-form entry skips a last JSON line with no newline", logtest.ServerLinesEitherForm, cut(cloud), cloudLines[:len(cloudLines)-1]},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := row.read(row.output)
			if len(got) != len(row.want) {
				t.Fatalf("read %d lines, want %d: %q", len(got), len(row.want), lineMessages(got))
			}
			for i, want := range row.want {
				line := got[i]
				if line.Level != want.level || line.Message != want.message {
					t.Errorf("line %d is %s %q, want %s %q", i, line.Level, line.Message, want.level, want.message)
				}
				if !strings.Contains(row.output, line.Raw+"\n") {
					t.Errorf("line %d's Raw %q is no whole line of the output", i, line.Raw)
				}
				for name, value := range want.fields {
					if got, found := line.Field(name); !found || got != value {
						t.Errorf("line %d (%q) has %s %q (found %t), want %q", i, line.Message, name, got, found, value)
					}
				}
			}
		})
	}
	listening := logtest.ServerLines(cloud)[2]
	if number, isNumber := listening.Attrs["since_start_ms"].(json.Number); !isNumber || number != "15836" {
		t.Errorf("since_start_ms of %q is %#v, want the json.Number 15836", listening.Raw, listening.Attrs["since_start_ms"])
	}
}

func lineMessages(lines []logtest.Line) []string {
	var messages []string
	for _, line := range lines {
		messages = append(messages, line.Message)
	}
	return messages
}

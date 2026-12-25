package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestRenderFramesOutputLines(t *testing.T) {
	long := strings.Repeat("x", 20000)
	for _, tc := range []struct {
		name   string
		events []map[string]any
		want   string
	}{
		{
			name: "streams complete lines and skips non-output events",
			events: []map[string]any{
				{"Action": "run"},
				{"Output": "first\nsecond\n"},
				{"Output": nil},
			},
			want: "case: first\ncase: second\n",
		},
		{
			name: "joins fragments longer than PIPE_BUF before adding a prefix",
			events: []map[string]any{
				{"Output": long[:1024]},
				{"Output": long[1024:]},
				{"Output": "\n"},
			},
			want: "case: " + long + "\n",
		},
		{
			name: "ignores verdict fields in the event stream",
			events: []map[string]any{
				{"Output": "partial"},
				{"ForcedOrderVerdict": "ok example.com/pkg"},
			},
			want: "case: partial\n",
		},
		{
			name:   "flushes unterminated output at EOF",
			events: []map[string]any{{"Output": "partial"}},
			want:   "case: partial\n",
		},
		{
			name:   "preserves blank lines",
			events: []map[string]any{{"Output": "\n\n"}},
			want:   "case: \ncase: \n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var input, output bytes.Buffer
			for _, event := range tc.events {
				if err := json.NewEncoder(&input).Encode(event); err != nil {
					t.Fatal(err)
				}
			}
			lock, err := os.OpenFile(filepath.Join(t.TempDir(), "log.lock"), os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := render(&input, &output, lock, "case: "); err != nil {
				t.Fatal(err)
			}
			if output.String() != tc.want {
				t.Fatalf("rendered %q; want %q", output.String(), tc.want)
			}
		})
	}
}

func TestRenderReportsMalformedEvents(t *testing.T) {
	for _, input := range []string{`{"Output":`, `{"Output":123}`} {
		t.Run(input, func(t *testing.T) {
			lock, err := os.CreateTemp(t.TempDir(), "log.lock")
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := render(strings.NewReader(input), io.Discard, lock, "case: "); err == nil {
				t.Fatal("malformed event succeeded")
			}
		})
	}
}

type failedOutput struct{ err error }

func (w failedOutput) Write([]byte) (int, error) { return 0, w.err }

func TestRenderReportsOutputFailure(t *testing.T) {
	lock, err := os.CreateTemp(t.TempDir(), "log.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	want := fmt.Errorf("output closed")
	for _, input := range []string{
		"{\"Output\":\"line\\n\"}\n",
		"{\"Output\":\"partial\"}\n",
		"{\"Output\":\"partial\"}\n{\"Output\":",
	} {
		if err := render(strings.NewReader(input), failedOutput{want}, lock, "case: "); !errors.Is(err, want) {
			t.Fatalf("render(%q) error = %v; want %v", input, err, want)
		}
	}
}

func TestRenderKeepsConcurrentLongLinesWholeOnOnePipe(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "log.lock")
	const workers = 4
	const linesPerWorker = 20
	const payloadLen = 16384
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var collected bytes.Buffer
	readDone := make(chan error, 1)
	go func() {
		chunk := make([]byte, 512)
		for {
			n, err := reader.Read(chunk)
			collected.Write(chunk[:n])
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				readDone <- err
				return
			}
		}
	}()
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for id := range workers {
		fd, err := syscall.Dup(int(writer.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		out := os.NewFile(uintptr(fd), "pipe")
		wg.Add(1)
		go func(id int, out *os.File) {
			defer wg.Done()
			defer out.Close()
			lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				errs <- err
				return
			}
			defer lock.Close()
			payload := strings.Repeat(string(rune('a'+id)), payloadLen)
			var input bytes.Buffer
			enc := json.NewEncoder(&input)
			for range linesPerWorker {
				for offset := 0; offset < len(payload); offset += 1024 {
					if err := enc.Encode(map[string]any{"Output": payload[offset:min(offset+1024, len(payload))]}); err != nil {
						errs <- err
						return
					}
				}
				if err := enc.Encode(map[string]any{"Output": "\n"}); err != nil {
					errs <- err
					return
				}
			}
			if err := enc.Encode(map[string]any{"Output": fmt.Sprintf("ok worker-%d\n", id)}); err != nil {
				errs <- err
				return
			}
			if err := render(&input, out, lock, fmt.Sprintf("case-%d: ", id)); err != nil {
				errs <- err
			}
		}(id, out)
	}
	wg.Wait()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-readDone; err != nil {
		t.Fatal(err)
	}
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(collected.String(), "\n"), "\n")
	wantLines := workers * (linesPerWorker + 1)
	if len(lines) != wantLines {
		t.Fatalf("got %d lines; want %d", len(lines), wantLines)
	}
	for i, line := range lines {
		var id int
		if _, err := fmt.Sscanf(line, "case-%d: ", &id); err != nil || id < 0 || id >= workers {
			t.Fatalf("line %d has invalid prefix: %.60q", i, line)
		}
		body := strings.TrimPrefix(line, fmt.Sprintf("case-%d: ", id))
		if body == fmt.Sprintf("ok worker-%d", id) {
			continue
		}
		if body != strings.Repeat(string(rune('a'+id)), payloadLen) {
			t.Fatalf("line %d for case-%d was corrupted or interleaved (len=%d)", i, id, len(body))
		}
	}
}

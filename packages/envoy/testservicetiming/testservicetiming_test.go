package testservicetiming_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testservicetiming"
)

// line is one line of services-start.jsonl, the shape every writer of the file gives it.
type line struct {
	Service string  `json:"service"`
	Part    string  `json:"part"`
	Seconds float64 `json:"seconds"`
	PID     int     `json:"pid"`
	Server  string  `json:"server,omitempty"`
}

// server is the key the reader pairs a server's lines by.
type server struct {
	service string
	pid     int
}

// pair is the seconds of one start's process-start line and of its process-ready line.
type pair struct{ start, ready float64 }

// Servers that start at once, each several times over, with preparations appended among them,
// all land in the file: each start's process-start line has its process-ready line right after
// it, under the server's own service and pid, with the seconds of the start's own two spans, from
// its begin to its Start and from its Start to its readiness, in the order the server started;
// and each preparation is one process-prepare line of its own, outside every pair. The reader
// pairs lines by service and pid and refuses a start with no ready, so a pair another server's
// write cut in two, a line a write overwrote, or a ready span that counts the start again would
// each misreport a target's start.
func TestServersStartedAtOnceEachAppendTheirWholePairs(t *testing.T) {
	// Not parallel: it sets the environment.
	outputs := t.TempDir()
	t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)

	const serversPerService, restarts = 8, 4
	base := time.Now()
	want := map[server][]pair{}
	wantPrepared := map[server][]float64{}
	release := make(chan struct{})
	var wg sync.WaitGroup
	for s, service := range []string{"postgres", "nats", "pgbouncer", "seaweedfs"} {
		prepared := server{service, 100 + s}
		prepareTook := time.Duration(s+1) * time.Minute
		wantPrepared[prepared] = []float64{prepareTook.Seconds()}
		wg.Go(func() {
			<-release
			if err := testservicetiming.Preparation(service, prepared.pid, base, base.Add(prepareTook)); err != nil {
				t.Errorf("append the %s preparation: %v", service, err)
			}
		})
		for n := range serversPerService {
			i := s*serversPerService + n
			started := server{service, 1000 + i}
			// Every span differs from every other, and a start's ready span differs from the
			// whole of its start, so each line's seconds name the one span it must measure.
			var starts [restarts]struct{ began, started, ready time.Time }
			for r := range starts {
				startTook := time.Duration(i+1)*time.Millisecond + time.Duration(r)*time.Microsecond
				readyTook := time.Duration(i+1)*time.Second + time.Duration(r)*time.Microsecond
				began := base.Add(time.Duration(r) * time.Hour)
				starts[r].began, starts[r].started, starts[r].ready = began, began.Add(startTook), began.Add(startTook+readyTook)
				want[started] = append(want[started], pair{startTook.Seconds(), readyTook.Seconds()})
			}
			wg.Go(func() {
				<-release
				for _, start := range starts {
					if err := testservicetiming.Process(service, started.pid, start.began, start.started, start.ready); err != nil {
						t.Errorf("append the start of %s %d: %v", service, started.pid, err)
					}
				}
			})
		}
	}
	close(release)
	wg.Wait()

	text, err := os.ReadFile(filepath.Join(outputs, "services-start.jsonl"))
	if err != nil {
		t.Fatalf("read the timing file: %v", err)
	}
	lines := decode(t, text)
	got := map[server][]pair{}
	gotPrepared := map[server][]float64{}
	for i := 0; i < len(lines); i++ {
		at := lines[i]
		key := server{at.Service, at.PID}
		switch at.Part {
		case "process-prepare":
			gotPrepared[key] = append(gotPrepared[key], at.Seconds)
		case "process-start":
			if i+1 == len(lines) || lines[i+1] != (line{Service: at.Service, Part: "process-ready", Seconds: lines[i+1].Seconds, PID: at.PID}) {
				t.Fatalf("line %d, the process-start of %s %d, has no process-ready of that server after it:\n%s", i+1, at.Service, at.PID, text)
			}
			got[key] = append(got[key], pair{at.Seconds, lines[i+1].Seconds})
			i++
		default:
			t.Fatalf("line %d is a %s line of %s %d outside a start's pair:\n%s", i+1, at.Part, at.Service, at.PID, text)
		}
	}
	for key, pairs := range want {
		if !slices.Equal(got[key], pairs) {
			t.Errorf("%s %d appended the (start, ready) seconds %v, want %v", key.service, key.pid, got[key], pairs)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the file holds the pairs of %d servers, want %d:\n%s", len(got), len(want), text)
	}
	for key, seconds := range wantPrepared {
		if !slices.Equal(gotPrepared[key], seconds) {
			t.Errorf("%s %d appended the preparation seconds %v, want %v", key.service, key.pid, gotPrepared[key], seconds)
		}
	}
	if len(gotPrepared) != len(wantPrepared) {
		t.Errorf("the file holds the preparations of %d servers, want %d:\n%s", len(gotPrepared), len(wantPrepared), text)
	}
}

// An append that the outputs directory refuses fails the call that made it, for its caller to fail
// its test with: a start that the file lost would read as a start that was never measured. The
// open refuses it when the directory is gone, and the write when the file is a full device.
func TestAnAppendThatFailsIsReturned(t *testing.T) {
	// Not parallel: it sets the environment.
	for _, row := range []struct {
		name    string
		outputs func(t *testing.T) string
		want    error
	}{
		{
			name:    "the outputs directory is gone",
			outputs: func(t *testing.T) string { return filepath.Join(t.TempDir(), "gone") },
			want:    fs.ErrNotExist,
		},
		{
			name: "the timing file is a full device",
			outputs: func(t *testing.T) string {
				if info, err := os.Stat("/dev/full"); err != nil || info.Mode()&fs.ModeCharDevice == 0 {
					reason := fmt.Sprintf("this row appends to Linux's /dev/full, which this system does not have (%v)", err)
					// The CI job runs each row, and go test prints no skip of a package that
					// passes, so only a failure there shows a row that did not run.
					if os.Getenv("GITHUB_ACTIONS") == "true" {
						t.Fatalf("the CI job runs each row, and this one cannot make its state here: %s", reason)
					}
					t.Skip(reason)
				}
				dir := t.TempDir()
				if err := os.Symlink("/dev/full", filepath.Join(dir, "services-start.jsonl")); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			want: syscall.ENOSPC,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", row.outputs(t))
			began := time.Now()
			if err := testservicetiming.Process("postgres", 4242, began, began.Add(time.Second), began.Add(2*time.Second)); !errors.Is(err, row.want) {
				t.Errorf("Process: %v, want %v", err, row.want)
			}
			if err := testservicetiming.Preparation("postgres", 4242, began, began.Add(time.Second)); !errors.Is(err, row.want) {
				t.Errorf("Preparation: %v, want %v", err, row.want)
			}
		})
	}
}

func TestProcessServerIdentityIsOptionalOnBothParts(t *testing.T) {
	// Synthetic timestamps stay in a private directory, never the inherited outputs.
	for _, key := range []string{"", "/path/to/socket:5432"} {
		t.Run(key, func(t *testing.T) {
			outputs := t.TempDir()
			t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)
			began := time.Now()
			var options []testservicetiming.Option
			if key != "" {
				options = append(options, testservicetiming.Server(key))
			}
			if err := testservicetiming.Process("postgres", 4242, began, began.Add(time.Second), began.Add(2*time.Second), options...); err != nil {
				t.Fatal(err)
			}
			text, err := os.ReadFile(filepath.Join(outputs, "services-start.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			lines := decode(t, text)
			if len(lines) != 2 {
				t.Fatalf("Process wrote %d lines, want 2", len(lines))
			}
			for i, part := range []string{"process-start", "process-ready"} {
				if lines[i].Part != part || lines[i].Server != key {
					t.Errorf("line %d = %+v, want %s with server %q", i, lines[i], part, key)
				}
			}
			if key == "" && bytes.Contains(text, []byte(`"server"`)) {
				t.Errorf("Process without Server wrote a server field: %s", text)
			}
		})
	}
}

// decode reads each line of the timing file, including its optional server identity.
func decode(t *testing.T, text []byte) []line {
	t.Helper()
	var lines []line
	scanner := bufio.NewScanner(bytes.NewReader(text))
	for scanner.Scan() {
		var at line
		decoder := json.NewDecoder(strings.NewReader(scanner.Text()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&at); err != nil || decoder.More() {
			t.Fatalf("the timing line %q is not one {service, part, seconds, pid} object (%v):\n%s", scanner.Text(), err, text)
		}
		lines = append(lines, at)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read the timing file's lines: %v", err)
	}
	return lines
}

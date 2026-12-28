package envoyload

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

//go:embed spike/check.py
var checkScript string

//go:embed spike.sh
var spikeRenderScript string

//go:embed spike/job.yaml.tmpl
var spikeJobTemplate string

type checkScan struct {
	Frames    int  `json:"frames"`
	Matching  int  `json:"matching"`
	Errors    int  `json:"errors"`
	Truncated bool `json:"truncated"`
}

func scanCapture(t *testing.T, capture []byte, tests ...string) checkScan {
	t.Helper()
	path := filepath.Join(t.TempDir(), "capture.wire")
	if err := os.WriteFile(path, capture, 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd := exec.Command("python3", append([]string{"-c", checkScript, path}, tests...)...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("check.py %q: %v; its standard error:\n%s", tests, err, stderr.String())
	}
	var scan checkScan
	if err := json.Unmarshal(out, &scan); err != nil {
		t.Fatalf("check.py %q printed %q, which is no JSON line: %v", tests, out, err)
	}
	return scan
}

// TestTheSpikeCheckFramesACaptureAsTheAuditReaderDoes: spike/check.py reads the genuine audit
// capture's frames whole, as readAuditWire does, and refuses each frame that readAuditWire's
// framing refuses: one whose sizes do not hold (a negative size, or a header size above the
// total) or whose payload is not followed by CRLF. A capture with such a frame is truncated, and
// that frame and everything after it, a genuine frame and a refusal line among them, count as no
// frame, no matching frame and no -ERR line, so spike.sh's expect_frames and expect_refusals both
// read the capture as broken. Each malformed frame is the capture's own first frame with one
// change.
func TestTheSpikeCheckFramesACaptureAsTheAuditReaderDoes(t *testing.T) {
	t.Parallel()
	gz, err := gzip.NewReader(bytes.NewReader(capturedBytes(t, "audit/audit-advisories.wire.gz")))
	if err != nil {
		t.Fatal(err)
	}
	wire, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	readAudit := func(capture string) (int, error) {
		advs, err := readAuditWire(strings.NewReader(capture), "spike-", map[string]bool{AccountSYS: true, AccountNOJS: true})
		return len(advs), err
	}
	frames, err := readAudit(string(wire))
	if err != nil {
		t.Fatal(err)
	}
	if got := scanCapture(t, wire, "--subject", `ENVOY\.\$JS\.EVENT\.ADVISORY\.API`); got.Frames != frames || got.Matching == 0 || got.Truncated {
		t.Fatalf("check.py reads the genuine capture as %+v; want its %d frames, as readAuditWire reads them, ENVOY advisories among them, and no truncation", got, frames)
	}

	first := bytes.Index(wire, []byte("\r\nMSG "))
	if first < 0 {
		t.Fatal("the genuine capture holds no MSG line")
	}
	at := first + len("\r\n")
	lineEnd := at + bytes.Index(wire[at:], []byte("\r\n"))
	line := string(wire[at:lineEnd])
	cut := strings.LastIndexByte(line, ' ')
	head := line[:cut]
	size, err := strconv.Atoi(line[cut+1:])
	if err != nil {
		t.Fatalf("the genuine capture's first frame line %q: %v", line, err)
	}
	payloadAt := lineEnd + len("\r\n")
	payload := string(wire[payloadAt : payloadAt+size])
	frame := string(wire[at : payloadAt+size+len("\r\n")])
	if !strings.HasSuffix(frame, "\r\n") {
		t.Fatalf("the genuine capture's first frame %q does not end in CRLF", line)
	}
	prelude := string(wire[:at])
	const refusal = "-ERR 'Permissions Violation for Publish to \"capture.stream\"'\r\n"
	tests := []string{"--subject", regexp.QuoteMeta(strings.Fields(head)[1]), "--err", "Permissions Violation for Publish"}

	headers := "NATS/1.0\r\n\r\n"
	for _, row := range []struct{ name, frame string }{
		{"the genuine frame again", frame},
		{"the frame as an HMSG with headers", fmt.Sprintf("H%s %d %d\r\n%s%s\r\n", head, len(headers), len(headers)+size, headers, payload)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			capture := prelude + frame + row.frame
			if n, err := readAudit(capture); err != nil || n != 2 {
				t.Fatalf("readAuditWire reads %d frames (%v), want the 2 of a well-framed capture", n, err)
			}
			want := checkScan{Frames: 2, Matching: 2, Errors: 1}
			if got := scanCapture(t, []byte(capture+refusal), tests...); got != want {
				t.Errorf("check.py reads %+v, want %+v", got, want)
			}
		})
	}

	for _, row := range []struct{ name, frame string }{
		{"a payload not followed by CRLF", fmt.Sprintf("%s\r\n%s\n\r", line, payload)},
		{"a stated size two bytes short of the payload", fmt.Sprintf("%s %d\r\n%s\r\n", head, size-2, payload)},
		{"a negative size", fmt.Sprintf("%s -%d\r\n%s\r\n", head, size, payload)},
		{"an HMSG whose header size passes its total", fmt.Sprintf("H%s %d %d\r\n%s\r\n", head, size+1, size, payload)},
		{"an HMSG with a negative header size", fmt.Sprintf("H%s -1 %d\r\n%s\r\n", head, size, payload)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			capture := prelude + frame + row.frame + frame
			if _, err := readAudit(capture); err == nil {
				t.Fatal("readAuditWire reads the capture, so its framing does not refuse this frame")
			}
			want := checkScan{Frames: 1, Matching: 1, Truncated: true}
			if got := scanCapture(t, []byte(capture+refusal), tests...); got != want {
				t.Errorf("check.py reads %+v, want %+v", got, want)
			}
		})
	}
}

func TestSpikeRenderRequiresItsComputeClass(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "spike"), 0o755); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{"spike.sh": spikeRenderScript, "spike/job.yaml.tmpl": spikeJobTemplate} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "job.yaml")
	args := []string{filepath.Join(dir, "spike.sh"), "render", "-image", "registry.example/worker@sha256:" + strings.Repeat("a", 64),
		"-bucket", "example-bucket", "-label-domain", "example.com", "-results-folder", "folder", "-run", "run-1", "-session", "session-1",
		"-title", "capture", "-owner", "owner", "-project", "project", "-input-object", "in/folder/envoy-harness/run-1/inputs.tgz",
		"-input-generation", "123", "-input-sha256", strings.Repeat("b", 64), "-out", out}
	if output, err := exec.Command("bash", args...).CombinedOutput(); err == nil || !bytes.Contains(output, []byte("COMPUTE_CLASS")) {
		t.Errorf("render without compute class: %v\n%s", err, output)
	}
	if output, err := exec.Command("bash", append(args, "-compute-class", "example-compute")...).CombinedOutput(); err != nil {
		t.Fatalf("render with compute class: %v\n%s", err, output)
	}
	rendered, err := os.ReadFile(out)
	if err != nil || !bytes.Contains(rendered, []byte(`cloud.google.com/compute-class: "example-compute"`)) {
		t.Errorf("render does not use the supplied compute class: %v", err)
	}
}

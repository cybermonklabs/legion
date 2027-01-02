package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const serverLogRateEnv = "LOADTEST_TEST_SERVER_LOG_RATE"

type serverLogRate struct {
	LinesPerSecond int           `json:"lines_per_second"`
	For            time.Duration `json:"for"`
	Busy           bool          `json:"busy"`
	Result         string        `json:"result"`
}

type serverLogWritten struct {
	Lines, Bytes, Answers int64
	SHA256                string
	LongestWrite, Took    time.Duration
}

// TestServerLogRateWriter is the server of the rate tests, which start it alone: it writes one request line at
// a time, one in ten of a search.
func TestServerLogRateWriter(t *testing.T) {
	given := os.Getenv(serverLogRateEnv)
	if given == "" {
		t.Skip(serverLogRateEnv + " names what a rate test has this process write")
	}
	var rate serverLogRate
	if err := json.Unmarshal([]byte(given), &rate); err != nil {
		t.Fatal(err)
	}
	line := func(route, target string) []byte {
		text := serverRequestLine(t, http.MethodGet, route, target+strings.Repeat("0123456789", 60), func(ctx context.Context) {
			accesslog.NoteSearch(ctx, "word", "keyword")
		})
		return []byte(text)
	}
	search, other := line("/api/v1/search", "/api/v1/search?q="), line("/api/v1/issues/{key}", "/api/v1/issues/")
	if rate.Busy {
		for range runtime.GOMAXPROCS(0) {
			go func() {
				for {
				}
			}()
		}
	}
	var wrote serverLogWritten
	sum, began := sha256.New(), time.Now()
	for i := range int64(rate.LinesPerSecond) * int64(rate.For/time.Second) {
		if ahead := time.Until(began.Add(time.Duration(i) * time.Second / time.Duration(rate.LinesPerSecond))); ahead > 0 {
			time.Sleep(ahead)
		}
		b := other
		if i%10 == 0 {
			b = search
			wrote.Answers++
		}
		at := time.Now()
		if _, err := os.Stderr.Write(b); err != nil {
			t.Fatal(err)
		}
		wrote.LongestWrite = max(wrote.LongestWrite, time.Since(at))
		wrote.Lines++
		wrote.Bytes += int64(len(b))
		_, _ = sum.Write(b)
	}
	wrote.SHA256, wrote.Took = hex.EncodeToString(sum.Sum(nil)), time.Since(began)
	b, err := json.Marshal(wrote)
	if err == nil {
		err = os.WriteFile(rate.Result, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

var serverLogSummary = regexp.MustCompile(`(?m)^loadtest: server log ended lines=([0-9]+) bytes=([0-9]+) search_answers=([0-9]+) longest_wait_ms=([0-9.]+) cpu_ms=([0-9]+)$`)

func runServerLogRate(t *testing.T, rate serverLogRate) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rate.Result = filepath.Join(t.TempDir(), "written.json")
	given, err := json.Marshal(rate)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "server-log", "-dir", dir, "-run", serverLogTestRun, "-limit-bytes=4294967296", "--",
		"env", "-u", testLoadgenEnv, serverLogRateEnv+"="+string(given), binary, "-test.run=^TestServerLogRateWriter$")
	cmd.Env = append(os.Environ(), testLoadgenEnv+"=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the filter ended with %v: %s", err, stderr.String())
	}
	b, err := os.ReadFile(rate.Result)
	if err != nil {
		t.Fatal(err)
	}
	var wrote serverLogWritten
	if err := json.Unmarshal(b, &wrote); err != nil {
		t.Fatal(err)
	}
	kept, sum := int64(0), sha256.New()
	paths, err := filepath.Glob(filepath.Join(dir, "*", "*"+serverLogSuffix))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		n, err := io.Copy(sum, f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		kept += n
	}
	if kept != wrote.Bytes || hex.EncodeToString(sum.Sum(nil)) != wrote.SHA256 {
		t.Errorf("the log holds %d bytes of SHA-256 %x, want the server's %d of %s", kept, sum.Sum(nil), wrote.Bytes, wrote.SHA256)
	}
	extracts := extractsOf(stdout.String())
	for i, extract := range extracts {
		if n, ok, err := searchExtractNumberOf(extract); err != nil || !ok || n.seq != int64(i+1) {
			t.Fatalf("line %d of the answers' does not have the number %d: %s", i+1, i+1, extract)
		}
	}
	if int64(len(extracts)) != wrote.Answers {
		t.Errorf("the output holds %d search answers, want the server's %d", len(extracts), wrote.Answers)
	}
	said := serverLogSummary.FindStringSubmatch(stdout.String())
	if said == nil || said[1] != strconv.FormatInt(wrote.Lines, 10) || said[3] != strconv.FormatInt(wrote.Answers, 10) {
		t.Fatalf("the filter counts %q, want %d lines and %d search answers", said, wrote.Lines, wrote.Answers)
	}
	limit, err := os.ReadFile("/sys/fs/cgroup/cpu.max")
	if err != nil {
		limit = []byte(err.Error())
	}
	cpuMs, err := strconv.ParseFloat(said[5], 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("server log at %d lines a second for %s (server takes every CPU: %t): %d lines, %d bytes, %d search answers, none lost, in %s; the server's longest write %s, the queue's longest wait %s ms; the filter took %.0f ms of CPU, %.3f CPUs; cpu.max %s, GOMAXPROCS %d",
		rate.LinesPerSecond, rate.For, rate.Busy, wrote.Lines, wrote.Bytes, wrote.Answers, wrote.Took.Round(time.Millisecond), wrote.LongestWrite, said[4],
		cpuMs, cpuMs/float64(wrote.Took.Milliseconds()), strings.TrimSpace(string(limit)), runtime.GOMAXPROCS(0))
}

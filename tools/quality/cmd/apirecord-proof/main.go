// Command apirecord-proof is a temporary real busy.Read caller for the proof workflow.
// Its independent outer transport counts actual requests around the production recorder adapter.
// It writes only times, host, method, path, status and five rate headers, never a body or token.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/apirecord"
	"github.com/sjawhar/legion/tools/quality/internal/busy"
)

type countingTransport struct {
	base http.RoundTripper
	out  *os.File
}

func cell(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return '_'
		}
		return r
	}, s)
}

func (t countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	started := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	resp, err := t.base.RoundTrip(req)
	row := []string{started, "", "api", req.URL.Hostname(), req.Method, req.URL.EscapedPath(), "", "", "", "", "", "", ""}
	if resp != nil {
		row[1] = time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
		row[6] = fmt.Sprint(resp.StatusCode)
		for i, key := range []string{"limit", "remaining", "used", "reset", "resource"} {
			row[7+i] = resp.Header.Get("X-Ratelimit-" + key)
		}
	}
	if err != nil {
		row[12] = "transport_error"
	}
	for i := range row {
		row[i] = cell(row[i])
	}
	// One request through busy.Read is serial; no goroutine shares the trace descriptor.
	if _, writeErr := fmt.Fprintln(t.out, strings.Join(row, "\t")); writeErr != nil && err == nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("write independent proof trace: %w", writeErr)
	}
	return resp, err
}

func run() error {
	q, ok := busy.FromEnv(os.Getenv)
	if !ok {
		return fmt.Errorf("busy.Read is missing this Actions job's query environment")
	}
	out, err := os.OpenFile(filepath.Join(os.Getenv("RUNNER_TEMP"), "api-trace-go.tsv"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open independent proof trace: %w", err)
	}
	defer out.Close()
	client := &http.Client{Transport: countingTransport{base: apirecord.New(http.DefaultTransport), out: out}, Timeout: 45 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	job, err := busy.Read(ctx, client, q)
	if err != nil {
		// busy.Read's errors can contain a URL or upstream text. Neither belongs in a proof log.
		return fmt.Errorf("busy.Read could not read this proof job")
	}
	fmt.Printf("proof-go: busy.Read found this runner's job; created=%s started=%s\n", job.Created.UTC().Format(time.RFC3339), job.Started.UTC().Format(time.RFC3339))
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "::error::"+err.Error())
		os.Exit(1)
	}
}

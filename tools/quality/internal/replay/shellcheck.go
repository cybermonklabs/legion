package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/quality/internal/tools"
)

// shellCheckBatch is the count of files one ShellCheck process reads, and shellCheckParallel the
// count of processes at once.
const (
	shellCheckBatch    = 200
	shellCheckParallel = 4
)

// DockerShellCheck runs ShellCheck from image (its entrypoint replaced by shellcheck) over the
// files, with --norc and --severity=error, the gate's own options, in batches beside each other.
func DockerShellCheck(image string) ShellCheck {
	return func(ctx context.Context, dir string, files []string) ([]Finding, error) {
		var (
			mu       sync.Mutex
			findings []Finding
			errs     []error
			wg       sync.WaitGroup
			slots    = make(chan struct{}, shellCheckParallel)
		)
		for start := 0; start < len(files); start += shellCheckBatch {
			batch := files[start:min(start+shellCheckBatch, len(files))]
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				args := append([]string{"run", "--rm", "--mount", tools.DockerMount(dir, "/repo"), "-w", "/repo", "--entrypoint", "shellcheck", image,
					"--norc", "--severity=error", "--format=json1", "--"}, batch...)
				cmd := exec.CommandContext(ctx, "docker", args...)
				var stdout, stderr bytes.Buffer
				cmd.Stdout = &stdout
				cmd.Stderr = &stderr
				err := cmd.Run()
				var exitErr *exec.ExitError
				if err != nil && !(errors.As(err, &exitErr) && exitErr.ExitCode() == 1) {
					mu.Lock()
					errs = append(errs, fmt.Errorf("docker run %s shellcheck: %v: %s", image, err, strings.TrimSpace(stderr.String())))
					mu.Unlock()
					return
				}
				found, err := parseJSON1(stdout.Bytes())
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					errs = append(errs, err)
					return
				}
				findings = append(findings, found...)
			}()
		}
		wg.Wait()
		return findings, errors.Join(errs...)
	}
}

// parseJSON1 reads ShellCheck's --format=json1 output.
func parseJSON1(out []byte) ([]Finding, error) {
	var parsed struct {
		Comments []struct {
			File    string `json:"file"`
			Line    int    `json:"line"`
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"comments"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, fmt.Errorf("ShellCheck's json1 output does not parse: %v", err)
	}
	findings := make([]Finding, 0, len(parsed.Comments))
	for _, c := range parsed.Comments {
		findings = append(findings, Finding{File: c.File, Line: c.Line, Code: c.Code, Message: c.Message})
	}
	return findings, nil
}

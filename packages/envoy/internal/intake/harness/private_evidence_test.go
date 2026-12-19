//go:build intake_harness && unix

package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type privateSource struct {
	Path  string   `json:"path"`
	Lines []string `json:"lines"`
}

type privateEvidence struct {
	Status            string           `json:"status"`
	DeliveryStatus    string           `json:"delivery_status"`
	DeliveryPass      *bool            `json:"delivery_pass"`
	DeliveryCondition string           `json:"delivery_condition,omitempty"`
	Controls          map[string]any   `json:"controls,omitempty"`
	Project           map[string]any   `json:"project,omitempty"`
	Publication       map[string]any   `json:"publication,omitempty"`
	PrivateSources    []privateSource  `json:"private_bucket_sources,omitempty"`
	Reads             []map[string]any `json:"reads,omitempty"`
	Subscriptions     []map[string]any `json:"subscriptions,omitempty"`
	ExportedLogs      []string         `json:"exported_logs,omitempty"`
	ProcessorBefore   string           `json:"-"`
}

// privateSourceEvidence scans non-test Go source under packages/envoy for
// references to the private-projects bucket, proving whether any listener or
// publisher surface beyond the baseline bucket constant and fault check exists.
func privateSourceEvidence(t testing.TB, module string) []privateSource {
	t.Helper()
	var found []privateSource
	err := filepath.WalkDir(module, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != module && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(data, []byte("PrivateProjectsBucket")) && !bytes.Contains(data, []byte("envoy_private_projects")) {
			return nil
		}
		rel, err := filepath.Rel(module, path)
		if err != nil {
			return err
		}
		var lines []string
		for i, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "PrivateProjectsBucket") || strings.Contains(line, "envoy_private_projects") {
				lines = append(lines, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(line)))
			}
		}
		found = append(found, privateSource{Path: filepath.ToSlash(rel), Lines: lines})
		return nil
	})
	if err != nil {
		t.Fatalf("scan module for private-projects bucket references: %v", err)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	return found
}

// privateExport writes only an explicit sanitized allowlist under
// <out>/private-evidence. Never export Stack.Dir, which holds NATS seed files,
// broker keys/state and token files.
func privateExport(t testing.TB, out string, stack *Stack, evidence *privateEvidence) {
	t.Helper()
	dir := filepath.Join(out, "private-evidence")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Errorf("create private evidence directory: %v", err)
		return
	}
	if t.Failed() {
		evidence.Status = "FAILED"
	}
	writeLog := func(name, content string) {
		if content == "" {
			content = "[not started]\n"
		} else if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Errorf("write sanitized log %s: %v", name, err)
			return
		}
		evidence.ExportedLogs = append(evidence.ExportedLogs, "private-evidence/"+name)
	}
	tailOf := func(program *Program) string {
		if program == nil {
			return ""
		}
		return program.LogTail(1000)
	}
	if stack != nil {
		writeLog("receiver.log", tailOf(stack.Receiver()))
		writeLog("processor-1.log", evidence.ProcessorBefore)
		writeLog("processor-2.log", tailOf(stack.Processor()))
		writeLog("dispatch.log", tailOf(stack.Dispatch()))
		for i := range 3 {
			var server *Program
			if i < len(stack.servers) {
				server = stack.Server(i)
			}
			writeLog(fmt.Sprintf("nats-%d.log", i), tailOf(server))
		}
	} else {
		for _, name := range []string{"receiver.log", "processor-1.log", "processor-2.log", "dispatch.log", "nats-0.log", "nats-1.log", "nats-2.log"} {
			writeLog(name, "")
		}
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(evidence); err != nil {
		t.Errorf("encode private evidence: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "observations.json"), encoded.Bytes(), 0o600); err != nil {
		t.Errorf("write private evidence observations: %v", err)
	}
}

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/proxyreplay"
)

// lockFixture records a successful .info response from upstream and caches Go's own
// encoding of it, whose bytes differ, as writeDiskStat's rewrite makes them. It
// returns the capture path, the cache root, the output path, the recorded .info
// row and the cached bytes.
func lockFixture(t *testing.T) (string, string, string, proxyreplay.Response, []byte) {
	t.Helper()
	body := []byte(`{"Version":"v1.2.3","Time":"2026-01-02T03:04:05Z","Origin":{"VCS":"git","URL":"https://example.org/module","Hash":"exact-origin","TagSum":"t1:tag-sum","RepoSum":"r1:repo-sum"}}` + "\n")
	cached := []byte(`{"Version":"v1.2.3","Time":"2026-01-02T03:04:05Z","Origin":{"VCS":"git","URL":"https://example.org/module","Hash":"exact-origin"}}`)
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	info := proxyreplay.Response{Path: "/module/@v/v1.2.3.info", Status: 200, ContentType: "application/json", SHA256: digest, File: "responses/" + digest}
	missing := info
	missing.Path, missing.Status = "/absent/@v/v1.2.3.info", 404
	module := info
	module.Path, module.File = "/module/@v/v1.2.3.mod", ""
	record := proxyreplay.Record{Upstream: "https://capture.example", Responses: []proxyreplay.Response{info, module, missing}}
	dir := t.TempDir()
	capturePath := filepath.Join(dir, "record.json")
	file, err := os.Create(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := proxyreplay.WriteRecord(file, record)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal(writeErr, closeErr)
	}
	cacheRoot := filepath.Join(dir, "cache")
	cacheFile := filepath.Join(cacheRoot, "module/@v/v1.2.3.info")
	if err := os.MkdirAll(filepath.Dir(cacheFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cacheFile, cached, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheRoot, "module/@v/v1.2.3.mod"), []byte("other suffix"), 0o644); err != nil {
		t.Fatal(err)
	}
	outputDir := filepath.Join(dir, "output")
	if err := os.Mkdir(outputDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return capturePath, cacheRoot, filepath.Join(outputDir, "info.lock"), info, cached
}

func TestInfoLockPublishesOnlyVerifiedSuccessfulInfoRows(t *testing.T) {
	t.Parallel()
	capturePath, cacheRoot, output, info, cached := lockFixture(t)
	if err := os.WriteFile(output, []byte("previous lock"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	rows, err := writeInfoLock(capturePath, cacheRoot, output, &stderr)
	if err != nil || rows != 1 || stderr.Len() != 0 {
		t.Fatalf("rows %d, error %v, stderr %q", rows, err, stderr.String())
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	record, err := proxyreplay.ReadRecord(bytes.NewReader(data))
	want := info
	want.File, want.SHA256 = "", fmt.Sprintf("%x", sha256.Sum256(cached))
	if want.SHA256 == info.SHA256 {
		t.Fatal("fixture: the cached bytes equal the recorded upstream body")
	}
	wantLock := proxyreplay.Record{Upstream: upstream, Responses: []proxyreplay.Response{want}}
	if err != nil || !reflect.DeepEqual(record, wantLock) {
		t.Fatalf("lock %#v, error %v, want %#v", record, err, wantLock)
	}
	var canonical bytes.Buffer
	if err := proxyreplay.WriteRecord(&canonical, wantLock); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, canonical.Bytes()) {
		t.Fatalf("lock bytes %q, want %q", data, canonical.Bytes())
	}
	got, err := os.ReadFile(filepath.Join(cacheRoot, "module/@v/v1.2.3.info"))
	if err != nil || !bytes.Equal(got, cached) {
		t.Fatalf("cached bytes changed: %q, %v", got, err)
	}
	entries, err := os.ReadDir(filepath.Dir(output))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(output) {
		t.Fatalf("publication left temporary files: %v, %v", entries, err)
	}
}

func TestInfoLockDoesNotReplaceOutputWhenVerificationFails(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"missing", "not regular", "extra info", "malformed record"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			capturePath, cacheRoot, output, info, _ := lockFixture(t)
			previous := []byte("previous lock\n")
			if err := os.WriteFile(output, previous, 0o644); err != nil {
				t.Fatal(err)
			}
			cacheFile := filepath.Join(cacheRoot, "module/@v/v1.2.3.info")
			want := info.Path
			var err error
			switch fault {
			case "missing":
				err = os.Remove(cacheFile)
			case "not regular":
				if err = os.Remove(cacheFile); err == nil {
					err = os.Mkdir(cacheFile, 0o755)
				}
			case "extra info":
				want = "/module/@v/v9.9.9.info"
				err = os.WriteFile(filepath.Join(cacheRoot, "module/@v/v9.9.9.info"), nil, 0o644)
			case "malformed record":
				want = capturePath
				err = os.WriteFile(capturePath, []byte("{}"), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			_, err = writeInfoLock(capturePath, cacheRoot, output, &stderr)
			if err == nil || !strings.Contains(err.Error()+stderr.String(), want) {
				t.Fatalf("publication error %v, stderr %q", err, stderr.String())
			}
			got, err := os.ReadFile(output)
			if err != nil || !bytes.Equal(got, previous) {
				t.Fatalf("failed verification replaced lock: %q, %v", got, err)
			}
			entries, err := os.ReadDir(filepath.Dir(output))
			if err != nil || len(entries) != 1 {
				t.Fatalf("failed verification left temporary files: %v, %v", entries, err)
			}
		})
	}
}

func TestRemoveScratchRemovesReadOnlyModuleDirectories(t *testing.T) {
	t.Parallel()
	scratch := filepath.Join(t.TempDir(), "scratch")
	module := filepath.Join(scratch, "module", "nested")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module example.org/module\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{module, filepath.Dir(module)} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeScratch(scratch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Fatalf("scratch remains: %v", err)
	}
}

func TestInfoLockRejectsInvalidArgumentsAndShowsHelp(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		args   []string
		status int
	}{
		{[]string{"--unknown"}, 2},
		{[]string{"one", "two"}, 2},
		{[]string{"--help"}, 0},
	} {
		var stdout, stderr bytes.Buffer
		status := execute(context.Background(), test.args, &stdout, &stderr)
		if status != test.status || !strings.Contains(stdout.String()+stderr.String(), "usage:") {
			t.Errorf("args %q: status %d, stdout %q, stderr %q", test.args, status, stdout.String(), stderr.String())
		}
	}
}

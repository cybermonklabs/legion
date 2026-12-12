package proxyreplay

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func writeVerifyFile(t *testing.T, root, path string, body []byte) string {
	t.Helper()
	name := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(path, "/")))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestVerifyTreeAcceptsMatchingBytesAndOtherSuffixes(t *testing.T) {
	t.Parallel()
	body := []byte("{\"Version\":\"v1.2.3\",\"Time\":\"2026-01-02T03:04:05Z\",\"Origin\":{\"Hash\":\"exact\"}}\r\n")
	response := responseFor("/example.org/!module/@v/v1.2.3.info", 200, "application/json", body)
	record := Record{Upstream: "https://proxy.example", Responses: []Response{response}}
	recordPath, root := replayTree(t, record, nil)
	writeVerifyFile(t, root, response.Path, body)
	writeVerifyFile(t, root, "/example.org/!module/@v/v1.2.3.mod", []byte("unlocked module bytes"))
	if err := VerifyTree(record, root, ".info"); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	status := ExecuteVerify([]string{"--record", recordPath, "--root", root, "--suffix", ".info"}, &stdout, &stderr)
	if status != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
	}
	got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(response.Path, "/"))))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("verification changed bytes: %q, %v", got, err)
	}
}

func TestVerifyTreeRejectsChangedMissingAndNonRegularFiles(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"changed byte", "missing", "directory"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			body := []byte("bound bytes")
			response := responseFor("/module/@v/v1.2.3.info", 200, "application/json", body)
			record := Record{Upstream: "https://proxy.example", Responses: []Response{response}}
			root := t.TempDir()
			switch fault {
			case "changed byte":
				writeVerifyFile(t, root, response.Path, []byte("Bound bytes"))
			case "directory":
				if err := os.MkdirAll(filepath.Join(root, "module/@v/v1.2.3.info"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			err := VerifyTree(record, root, ".info")
			if err == nil || !strings.Contains(err.Error(), response.Path) {
				t.Fatalf("verification error %v", err)
			}
		})
	}
}

func TestVerifyTreeRejectsUnrecordedFilesWithTheRequestedSuffix(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{".info", ".mod"} {
		t.Run(suffix, func(t *testing.T) {
			t.Parallel()
			body := []byte("bound bytes")
			response := responseFor("/module/@v/v1.2.3.info", 200, "application/json", body)
			record := Record{Upstream: "https://proxy.example", Responses: []Response{response}}
			root := t.TempDir()
			writeVerifyFile(t, root, response.Path, body)
			extra := "/other/@v/v1.0.0" + suffix
			writeVerifyFile(t, root, extra, nil)
			err := VerifyTree(record, root, suffix)
			if err == nil || !strings.Contains(err.Error(), extra) || !strings.Contains(err.Error(), "no record row") {
				t.Fatalf("verification error %v", err)
			}
		})
	}
}

func TestVerifyTreeRefusesNonSuccessfulAndMaterializedRows(t *testing.T) {
	t.Parallel()
	response := responseFor("/module/@v/v1.2.3.info", 200, "application/json", nil)
	for _, fault := range []string{"status", "file"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			row := response
			want := "status 404, want 200"
			if fault == "status" {
				row.Status = 404
			} else {
				row.File = "responses/" + row.SHA256
				want = "file must be empty"
			}
			record := Record{Upstream: "https://proxy.example", Responses: []Response{row}}
			err := VerifyTree(record, t.TempDir(), ".info")
			if err == nil || !strings.Contains(err.Error(), row.Path) || !strings.Contains(err.Error(), want) {
				t.Fatalf("verification error %v", err)
			}
		})
	}
}

func TestVerifyTreeCannotFollowSymlinksOutsideTheRoot(t *testing.T) {
	t.Parallel()
	for _, link := range []string{"file", "directory", "relative directory"} {
		t.Run(link, func(t *testing.T) {
			t.Parallel()
			body := []byte("bound bytes")
			response := responseFor("/module/@v/v1.2.3.info", 200, "application/json", body)
			record := Record{Upstream: "https://proxy.example", Responses: []Response{response}}
			parent := t.TempDir()
			root, outside := filepath.Join(parent, "root"), filepath.Join(parent, "outside")
			if err := os.Mkdir(root, 0o755); err != nil {
				t.Fatal(err)
			}
			outsideFile := writeVerifyFile(t, outside, "/@v/v1.2.3.info", body)
			name, target := filepath.Join(root, "module"), outside
			if link == "file" {
				name, target = filepath.Join(root, "module/@v/v1.2.3.info"), outsideFile
				if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
					t.Fatal(err)
				}
			} else if link == "relative directory" {
				target = "../outside"
			}
			if err := os.Symlink(target, name); err != nil {
				t.Fatal(err)
			}
			err := VerifyTree(record, root, ".info")
			if err == nil || !strings.Contains(err.Error(), response.Path) {
				t.Fatalf("outside bytes satisfied the lock: %v", err)
			}
		})
	}
}

func TestVerifyReportsAllTreeProblemsOnSeparatePrefixedLines(t *testing.T) {
	t.Parallel()
	body := []byte("bound bytes")
	a := responseFor("/b/@v/v1.0.0.info", 200, "", body)
	b := responseFor("/c/@v/v1.0.0.info", 200, "", body)
	recordPath, root := replayTree(t, Record{Upstream: "https://proxy.example", Responses: []Response{a, b}}, nil)
	writeVerifyFile(t, root, a.Path, []byte("Bound bytes"))
	extra := "/a/@v/v1.0.0.info"
	writeVerifyFile(t, root, extra, body)
	var stdout, stderr bytes.Buffer
	status := ExecuteVerify([]string{"--record", recordPath, "--root", root, "--suffix", ".info"}, &stdout, &stderr)
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if status != 1 || stdout.Len() != 0 || len(lines) != 3 {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
	}
	for i, path := range []string{extra, a.Path, b.Path} {
		if !strings.HasPrefix(lines[i], "proxy-verify: ") || !strings.Contains(lines[i], path) {
			t.Errorf("diagnostic %q does not name %s with the command prefix", lines[i], path)
		}
	}
}

func TestVerifyReportsAllRefusedRows(t *testing.T) {
	t.Parallel()
	a := responseFor("/a/@v/v1.0.0.info", 404, "", nil)
	b := responseFor("/b/@v/v1.0.0.info", 200, "", nil)
	b.File = "responses/" + b.SHA256
	err := VerifyTree(Record{Upstream: "https://proxy.example", Responses: []Response{a, b}}, t.TempDir(), ".info")
	if err == nil || !strings.Contains(err.Error(), a.Path) || !strings.Contains(err.Error(), b.Path) {
		t.Fatalf("verification error %v", err)
	}
}

func TestVerifyRejectsInvalidArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil,
		{"--unknown"},
		{"--record", "unused", "--root", "unused"},
		{"--record", "unused", "--root", "unused", "--suffix", ""},
		{"--record", "unused", "--suffix", ".info"},
		{"--root", "unused", "--suffix", ".info"},
		{"--record", "unused", "--root", "unused", "--suffix", ".info", "extra"},
	} {
		var stdout, stderr bytes.Buffer
		if status := ExecuteVerify(args, &stdout, &stderr); status != 2 || !strings.Contains(stderr.String(), "usage:") {
			t.Errorf("args %q: status %d, stderr %q", args, status, stderr.String())
		}
	}
}

func TestVerifyHelpExitsSuccessfully(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if status := ExecuteVerify([]string{"--help"}, &stdout, &stderr); status != 0 || !strings.Contains(stdout.String(), "usage:") || stderr.Len() != 0 {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
	}
}

func TestVerifyReportsRecordAndRootReadFailures(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"missing record", "malformed record", "missing root"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			response := responseFor("/module/@v/v1.2.3.info", 200, "", nil)
			recordPath, root := replayTree(t, Record{Upstream: "https://proxy.example", Responses: []Response{response}}, nil)
			want := recordPath
			switch fault {
			case "missing record":
				recordPath += ".missing"
				want = recordPath
			case "malformed record":
				if err := os.WriteFile(recordPath, []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "missing root":
				root += ".missing"
				want = root
			}
			var stdout, stderr bytes.Buffer
			status := ExecuteVerify([]string{"--record", recordPath, "--root", root, "--suffix", ".info"}, &stdout, &stderr)
			if status != 1 || !strings.HasPrefix(stderr.String(), "proxy-verify: ") || !strings.Contains(stderr.String(), want) {
				t.Fatalf("status %d, stderr %q", status, stderr.String())
			}
		})
	}
}

func TestVerifyTreeRefusesLockedAndUnlistedNonRegularEntriesWithoutBlocking(t *testing.T) {
	t.Parallel()
	for _, lock := range []string{"locked", "unlisted"} {
		for _, kind := range []string{"directory", "symlink to file", "symlink to directory", "fifo"} {
			t.Run(lock+"/"+kind, func(t *testing.T) {
				t.Parallel()
				body := []byte("bound bytes")
				response := responseFor("/module/@v/v1.2.3.info", 200, "", body)
				record := Record{Upstream: "https://proxy.example", Responses: []Response{response}}
				root := t.TempDir()
				path := response.Path
				if lock == "unlisted" {
					writeVerifyFile(t, root, response.Path, body)
					path = "/extra/@v/v1.0.0.info"
				}
				name := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(path, "/")))
				if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
					t.Fatal(err)
				}
				var err error
				switch kind {
				case "directory":
					err = os.Mkdir(name, 0o755)
				case "symlink to file":
					target := writeVerifyFile(t, root, "/payload", body)
					err = os.Symlink(target, name)
				case "symlink to directory":
					target := filepath.Join(root, "target")
					if err := os.Mkdir(target, 0o755); err != nil {
						t.Fatal(err)
					}
					err = os.Symlink(target, name)
				case "fifo":
					err = syscall.Mkfifo(name, 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- VerifyTree(record, root, ".info") }()
				select {
				case err = <-done:
				case <-testContext(t).Done():
					// Release an open blocked on a bare FIFO before failing the test.
					if kind == "fifo" {
						fd, openErr := syscall.Open(name, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
						if openErr == nil {
							t.Cleanup(func() { _ = syscall.Close(fd) })
						}
					}
					t.Fatal("verification blocked on a non-regular entry")
				}
				if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "not a regular file") {
					t.Fatalf("verification error %v", err)
				}
			})
		}
	}
}

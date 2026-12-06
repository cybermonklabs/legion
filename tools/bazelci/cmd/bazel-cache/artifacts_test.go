package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A writer failure must remain distinguishable from a checksum failure returned by the reader.
// A close failure still fails the upload when the reader has already refused the archive.
func TestLocalWriterSeparatesDiskAndArchiveErrors(t *testing.T) {
	disk := errors.New("disk write failed")
	closeErr := errors.New("disk close failed")
	for _, c := range []struct {
		name                        string
		readErr, writeErr, closeErr error
		short, local                bool
		want                        error
	}{
		{name: "write", writeErr: disk, local: true, want: disk},
		{name: "short write", short: true, local: true, want: io.ErrShortWrite},
		{name: "close", closeErr: closeErr, local: true, want: closeErr},
		{name: "checksum", readErr: zip.ErrChecksum, want: zip.ErrChecksum},
		{name: "checksum and close", readErr: zip.ErrChecksum, closeErr: closeErr, local: true, want: closeErr},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := io.Reader(strings.NewReader("archive bytes"))
			if c.readErr != nil {
				in = failedReader{c.readErr}
			}
			out := localWriter{failedOutput{writeErr: c.writeErr, closeErr: c.closeErr, short: c.short}}
			_, err := io.Copy(out, in)
			err = errors.Join(err, out.Close())
			var local localError
			if got := errors.As(err, &local); got != c.local || !errors.Is(err, c.want) {
				t.Fatalf("copy and close returned %v (local %v), want %v (local %v)", err, got, c.want, c.local)
			}
			if c.readErr != nil && !errors.Is(err, c.readErr) {
				t.Errorf("copy and close lost the reader's error %v: %v", c.readErr, err)
			}
		})
	}
}

type failedReader struct{ err error }

func (r failedReader) Read([]byte) (int, error) { return 0, r.err }

type failedOutput struct {
	writeErr, closeErr error
	short              bool
}

func (w failedOutput) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	if w.short {
		return len(p) - 1, nil
	}
	return len(p), nil
}

func (w failedOutput) Close() error { return w.closeErr }

// Failure to open or read the downloaded archive is local; malformed zip bytes are not.
func TestArchiveOpenErrorsAreLocal(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.zip")
	for _, src := range []string{missing, t.TempDir()} {
		_, extractErr := extract(src, t.TempDir(), extraction{})
		_, _, sizeErr := payloadBytes(src, maxRunBlobBytes)
		for _, err := range []error{extractErr, sizeErr} {
			var local localError
			if !errors.As(err, &local) {
				t.Errorf("opening %s returned %v, want a local failure", src, err)
			}
		}
	}
}

// The local marker must not turn format, checksum, path or duplicate-member refusals into
// retriable disk failures. The exclusive create keeps duplicate members from replacing a file.
func TestExtractKeepsArchiveRefusals(t *testing.T) {
	for _, c := range []struct {
		name     string
		names    []string
		checksum uint32
		want     error
		why      string
	}{
		{name: "format", want: zip.ErrFormat},
		{name: "checksum", names: []string{"file"}, checksum: 1, want: zip.ErrChecksum},
		{name: "duplicate", names: []string{"file", "file"}, checksum: crc32.ChecksumIEEE([]byte("bytes")), want: fs.ErrExist},
		{name: "path", names: []string{"../escape"}, why: "leaves the artifact"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			if len(c.names) != 0 {
				zw := zip.NewWriter(&buf)
				for _, name := range c.names {
					w, err := zw.CreateRaw(&zip.FileHeader{Name: name, Method: zip.Store, CRC32: c.checksum, CompressedSize64: 5, UncompressedSize64: 5})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := io.WriteString(w, "bytes"); err != nil {
						t.Fatal(err)
					}
				}
				if err := zw.Close(); err != nil {
					t.Fatal(err)
				}
			}
			src := filepath.Join(t.TempDir(), "archive.zip")
			if err := os.WriteFile(src, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := extract(src, t.TempDir(), extraction{})
			var local localError
			if err == nil || errors.As(err, &local) {
				t.Fatalf("extract returned %v, want a content refusal", err)
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Errorf("extract returned %v, want %v", err, c.want)
			}
			if !strings.Contains(err.Error(), c.why) {
				t.Errorf("extract returned %v, want %q", err, c.why)
			}
		})
	}
}

// A skipped member may be irrelevant rather than refused. Only non-empty refusal text reaches
// the caller, and that text has no required prefix.
func TestExtractCollectsOnlyRefusals(t *testing.T) {
	src := filepath.Join(t.TempDir(), "archive.zip")
	if err := os.WriteFile(src, zipWith(t, t.TempDir(), map[string]uint64{"keep": 11, "silent": 11, "named": 11}), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	refusals, err := extract(src, dst, extraction{skip: func(name string, _ uint64) (bool, string) {
		switch name {
		case "silent":
			return true, ""
		case "named":
			return true, "skipped named"
		default:
			return false, ""
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(refusals) != 1 || refusals[0] != "skipped named" {
		t.Errorf("extract returned refusals %q, want only %q", refusals, "skipped named")
	}
	for _, name := range []string{"silent", "named"} {
		if _, err := os.Stat(filepath.Join(dst, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the skipped member %s was written (%v)", name, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(dst, "keep")); err != nil || string(data) != "a few bytes" {
		t.Errorf("the kept member holds %q (%v), want its bytes", data, err)
	}
}

func TestPayloadSkipSeparatesIgnoredAndRefusedMembers(t *testing.T) {
	for _, c := range []struct {
		name          string
		size          uint64
		skip, refusal bool
	}{
		{name: "README", skip: true},
		{name: "invocation-id.txt", size: maxInvocationIDBytes},
		{name: "invocation-id.txt", size: maxInvocationIDBytes + 1, skip: true, refusal: true},
		{name: "bazel-new/ac/ab/hash", size: maxBlobBytes},
		{name: "bazel-new/cas/ab/hash", size: maxBlobBytes + 1, skip: true, refusal: true},
	} {
		skip, refusal := payloadSkip(c.name, c.size)
		if skip != c.skip || (refusal != "") != c.refusal {
			t.Errorf("payloadSkip(%q, %d) = (%v, %q), want skip %v and refusal %v", c.name, c.size, skip, refusal, c.skip, c.refusal)
		}
	}
}

package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestIsLocalClassifiesCauses(t *testing.T) {
	if isLocal(nil) || isLocal(zip.ErrFormat) {
		t.Fatal("success and ZIP format errors are not environment failures")
	}
	for _, c := range []struct {
		cause error
		local bool
	}{
		{syscall.ENOSPC, true}, {syscall.EDQUOT, true}, {syscall.EIO, true},
		{syscall.EROFS, true}, {syscall.EMFILE, true}, {syscall.ENFILE, true},
		{syscall.ENOMEM, true}, {syscall.EACCES, true}, {syscall.EPERM, true},
		{syscall.ENOTDIR, false}, {syscall.ENAMETOOLONG, false}, {syscall.EINVAL, false},
		{syscall.EEXIST, false}, {syscall.ELOOP, false}, {syscall.ENOENT, false},
		{syscall.EISDIR, false}, {errors.New("negative offset"), false},
	} {
		t.Run(c.cause.Error(), func(t *testing.T) {
			pathErr := &fs.PathError{Op: "read", Path: "artifact", Err: c.cause}
			for _, err := range []error{
				c.cause,
				fmt.Errorf("reading artifact: %w", pathErr),
				errors.Join(zip.ErrChecksum, fmt.Errorf("closing artifact: %w", pathErr)),
				errors.Join(&fs.PathError{Op: "open", Path: "member", Err: syscall.ENOTDIR}, pathErr),
			} {
				if got := isLocal(err); got != c.local {
					t.Errorf("classifying %v gave local %v, want %v", err, got, c.local)
				}
			}
		})
	}
}

// The reader's content error and the output's environment error must both survive extraction.
func TestExtractPreservesWriteAndCloseErrors(t *testing.T) {
	for _, c := range []struct {
		name               string
		checksum           uint32
		writeErr, closeErr error
	}{
		{name: "write", checksum: crc32.ChecksumIEEE([]byte("bytes")), writeErr: syscall.ENOSPC},
		{name: "close", checksum: crc32.ChecksumIEEE([]byte("bytes")), closeErr: syscall.EIO},
		{name: "checksum and close", checksum: 1, closeErr: syscall.EDQUOT},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "archive.zip")
			if err := os.WriteFile(src, memberArchive(t, []string{"file"}, c.checksum, false), 0o644); err != nil {
				t.Fatal(err)
			}
			create := createArtifactFile
			t.Cleanup(func() { createArtifactFile = create })
			createArtifactFile = func(dst string) (io.WriteCloser, error) {
				out, err := create(dst)
				return failedOutput{WriteCloser: out, writeErr: c.writeErr, closeErr: c.closeErr}, err
			}
			_, err := extract(src, t.TempDir(), extraction{})
			if !isLocal(err) {
				t.Fatalf("extract returned %v, want an environment failure", err)
			}
			for _, want := range []error{c.writeErr, c.closeErr} {
				if want != nil && !errors.Is(err, want) {
					t.Errorf("extract lost %v: %v", want, err)
				}
			}
			if c.checksum == 1 && !errors.Is(err, zip.ErrChecksum) {
				t.Errorf("extract lost the checksum refusal: %v", err)
			}
		})
	}
}

type failedOutput struct {
	io.WriteCloser
	writeErr, closeErr error
}

func (w failedOutput) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.WriteCloser.Write(p)
}

func (w failedOutput) Close() error {
	return errors.Join(w.WriteCloser.Close(), w.closeErr)
}

// An archive with no readable file at its path cannot supply artifact contents.
func TestArchiveOpenShapeErrorsAreRefusals(t *testing.T) {
	for _, src := range []string{filepath.Join(t.TempDir(), "missing.zip"), t.TempDir()} {
		_, extractErr := extract(src, t.TempDir(), extraction{})
		_, _, sizeErr := payloadBytes(src, maxRunBlobBytes)
		for _, err := range []error{extractErr, sizeErr} {
			if err == nil || isLocal(err) {
				t.Errorf("opening %s returned %v, want a content refusal", src, err)
			}
		}
	}
}

// Archive-controlled paths and offsets must not become retriable environment failures.
func TestExtractKeepsArchiveRefusals(t *testing.T) {
	for _, c := range []struct {
		name           string
		names          []string
		checksum       uint32
		negativeOffset bool
		want           error
	}{
		{name: "format", want: zip.ErrFormat},
		{name: "checksum", names: []string{"file"}, checksum: 1, want: zip.ErrChecksum},
		{name: "duplicate", names: []string{"file", "file"}},
		{name: "path", names: []string{"../escape"}},
		{name: "parent file", names: []string{"x", "x/y"}},
		{name: "child file first", names: []string{"x/y", "x"}},
		{name: "payload parent file", names: []string{"bazel-new/ac/ab", "bazel-new/ac/ab/h"}},
		{name: "long component", names: []string{strings.Repeat("x", 300)}},
		{name: "nul", names: []string{"x\x00y"}},
		{name: "negative zip64 offset", names: []string{"file"}, negativeOffset: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			checksum := c.checksum
			if checksum == 0 {
				checksum = crc32.ChecksumIEEE([]byte("bytes"))
			}
			src := filepath.Join(t.TempDir(), "archive.zip")
			if err := os.WriteFile(src, memberArchive(t, c.names, checksum, c.negativeOffset), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := extract(src, t.TempDir(), extraction{})
			if err == nil || isLocal(err) {
				t.Fatalf("extract returned %v, want a content refusal", err)
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Errorf("extract returned %v, want %v", err, c.want)
			}
		})
	}
}

// memberArchive writes ordered members, including paths a local filesystem cannot create.
// The ZIP64 case places an archive-controlled offset outside int64's positive range.
func memberArchive(t *testing.T, names []string, checksum uint32, negativeOffset bool) []byte {
	t.Helper()
	if len(names) == 0 {
		return nil
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range names {
		header := &zip.FileHeader{Name: name, Method: zip.Store, CRC32: checksum, CompressedSize64: 5, UncompressedSize64: 5}
		if negativeOffset {
			header.Extra = binary.LittleEndian.AppendUint16(nil, 1)
			header.Extra = binary.LittleEndian.AppendUint16(header.Extra, 8)
			header.Extra = binary.LittleEndian.AppendUint64(header.Extra, 1<<63)
		}
		w, err := zw.CreateRaw(header)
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
	if negativeOffset {
		central := bytes.Index(buf.Bytes(), []byte{'P', 'K', 1, 2})
		if central < 0 {
			t.Fatal("the fixture has no central directory")
		}
		binary.LittleEndian.PutUint32(buf.Bytes()[central+42:], ^uint32(0))
	}
	return buf.Bytes()
}

// A skipped member may be irrelevant rather than refused. Only non-empty refusal text reaches
// the caller.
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

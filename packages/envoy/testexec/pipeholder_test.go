package testexec_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// The holder marks its start, keeps stdout open without writing to it, and exits cleanly only
// after the release. A nonblocking read distinguishes an open, empty pipe (EAGAIN) from EOF
// without giving the child a span of real time to stay alive for.
func TestPipeHolderKeepsItsOutputOpenUntilReleased(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	t.Cleanup(func() { _ = testexec.ReleasePipeHolder(dir) })
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	stdout, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("make the holder's stdout pipe: %v", err)
	}
	defer stdout.Close()
	defer writer.Close()
	cmd := exec.CommandContext(ctx, "sh", "-c", testexec.PipeHolder, "sh", dir)
	cmd.Stdout = writer
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the pipe holder: %v", err)
	}
	answered := make(chan error, 1)
	go func() { answered <- cmd.Wait() }()
	if err := writer.Close(); err != nil {
		t.Fatalf("close the parent's copy of the pipe writer: %v", err)
	}
	mark := testexec.PipeHolderMark(dir)
	testwait.Eventually(t, "the pipe holder's start mark ("+mark+")", func() bool {
		select {
		case err := <-answered:
			t.Fatalf("the pipe holder exited before its release: %v", err)
		default:
		}
		_, err := os.Stat(mark)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read the pipe holder's start mark: %v", err)
		}
		return err == nil
	})
	fd := int(stdout.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatalf("make the holder's stdout read nonblocking: %v", err)
	}
	var data [1]byte
	if n, err := syscall.Read(fd, data[:]); !errors.Is(err, syscall.EAGAIN) {
		t.Fatalf("stdout before release = %d bytes, %v; want EAGAIN from an open, empty pipe", n, err)
	}

	if err := testexec.ReleasePipeHolder(dir); err != nil {
		t.Fatalf("release the pipe holder: %v", err)
	}
	release, err := os.Stat(filepath.Join(dir, "release"))
	if err != nil {
		t.Fatalf("read the release file: %v", err)
	}
	if release.Mode().Perm() != 0o600 || release.Size() != 0 {
		t.Errorf("release file = mode %04o, size %d; want mode 0600 and an empty file", release.Mode().Perm(), release.Size())
	}
	if err := testwait.Receive(t, "the pipe holder's clean exit after release", answered); err != nil {
		t.Fatalf("the pipe holder exited with %v, want no error", err)
	}
	if n, err := syscall.Read(fd, data[:]); n != 0 || err != nil {
		t.Errorf("stdout after release = %d bytes, %v; want EOF", n, err)
	}
}

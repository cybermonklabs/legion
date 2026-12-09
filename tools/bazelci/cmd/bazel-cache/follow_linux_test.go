//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

type nativeFollowRun struct {
	err            error
	stdout, marker []byte
}

type nativeFollowRig struct {
	ctx      context.Context
	cancel   context.CancelFunc
	path     string
	writer   *os.File
	control  *os.File
	producer *os.File
	follower *nativeFollower
	idle     chan int64
	finished chan struct{}
	result   nativeFollowRun // published by closing finished
}

func newNativeFollowRig(t *testing.T, initial []byte) *nativeFollowRig {
	t.Helper()
	ctx := t.Context()
	// This is only a hang guard. All synchronization below waits for notification,
	// callback, or temporary-EOF facts, never for elapsed time.
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		t.Cleanup(cancel)
	}
	ctx, cancel := context.WithCancel(ctx)
	r := &nativeFollowRig{ctx: ctx, cancel: cancel, path: filepath.Join(t.TempDir(), "events"), idle: make(chan int64), finished: make(chan struct{})}
	t.Cleanup(cancel)
	if err := os.WriteFile(r.path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	r.writer, err = os.OpenFile(r.path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.writer.Close() })
	r.control, r.producer, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.control.Close(); r.producer.Close() })
	r.follower, err = openNativeFollower(ctx, r.path, r.control)
	if err != nil {
		t.Fatal(err)
	}
	r.follower.waiting = func(offset int64) {
		select {
		case r.idle <- offset:
		case <-ctx.Done():
		}
	}
	return r
}

func (r *nativeFollowRig) start(t *testing.T, labels []string, onWrite func([]byte)) {
	t.Helper()
	go func() {
		var stdout, marker bytes.Buffer
		sink := nativeMarkerWriter(func(p []byte) (int, error) {
			n, err := marker.Write(p)
			if onWrite != nil {
				onWrite(p)
			}
			return n, err
		})
		err := readNativeFollow(r.ctx, r.follower, labels, "test", sink, &stdout, nil)
		r.follower.Close()
		r.result = nativeFollowRun{err, stdout.Bytes(), marker.Bytes()}
		close(r.finished)
	}()
	t.Cleanup(func() {
		r.cancel()
		<-r.finished // includes control-reader and cancellation-callback joins
	})
}

func (r *nativeFollowRig) awaitOffset(t *testing.T, want int64) {
	t.Helper()
	for {
		select {
		case offset := <-r.idle:
			if offset == want {
				return
			}
			if offset > want {
				t.Fatalf("read offset %d exceeds written bytes %d", offset, want)
			}
		case <-r.finished:
			t.Fatalf("follow ended before producer EOF at %d: %v, stdout %s", want, r.result.err, r.result.stdout)
		case <-r.ctx.Done():
			t.Fatalf("waiting for temporary EOF at %d: %v", want, r.ctx.Err())
		}
	}
}

func (r *nativeFollowRig) finish(t *testing.T) nativeFollowRun {
	t.Helper()
	for {
		select {
		case <-r.finished:
			return r.result
		case <-r.idle: // acknowledge any stale queued filesystem notification
		case <-r.ctx.Done():
			// Cancellation is an expected result in some rows. The goroutine must
			// return and join its owned resources, not wait for control stdin EOF.
			<-r.finished
			return r.result
		}
	}
}

func TestNativeFollowPreservesFramingAndCompletion(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"cold", "failure"} {
		t.Run(shape, func(t *testing.T) {
			t.Parallel()
			data := bytes.TrimSuffix(nativeFixture(t, shape), []byte("\n"))
			labels := []string{"//:pass_test", "//:gen"}
			if shape == "failure" {
				labels = []string{"//:fail_test"}
			}
			r := newNativeFollowRig(t, nil)
			r.start(t, labels, nil)
			r.awaitOffset(t, 0) // watch is installed before the first producer write
			written := 0
			for _, size := range []int{1, 7, 19, 103, 4093} {
				end := min(written+size, len(data))
				if _, err := r.writer.Write(data[written:end]); err != nil {
					t.Fatal(err)
				}
				written = end
				r.awaitOffset(t, int64(written))
			}
			if _, err := r.writer.Write(data[written:]); err != nil {
				t.Fatal(err)
			}
			r.awaitOffset(t, int64(len(data)))
			// Closing the data writer is NOT producer completion (IN_CLOSE_WRITE).
			if err := r.writer.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-r.finished:
				t.Fatalf("current EOF or data-writer close ended follow: %+v", r.result)
			default:
			}
			if err := r.producer.Close(); err != nil {
				t.Fatal(err)
			}
			got := r.finish(t)
			stream, err := bep.Read(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			want := nativeVerdicts(stream, nil, labels, "test")
			var report nativeReport
			if err := json.Unmarshal(got.stdout, &report); err != nil {
				t.Fatalf("final JSON %q: %v (reader %v)", got.stdout, err, got.err)
			}
			if got.err != nil || !reflect.DeepEqual(report, want) || bytes.Count(got.stdout, []byte("\n")) != 1 {
				t.Fatalf("follow differs from one-shot: reader %v, report %+v, want %+v", got.err, report, want)
			}
			records := nativeMarkerRecords(t, got.marker)
			wantRecords := 0
			if shape == "failure" {
				wantRecords = 1
			}
			if len(records) != wantRecords {
				t.Fatalf("marker records %+v for %s, want exactly %d", records, shape, wantRecords)
			}
		})
	}
	t.Run("final append concurrent with completion", func(t *testing.T) {
		t.Parallel()
		data := bytes.TrimSuffix(nativeFixture(t, "failure"), []byte("\n"))
		r := newNativeFollowRig(t, data[:len(data)/2])
		r.start(t, []string{"//:fail_test"}, nil)
		r.awaitOffset(t, int64(len(data)/2))
		if _, err := r.writer.Write(data[len(data)/2:]); err != nil {
			t.Fatal(err)
		}
		if err := r.producer.Close(); err != nil {
			t.Fatal(err)
		}
		got := r.finish(t)
		var report nativeReport
		if err := json.Unmarshal(got.stdout, &report); err != nil {
			t.Fatal(err)
		}
		if got.err != nil || report.Outcome != nativeFail || !report.Complete {
			t.Fatalf("lost concurrent final append: %+v, %v", report, got.err)
		}
	})
	t.Run("command flags and fresh marker", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		labels, path, marker := filepath.Join(dir, "labels"), filepath.Join(dir, "events"), filepath.Join(dir, "marker")
		if err := os.WriteFile(labels, []byte("//:fail_test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nativeFixture(t, "failure"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, extra := range [][]string{{"--follow"}, {"--failure-marker", marker}, {"--failure-marker", ""}, {"--follow", "--failure-marker", ""}} {
			var stdout, stderr bytes.Buffer
			args := append([]string{"verdict", "--requested", labels, path}, extra...)
			if status := execute(context.Background(), args, &stdout, &stderr); status != 2 || stdout.Len() != 0 {
				t.Fatalf("unpaired flags %v: status %d, stdout %q, stderr %q", extra, status, stdout.String(), stderr.String())
			}
		}
		control, producer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer control.Close()
		producer.Close()
		var stdout, stderr bytes.Buffer
		visibleOutput := nativeMarkerWriter(func(p []byte) (int, error) {
			records, err := os.ReadFile(marker)
			if err != nil || len(nativeMarkerRecords(t, records)) != 1 {
				t.Fatalf("stdout preceded the confirmed failure marker: %q, %v", records, err)
			}
			return stdout.Write(p)
		})
		root := newRoot(visibleOutput, &stderr)
		root.SetIn(control)
		root.SetArgs([]string{"verdict", "--requested", labels, "--follow", "--failure-marker", marker, path})
		status := commandStatus(root.ExecuteContext(t.Context()), &stderr)
		records, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		var report nativeReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if status != 0 || stderr.Len() != 0 || report.Outcome != nativeFail || len(nativeMarkerRecords(t, records)) != 1 {
			t.Fatalf("command: status %d, stdout %q, stderr %q, marker %q", status, stdout.String(), stderr.String(), records)
		}
		stdout.Reset()
		stderr.Reset()
		root = newRoot(&stdout, &stderr)
		root.SetIn(control)
		root.SetArgs([]string{"verdict", "--requested", labels, "--follow", "--failure-marker", marker, path})
		if status := commandStatus(root.ExecuteContext(t.Context()), &stderr); status != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "not empty") {
			t.Fatalf("reused marker: status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
		}
		retained, err := os.ReadFile(marker)
		if err != nil || !bytes.Equal(retained, records) {
			t.Fatalf("marker was truncated or cleared: %q, %v", retained, err)
		}
	})
	t.Run("startup failures are command errors", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		labels := filepath.Join(dir, "labels")
		if err := os.WriteFile(labels, []byte("//:pass_test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fifo := filepath.Join(dir, "fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{filepath.Join(dir, "absent"), dir, fifo} {
			var stdout, stderr bytes.Buffer
			args := []string{"verdict", "--requested", labels, "--follow", "--failure-marker", filepath.Join(t.TempDir(), "marker"), path}
			if status := execute(t.Context(), args, &stdout, &stderr); status != 1 || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("startup input %q: status %d, stdout %q, stderr %q", path, status, stdout.String(), stderr.String())
			}
		}
		var stdout, stderr bytes.Buffer
		args := []string{"verdict", "--requested", labels, "--follow", "--failure-marker", filepath.Join(dir, "absent", "marker"), testdata("bazel", "cold", "bep.json")}
		if status := execute(t.Context(), args, &stdout, &stderr); status != 1 || stdout.Len() != 0 {
			t.Fatalf("startup marker open: status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
		}
		// A successful empty marker open must never turn the evidence file into its sink.
		same := filepath.Join(dir, "same")
		if err := os.WriteFile(same, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		control, producer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer control.Close()
		defer producer.Close()
		stdout.Reset()
		stderr.Reset()
		root := newRoot(&stdout, &stderr)
		root.SetIn(control)
		root.SetArgs([]string{"verdict", "--requested", labels, "--follow", "--failure-marker", same, same})
		if status := commandStatus(root.ExecuteContext(t.Context()), &stderr); status != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "separate files") {
			t.Fatalf("marker aliases BEP: status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
		}
	})
}

// Two captured native failed events, the second with a distinct selected identity.
func nativeQueuedFailures(t *testing.T) ([]byte, []byte) {
	t.Helper()
	for _, line := range bytes.Split(nativeFixture(t, "failure"), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		if id := nativeID(e, "testResult"); id != nil {
			id["label"] = "//:later_test"
			second, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			return append(append([]byte{}, line...), '\n'), append(second, '\n')
		}
	}
	t.Fatal("captured failure has no result")
	return nil, nil
}

func TestNativeFollowStopsAtCancellation(t *testing.T) {
	t.Parallel()
	first, second := nativeQueuedFailures(t)
	t.Run("idle retains earlier failure and refuses later data", func(t *testing.T) {
		t.Parallel()
		r := newNativeFollowRig(t, first)
		r.start(t, []string{"//:fail_test", "//:later_test"}, nil)
		r.awaitOffset(t, int64(len(first)))
		r.cancel()
		if _, err := r.writer.Write(second); err != nil {
			t.Fatal(err)
		}
		got := r.finish(t)
		records := nativeMarkerRecords(t, got.marker)
		if !errors.Is(got.err, context.Canceled) || len(got.stdout) != 0 || len(records) != 1 || records[0].Label != "//:fail_test" {
			t.Fatalf("post-cutoff evidence/output: %+v, records %+v", got, records)
		}
		// The caller still owns its control fd after follow has joined and returned.
		if _, err := r.control.Stat(); err != nil {
			t.Fatalf("follow closed shared stdin: %v", err)
		}
	})
	t.Run("queued complete lines stop at callback entry", func(t *testing.T) {
		t.Parallel()
		data := append(append([]byte{}, first...), second...)
		if len(data) > 4096 {
			t.Fatal("queued-line fixture no longer fits the parser's initial bufio read")
		}
		r := newNativeFollowRig(t, data)
		r.start(t, []string{"//:fail_test", "//:later_test"}, func([]byte) { r.cancel() })
		got := r.finish(t)
		records := nativeMarkerRecords(t, got.marker)
		if !errors.Is(got.err, context.Canceled) || len(got.stdout) != 0 || len(records) != 1 || records[0].Label != "//:fail_test" {
			t.Fatalf("buffered event promoted after cancellation: %+v, records %+v", got, records)
		}
	})
	t.Run("already cancelled never classifies", func(t *testing.T) {
		t.Parallel()
		r := newNativeFollowRig(t, first)
		r.cancel()
		r.start(t, []string{"//:fail_test"}, nil)
		got := r.finish(t)
		if !errors.Is(got.err, context.Canceled) || len(got.stdout) != 0 || len(got.marker) != 0 {
			t.Fatalf("cancelled observer read native failure: %+v", got)
		}
	})
	t.Run("final JSON output gate checks cancellation", func(t *testing.T) {
		t.Parallel()
		stream, err := bep.Read(bytes.NewReader(nativeFixture(t, "failure")))
		if err != nil {
			t.Fatal(err)
		}
		report := nativeVerdicts(stream, nil, []string{"//:fail_test"}, "test")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var stdout bytes.Buffer
		if err := json.NewEncoder(nativeFollowOutput{ctx, &stdout}).Encode(report); err != nil {
			t.Fatal(err)
		}
		expected, err := json.Marshal(report)
		if err != nil || !bytes.Equal(stdout.Bytes(), append(expected, '\n')) {
			t.Fatalf("live output gate changed JSON: %q, %v", stdout.Bytes(), err)
		}
		stdout.Reset()
		cancel()
		if err := json.NewEncoder(nativeFollowOutput{ctx, &stdout}).Encode(report); !errors.Is(err, context.Canceled) || stdout.Len() != 0 {
			t.Fatalf("cancelled output gate wrote a verdict: %q, %v", stdout.Bytes(), err)
		}
	})
}

func TestNativeFollowRefusesFileInvalidation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"unlink", "move", "replace", "shrink", "overflow", "failure then unlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			initial := []byte("{\"id\":{\"progress\":{}}}\n")
			labels := []string{"//:pass_test"}
			if kind == "failure then unlink" {
				initial, _ = nativeQueuedFailures(t)
				labels = []string{"//:fail_test"}
			}
			r := newNativeFollowRig(t, initial)
			if kind == "overflow" {
				// Inject the exact kernel record at the nonblocking notification-read
				// seam, without depending on a machine's inotify queue-size limit.
				original := r.follower.readNotify
				injected := false
				r.follower.readNotify = func(p []byte) (int, error) {
					if !injected {
						injected = true
						clear(p[:syscall.SizeofInotifyEvent])
						binary.NativeEndian.PutUint32(p[:4], ^uint32(0))
						binary.NativeEndian.PutUint32(p[4:8], syscall.IN_Q_OVERFLOW)
						return syscall.SizeofInotifyEvent, nil
					}
					return original(p)
				}
			}
			r.start(t, labels, nil)
			if kind != "overflow" {
				r.awaitOffset(t, int64(len(initial)))
				var err error
				switch kind {
				case "unlink", "failure then unlink":
					err = os.Remove(r.path)
				case "move":
					err = os.Rename(r.path, r.path+".moved")
				case "replace":
					replacement := r.path + ".replacement"
					if err := os.WriteFile(replacement, nativeFixture(t, "cold"), 0o600); err != nil {
						t.Fatal(err)
					}
					err = os.Rename(replacement, r.path)
				case "shrink":
					err = r.writer.Truncate(0)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			got := r.finish(t)
			var report nativeReport
			if err := json.Unmarshal(got.stdout, &report); err != nil {
				t.Fatalf("invalidation JSON %q, reader %v: %v", got.stdout, got.err, err)
			}
			want := nativeIncomplete
			if kind == "failure then unlink" {
				want = nativeFail
				if len(nativeMarkerRecords(t, got.marker)) != 1 {
					t.Fatalf("invalidation lost earlier marker: %q", got.marker)
				}
			}
			if got.err != nil || report.Outcome != want || report.Complete || !strings.Contains(strings.Join(report.Reasons, "\n"), "BEP read:") {
				t.Fatalf("invalidation silently accepted/reopened: report %+v, error %v", report, got.err)
			}
			if kind == "overflow" && !strings.Contains(string(got.stdout), "queue overflow") {
				t.Fatalf("overflow was not explicit: %s", got.stdout)
			}
		})
	}
	t.Run("unrelated sibling and unchanged-file events keep a valid BEP", func(t *testing.T) {
		t.Parallel()
		data := nativeFixture(t, "cold")
		labels := []string{"//:pass_test", "//:gen"}
		half := len(data) / 2
		r := newNativeFollowRig(t, data[:half])
		r.start(t, labels, nil)
		r.awaitOffset(t, int64(half))
		// Every sibling name shares the BEP name's prefix, but none is the BEP entry.
		sibling, renamed, subdir := r.path+".sibling", r.path+".renamed", r.path+".d"
		for _, step := range []func() error{
			func() error { return os.WriteFile(sibling, data, 0o600) },
			func() error { return os.Rename(sibling, renamed) },
			func() error { return os.Remove(renamed) },
			func() error { return os.Mkdir(subdir, 0o700) },
			func() error { return os.Remove(subdir) },
			// Metadata change of the followed inode, whose path still names it.
			func() error { return os.Chmod(r.path, 0o640) },
		} {
			if err := step(); err != nil {
				t.Fatal(err)
			}
		}
		// Hard-link aliases are not benign here: under gVisor, unlinking an alias
		// removes the file watch even while the BEP path still names its original
		// inode. That real watch loss must be incomplete, as the rows below require.
		if _, err := r.writer.Write(data[half:]); err != nil {
			t.Fatal(err)
		}
		r.awaitOffset(t, int64(len(data)))
		if err := r.producer.Close(); err != nil {
			t.Fatal(err)
		}
		got := r.finish(t)
		stream, err := bep.Read(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		want := nativeVerdicts(stream, nil, labels, "test")
		var report nativeReport
		if err := json.Unmarshal(got.stdout, &report); err != nil {
			t.Fatalf("final JSON %q, reader %v: %v", got.stdout, got.err, err)
		}
		if got.err != nil || !reflect.DeepEqual(report, want) || report.Outcome != nativePass || !report.Complete || len(got.marker) != 0 {
			t.Fatalf("unrelated directory activity invalidated BEP: report %+v, error %v, marker %q", report, got.err, got.marker)
		}
	})
	for _, which := range []string{"file", "directory"} {
		for _, earlierFailure := range []bool{false, true} {
			name := which + " watch removal"
			if earlierFailure {
				name += " preserves earlier failure"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				initial := []byte("{\"id\":{\"progress\":{}}}\n")
				labels := []string{"//:pass_test"}
				if earlierFailure {
					initial, _ = nativeQueuedFailures(t)
					labels = []string{"//:fail_test"}
				}
				r := newNativeFollowRig(t, initial)
				r.start(t, labels, nil)
				r.awaitOffset(t, int64(len(initial)))
				wd := r.follower.fileWatch
				if which == "directory" {
					wd = r.follower.dirWatch
				}
				raw, err := r.follower.notify.SyscallConn()
				if err != nil {
					t.Fatal(err)
				}
				// Do not call notify.Fd(): it changes the owned pollable fd to
				// blocking mode. Remove the actual watch without changing its mode.
				var removeErr error
				if err := raw.Control(func(fd uintptr) {
					_, removeErr = syscall.InotifyRmWatch(int(fd), uint32(wd))
				}); err != nil {
					t.Fatal(err)
				}
				if removeErr != nil {
					t.Fatal(removeErr)
				}
				// Control stdin remains open. IN_IGNORED must itself wake and end
				// observation, never rearm the watch or wait for producer completion.
				got := r.finish(t)
				var report nativeReport
				if err := json.Unmarshal(got.stdout, &report); err != nil {
					t.Fatalf("watch-removal JSON %q, reader %v: %v", got.stdout, got.err, err)
				}
				wantOutcome, wantRecords := nativeIncomplete, 0
				if earlierFailure {
					wantOutcome, wantRecords = nativeFail, 1
				}
				records := nativeMarkerRecords(t, got.marker)
				if got.err != nil || report.Outcome != wantOutcome || report.Complete || len(records) != wantRecords ||
					!strings.Contains(strings.Join(report.Reasons, "\n"), "BEP read: BEP "+which) ||
					!strings.Contains(strings.Join(report.Reasons, "\n"), "lost its watch") {
					t.Fatalf("lost watch was not explicit incomplete evidence: report %+v, reader %v, records %+v", report, got.err, records)
				}
				if earlierFailure && (records[0].Label != "//:fail_test" || records[0].Event != 0 || !strings.Contains(strings.Join(records[0].Reasons, "\n"), "reports FAILED")) {
					t.Fatalf("watch removal lost the first native failure: %+v", records[0])
				}
			})
		}
	}
}

func TestNativeFollowBuildCommandFlag(t *testing.T) {
	t.Parallel()
	for _, success := range []bool{true, false} {
		name := "pass"
		if !success {
			name = "failed build"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			requested, events, marker := filepath.Join(dir, "requested"), filepath.Join(dir, "events"), filepath.Join(dir, "marker")
			if err := os.WriteFile(requested, []byte("//:pass_test\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(events, nativeCompileOnlyStream(t, success), 0o600); err != nil {
				t.Fatal(err)
			}
			control, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			defer control.Close()
			want, wantRecords := nativePass, 0
			if !success {
				want, wantRecords = nativeFail, 1
			}
			var stdout, stderr bytes.Buffer
			output := nativeMarkerWriter(func(p []byte) (int, error) {
				data, err := os.ReadFile(marker)
				if err != nil || len(nativeMarkerRecords(t, data)) != wantRecords {
					t.Fatalf("output preceded the native marker: %q, %v", data, err)
				}
				return stdout.Write(p)
			})
			root := newRoot(output, &stderr)
			root.SetIn(control)
			root.SetArgs([]string{"verdict", "--command", "build", "--requested", requested, "--follow", "--failure-marker", marker, events})
			status := commandStatus(root.ExecuteContext(t.Context()), &stderr)
			var report nativeReport
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
				t.Fatalf("invalid final JSON %q: %v", stdout.String(), err)
			}
			if status != 0 || stderr.Len() != 0 || report.Outcome != want || !report.Complete {
				t.Fatalf("build follow: status %d, stdout %q, stderr %q; want complete %s", status, stdout.String(), stderr.String(), want)
			}
		})
	}
}

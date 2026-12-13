package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func followReader(t *testing.T) string {
	t.Helper()
	path := os.Getenv("PREPUSH_TEST_BAZEL_CACHE")
	if path == "" {
		path = "../bazel-cache/bazel-cache_/bazel-cache"
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(absolute); err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("native follower executable is required: set PREPUSH_TEST_BAZEL_CACHE (%s)", absolute)
	}
	return absolute
}

const followProducer = `import ctypes,json,os,select,signal,sys,time
from pathlib import Path
path, fixture, marker, mode, ready = sys.argv[1:]
path, marker = Path(path), Path(marker)
watch = None
if mode == 'marker':
    libc=ctypes.CDLL(None,use_errno=True)
    watch=libc.inotify_init1(os.O_NONBLOCK|os.O_CLOEXEC)
    assert watch >= 0
    assert libc.inotify_add_watch(watch,os.fsencode(marker.parent),0x2|0x8|0x80|0x100) >= 0
if mode == 'replace':
    path.unlink()
    path.write_bytes(Path(fixture).read_bytes())
else:
    with path.open('ab',buffering=0) as output:
        output.write(Path(fixture).read_bytes())
if mode in ('marker','reader'):
    if mode == 'marker':
        deadline=time.monotonic()+10
        while not marker.exists() or not marker.stat().st_size:
            left=deadline-time.monotonic()
            assert left > 0 and select.select([watch],[],[],left)[0], 'no live failure record'
            os.read(watch,65536)
        os.close(watch)
    else:
        descriptor=os.open(ready,os.O_RDONLY|os.O_NONBLOCK)
        assert select.select([descriptor],[],[],10)[0], 'the native follower did not finish'
        assert os.read(descriptor,64).strip() == b'3', 'the actual native follower did not return unrecordable failure'
        os.close(descriptor)
    signal.pthread_sigmask(signal.SIG_BLOCK,{signal.SIGTERM})
    os.kill(os.getppid(),signal.SIGTERM)
    assert signal.sigtimedwait({signal.SIGTERM},10), 'producer was not ended by its owner'
`

func followFixture(t *testing.T, ctx context.Context, dir, recoveryDir, mode string, fullMarker bool) (int, error) {
	t.Helper()
	reader := followReader(t)
	fixture, err := filepath.Abs("../../testdata/bazel/failure/bep.json")
	if err != nil {
		t.Fatal(err)
	}
	requested := "//:fail_test\n"
	if mode == "replace" {
		fixture = filepath.Join(filepath.Dir(filepath.Dir(fixture)), "cold", "bep.json")
		requested = "//:pass_test\n"
	}
	labels := filepath.Join(dir, "targets.txt")
	if err := os.WriteFile(labels, []byte(requested), 0o644); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(dir, "reader-ready")
	if fullMarker {
		// The real native follower, not a fake exit3 program, encounters /dev/full. Its
		// exact status reaches the owner even when neither failure-marker nor verdict can publish.
		wrapper := filepath.Join(dir, "reader")
		body := "#!/usr/bin/env bash\nargs=()\nwhile [ \"$#\" -gt 0 ]; do\n" +
			" if [ \"$1\" = --failure-marker ]; then args+=(\"$1\" /dev/full); shift 2; else args+=(\"$1\"); shift; fi\ndone\n" +
			"\"$ACTUAL_NATIVE_READER\" \"${args[@]}\"\nstatus=$?\n" +
			"if [ -n \"${FOLLOW_READY:-}\" ]; then printf '%s\\n' \"$status\" > \"$FOLLOW_READY\"; fi\nexit \"$status\"\n"
		if err := os.WriteFile(wrapper, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if mode == "reader" {
			if out, err := exec.Command("mkfifo", ready).CombinedOutput(); err != nil {
				t.Fatalf("mkfifo: %v: %s", err, out)
			}
		}
		reader = wrapper
	}
	producer := exec.Command("python3", "-c", followProducer, filepath.Join(dir, "bep.json"), fixture, filepath.Join(dir, "native-failures"), mode, ready)
	producer.Stdout, producer.Stderr = io.Discard, os.Stderr
	producer.Env = os.Environ()
	// The reader inherits the test environment. The named subprocess keeps these values local.
	if fullMarker {
		t.Setenv("ACTUAL_NATIVE_READER", followReader(t))
		if mode == "reader" {
			t.Setenv("FOLLOW_READY", ready)
		}
	}
	return followGroup(ctx, producer, reader, group{Command: "test", Labels: []string{"//:fail_test"}}, filepath.Join(dir, "bep.json"), labels, dir, recoveryDir, io.Discard)
}

func TestRunFollowKeepsNativeFailureAndVerdictWritePrecedence(t *testing.T) {
	for _, fullMarker := range []bool{false, true} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "verdict.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		state, err := followFixture(t, context.Background(), dir, dir, "complete", fullMarker)
		if state != 1 || err == nil {
			t.Fatalf("failure with unwriteable verdict (full marker=%v): state=%d err=%v", fullMarker, state, err)
		}
		if fullMarker && !strings.Contains(err.Error(), "exit 3") {
			t.Fatalf("unrecordable failure lost its direct native follower status: %v", err)
		}
	}
}

func TestRunFollowResetsStaleEvidenceBeforeTheProducer(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"bep.json", "native-failures", "verdict.json", "execution-log.binpb.zst", "profile.json.gz"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("stale native failure\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fixture, err := filepath.Abs("../../testdata/bazel/cold/bep.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHARD_NATIVE_FIXTURE", fixture)
	t.Setenv("GRAPH_AUDIT_RECORDS", "/caller/records")
	t.Setenv("GRAPH_AUDIT_HEAD", "caller-head")
	producer := filepath.Join(t.TempDir(), "bazel")
	body := "#!/bin/sh\n[ -z \"${GRAPH_AUDIT_RECORDS+x}\" ] && [ -z \"${GRAPH_AUDIT_HEAD+x}\" ] || exit 90\nfor arg; do case \"$arg\" in --build_event_json_file=*) bep=${arg#*=};; esac; done\ncat \"$SHARD_NATIVE_FIXTURE\" >> \"$bep\"\n"
	if err := os.WriteFile(producer, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	state, err := executeGroup(context.Background(), &shardPlan{Head: testHead}, entry{Entry: "fixture-1"},
		group{Command: "test", Labels: []string{"//:pass_test"}}, "digest", t.TempDir(), dir, dir, producer, followReader(t),
		os.Environ(), false, true, io.Discard, io.Discard)
	if state != 0 || err != nil {
		t.Fatalf("stale evidence contaminated the fresh native invocation: state=%d err=%v", state, err)
	}
	if marker, err := os.ReadFile(filepath.Join(dir, "native-failures")); err != nil || len(marker) != 0 {
		t.Fatalf("failure marker was not fresh: %q %v", marker, err)
	}
	for _, name := range []string{"execution-log.binpb.zst", "profile.json.gz"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("stale %s survived reset: %v", name, err)
		}
	}
}

func TestRunFollowRefusesInodeReplacement(t *testing.T) {
	dir := t.TempDir()
	state, err := followFixture(t, context.Background(), dir, dir, "replace", false)
	// Even if the producer replaces the path before the follower opens it, the runner's held
	// original inode prevents a replacement's passing bytes from becoming a passing invocation.
	if state == 0 || err == nil {
		t.Fatalf("replaced BEP became a pass: state=%d err=%v", state, err)
	}
}

func TestRunFollowNestedInvocationsKeepThePushRecoveryRecord(t *testing.T) {
	root := t.TempDir()
	var first os.FileInfo
	for _, mode := range []string{"complete", "replace"} {
		dir := filepath.Join(root, mode)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		state, err := followFixture(t, context.Background(), dir, root, mode, false)
		if mode == "complete" && (state != 1 || err != nil) || mode == "replace" && state != statusIncomplete {
			t.Fatalf("%s invocation: state=%d err=%v", mode, state, err)
		}
		recovery := filepath.Join(root, "native-failures")
		info, err := os.Stat(recovery)
		if err != nil || info.Size() == 0 {
			t.Fatalf("push recovery point holds no native failure: %v", err)
		}
		if first == nil {
			invocation, err := os.Stat(filepath.Join(dir, "native-failures"))
			if err != nil || !os.SameFile(info, invocation) {
				t.Fatalf("push recovery point is not the native follower's live sink: %v", err)
			}
			first = info
		} else if !os.SameFile(first, info) {
			t.Fatal("later incomplete invocation replaced the known failure's recovery record")
		}
	}
}

func TestRunFollowSignalChild(t *testing.T) {
	mode := os.Getenv("BAZEL_SHARDS_SIGNAL_CHILD")
	if mode == "" {
		return
	}
	ctx, stop := executionContext(true)
	defer stop()
	dir := os.Getenv("BAZEL_SHARDS_SIGNAL_DIR")
	state, _ := followFixture(t, ctx, dir, dir, mode, mode == "reader")
	os.Exit(state)
}

func TestRunFollowCancellationRetainsRecordedAndUnrecordableFailures(t *testing.T) {
	if os.Getenv("BAZEL_SHARDS_SIGNAL_CHILD") != "" {
		t.Fatal("a signal helper must not start another copy")
	}
	reader := followReader(t)
	for _, mode := range []string{"marker", "reader"} {
		t.Run(mode, func(t *testing.T) {
			command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunFollowSignalChild$")
			command.Env = append(os.Environ(), "BAZEL_SHARDS_SIGNAL_CHILD="+mode, "BAZEL_SHARDS_SIGNAL_DIR="+t.TempDir(), "PREPUSH_TEST_BAZEL_CACHE="+reader)
			out, err := command.CombinedOutput()
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 1 {
				t.Fatalf("cancelled owner lost known native failure (%s): %v\n%s", mode, err, out)
			}
		})
	}
}

func TestRunLocalCacheRestoreCannotEscapeOrOverlapRunnerTemp(t *testing.T) {
	root := t.TempDir()
	runnerTemp := filepath.Join(root, "runner-temp")
	if err := os.Mkdir(runnerTemp, 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(runnerTemp, "go-build")
	call := localInvocation{Env: map[string]string{"GOCACHE": inside}, CacheRestorePaths: []string{inside}}
	if _, err := call.environment(group{}, runnerTemp); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(inside); err != nil || link != filepath.Join(root, "go-caches/go-build") {
		t.Fatalf("unchanged CI path has no owned persistent backing: %q %v", link, err)
	}
	call.Env["GOCACHE"] = filepath.Join(inside, "nested")
	call.CacheRestorePaths = []string{call.Env["GOCACHE"]}
	if _, err := call.environment(group{}, runnerTemp); err == nil {
		t.Fatal("overlapping restored Go caches passed")
	}
	outside := filepath.Join(root, "runner-temp-outside")
	call.Env["GOCACHE"], call.CacheRestorePaths = outside, []string{outside}
	if _, err := call.environment(group{}, runnerTemp); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatalf("outside restore was modified: %v", err)
	}
}

func TestRunLocalRejectsBatchOutputBaseConflicts(t *testing.T) {
	for _, flag := range []string{"--batch", "--nobatch", "--output_base=/another/base", "--output_base"} {
		call := localInvocation{Env: map[string]string{"PATH": "/usr/bin:/bin"}}
		if _, err := call.environment(group{StartupFlags: []string{flag}}, t.TempDir()); err == nil {
			t.Fatalf("catalog startup flag %s overrode the consumer's one batch output base", flag)
		}
	}
}

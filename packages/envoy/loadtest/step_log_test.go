package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gzipText(t *testing.T, texts ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	for _, text := range texts {
		w := gzip.NewWriter(&b)
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

func podLogText() (beforeStop, atStop string) {
	at := func(d time.Duration) string { return winStart.Add(d).Format(time.RFC3339Nano) }
	var b strings.Builder
	fmt.Fprintf(&b, "time=%s level=INFO msg=\"dispatch: display tree fill began\" version=7 rows_left=90\n", at(-time.Hour))
	fmt.Fprintf(&b, "time=%s level=INFO msg=\"dispatch: display tree fill\" version=7 rows=90 seconds=9 finished=true\n", at(-time.Minute))
	for i := range 200 {
		fmt.Fprintf(&b, "time=%s level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/issues/{key} path=/api/v1/issues/FIXT-%d "+
			"caller_kind=shared-token user_agent=\"x y\" status=200 elapsed_ms=%d bytes=%d db_ms=%d db_calls=13\n", at(time.Duration(i)*time.Second), i, i, i*100, i%7)
	}
	fmt.Fprintf(&b, "time=%s level=INFO msg=\"dispatch: request\" method=GET route=%q status=200 elapsed_ms=3 bytes=4321 db_ms=2\n", at(time.Second), artifactsRoutePattern)
	fmt.Fprintf(&b, "time=%s level=INFO msg=\"dispatch: document compaction sweep\" candidates=5 compacted=3 rows_deleted=40 left_to_queue=1 forgotten=1\n", at(time.Minute))
	fmt.Fprintf(&b, "time=%s level=INFO msg=\"dispatch outbox: sent batch\" instance=a first_id=1 last_id=9 sent=9 published=9\n", at(2*time.Minute))
	beforeStop = b.String()
	stop := at(20 * time.Minute)
	atStop = fmt.Sprintf("time=%s level=WARN msg=\"dispatch: live delivery unstamped\" total=4\n", stop) +
		fmt.Sprintf("time=%s level=INFO msg=\"dispatch: final metrics envoy_dispatch_outbox_oldest_unsent_seconds 2\"\n", stop) +
		fmt.Sprintf("time=%s level=INFO msg=\"dispatch: final metrics end\" lines=1 complete=true\n", stop)
	return beforeStop, atStop
}

func judgeInputOfPodLog(t *testing.T, log []byte) ([]byte, judgeInputJSON) {
	t.Helper()
	dir := judgeInputFixture(t)
	record := judgeProcessRecord{Address: finalSettingAddress, Pod: "pod", FinalLog: "final-metrics-pod.log", Ended: true,
		Scrapes: []processScrape{issueReadScrape(0, 100), issueReadScrape(1, 200)}}
	writeJudgeStepJSON(t, dir, judgeProcessesFile, record)
	if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod.log"), log, 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	b, err := os.ReadFile(filepath.Join(dir, judgeInputFile))
	if err != nil {
		t.Fatal(err)
	}
	return b, j
}

func TestJudgeInputReadsACompressedPodLogAsItsText(t *testing.T) {
	t.Parallel()
	before, atStop := podLogText()
	want, j := judgeInputOfPodLog(t, []byte(before+atStop))
	if len(j.RequestLineP95) == 0 || j.ArtifactsLargestBytes == nil || j.Background.CompactionSweep == nil || len(j.Background.CompactionSweep.Passes) != 1 {
		t.Fatalf("the text log's judge input lacks a reading of the pod's log, so an equal one would show nothing: %s", want)
	}
	if got, _ := judgeInputOfPodLog(t, []byte(before)); bytes.Equal(got, want) {
		t.Fatal("the log without its final metrics lines gives the same judge input, so an equal one would show nothing of them")
	}
	got, _ := judgeInputOfPodLog(t, gzipText(t, before, atStop))
	gotLines, wantLines := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	for i := range min(len(gotLines), len(wantLines)) {
		if gotLines[i] != wantLines[i] {
			t.Fatalf("the compressed log's judge input differs from the text's at line %d: %s, want %s", i+1, gotLines[i], wantLines[i])
		}
	}
	if len(gotLines) != len(wantLines) {
		t.Errorf("the compressed log's judge input has %d lines, the text's %d", len(gotLines), len(wantLines))
	}
}

func TestJudgeInputRefusesACompressedPodLogCutOff(t *testing.T) {
	t.Parallel()
	before, atStop := podLogText()
	whole := gzipText(t, before, atStop)
	for _, cut := range []int{1, 20, len(whole) / 2, len(whole) - 5} {
		dir := judgeInputFixture(t)
		if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod.log"), whole[:len(whole)-cut], 0o600); err != nil {
			t.Fatal(err)
		}
		err := runJudgeInput([]string{"-step", dir})
		if err == nil || !strings.Contains(err.Error(), "final-metrics-pod.log") || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("a compressed log short of its last %d bytes gave the error %v, want one that names the log and its unexpected end", cut, err)
		}
	}
}

func TestTheSizingReadsTheBootLineOfACompressedPodLog(t *testing.T) {
	t.Parallel()
	const boot = `time=2026-12-01T11:50:00Z level=INFO msg="dispatch: roles" roles=all shared=32 rooms=4 connections=87` + "\n"
	path := filepath.Join(t.TempDir(), "final-metrics-pod.log")
	write := func(log []byte) {
		t.Helper()
		if err := os.WriteFile(path, log, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(gzipText(t, boot))
	if connections, sizes, found, err := readRolesBootLine(path); err != nil || !found || connections != 87 || sizes["shared"] != 32 {
		t.Errorf("the boot line reads as %d connections, sizes %v, found %t and the error %v, want 87 and the shared pool's 32", connections, sizes, found, err)
	}
	whole := gzipText(t, strings.Repeat("another line\n", 9))
	write(whole[:len(whole)-1])
	if _, _, _, err := readRolesBootLine(path); !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "final-metrics-pod.log") {
		t.Errorf("a log cut before any boot line gave the error %v, want one that names the log and its unexpected end", err)
	}
}

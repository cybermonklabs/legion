package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func restartPod(name, uid string, restarts int) kubePod {
	var pod kubePod
	pod.Metadata.Name, pod.Metadata.UID = name, uid
	pod.Status.ContainerStatuses = []kubeContainerStatus{{Name: cgroupDispatchContainer, RestartCount: restarts}}
	return pod
}

func TestDeletedPodsUseOnlyMatchingTerminalWatchEvidence(t *testing.T) {
	t.Parallel()
	ws, we := winStart, winStart.Add(time.Hour)
	api := restartPod("api-a", "api-old", 1)
	worker := restartPod("worker-a", "worker", 0)
	start := kubePodList{Items: []kubePod{api, worker}}
	start.Metadata.ResourceVersion = "100"
	end := kubePodList{Items: []kubePod{worker}}
	record := func() podDeletionRecord {
		return podDeletionRecord{ResourceVersion: "100", Complete: true, Events: []podDeletionEvent{{
			At: ws.Add(time.Minute), Type: "DELETED", Object: restartPod("api-a", "api-old", 1),
		}}}
	}
	for _, c := range []struct {
		name   string
		change func(*podDeletionRecord)
		want   measureState
	}{
		{"terminal zero delta", func(*podDeletionRecord) {}, measurePass},
		{"restart before deletion", func(r *podDeletionRecord) { r.Events[0].Object.Status.ContainerStatuses[0].RestartCount = 2 }, measureFail},
		{"wrong UID", func(r *podDeletionRecord) { r.Events[0].Object.Metadata.UID = "other" }, measureUnmeasured},
		{"missing UID", func(r *podDeletionRecord) { r.Events[0].Object.Metadata.UID = "" }, measureUnmeasured},
		{"wrong name", func(r *podDeletionRecord) { r.Events[0].Object.Metadata.Name = "other" }, measureUnmeasured},
		{"before window", func(r *podDeletionRecord) { r.Events[0].At = ws.Add(-time.Nanosecond) }, measureUnmeasured},
		{"at window end", func(r *podDeletionRecord) { r.Events[0].At = we }, measureUnmeasured},
		{"not a deletion", func(r *podDeletionRecord) { r.Events[0].Type = "MODIFIED" }, measureUnmeasured},
		{"wrong resource version", func(r *podDeletionRecord) { r.ResourceVersion = "99" }, measureUnmeasured},
		{"failed watcher", func(r *podDeletionRecord) { r.Complete, r.Error = false, "watch failed" }, measureUnmeasured},
		{"missing container status", func(r *podDeletionRecord) { r.Events[0].Object.Status.ContainerStatuses = nil }, measureUnmeasured},
		{"decreasing restart count", func(r *podDeletionRecord) { r.Events[0].Object.Status.ContainerStatuses[0].RestartCount = 0 }, measureUnmeasured},
		{"partial watcher with positive restart", func(r *podDeletionRecord) {
			r.Complete = false
			r.Events[0].Object.Status.ContainerStatuses[0].RestartCount = 2
		}, measureFail},
	} {
		t.Run(c.name, func(t *testing.T) {
			step := t.TempDir()
			watch := record()
			c.change(&watch)
			writeJudgeStepJSON(t, step, podsWindowStartFile, start)
			writeJudgeStepJSON(t, step, podsWindowEndFile, end)
			writeJudgeStepJSON(t, step, podsWindowDeletedFile, watch)
			got, err := readStepPodRestarts(step, ws, we)
			if err != nil {
				t.Fatal(err)
			}
			if m := got.measure(); m.State != c.want || !strings.Contains(m.Reason, podsWindowDeletedFile) {
				t.Errorf("restart verdict %+v, want %s naming terminal watch evidence", m, c.want)
			}
		})
	}
	for _, raw := range []string{"", `{"broken":`} {
		step := t.TempDir()
		writeJudgeStepJSON(t, step, podsWindowStartFile, start)
		writeJudgeStepJSON(t, step, podsWindowEndFile, end)
		if raw != "" {
			if err := os.WriteFile(filepath.Join(step, podsWindowDeletedFile), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := readStepPodRestarts(step, ws, we)
		if err != nil || got == nil || got.measure().State != measureUnmeasured {
			t.Fatalf("missing/unread watch gives %+v, %v; want unmeasured", got, err)
		}
	}
}

func TestReplacementPodDoesNotHideItsPredecessorsRestarts(t *testing.T) {
	t.Parallel()
	ws, we := winStart, winStart.Add(time.Hour)
	start := kubePodList{Items: []kubePod{restartPod("api-a", "old", 4)}}
	start.Metadata.ResourceVersion = "100"
	end := kubePodList{Items: []kubePod{restartPod("api-a", "new", 0)}}
	if got := podRestartsOf(start, end); len(got.Gone) != 1 || got.measure().State != measureUnmeasured {
		t.Fatalf("the replacement pod hid its predecessor: %+v", got)
	}
	// A replacement whose count reached its predecessor's is still another pod: its restarts are its
	// own, and its predecessor is gone, which a match by name alone would take for one pod.
	if got := podRestartsOf(kubePodList{Items: []kubePod{restartPod("api-a", "old", 1)}}, kubePodList{Items: []kubePod{restartPod("api-a", "new", 3)}}); got.Restarts != 3 || len(got.Gone) != 1 {
		t.Fatalf("a replacement at its predecessor's count gives %+v; want its own 3 restarts and its predecessor gone", got)
	}
	step := t.TempDir()
	writeJudgeStepJSON(t, step, podsWindowStartFile, start)
	writeJudgeStepJSON(t, step, podsWindowEndFile, end)
	writeJudgeStepJSON(t, step, podsWindowDeletedFile, podDeletionRecord{ResourceVersion: "100", Complete: true,
		Events: []podDeletionEvent{{At: ws.Add(time.Minute), Type: "DELETED", Object: restartPod("api-a", "old", 5)}}})
	got, err := readStepPodRestarts(step, ws, we)
	if err != nil || got == nil || got.Restarts != 1 || got.measure().State != measureFail || len(got.Gone) != 0 {
		t.Fatalf("terminal status with one restart gives %+v, %v; want a measured failure of one", got, err)
	}
}

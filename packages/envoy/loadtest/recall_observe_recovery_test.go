package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecallObserveIntervalsRemainNullableAfterEarlyFailure(t *testing.T) {
	for _, phase := range []string{"staging_build", "create_claim", "submit", "transfer", "readiness"} {
		t.Run(phase, func(t *testing.T) {
			r := observationTestRequest(t)
			f := observationTestFake(r)
			f.phaseError = phase
			dir := t.TempDir()
			_, err := recallObserve(context.Background(), dir, r, false, f, &bytes.Buffer{})
			if err == nil {
				t.Fatal("injected early failure succeeded")
			}
			data, err := os.ReadFile(filepath.Join(dir, "observation.json"))
			if err != nil {
				t.Fatal(err)
			}
			var value struct {
				Intervals map[string]struct {
					StartedAt *time.Time `json:"started_at"`
					EndedAt   *time.Time `json:"ended_at"`
					Status    string     `json:"status"`
				} `json:"intervals"`
			}
			if err := json.Unmarshal(data, &value); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"observation_work", "cooperative_stop", "escalation", "backend_confirmation"} {
				got := value.Intervals[name]
				if got.StartedAt != nil || got.EndedAt != nil || got.Status != "unobserved" {
					t.Fatalf("%s fabricated actual interval: %+v", name, got)
				}
			}
			if phase == "transfer" || phase == "readiness" || phase == "submit" {
				f.phaseError = ""
				f.terminal.Condition = "Lost"
				f.terminal.ExitStatus = nil
				f.source = map[string][]byte{"outcome/stderr": []byte("partial private setup")}
				before := len(f.calls)
				rec, err := recallObserve(context.Background(), dir, recallObserveRequest{}, true, f, &bytes.Buffer{})
				var status exitStatusError
				if !errors.As(err, &status) || status.status != 5 || rec.HostResumePermitted || !rec.EvidenceAbsent {
					t.Fatalf("loss: %+v %v", rec, err)
				}
				for _, call := range f.calls[before:] {
					if observationOneOf(call, "create_claim", "submit", "transfer", "readiness", "staging_build") {
						t.Fatalf("recovery repeated %s", call)
					}
				}
			}
		})
	}
}

func TestRecallObserveClaimReplacementRefusesEveryPhase(t *testing.T) {
	for _, phase := range []string{"recover", "terminal_persistence", "cleanup", "collect"} {
		t.Run(phase, func(t *testing.T) {
			r := observationTestRequest(t)
			f := observationTestFake(r)
			dir := t.TempDir()
			f.phaseError = "terminal_persistence"
			_, _ = recallObserve(context.Background(), dir, r, false, f, &bytes.Buffer{})
			var journal recallObserveJournal
			if _, err := readRecallDispositionJSON(filepath.Join(dir, "journal.json"), &journal); err != nil {
				t.Fatal(err)
			}
			if journal.Request.ClaimUID != "claim-original" {
				t.Fatalf("original UID not journaled: %q", journal.Request.ClaimUID)
			}
			f.phaseError = ""
			f.claimReplaced = true
			if phase == "recover" {
				journal.Receipt.Terminal = nil
			}
			if phase == "cleanup" || phase == "collect" {
				journal.TerminalPersisted = true
			}
			if phase == "collect" {
				journal.WriterCleaned = true
			}
			if err := writeRecallDispositionJSON(filepath.Join(dir, "journal.json"), journal); err != nil {
				t.Fatal(err)
			}
			_, err := recallObserve(context.Background(), dir, recallObserveRequest{}, true, f, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "original claim") {
				t.Fatalf("replacement accepted by %s: %v", phase, err)
			}
			if f.replacementTouched {
				t.Fatalf("replacement was accessed by %s", phase)
			}
		})
	}
}

func TestRecallObserveWriterRouteRejectsOrdinaryCLI(t *testing.T) {
	r := observationTestRequest(t)
	root := t.TempDir()
	request := filepath.Join(root, "request.json")
	if err := writeRecallDispositionJSON(request, r); err != nil {
		t.Fatal(err)
	}
	err := runRecallObserve([]string{"-writer-backend", "-request", request, "-private", root})
	if !errors.Is(err, errRecallCustody) {
		t.Fatalf("ordinary CLI bypassed custody: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "outcome/monitor.json")); !os.IsNotExist(err) {
		t.Fatal("ordinary CLI wrote backend receipt")
	}
}

func TestRecallObserveIntervalReconstructionRejectsFalseCompletion(t *testing.T) {
	r := observationTestRequest(t)
	r.ClaimUID = "claim-original"
	root := t.TempDir()
	started := time.Now().UTC().Add(-time.Minute)
	ended := started.Add(time.Second)
	intervals := map[string]recallObserveInterval{}
	for _, name := range recallObserveIntervalNames {
		intervals[name] = recallObserveInterval{Limit: r.Bounds.values()[name], Status: "unobserved"}
	}
	file := recallObserveWriterIntervals{Schema: "recall-observation-intervals-v1", Attempt: r.Attempt, ClaimUID: r.ClaimUID, Intervals: map[string]recallObserveInterval{
		"transfer":  {Limit: r.Bounds.Transfer, StartedAt: &started, EndedAt: &ended, Status: "completed", Source: "writer"},
		"readiness": {Limit: r.Bounds.Readiness, StartedAt: &ended, Status: "running", Source: "writer"},
	}}
	if err := os.MkdirAll(filepath.Join(root, "outcome"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeRecallDispositionJSON(filepath.Join(root, "outcome/intervals.json"), file); err != nil {
		t.Fatal(err)
	}
	if err := mergeRecallObserveWriterIntervals(root, r, intervals); err != nil {
		t.Fatal(err)
	}
	if intervals["transfer"].Status != "completed" || intervals["readiness"].Status != "incomplete" || intervals["readiness"].EndedAt != nil || intervals["observation_work"].StartedAt != nil {
		t.Fatalf("false timing reconstruction: %+v", intervals)
	}
	bad := file.Intervals["transfer"]
	bad.EndedAt = nil
	file.Intervals["transfer"] = bad
	if err := writeRecallDispositionJSON(filepath.Join(root, "outcome/intervals.json"), file); err != nil {
		t.Fatal(err)
	}
	if mergeRecallObserveWriterIntervals(root, r, intervals) == nil {
		t.Fatal("completed interval without end accepted")
	}
}

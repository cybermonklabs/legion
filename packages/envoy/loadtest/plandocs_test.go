package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func planDocsFixture(t *testing.T) (seedFile, runConfig) {
	t.Helper()
	seed := seedFile{Projects: []string{"LGA"}}
	for i := range 20 {
		seed.Issues = append(seed.Issues, seedIssue{
			Key:                fmt.Sprintf("LGA-%03d", i+1),
			Project:            "LGA",
			ArtifactID:         fmt.Sprintf("20000000-0000-4000-8000-%012d", i+1),
			SpecName:           "spec.md",
			SpecBytes:          4000,
			Quotes:             []string{"A requirement holds."},
			AnchoredCommentIDs: []string{fmt.Sprintf("30000000-0000-4000-8000-%012d", i+1)},
			PlainCommentIDs:    []string{fmt.Sprintf("40000000-0000-4000-8000-%012d", i+1)},
			Route:              "session:" + sessionID(i),
		})
	}
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	return seed, runConfig{sessions: 12, events: 40, warmup: 2 * time.Second, duration: 8 * time.Second, mix: mix, rngSeed: 1}
}

// Sample the schedule the writer actually runs, with arrivals far in the past
// so the walk does not wait. Do not use the document planner's planWrites helper.
func plannedWritesForTest(cfg runConfig, seed seedFile) []docVersions {
	step := newStep(cfg, seed, log.New(io.Discard, "", 0), 0)
	step.openWindow(time.Unix(1_700_000_000, 0))
	byArtifact := make(map[string]docVersions)
	pop := step.pops[0]
	var marker int64
	openLoop(context.Background(), cfg.rngSeed, pop.eventStream, step.ratePlan(pop.events), step.winStart, step.winEnd, func(rng *rand.Rand, _ time.Time, measured bool) {
		marker++
		event := planEvent(rng, pop, cfg, marker)
		if !measured || event.kind != kindUpload && event.kind != kindEdit {
			return
		}
		id := seed.Issues[event.issue].ArtifactID
		row := byArtifact[id]
		row.Artifact = id
		row.Versions++
		if event.kind == kindEdit {
			row.Edits++
		} else {
			row.Uploads++
		}
		byArtifact[id] = row
	})
	rows := make([]docVersions, 0, len(byArtifact))
	for _, row := range byArtifact {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b docVersions) int {
		if n := cmp.Compare(b.Versions, a.Versions); n != 0 {
			return n
		}
		return strings.Compare(a.Artifact, b.Artifact)
	})
	return rows
}

func TestPlanDocsGivesTheRunsOwnCounts(t *testing.T) {
	seed, cfg := planDocsFixture(t)
	want := plannedWritesForTest(cfg, seed)
	if len(want) < 2 {
		t.Fatalf("fixture planned writes for %d documents, need at least two", len(want))
	}
	got := planVersionDocs(cfg, seed)
	if !slices.Equal(got, want) {
		t.Fatalf("document plan = %+v, observed run writes = %+v", got, want)
	}
	if again := planVersionDocs(cfg, seed); !slices.Equal(again, got) {
		t.Fatal("the same inputs produced a different plan")
	}
	cfg.rngSeed = 2
	if other := planVersionDocs(cfg, seed); slices.Equal(other, got) {
		t.Error("changing the random seed did not change the plan")
	}
	cfg.events = 0
	if none := planVersionDocs(cfg, seed); len(none) != 0 {
		t.Errorf("a run with no events planned writes to %d documents", len(none))
	}
}

func writePlanDocsSeed(t *testing.T, seed seedFile) string {
	t.Helper()
	b, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPlanDocsScheduledCountsMatchRun(t *testing.T) {
	seed, cfg := planDocsFixture(t)
	flat := plannedWritesForTest(cfg, seed)
	const schedule = "1x:2s,5x:6s"
	var err error
	cfg.schedule, err = parseSchedule(schedule)
	if err != nil {
		t.Fatal(err)
	}
	want := plannedWritesForTest(cfg, seed)
	if len(want) == 0 || slices.Equal(flat, want) {
		t.Fatal("fixture did not distinguish the scheduled run from the flat run")
	}
	args := []string{"-seed", writePlanDocsSeed(t, seed), "-events", "40", "-sessions", "12", "-warmup", "2s", "-schedule", schedule, "-json"}
	var output bytes.Buffer
	if err := runPlanDocs(args, &output); err != nil {
		t.Fatal(err)
	}
	var got []docVersions
	if err := json.Unmarshal(output.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("scheduled plan = %+v, observed run writes = %+v", got, want)
	}
	output.Reset()
	if err := runPlanDocs(append(args, "-duration", "9s"), &output); err == nil || !strings.Contains(err.Error(), "-duration 9s differs from the -schedule total 8s") || output.Len() != 0 {
		t.Errorf("conflicting duration: error %v, output %q; want refusal before output", err, output.String())
	}
}

func TestPlanDocsCommandPrintsTheTopDocuments(t *testing.T) {
	seed, cfg := planDocsFixture(t)
	want := plannedWritesForTest(cfg, seed)
	if len(want) < 4 {
		t.Fatalf("fixture planned writes for %d documents, need more than three", len(want))
	}
	args := []string{"-seed", writePlanDocsSeed(t, seed), "-events", "40", "-sessions", "12", "-warmup", "2s", "-duration", "8s", "-top", "3"}
	var output bytes.Buffer
	if err := runPlanDocs(args, &output); err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{want[0].Artifact, want[1].Artifact, want[2].Artifact}
	if got := strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n"); !slices.Equal(got, wantIDs) {
		t.Errorf("printed top IDs %v, want %v", got, wantIDs)
	}
	output.Reset()
	if err := runPlanDocs(append(args, "-json"), &output); err != nil {
		t.Fatal(err)
	}
	var got []docVersions
	if err := json.Unmarshal(output.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want[:3]) {
		t.Errorf("printed top JSON rows %+v, want %+v", got, want[:3])
	}
}

func TestPlanDocsRefusals(t *testing.T) {
	seed, _ := planDocsFixture(t)
	path := writePlanDocsSeed(t, seed)
	valid := []string{"-seed", path, "-events", "4", "-sessions", "3"}
	for want, args := range map[string][]string{
		"-events":             {"-seed", path, "-sessions", "3"},
		"-sessions":           {"-seed", path, "-events", "4"},
		"-duration":           append(slices.Clone(valid), "-duration", "0s"),
		"-top":                append(slices.Clone(valid), "-top", "0"),
		"event mix":           append(slices.Clone(valid), "-event-mix", "bogus=1"),
		"read seed":           {"-seed", filepath.Join(t.TempDir(), "missing.json"), "-events", "4", "-sessions", "3"},
		"unexpected argument": append(slices.Clone(valid), "extra"),
	} {
		t.Run(want, func(t *testing.T) {
			var output bytes.Buffer
			if err := runPlanDocs(args, &output); err == nil || !strings.Contains(err.Error(), want) || output.Len() != 0 {
				t.Errorf("%v returned %v with output %q, want refusal naming %q and no plan", args, err, output.String(), want)
			}
		})
	}
}

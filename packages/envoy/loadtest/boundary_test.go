package main

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

const boundaryTestPG = "postgres://loader:s3cret-pw@127.0.0.1:1/dispatch?sslmode=disable"

func boundaryTestRoot(t *testing.T, script string, change func(record map[string]any)) string {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	helper := []byte("#!/bin/sh\n" + script)
	if err := testexec.WriteFile(filepath.Join(bin, "boundary-state"), helper, 0o755); err != nil {
		t.Fatal(err)
	}
	record := map[string]any{
		"dispatch_commit": "measured", "source_sha256": "source", "binary_sha256": sha256Hex(helper),
		"go_version": "go1.27.3", "coverage_report_pools": nil, "error": nil,
	}
	if change != nil {
		change(record)
	}
	for name, v := range map[string]any{
		"envoy-dispatch.json": map[string]any{"dispatch_commit": "measured"}, "boundary-state.json": record,
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func asJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func answers(record string) string { return "cat <<'JSON'\n" + record + "\nJSON\n" }

func TestABoundaryReadThatDidNotSucceedIsNullWithItsError(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, script        string
		change              func(record map[string]any)
		unrecorded          bool
		limit               time.Duration
		bm25Error, rowError string
	}{
		{
			name:      "the reads failed, and the helper still gave values",
			script:    answers(`{"bm25":{"indexes":[],"error":"statement timeout"},"version_rows":{"left":0,"error":"permission denied for table artifact_versions"}}`),
			bm25Error: "statement timeout", rowError: "permission denied for table artifact_versions",
		},
		{
			name:   "the helper gave neither values nor errors",
			script: answers(`{}`), bm25Error: "neither", rowError: "neither",
		},
		{
			name:      "the helper could not reach the database",
			script:    "echo \"open " + boundaryTestPG + ": password s3cret-pw refused\" >&2\nexit 1\n",
			bm25Error: "exit status 1", rowError: "exit status 1",
		},
		{
			name:      "the helper outlived its time",
			script:    "exec sleep 600\n",
			limit:     100 * time.Millisecond,
			bm25Error: "deadline exceeded", rowError: "deadline exceeded",
		},
		{
			name:   "the helper answered no JSON",
			script: "echo 0\n", bm25Error: "JSON", rowError: "JSON",
		},
		{
			name:      "the helper did not build",
			script:    answers(`{"bm25":{"indexes":[]},"version_rows":{"left":0}}`),
			change:    func(r map[string]any) { r["error"], r["binary_sha256"] = "undefined: versions.Left", nil },
			bm25Error: "undefined: versions.Left", rowError: "undefined: versions.Left",
		},
		{
			name:      "the helper was built from another commit",
			script:    answers(`{"bm25":{"indexes":[]},"version_rows":{"left":0}}`),
			change:    func(r map[string]any) { r["dispatch_commit"] = "older" },
			bm25Error: "older", rowError: "older",
		},
		{
			name:      "the helper is not the one its record names",
			script:    answers(`{"bm25":{"indexes":[]},"version_rows":{"left":0}}`),
			change:    func(r map[string]any) { r["binary_sha256"] = sha256Hex([]byte("another build")) },
			bm25Error: "sha256", rowError: "sha256",
		},
		{
			name:       "setup built no helper",
			script:     answers(`{"bm25":{"indexes":[]},"version_rows":{"left":0}}`),
			unrecorded: true,
			bm25Error:  "LOADTEST_BOUNDARY_STATE=1", rowError: "LOADTEST_BOUNDARY_STATE=1",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := boundaryTestRoot(t, c.script, c.change)
			if c.unrecorded {
				if err := os.Remove(filepath.Join(root, "bin", "boundary-state.json")); err != nil {
					t.Fatal(err)
				}
			}
			b := newBoundaryProbe(root, boundaryTestPG, os.Getpid())
			ctx, cancel := context.WithTimeout(t.Context(), cmp.Or(c.limit, time.Minute))
			defer cancel()
			raw, err := json.Marshal(b.read(ctx))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "s3cret-pw") {
				t.Errorf("the record holds the database password: %s", raw)
			}
			got := asJSON(t, json.RawMessage(raw))
			bm25, rows := got["bm25"].(map[string]any), got["version_rows"].(map[string]any)
			if v, ok := bm25["indexes"]; !ok || v != nil {
				t.Errorf("bm25.indexes is %v, want null", v)
			}
			if v, ok := rows["left"]; !ok || v != nil {
				t.Errorf("version_rows.left is %v, want null", v)
			}
			if why, _ := bm25["error"].(string); !strings.Contains(why, c.bm25Error) {
				t.Errorf("bm25.error is %q, want it to name %q", why, c.bm25Error)
			}
			if why, _ := rows["error"].(string); !strings.Contains(why, c.rowError) {
				t.Errorf("version_rows.error is %q, want it to name %q", why, c.rowError)
			}
		})
	}
}

func TestABoundaryReadKeepsAMeasuredZeroAndEachIndexesOwnFailure(t *testing.T) {
	t.Parallel()
	b := newBoundaryProbe(boundaryTestRoot(t, answers(`{
		"bm25":{"ranker":"bm25","indexes":[
			{"index":"joined","levels":[0,1],"needs_compaction":false},
			{"index":"unanswered","levels":[7,0],"needs_compaction":false,"error":"function bm25_needs_compaction does not exist"},
			{"index":"unbuilt","levels":null,"needs_compaction":null}]},
		"version_rows":{"left":0}}`), nil), boundaryTestPG, os.Getpid())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	got := asJSON(t, b.read(ctx))

	rows := got["version_rows"].(map[string]any)
	if left, ok := rows["left"].(float64); !ok || left != 0 || rows["error"] != nil {
		t.Errorf("version_rows is %v, want a measured 0 with no error", rows)
	}
	indexes := got["bm25"].(map[string]any)["indexes"].([]any)
	if len(indexes) != 3 {
		t.Fatalf("%d indexes, want 3: %v", len(indexes), indexes)
	}
	joined, unanswered, unbuilt := indexes[0].(map[string]any), indexes[1].(map[string]any), indexes[2].(map[string]any)
	if joined["needs_compaction"] != false || joined["error"] != nil {
		t.Errorf("the index with no join due is %v, want false with no error", joined)
	}
	if unanswered["needs_compaction"] != nil || unanswered["error"] == nil {
		t.Errorf("the index whose question failed is %v, want null with its error", unanswered)
	}
	if levels, ok := unanswered["levels"].([]any); !ok || len(levels) != 2 || levels[0] != 7.0 {
		t.Errorf("the index whose question failed has levels %v, want the ones it read", unanswered["levels"])
	}
	if unbuilt["levels"] != nil || unbuilt["needs_compaction"] != nil || unbuilt["error"] == nil {
		t.Errorf("the index with no levels is %v, want nulls with an error", unbuilt)
	}
}

func TestABoundaryHelperThatNeverAnswersIsGoneBeforeTheWindowEnds(t *testing.T) {
	for _, duration := range []time.Duration{10 * time.Second, 39 * time.Second, 30 * time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			winStart := time.Now().Add(30 * time.Second)
			winEnd := winStart.Add(duration)
			b := &boundaryProbe{read: func(ctx context.Context) boundaryAnswer {
				<-ctx.Done()
				return unreadBoundary(ctx.Err().Error())
			}}
			var wg sync.WaitGroup
			b.watch(t.Context(), &wg, winStart, winEnd)
			wg.Wait()

			if at := b.start.StartedAt; at == nil || !at.Equal(winStart) {
				t.Errorf("a window of %s: the start's helper started at %v, want %v", duration, at, winStart)
			}
			if at := b.start.FinishedAt; at == nil || !at.Before(winEnd) {
				t.Errorf("a window of %s: the start's helper was gone at %v, want before the window's end at %v", duration, at, winEnd)
			}
			if at := b.end.StartedAt; at == nil || !at.Equal(winEnd) {
				t.Errorf("a window of %s: the end's helper started at %v, want %v", duration, at, winEnd)
			}
		})
	}
}

func TestABoundaryTheStepNeverReachedIsNullWithAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		b := &boundaryProbe{read: func(context.Context) boundaryAnswer {
			t.Error("a boundary the step never reached was read")
			return boundaryAnswer{}
		}}
		var wg sync.WaitGroup
		b.watch(ctx, &wg, time.Now().Add(time.Minute), time.Now().Add(time.Hour))
		cancel()
		wg.Wait()
		end := asJSON(t, b.end)
		if rows := end["version_rows"].(map[string]any); end["started_at"] != nil || rows["left"] != nil || rows["error"] == nil {
			t.Errorf("the end's reading is %v, want nulls with an error", end)
		}
	})
}

const boundaryTestLog = `applied migration 114
time=2026-12-29T09:58:00Z level=INFO msg="dispatch: roles" roles="web, worker"
time=2026-12-29T09:58:01Z level=INFO msg="dispatch: jobs" jobs="search coverage counts, search coverage report, search index compaction"
time=2026-12-29T09:59:00Z level=INFO msg="dispatch embedqueue: coverage counts recounted" elapsed_ms=111
time=2026-12-29T10:01:00Z level=INFO msg="dispatch embedqueue: coverage counts recount started" timeout=1m20s
time=2026-12-29T10:01:04Z level=INFO msg="dispatch embedqueue: coverage counts recounted" elapsed_ms=4321
time=2026-12-29T10:02:00Z level=INFO msg="dispatch duty: leased pass ran" lease=another-loop
time=2026-12-29T10:03:00Z level=INFO msg="dispatch duty: leased pass ran" lease=search-coverage-report due=2026-12-29T10:02:58Z
time=2026-12-29T10:31:00Z level=INFO msg="dispatch embedqueue: coverage counts recounted" elapsed_ms=999
`

func boundaryTestLogOf(t *testing.T, text string) map[string]map[string]any {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return boundaryWorkersOf(t, path)
}

func boundaryWorkersOf(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	from := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	log := asJSON(t, readBoundaryLog(path, from, from.Add(30*time.Minute)))
	workers := map[string]map[string]any{"": log}
	for _, w := range log["workers"].([]any) {
		worker := w.(map[string]any)
		workers[worker["job"].(string)] = worker
	}
	return workers
}

func TestTheBoundaryLogHoldsEachWorkersLinesOfTheWindow(t *testing.T) {
	t.Parallel()
	workers := boundaryTestLogOf(t, boundaryTestLog)
	if why := workers[""]["error"]; why != nil {
		t.Errorf("a whole log was read with the error %v", why)
	}

	counts := workers["search coverage counts"]
	lines := counts["lines"].([]any)
	if len(lines) != 2 {
		t.Fatalf("the coverage counts have %d lines in the window, want the recount's start and end: %v", len(lines), lines)
	}
	if took := lines[1].(map[string]any)["fields"].(map[string]any)["elapsed_ms"]; took != "4321" {
		t.Errorf("the recount in the window took %v ms, want 4321", took)
	}
	if reports := workers["search coverage report"]["lines"].([]any); len(reports) != 1 {
		t.Errorf("the coverage report has %d lines, want its own leased pass alone: %v", len(reports), reports)
	}

	compaction := workers["search index compaction"]
	if lines, ok := compaction["lines"].([]any); !ok || len(lines) != 0 || compaction["started"] != true {
		t.Errorf("the compaction, started and silent, is %v, want no line and started", compaction)
	}
	if unlogged, _ := compaction["not_logged"].(string); unlogged == "" {
		t.Error("the compaction's silence does not say which joins Dispatch logs nothing about")
	}
	if pass := workers["version pass"]; pass["started"] != false {
		t.Errorf("the version pass, absent from the process's jobs, has started %v, want false", pass["started"])
	}
}

func TestALogThatWasNotReadWholeLeavesAnAbsentLineUnknown(t *testing.T) {
	t.Parallel()
	for name, workers := range map[string]map[string]map[string]any{
		"no log":     boundaryWorkersOf(t, filepath.Join(t.TempDir(), "dispatch.log")),
		"a cut line": boundaryTestLogOf(t, boundaryTestLog+`time=2026-12-29T10:04:00Z level=ERROR msg="dispatch: version pass failed" error="unterm`),
	} {
		if workers[""]["error"] == nil {
			t.Errorf("%s: the log's record has no error", name)
		}
		if lines := workers["version pass"]["lines"]; lines != nil {
			t.Errorf("%s: the version pass has lines %v, want null", name, lines)
		}
	}
	unbooted := boundaryTestLogOf(t, boundaryTestLog[strings.Index(boundaryTestLog, "time=2026-12-29T09:59"):])
	if started, ok := unbooted["version pass"]["started"]; !ok || started != nil || unbooted[""]["boots"] != nil || unbooted[""]["error"] == nil {
		t.Errorf("with no line of the process's jobs, started is %v and boots %v with the error %v, want null for both and an error", started, unbooted[""]["boots"], unbooted[""]["error"])
	}
}

func TestTheDispatchProcessShowsTheTwoSettingsAlone(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	cmd := exec.Command("cat")
	cmd.Env = []string{"DISPATCH_VERSION_PASS=off", "DATABASE_URL=" + boundaryTestPG}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stdin.Close()
		_ = cmd.Wait()
	}()
	raw, err := json.Marshal(readDispatchSettings(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "s3cret-pw") {
		t.Errorf("the record holds another variable of the process: %s", raw)
	}
	got := asJSON(t, json.RawMessage(raw))
	pass, roles := got["DISPATCH_VERSION_PASS"].(map[string]any), got["DISPATCH_ROLES"].(map[string]any)
	if pass["set"] != true || pass["value"] != "off" {
		t.Errorf("DISPATCH_VERSION_PASS=off is recorded as %v", pass)
	}
	if roles["set"] != false || roles["value"] != nil {
		t.Errorf("an unset DISPATCH_ROLES is recorded as %v, want unset with no value", roles)
	}
	if unread := asJSON(t, readDispatchSettings(0)); unread["DISPATCH_ROLES"] != nil || unread["error"] == nil {
		t.Errorf("with no pid the settings are %v, want null with an error", unread)
	}
}

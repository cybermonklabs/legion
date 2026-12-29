package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var zzKept = regexp.MustCompile(`^\s*--- FAIL|_test\.go:\d+:|^(FAIL|PASS|panic)`)

func TestZZControls(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{
		{"none", "TestADataCacheSettles|TestCampaign(EndsAWarmUp|WaitsForAPersonWhereADataCache|ReadsADataCache|RecordsAWarmUp|TouchesNoFileThat|GoesOnPastAReplay|ReadsAndEndsAWarmUp)|TestAResumedCampaignKeepsTheWarmUp|TestShapesReportPostsHowEach"},
		{"flat", "TestADataCacheSettles"},
		{"clock", "TestADataCacheSettles"},
		{"stale", "TestADataCacheSettles"},
		{"step", "TestADataCacheSettles"},
		{"minimum", "TestCampaignEndsAWarmUpOnce"},
		{"nocache", "TestCampaignEndsAWarmUpOnce"},
		{"nostop", "TestCampaignWaitsForAPersonWhere"},
		{"notreset", "TestCampaignReadsADataCachesSizeAgain"},
		{"unreadend", "TestCampaignRecordsAWarmUpThatEndedUnread"},
		{"nosave", "TestAResumedCampaignKeepsTheWarmUp"},
		{"file", "TestAResumedCampaignKeepsTheWarmUp|TestCampaignTouchesNoFile"},
		{"hold", "TestCampaignGoesOnPastAReplay"},
		{"touch", "TestCampaignReadsAndEndsAWarmUp"},
		{"noreport", "TestShapesReportPostsHowEach"},
		{"nomark", "TestShapesReportPostsHowEach"},
		{"nofallback", "TestShapesReportPostsHowEach"},
	} {
		cmd := exec.CommandContext(t.Context(), bin, "-test.count=1", "-test.run=^("+c[1]+")")
		cmd.Env = append(os.Environ(), "MUT="+c[0], "TESTBRIDGE_TEST_ONLY=", "TEST_TOTAL_SHARDS=", "TEST_SHARD_INDEX=", "XML_OUTPUT_FILE=")
		out, err := cmd.CombinedOutput()
		var kept []string
		for line := range strings.Lines(string(out)) {
			if zzKept.MatchString(line) {
				line = strings.TrimRight(line, "\n")
				kept = append(kept, line[:min(len(line), 420)])
			}
		}
		t.Errorf("CONTROL %s ended with %v:\n%s", c[0], err, strings.Join(kept, "\n"))
	}
}

func TestZZUse(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "run")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(path string, v any) {
		b, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(path, b, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	type m = map[string]any
	price := m{"monthly_usd": m{"zonal": m{"total": 4500}, "regional": m{"total": 9000}}}
	put(filepath.Join(root, "extra.json"), price)
	files := m{
		"graphs-warm.json": m{"walkable_at": "2026-12-22T10:00:00Z", "graphs": []any{}},
		"report.json":      report{Schema: reportSchema, Measures: passingLines()},
		"instance.json":    m{"name": "scratch-1", "tier": "db-perf-optimized-N-32", "edition": "ENTERPRISE_PLUS", "dataDiskType": "PD_SSD", "dataDiskSizeGb": 6426, "dataCacheEnabled": true},
		"price.json":       price,
		"shape.json":       m{"copy_build_started_at": "2026-12-01T06:00:00Z", "copy_ready_at": "2026-12-01T06:00:00Z", "run_started_at": "2026-12-01T16:00:00Z"},
		"summary.json":     m{"warmup": m{"start": "2026-12-01T16:00:00Z", "end": "2026-12-01T18:00:00Z", "ended_by": "bound", "min_s": 1800, "max_s": 7200}},
	}
	for name, v := range files {
		put(filepath.Join(run, name), v)
	}
	for _, c := range []struct {
		name   string
		warmup any
	}{
		{"a run that the campaign recorded at its limit", m{"ended_at": "2026-12-01T18:00:00Z", "ended_by": "limit",
			"reading": m{"at": "2026-12-01T17:57:00Z", "size_bytes": 90 << 30, "step_bytes": 15 << 30, "since_step_s": 1020}}},
		{"a run without a campaign", nil},
		{"a malformed record", m{"ended_at": "yesterday"}},
	} {
		rec := m{"dump_snapshot": "2026-12-01T06:00:00Z", "copy": "copy-1", "wave": 1, "kind": "first", "layout": "A", "replay_start": "2026-12-01T16:00:00Z", "server_commit": "c0ffee0", "sql_proxy": nil}
		if c.warmup != nil {
			rec["data_cache_warmup"] = c.warmup
		}
		put(filepath.Join(run, "run.json"), rec)
		out := filepath.Join(root, "out-"+strings.ReplaceAll(c.name, " ", "-"))
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen([]string{"shapes-report", "-recall-not-gating", "-out", out, "-alone-extra", filepath.Join(root, "extra.json"), "-run", "ep-32-cache:alone:" + run}, &stdout, &stderr)
		md, _ := os.ReadFile(filepath.Join(out, "SHAPES.md"))
		var rows []string
		for line := range strings.Lines(string(md)) {
			if strings.Contains(line, "warm-up ended") {
				rows = append(rows, line)
			}
		}
		t.Errorf("USE %s: exit %d, stderr %.300s\nrows %s", c.name, code, &stderr, strings.Join(rows, ""))
	}
}

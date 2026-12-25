package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func parityLatencyTestFile(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func parityLatencyTestArgs(figure, out string) []string {
	return []string{"-judge-latency", figure, "-latency-base", strings.Repeat("a", 40), "-latency-head", strings.Repeat("b", 40),
		"-latency-rate", "1", "-latency-window", "30m", "-latency-source-revision", strings.Repeat("c", 40), "-out", out}
}

func parityLatencyTestReport(t *testing.T, figure, rows, verdict string) string {
	t.Helper()
	return parityLatencyTestFile(t, "raw.txt", "figure "+figure+" measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n"+rows+verdict+"\n")
}

func parityLatencyTestRead(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(b, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestRecipientsParityLatencyReaderRequiresAValidSummary(t *testing.T) {
	for _, tc := range []struct {
		name, summary string
		valid         bool
	}{
		{"omitted", `{}`, true},
		{"null", `{"set_aside":null}`, true},
		{"set aside", `{"set_aside":{"why":"generator oversend"}}`, false},
		{"empty reason", `{"set_aside":{}}`, false},
		{"missing", "", false},
		{"malformed", `{"set_aside":`, false},
		{"null summary", `null`, false},
		{"nonobject", `[]`, false},
		{"two objects", `{} {}`, false},
		{"invalid marker", `{"set_aside":false}`, false},
		{"unreadable", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			summaryPath := filepath.Join(dir, "summary.json")
			if tc.name == "unreadable" {
				if err := os.Mkdir(summaryPath, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if tc.name != "missing" {
				if err := os.WriteFile(summaryPath, []byte(tc.summary), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "dispatch.log"), []byte(parityRequestLines("POST", "/api/v1/issues", 100, 20)), 0o644); err != nil {
				t.Fatal(err)
			}
			log, err := readParityLatency(parityStep{Dir: dir, WindowStart: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)})
			if !tc.valid {
				if err == nil || log.routes != nil {
					t.Fatalf("invalid summary supplied latency samples: %+v, %v", log, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			rows := parityLatencies(log, log)
			if len(rows) != 1 || rows[0].Family != "POST /api/v1/issues" || rows[0].Head == nil ||
				rows[0].Head.Count != 100 || rows[0].Head.P95 != 20 || rows[0].Head.P99 != 20 {
				t.Fatalf("valid summary lost its measured family: %+v", rows)
			}
		})
	}
}

func TestRecipientsParityLatencyRemeasureCLIRefusesSetAsideSteps(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, summary string
		invalid       int
	}{
		{"omitted", `{}`, -1},
		{"null", `{"set_aside":null}`, -1},
		{"base set aside", `{"set_aside":{"why":"generator oversend"}}`, 0},
		{"head set aside", `{"set_aside":{"why":"generator oversend"}}`, 3},
		{"empty reason", `{"set_aside":{}}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dirs []string
			for i, ms := range []int64{30, 40, 50, 20, 25, 35} {
				dir := t.TempDir()
				dirs = append(dirs, dir)
				sum := `{}`
				if tc.invalid < 0 || tc.invalid == i {
					sum = tc.summary
				}
				for name, content := range map[string]string{
					"summary.json": sum,
					"meta.json":    `{"window_start":"2026-12-20T10:00:00Z"}`,
					"dispatch.log": parityRequestLines("POST", "/api/v1/issues", 100, ms) +
						parityRequestLines("GET", "/api/v1/agents/{session_id}/answers", 100, ms),
				} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, figure := range []string{"writes", "answers"} {
				cmd := exec.Command(executable, "-test.run", "^TestRecipientsParityLatencyScriptCommand$", "--",
					"-remeasure", figure, "-remeasure-base", strings.Join(dirs[:3], ","), "-remeasure-head", strings.Join(dirs[3:], ","))
				cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
					name, _, _ := strings.Cut(entry, "=")
					return name == "TEST_TOTAL_SHARDS" || name == "TEST_SHARD_INDEX" || name == "TEST_SHARD_STATUS_FILE"
				})
				cmd.Env = append(cmd.Env, "PARITY_LATENCY_TEST_CHILD=1")
				output, err := cmd.CombinedOutput()
				if tc.invalid >= 0 {
					if err == nil || !strings.Contains(string(output), dirs[tc.invalid]) ||
						!strings.Contains(string(output), "set aside") || strings.Contains(string(output), "\nPASS\n") {
						t.Fatalf("%s accepted a set-aside step or hid its identity: %v\n%s", figure, err, output)
					}
					continue
				}
				family := "POST /api/v1/issues"
				if figure == "answers" {
					family = "GET /api/v1/agents/{session_id}/answers"
				}
				want := "  " + family + ": base p95 [30 40 50] p99 [30 40 50]; head p95 [20 25 35] p99 [20 25 35]; pass\nPASS\n"
				if err != nil || !strings.HasSuffix(string(output), want) {
					t.Fatalf("%s changed a valid comparison: %v\n%s", figure, err, output)
				}
			}
		})
	}
}

func TestRecipientsParityLatencyStoredAnswers(t *testing.T) {
	family := "GET /api/v1/agents/{session_id}/answers"
	raw := parityLatencyTestReport(t, "answers", "  "+family+": base p95 [13 12 12] p99 [183 22 26]; head p95 [20 20 21] p99 [43 35 256]; FAIL\n", "FAIL: "+family)
	out := filepath.Join(t.TempDir(), "judgment.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("answers", out), "-latency-report", raw)); err != nil {
		t.Fatalf("unjudged answers below both absolute bounds must pass despite the raw comparative failure: %v", err)
	}
	if state := parityLatencyTestRead(t, out); state["verdict"] != "pass" {
		t.Fatalf("judgment = %v, want pass", state)
	}
	b, err := os.ReadFile(raw)
	if err != nil || !strings.HasSuffix(string(b), "FAIL: "+family+"\n") {
		t.Fatalf("raw comparative report changed: %q, %v", b, err)
	}
}

func TestRecipientsParityLatencyConditional(t *testing.T) {
	for _, tc := range []struct {
		name, figure, family, base95, base99, head95, head99, rawVerdict string
		pass                                                             bool
	}{
		{"answers equality", "answers", "GET /api/v2/agents/{session_id}/answers", "10 10 10", "20 20 20", "300 300 300", "1000 1000 1000", "FAIL", true},
		{"writes equality", "writes", "POST /api/v1/issues", "10 10 10", "20 20 20", "500 500 500", "2000 2000 2000", "FAIL", true},
		{"new p95 breach relative pass", "answers", "GET /api/v1/agents/{session_id}/answers", "400 450 500", "600 700 800", "301 350 400", "500 600 700", "pass", true},
		{"new p99 breach relative pass", "answers", "GET /api/v1/agents/{session_id}/answers", "20 30 40", "1200 1300 1400", "10 20 30", "1001 1100 1200", "pass", true},
		{"new p95 breach relative fail", "answers", "GET /api/v1/agents/{session_id}/answers", "10 20 30", "500 600 700", "301 310 320", "500 600 700", "FAIL", false},
		{"new p99 breach relative fail", "answers", "GET /api/v1/agents/{session_id}/answers", "10 20 30", "500 600 700", "10 20 30", "1001 1100 1200", "FAIL", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := fmt.Sprintf("  %s: base p95 [%s] p99 [%s]; head p95 [%s] p99 [%s]; %s\n", tc.family, tc.base95, tc.base99, tc.head95, tc.head99, tc.rawVerdict)
			verdict := "PASS"
			if tc.rawVerdict == "FAIL" {
				verdict = "FAIL: " + tc.family
			}
			raw := parityLatencyTestReport(t, tc.figure, row, verdict)
			out := filepath.Join(t.TempDir(), "judgment.json")
			err := runRecipientsParity(append(parityLatencyTestArgs(tc.figure, out), "-latency-report", raw))
			if (err == nil) != tc.pass {
				t.Fatalf("error = %v, want pass %v", err, tc.pass)
			}
			want := "fail"
			if tc.pass {
				want = "pass"
			}
			if state := parityLatencyTestRead(t, out); state["verdict"] != want {
				t.Fatalf("judgment = %v, want %s", state, want)
			}
		})
	}
}

func TestRecipientsParityLatencyStickyTrigger(t *testing.T) {
	for _, sample := range []string{
		`{"count":100,"p95_ms":501,"p99_ms":600}`,
		`{"count":100,"p95_ms":400,"p99_ms":2001}`,
	} {
		t.Run(sample, func(t *testing.T) {
			family := "POST /api/v1/issues"
			initial := parityLatencyTestFile(t, "parity.json", `{"latency":[{"family":"`+family+`","base":null,"head":`+sample+`,"verdict":"OVER"}]}`)
			state := filepath.Join(t.TempDir(), "initial.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", state), "-latency-parity", initial)); err != nil {
				t.Fatal(err)
			}
			raw := parityLatencyTestReport(t, "writes", "  "+family+": base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n", "FAIL: "+family)
			out := filepath.Join(t.TempDir(), "judgment.json")
			args := append(parityLatencyTestArgs("writes", out), "-latency-initial", state, "-latency-report", raw)
			if err := runRecipientsParity(args); err == nil {
				t.Fatal("earlier measured breach was erased by later absolute-pass samples")
			}
			if got := parityLatencyTestRead(t, out); got["verdict"] != "fail" {
				t.Fatalf("judgment = %v", got)
			}
			again := filepath.Join(t.TempDir(), "again.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", again), "-latency-initial", out, "-latency-report", raw)); err == nil {
				t.Fatal("saved breach was erased on reload")
			}
		})
	}
}

func TestRecipientsParityLatencyIndependentFamilies(t *testing.T) {
	initial := parityLatencyTestFile(t, "parity.json", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"},{"family":"PATCH /api/v1/issues/{key}","base":null,"head":{"count":10,"p95_ms":50,"p99_ms":60},"verdict":"within"}]}`)
	state := filepath.Join(t.TempDir(), "initial.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", state), "-latency-parity", initial)); err != nil {
		t.Fatal(err)
	}
	raw := parityLatencyTestReport(t, "writes", "  PATCH /api/v1/issues/{key}: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n  POST /api/v1/issues: base p95 [600 600 600] p99 [700 700 700]; head p95 [500 500 500] p99 [600 600 600]; pass\n", "FAIL: PATCH /api/v1/issues/{key}")
	out := filepath.Join(t.TempDir(), "judgment.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-initial", state, "-latency-report", raw)); err != nil {
		t.Fatalf("an absolute-pass family inherited another family's comparative obligation: %v", err)
	}
}

func TestRecipientsParityLatencyInvalidEvidence(t *testing.T) {
	family := "GET /api/v1/agents/{session_id}/answers"
	row := "  " + family + ": base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n"
	for _, tc := range []struct{ name, rows, verdict string }{
		{"missing family", "", "PASS"},
		{"duplicate family", row + row, "FAIL: " + family + ", " + family},
		{"missing run", strings.Replace(row, "[30 30 30]", "[30 30]", 1), "FAIL: " + family},
		{"negative sample", strings.Replace(row, "[30 30 30]", "[-1 30 30]", 1), "FAIL: " + family},
		{"p99 below p95", strings.Replace(row, "[40 40 40]", "[20 20 20]", 1), "FAIL: " + family},
		{"unknown route", strings.ReplaceAll(row, family, "GET /api/v1/issues"), "FAIL: GET /api/v1/issues"},
		{"wrong raw verdict", strings.Replace(row, "; FAIL", "; pass", 1), "PASS"},
		{"unknown line", row + "unrecognized evidence\n", "FAIL: " + family},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := parityLatencyTestReport(t, "answers", tc.rows, tc.verdict)
			out := filepath.Join(t.TempDir(), "judgment.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("answers", out), "-latency-report", raw)); err == nil {
				t.Fatal("invalid comparative evidence passed")
			}
			if b, readErr := os.ReadFile(out); readErr == nil {
				state := parityLatencyTestRead(t, out)
				if state["verdict"] == "pass" {
					t.Fatalf("invalid evidence published passing state: %s", b)
				}
			} else if !os.IsNotExist(readErr) {
				t.Fatal(readErr)
			}
		})
	}
}

func TestRecipientsParityLatencyMissingAndSavedState(t *testing.T) {
	out := filepath.Join(t.TempDir(), "unjudged.json")
	if err := runRecipientsParity(parityLatencyTestArgs("answers", out)); err != nil {
		t.Fatal(err)
	}
	if state := parityLatencyTestRead(t, out); state["verdict"] != "unjudged" {
		t.Fatalf("missing evidence = %v", state)
	}
	family := "GET /api/v1/agents/{session_id}/answers"
	raw := parityLatencyTestReport(t, "answers", "  "+family+": base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n", "FAIL: "+family)
	for _, field := range []string{"base", "head", "rate", "window", "figure", "verdict"} {
		t.Run(field, func(t *testing.T) {
			state := parityLatencyTestRead(t, out)
			state[field] = "invalid"
			b, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			bad := parityLatencyTestFile(t, "bad.json", string(b))
			if err := runRecipientsParity(append(parityLatencyTestArgs("answers", filepath.Join(t.TempDir(), "result.json")), "-latency-initial", bad, "-latency-report", raw)); err == nil {
				t.Fatalf("invalid saved %s passed", field)
			}
		})
	}
}

func TestRecipientsParityLatencyInitialClassification(t *testing.T) {
	for _, tc := range []struct{ name, sample, initial, verdict string }{
		{"missing", "null", "unjudged", "unjudged"},
		{"absolute equality", `{"count":10,"p95_ms":500,"p99_ms":2000}`, "within", "pass"},
		{"p95 breach", `{"count":10,"p95_ms":501,"p99_ms":600}`, "OVER", "OVER"},
		{"p99 breach", `{"count":10,"p95_ms":400,"p99_ms":2001}`, "OVER", "OVER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial := parityLatencyTestFile(t, "parity.json", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":`+tc.sample+`,"verdict":"`+tc.initial+`"}]}`)
			out := filepath.Join(t.TempDir(), "classification.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-parity", initial)); err != nil {
				t.Fatal(err)
			}
			state := parityLatencyTestRead(t, out)
			if state["verdict"] != tc.verdict {
				t.Fatalf("classification = %v, want %s", state, tc.verdict)
			}
			family := state["families"].([]any)[0].(map[string]any)
			if family["initial"] != tc.initial || (family["trigger"] != nil) != (tc.initial == "OVER") {
				t.Fatalf("initial status or trigger lost: %v", family)
			}
		})
	}
}

func TestRecipientsParityLatencyNewBreachStaysSticky(t *testing.T) {
	family := "GET /api/v2/agents/{session_id}/answers"
	for _, tc := range []struct{ name, base95, base99, head95, head99 string }{
		{"p95 sample 1", "400 400 400", "600 600 600", "301 200 200", "500 500 500"},
		{"p95 sample 2", "400 400 400", "600 600 600", "200 301 200", "500 500 500"},
		{"p95 sample 3", "400 400 400", "600 600 600", "200 200 301", "500 500 500"},
		{"p99 sample 2", "200 200 200", "1200 1200 1200", "100 100 100", "500 1001 500"},
		{"p99 sample 3", "200 200 200", "1200 1200 1200", "100 100 100", "500 500 1001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			breach := parityLatencyTestReport(t, "answers", "  "+family+": base p95 ["+tc.base95+"] p99 ["+tc.base99+"]; head p95 ["+tc.head95+"] p99 ["+tc.head99+"]; pass\n", "PASS")
			state := filepath.Join(t.TempDir(), "breach.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("answers", state), "-latency-report", breach)); err != nil {
				t.Fatal(err)
			}
			below := parityLatencyTestReport(t, "answers", "  "+family+": base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n", "FAIL: "+family)
			out := filepath.Join(t.TempDir(), "judgment.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("answers", out), "-latency-initial", state, "-latency-report", below)); err == nil {
				t.Fatal("a newly measured breach was erased by later below-limit samples")
			}
			if got := parityLatencyTestRead(t, out); got["verdict"] != "fail" {
				t.Fatalf("sticky judgment = %v", got)
			}
		})
	}
	t.Run("late original breach clears older comparative pass", func(t *testing.T) {
		rawPass := parityLatencyTestReport(t, "answers", "  "+family+": base p95 [40 40 40] p99 [50 50 50]; head p95 [20 20 20] p99 [30 30 30]; pass\n", "PASS")
		initial := filepath.Join(t.TempDir(), "raw-pass.json")
		if err := runRecipientsParity(append(parityLatencyTestArgs("answers", initial), "-latency-report", rawPass)); err != nil {
			t.Fatal(err)
		}
		breach := parityLatencyTestFile(t, "breach.txt", "| "+family+" | 100 | 1 | 301 | 600 | 700 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 301 ms > 300 ms |\n")
		over := filepath.Join(t.TempDir(), "over.json")
		if err := runRecipientsParity(append(parityLatencyTestArgs("answers", over), "-latency-initial", initial, "-latency-answers-report", breach)); err != nil {
			t.Fatal(err)
		}
		got := parityLatencyTestRead(t, over)
		f := parityLatencyTestFamily(t, got, family)
		if got["verdict"] != "OVER" || f["trigger"] == nil || f["samples"] != nil {
			t.Fatalf("older comparative pass satisfied a breach measured later: %v", got)
		}
		laterPass := filepath.Join(t.TempDir(), "later-pass.json")
		if err := runRecipientsParity(append(parityLatencyTestArgs("answers", laterPass), "-latency-initial", over, "-latency-report", rawPass)); err != nil {
			t.Fatalf("later qualifying comparison should pass: %v", err)
		}
		if final := parityLatencyTestRead(t, laterPass); final["verdict"] != "pass" || parityLatencyTestFamily(t, final, family)["trigger"] == nil {
			t.Fatalf("later qualifying comparison lost trigger or did not pass: %v", final)
		}
	})
}

func TestRecipientsParityLatencyAnswersProducerRoundTrip(t *testing.T) {
	family := "GET /api/v1/agents/{session_id}/answers"
	routes := parityLatencyTestFile(t, "routes.txt", family+"\n")
	for _, tc := range []struct {
		name, logLine string
		wantVerdict   string
		wantErr       bool
	}{
		{"pass", `time=2026-12-20T10:00:01.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/agents/{session_id}/answers status=200 elapsed_ms=20 db_ms=1` + "\n", "pass", false},
		{"p95 breach", `time=2026-12-20T10:00:01.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/agents/{session_id}/answers status=200 elapsed_ms=301 db_ms=1` + "\n", "OVER", false},
		{"p95 and p99 breach", `time=2026-12-20T10:00:01.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/agents/{session_id}/answers status=200 elapsed_ms=1100 db_ms=1` + "\n", "OVER", false},
		{"p95 and 5xx rejected", `time=2026-12-20T10:00:01.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/agents/{session_id}/answers status=500 elapsed_ms=301 db_ms=1` + "\n", "unjudged", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "dispatch.log")
			if err := os.WriteFile(logPath, []byte(tc.logLine), 0o644); err != nil {
				t.Fatal(err)
			}
			sumPath := filepath.Join(dir, "summary.json")
			sum := `{"requests":{"routes":{"host GET /api/v1/agents/{a}/answers":{"scheduled":1,"count":1,"status":{"200":1}}}}}`
			if tc.wantErr {
				sum = `{"requests":{"routes":{"host GET /api/v1/agents/{a}/answers":{"scheduled":1,"count":1,"status":{"500":1}}}}}`
			}
			if err := os.WriteFile(sumPath, []byte(sum), 0o644); err != nil {
				t.Fatal(err)
			}
			var table, stderr bytes.Buffer
			_ = serverLatency([]string{"-log", logPath, "-from", "2026-12-20T10:00:00Z", "-routes", routes, "-scheduled", sumPath}, &table, &stderr)
			report := parityLatencyTestFile(t, "head-polls-latency.txt", table.String())
			out := filepath.Join(dir, "out.json")
			err := runRecipientsParity(append(parityLatencyTestArgs("answers", out), "-latency-answers-report", report))
			if (err != nil) != tc.wantErr {
				t.Fatalf("producer table import error = %v, wantErr %v\ntable:\n%s", err, tc.wantErr, table.String())
			}
			if !tc.wantErr {
				if got := parityLatencyTestRead(t, out); got["verdict"] != tc.wantVerdict {
					t.Fatalf("verdict = %v, want %s", got, tc.wantVerdict)
				}
			}
		})
	}
}

func TestRecipientsParityLatencyRejectsOriginalAndSavedCorruption(t *testing.T) {
	for _, text := range []string{
		`{"latency":[{"family":"POST /x","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"within"}]}`,
		`{"latency":[{"family":"POST /x","base":null,"head":{"count":0,"p95_ms":10,"p99_ms":20},"verdict":"within"}]}`,
		`{"latency":[{"family":"POST /x","base":null,"head":{"count":10,"p95_ms":10},"verdict":"within"}]}`,
		`{"latency":[{"family":"POST /x","base":null,"head":{"count":10,"p95_ms":null,"p99_ms":20},"verdict":"within"}]}`,
		`{"latency":[{"family":"GET /x","base":null,"head":null,"verdict":"unjudged"}]}`,
		`{"latency":[]}{}`,
		`null`,
		`{}`,
	} {
		t.Run(text, func(t *testing.T) {
			initial := parityLatencyTestFile(t, "parity.json", text)
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", filepath.Join(t.TempDir(), "result.json")), "-latency-parity", initial)); err == nil {
				t.Fatal("malformed initial evidence passed")
			}
		})
	}
	for _, text := range []string{`{}`, `null`, `{"version":1}`, `{"version":1} {}`} {
		t.Run("saved "+text, func(t *testing.T) {
			initial := parityLatencyTestFile(t, "saved.json", text)
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", filepath.Join(t.TempDir(), "result.json")), "-latency-initial", initial)); err == nil {
				t.Fatal("malformed saved classification passed")
			}
		})
	}
}

func TestRecipientsParityLatencyNullSavedSamples(t *testing.T) {
	raw := parityLatencyTestReport(t, "answers", "  GET /api/v1/agents/{session_id}/answers: base p95 [400 400 400] p99 [1200 1200 1200]; head p95 [301 301 301] p99 [1100 1100 1100]; pass\n", "PASS")
	saved := filepath.Join(t.TempDir(), "saved.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("answers", saved), "-latency-report", raw)); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"BaseP95", "BaseP99", "HeadP95", "HeadP99"} {
		t.Run(field, func(t *testing.T) {
			state := parityLatencyTestRead(t, saved)
			samples := state["families"].([]any)[0].(map[string]any)["samples"].(map[string]any)
			samples[field].([]any)[0] = nil
			b, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			bad := parityLatencyTestFile(t, "null.json", string(b))
			out := filepath.Join(t.TempDir(), "out.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("answers", out), "-latency-initial", bad)); err == nil {
				t.Fatal("null saved percentile manufactured a zero-valued measurement")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("invalid saved samples published state: %v", err)
			}
		})
	}
}

func TestRecipientsParityLatencyMixedAnswersReasons(t *testing.T) {
	questionsFail := "| GET /api/v1/references/questions | 100 | 1 | 500 | 1,500 | 2,000 | 1 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 500 ms > 300 ms |\n"
	for _, tc := range []struct {
		reason string
		valid  bool
	}{
		{"p95 301 ms > 300 ms; 1 sent request has no request line", false},
		{"p99 1100 ms > 1,000 ms; 1 unexpected 304", false},
		{"p95 301 ms > 300 ms; p99 1100 ms > 1,000 ms", true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			report := parityLatencyTestFile(t, "answers.txt", questionsFail+"| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 301 | 1,100 | 1,200 | 1 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: "+tc.reason+" |\n")
			out := filepath.Join(t.TempDir(), "out.json")
			err := runRecipientsParity(append(parityLatencyTestArgs("answers", out), "-latency-answers-report", report))
			if (err == nil) != tc.valid {
				t.Fatalf("reason %q error = %v, want valid %v", tc.reason, err, tc.valid)
			}
		})
	}
}

func TestRecipientsParityLatencyIncompleteSiblingKeepsBreach(t *testing.T) {
	initial := parityLatencyTestFile(t, "initial.json", `{"latency":[{"family":"POST /a","base":null,"head":null,"verdict":"unjudged"},{"family":"POST /b","base":null,"head":null,"verdict":"unjudged"}]}`)
	for _, sibling := range []string{"", "  POST /b: base p95 [10 10] p99 [20 20]; head p95 [30 30] p99 [40 40]; FAIL\n"} {
		t.Run(sibling, func(t *testing.T) {
			raw := parityLatencyTestReport(t, "writes", "  POST /a: base p95 [100 100 100] p99 [200 200 200]; head p95 [501 501 501] p99 [600 600 600]; FAIL\n"+sibling, "FAIL: POST /a")
			partial := filepath.Join(t.TempDir(), "partial.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", partial), "-latency-parity", initial, "-latency-report", raw)); err == nil {
				t.Fatal("incomplete required-family report passed")
			}
			state := parityLatencyTestRead(t, partial)
			if state["verdict"] == "pass" || state["families"].([]any)[0].(map[string]any)["trigger"] == nil {
				t.Fatalf("complete sibling breach was not retained: %v", state)
			}
			below := parityLatencyTestReport(t, "writes", "  POST /a: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n  POST /b: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n", "FAIL: POST /a, POST /b")
			out := filepath.Join(t.TempDir(), "later.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-initial", partial, "-latency-report", below)); err == nil {
				t.Fatal("later below-limit samples erased complete sibling breach")
			}
			if got := parityLatencyTestRead(t, out); got["verdict"] != "fail" {
				t.Fatalf("later judgment = %v", got)
			}
		})
	}
}

func TestRecipientsParityLatencyRequiredFamilyAndEvidenceIntegrity(t *testing.T) {
	initial := parityLatencyTestFile(t, "parity.json", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
	raw := parityLatencyTestReport(t, "writes", "  PATCH /api/v1/issues/{key}: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n", "FAIL: PATCH /api/v1/issues/{key}")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", filepath.Join(t.TempDir(), "result.json")), "-latency-parity", initial, "-latency-report", raw)); err == nil {
		t.Fatal("comparative report omitted a required initial family")
	}
	before, err := os.ReadFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", raw), "-latency-report", raw)); err == nil {
		t.Fatal("judgment overwrote its raw evidence")
	}
	after, err := os.ReadFile(raw)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("raw evidence changed: %v", err)
	}
}

func TestRecipientsParityLatencyAnswersInitialRoutes(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			family := "GET /api/" + version + "/agents/{session_id}/answers"
			table := "| " + family + " | 100 | 1 | 300 | 1,000 | 1,200 | 1 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | pass |\n"
			initial := parityLatencyTestFile(t, "polls.txt", table)
			out := filepath.Join(t.TempDir(), "initial.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("answers", out), "-latency-answers-report", initial)); err != nil {
				t.Fatal(err)
			}
			if state := parityLatencyTestRead(t, out); state["verdict"] != "pass" {
				t.Fatalf("absolute equality did not pass: %v", state)
			}
			bad := parityLatencyTestFile(t, "duplicate.txt", table+table)
			if err := runRecipientsParity(append(parityLatencyTestArgs("answers", filepath.Join(t.TempDir(), "bad.json")), "-latency-answers-report", bad)); err == nil {
				t.Fatal("duplicate answers row passed")
			}
		})
	}
}

func TestRecipientsParityLatencyFirstValidOriginal(t *testing.T) {
	for _, tc := range []struct{ sample, classification, verdict string }{
		{`{"count":10,"p95_ms":500,"p99_ms":2000}`, "within", "pass"},
		{`{"count":10,"p95_ms":501,"p99_ms":2000}`, "OVER", "OVER"},
	} {
		t.Run(tc.classification, func(t *testing.T) {
			missing := parityLatencyTestFile(t, "missing.json", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":null,"verdict":"unjudged"}]}`)
			saved := filepath.Join(t.TempDir(), "initial.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", saved), "-latency-parity", missing)); err != nil {
				t.Fatal(err)
			}
			valid := parityLatencyTestFile(t, "valid.json", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":`+tc.sample+`,"verdict":"`+tc.classification+`"}]}`)
			out := filepath.Join(t.TempDir(), "valid.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-initial", saved, "-latency-parity", valid)); err != nil {
				t.Fatal(err)
			}
			state := parityLatencyTestRead(t, out)
			family := state["families"].([]any)[0].(map[string]any)
			if state["verdict"] != tc.verdict || family["initial"] != tc.classification || family["initial_head"] == nil {
				t.Fatalf("first valid original measurement did not replace unjudged: %v", state)
			}
		})
	}
	over := parityLatencyTestFile(t, "over.json", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":2000},"verdict":"OVER"}]}`)
	savedOver := filepath.Join(t.TempDir(), "over.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", savedOver), "-latency-parity", over)); err != nil {
		t.Fatal(err)
	}
	below := parityLatencyTestFile(t, "below.json", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":100,"p99_ms":200},"verdict":"within"}]}`)
	merged := filepath.Join(t.TempDir(), "merged.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", merged), "-latency-initial", savedOver, "-latency-parity", below)); err != nil {
		t.Fatal(err)
	}
	state := parityLatencyTestRead(t, merged)
	family := state["families"].([]any)[0].(map[string]any)
	if state["verdict"] != "OVER" || family["trigger"] == nil {
		t.Fatalf("later within original measurement erased prior breach trigger: %v", state)
	}
}

func TestRecipientsParityLatencyExistingOutputCannotResetTrigger(t *testing.T) {
	initial := parityLatencyTestFile(t, "parity.json", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
	out := filepath.Join(t.TempDir(), "initial.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-parity", initial)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := runRecipientsParity(parityLatencyTestArgs("writes", out)); err == nil {
		t.Fatal("omitting the saved initial state reset an existing breach")
	}
	after, err := os.ReadFile(out)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("existing breach state changed: %v", err)
	}
}

func parityLatencyTestFamily(t *testing.T, state map[string]any, name string) map[string]any {
	t.Helper()
	for _, value := range state["families"].([]any) {
		family := value.(map[string]any)
		if family["family"] == name {
			return family
		}
	}
	t.Fatalf("required family %q disappeared: %v", name, state)
	return nil
}

func TestRecipientsParityLatencyOriginalSiblingValidity(t *testing.T) {
	valid := `{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}`
	for _, invalid := range []string{
		`{"family":"POST /b","base":null,"head":{"count":10,"p95_ms":"bad","p99_ms":20},"verdict":"within"}`,
		`{"family":"POST /b","base":null,"head":{"count":10,"p95_ms":null,"p99_ms":20},"verdict":"within"}`,
		`{"family":"POST /b","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"within"}`,
	} {
		for _, first := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/invalid-first=%v", invalid, first), func(t *testing.T) {
				rows := valid + "," + invalid
				if first {
					rows = invalid + "," + valid
				}
				original := parityLatencyTestFile(t, "original.json", `{"latency":[`+rows+`]}`)
				saved := filepath.Join(t.TempDir(), "saved.json")
				_ = runRecipientsParity(append(parityLatencyTestArgs("writes", saved), "-latency-parity", original))
				state := parityLatencyTestRead(t, saved)
				a := parityLatencyTestFamily(t, state, "POST /a")
				b := parityLatencyTestFamily(t, state, "POST /b")
				if state["verdict"] == "pass" || a["trigger"] == nil || b["trigger"] != nil || b["initial_head"] != nil {
					t.Fatalf("original sibling validity was not retained independently: %v", state)
				}
				onlyA := parityLatencyTestFile(t, "only-a.json", `{"latency":[`+valid+`]}`)
				omitted := filepath.Join(t.TempDir(), "omitted.json")
				_ = runRecipientsParity(append(parityLatencyTestArgs("writes", omitted), "-latency-initial", saved, "-latency-parity", onlyA))
				omittedState := parityLatencyTestRead(t, omitted)
				if b := parityLatencyTestFamily(t, omittedState, "POST /b"); b["verdict"] == "pass" {
					t.Fatalf("omitted unresolved original family became pass: %v", omittedState)
				}
				replacement := parityLatencyTestFile(t, "replacement.json", `{"latency":[{"family":"POST /b","base":null,"head":{"count":10,"p95_ms":10,"p99_ms":20},"verdict":"within"}]}`)
				resolved := filepath.Join(t.TempDir(), "resolved.json")
				if err := runRecipientsParity(append(parityLatencyTestArgs("writes", resolved), "-latency-initial", omitted, "-latency-parity", replacement)); err != nil {
					t.Fatal(err)
				}
				resolvedState := parityLatencyTestRead(t, resolved)
				if parityLatencyTestFamily(t, resolvedState, "POST /b")["verdict"] != "pass" || parityLatencyTestFamily(t, resolvedState, "POST /a")["trigger"] == nil {
					t.Fatalf("replacement did not resolve only its family: %v", resolvedState)
				}
			})
		}
	}
}

func TestRecipientsParityLatencyAnswersSiblingValidity(t *testing.T) {
	a := "GET /api/v1/agents/{session_id}/answers"
	b := "GET /api/v2/agents/{session_id}/answers"
	valid := "| " + a + " | 100 | 1 | 301 | 600 | 700 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 301 ms > 300 ms |\n"
	invalid := "| " + b + " | 100 | 1 | 20 | 30 | 40 | 0 | 0 | 0 | 1.0 | 100 | 0 | 101 | 100 | 100 | 0 | FAIL: 1 sent request has no request line |\n"
	for _, first := range []bool{true, false} {
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			table := valid + invalid
			if first {
				table = invalid + valid
			}
			original := parityLatencyTestFile(t, "answers.txt", table)
			saved := filepath.Join(t.TempDir(), "saved.json")
			_ = runRecipientsParity(append(parityLatencyTestArgs("answers", saved), "-latency-answers-report", original))
			state := parityLatencyTestRead(t, saved)
			if state["verdict"] == "pass" || parityLatencyTestFamily(t, state, a)["trigger"] == nil || parityLatencyTestFamily(t, state, b)["trigger"] != nil {
				t.Fatalf("answers siblings were not independently classified: %v", state)
			}
			replacement := parityLatencyTestFile(t, "replacement.txt", strings.Replace(invalid, "FAIL: 1 sent request has no request line", "pass", 1))
			resolved := filepath.Join(t.TempDir(), "resolved.json")
			if err := runRecipientsParity(append(parityLatencyTestArgs("answers", resolved), "-latency-initial", saved, "-latency-answers-report", replacement)); err != nil {
				t.Fatal(err)
			}
			resolvedState := parityLatencyTestRead(t, resolved)
			if parityLatencyTestFamily(t, resolvedState, b)["verdict"] != "pass" || parityLatencyTestFamily(t, resolvedState, a)["trigger"] == nil {
				t.Fatalf("valid answers replacement did not preserve earlier breach: %v", resolvedState)
			}
		})
	}
}

func TestRecipientsParityLatencyDiscoveredIncompleteFamily(t *testing.T) {
	a := "  POST /a: base p95 [700 700 700] p99 [2100 2100 2100]; head p95 [501 501 501] p99 [600 600 600]; pass\n"
	b := "  POST /b: base p95 [10 10] p99 [20 20]; head p95 [30 30] p99 [40 40]; FAIL\n"
	raw := parityLatencyTestReport(t, "writes", a+b, "FAIL: POST /b")
	saved := filepath.Join(t.TempDir(), "saved.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", saved), "-latency-report", raw)); err == nil {
		t.Fatal("new incomplete comparative family passed")
	}
	state := parityLatencyTestRead(t, saved)
	if parityLatencyTestFamily(t, state, "POST /b")["verdict"] == "pass" || parityLatencyTestFamily(t, state, "POST /a")["trigger"] == nil {
		t.Fatalf("discovered family inventory or valid sibling breach was lost: %v", state)
	}
	onlyA := parityLatencyTestReport(t, "writes", a, "PASS")
	omitted := filepath.Join(t.TempDir(), "omitted.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", omitted), "-latency-initial", saved, "-latency-report", onlyA)); err == nil {
		t.Fatal("omitting new incomplete family made the report pass")
	}
	omittedState := parityLatencyTestRead(t, omitted)
	if omittedState["verdict"] == "pass" || parityLatencyTestFamily(t, omittedState, "POST /b")["verdict"] == "pass" {
		t.Fatalf("omitted family requirement disappeared: %v", omittedState)
	}
	complete := parityLatencyTestReport(t, "writes", "  POST /a: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n  POST /b: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n", "FAIL: POST /a, POST /b")
	out := filepath.Join(t.TempDir(), "complete.json")
	if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-initial", omitted, "-latency-report", complete)); err == nil {
		t.Fatal("later below-limit samples erased prior A breach")
	}
	final := parityLatencyTestRead(t, out)
	if final["verdict"] != "fail" || parityLatencyTestFamily(t, final, "POST /b")["verdict"] != "pass" {
		t.Fatalf("complete replacement did not resolve B while preserving A fallback: %v", final)
	}
}

func TestRecipientsParityLatencyMissingFooterAndInvalidToken(t *testing.T) {
	header := "figure writes measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n"
	valid := "  POST /a: base p95 [10 10 10] p99 [20 20 20]; head p95 [501 501 501] p99 [600 600 600]; FAIL\n"
	for _, footer := range []string{"", "FAIL: POST /a\n"} {
		t.Run("unconfirmed pass/"+strings.TrimSpace(footer), func(t *testing.T) {
			for _, triggered := range []bool{true, false} {
				t.Run(fmt.Sprintf("triggered=%v", triggered), func(t *testing.T) {
					prior := ""
					if triggered {
						original := parityLatencyTestFile(t, "over.json", `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
						prior = filepath.Join(t.TempDir(), "over.json")
						if err := runRecipientsParity(append(parityLatencyTestArgs("writes", prior), "-latency-parity", original)); err != nil {
							t.Fatal(err)
						}
					}
					row := "  POST /a: base p95 [40 40 40] p99 [50 50 50]; head p95 [20 20 20] p99 [30 30 30]; pass\n"
					raw := parityLatencyTestFile(t, "unconfirmed.txt", header+row+footer)
					unconfirmed := filepath.Join(t.TempDir(), "unconfirmed.json")
					args := append(parityLatencyTestArgs("writes", unconfirmed), "-latency-report", raw)
					if prior != "" {
						args = append(args, "-latency-initial", prior)
					}
					if err := runRecipientsParity(args); err == nil {
						t.Fatal("unconfirmed comparative pass was accepted")
					}
					state := parityLatencyTestRead(t, unconfirmed)
					if state["verdict"] != "unjudged" || parityLatencyTestFamily(t, state, "POST /a")["samples"] == nil {
						t.Fatalf("unconfirmed complete row was not retained: %v", state)
					}
					replacement := parityLatencyTestFile(t, "replacement.json", `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":25,"p99_ms":35},"verdict":"within"}]}`)
					replaced := filepath.Join(t.TempDir(), "replaced.json")
					if err := runRecipientsParity(append(parityLatencyTestArgs("writes", replaced), "-latency-initial", unconfirmed, "-latency-parity", replacement)); err != nil {
						t.Fatal(err)
					}
					got := parityLatencyTestRead(t, replaced)
					family := parityLatencyTestFamily(t, got, "POST /a")
					want := "pass"
					if triggered {
						want = "OVER"
					}
					if got["verdict"] != want || family["samples"] != nil || (family["trigger"] != nil) != triggered {
						t.Fatalf("valid original certified an unconfirmed comparison: %v, want %s without samples", got, want)
					}
					confirmed := parityLatencyTestFile(t, "confirmed.txt", header+row+"PASS\n")
					out := filepath.Join(t.TempDir(), "confirmed.json")
					if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-initial", replaced, "-latency-report", confirmed)); err != nil {
						t.Fatalf("confirmed comparison did not resolve the family: %v", err)
					}
					if final := parityLatencyTestRead(t, out); final["verdict"] != "pass" {
						t.Fatalf("confirmed judgment = %v", final)
					}
				})
			}
		})
	}
	t.Run("missing footer retains complete breach", func(t *testing.T) {
		raw := parityLatencyTestFile(t, "raw.txt", header+valid)
		out := filepath.Join(t.TempDir(), "out.json")
		if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-report", raw)); err == nil {
			t.Fatal("missing aggregate footer passed")
		}
		state := parityLatencyTestRead(t, out)
		if state["verdict"] == "pass" || parityLatencyTestFamily(t, state, "POST /a")["trigger"] == nil {
			t.Fatalf("last complete row lost with missing aggregate footer: %v", state)
		}
	})
	t.Run("invalid integer token", func(t *testing.T) {
		raw := parityLatencyTestFile(t, "raw.txt", header+"  POST /b: base p95 [10 10 10] p99 [20 20 20]; head p95 [501 - 501 501] p99 [600 600 600]; FAIL\n"+valid+"FAIL: POST /b, POST /a\n")
		out := filepath.Join(t.TempDir(), "out.json")
		if err := runRecipientsParity(append(parityLatencyTestArgs("writes", out), "-latency-report", raw)); err == nil {
			t.Fatal("invalid percentile token passed")
		}
		state := parityLatencyTestRead(t, out)
		b := parityLatencyTestFamily(t, state, "POST /b")
		if b["trigger"] != nil || b["samples"] != nil || parityLatencyTestFamily(t, state, "POST /a")["trigger"] == nil {
			t.Fatalf("invalid token manufactured a sample or discarded valid sibling: %v", state)
		}
	})
}

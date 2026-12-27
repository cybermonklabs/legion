package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSearchTimesWritesTheWindowsSearchLinesWithNoTextOrCaller(t *testing.T) {
	step := t.TempDir()
	writeJudgeStepJSON(t, step, reportFile, report{Run: reportRun{Window: reportWindow{From: winStart, To: winStart.Add(time.Hour)}}})
	writeJudgeStepJSON(t, step, judgeInputFile, judgeInputJSON{Void: &voidReadings{SearchDegraded: &searchDegradedReading{Answers: 3}}})
	line := func(after time.Duration, rest string) string {
		return "time=" + winStart.Add(after).Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: request" method=GET route=/api/v1/search path=/api/v1/search ` +
			`caller_kind=session caller=example-caller search_key="example words" ` + rest
	}
	srv := httptest.NewServer(&fakeJobLogging{maxPage: 2, at: winStart, lines: []string{
		line(-time.Second, "status=200 elapsed_ms=11"),
		line(0, "status=200 elapsed_ms=12 search_shape=keyword"),
		line(time.Minute, "status=200 elapsed_ms=2501 search_shape=meaning-ask"),
		line(time.Hour-time.Millisecond, "status=200 elapsed_ms=40 search_degraded=meaning_timeout search_shape=meaning-ask search_fallback=keyword"),
		line(time.Hour, "status=200 elapsed_ms=13"),
	}})
	defer srv.Close()
	var out strings.Builder
	if err := searchTimesCommand(t.Context(), []string{"-step", step, "-project", "example-project", "-namespace", "example", "-pod-prefix", "example-run-", "-logging-api", srv.URL},
		&out, cloudsqlTestTokens, loggingPacing{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(step, searchTimesFile))
	if err != nil {
		t.Fatal(err)
	}
	at := func(after time.Duration) string { return winStart.Add(after).Format(time.RFC3339Nano) }
	want := "time,route,status,elapsed_ms,search_degraded,search_meaning_partial,search_shape,search_fallback\n" +
		at(0) + ",GET /api/v1/search,200,12,,,keyword,\n" +
		at(time.Minute) + ",GET /api/v1/search,200,2501,,,meaning-ask,\n" +
		at(time.Hour-time.Millisecond) + ",GET /api/v1/search,200,40,meaning_timeout,,meaning-ask,keyword\n"
	if string(b) != want {
		t.Errorf("the file holds\n%s\nwant the window's three lines alone, with no text and no caller:\n%s", b, want)
	}
	if !strings.Contains(out.String(), "3 rows, 2 slower than 2.5 s or degraded; judge-input.json: 3 search answers counted") {
		t.Errorf("the command printed %q, want its counts beside the judge's", out.String())
	}
}

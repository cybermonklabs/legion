package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
	if err := searchTimesCommand(t.Context(), []string{"-step", step, "-project", "example-project", "-view", mixTestView, "-namespace", "example", "-pod-prefix", "example-run-", "-logging-api", srv.URL},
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

type fakeLogView struct {
	fakeJobLogging
	status int
	names  int
}

func (f *fakeLogView) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/v2/"+mixTestView+"/logs" {
		f.names++
		if f.status != http.StatusOK {
			http.Error(w, http.StatusText(f.status), f.status)
			return
		}
		_, _ = w.Write([]byte("{}"))
		return
	}
	f.fakeJobLogging.ServeHTTP(w, r)
}

func searchTimesStep(t *testing.T) string {
	t.Helper()
	step := t.TempDir()
	writeJudgeStepJSON(t, step, reportFile, report{Run: reportRun{Window: reportWindow{From: winStart, To: winStart.Add(time.Hour)}}})
	writeJudgeStepJSON(t, step, judgeInputFile, judgeInputJSON{Void: &voidReadings{SearchDegraded: &searchDegradedReading{Answers: 4}}})
	return step
}

// TestAViewThatGivesNoLineSaysWhy: the Job's files and the search answers' times are read alike.
func TestAViewThatGivesNoLineSaysWhy(t *testing.T) {
	commands := map[string]func(url string, view ...string) error{
		"search-times": func(url string, view ...string) error {
			return searchTimesCommand(t.Context(), append([]string{"-step", searchTimesStep(t), "-project", "example-project", "-namespace", "example", "-pod-prefix", "example-run-",
				"-logging-api", url}, view...), io.Discard, cloudsqlTestTokens, loggingPacing{})
		},
		"job-files-fetch": func(url string, view ...string) error {
			return jobFilesFetchCommand(t.Context(), append([]string{"-project", "example-project", "-namespace", "example", "-job", "example-job", "-run", "run-7",
				"-from", winStart.Format(time.RFC3339), "-to", winStart.Add(time.Hour).Format(time.RFC3339), "-out", t.TempDir(), "-logging-api", url}, view...), cloudsqlTestTokens, loggingPacing{})
		},
	}
	for name, command := range commands {
		for _, tt := range []struct {
			what   string
			status int
			view   []string
			want   string
		}{
			{"an empty view", http.StatusOK, []string{"-view", mixTestView}, "can be read and holds no line of"},
			{"a view that is not there", http.StatusNotFound, []string{"-view", mixTestView}, "Cloud Logging answered 404"},
			{"a view that is refused", http.StatusForbidden, []string{"-view", mixTestView}, "Cloud Logging answered 403"},
			{"no view", http.StatusOK, nil, "-view is required"},
			{"a project in place of a view", http.StatusOK, []string{"-view", "projects/example-project"}, "is not projects/<p>/locations/<l>/buckets/<b>/views/<v>"},
		} {
			view := &fakeLogView{status: tt.status}
			srv := httptest.NewServer(view)
			err := command(srv.URL, tt.view...)
			srv.Close()
			if err == nil || !strings.Contains(err.Error(), tt.want) || (tt.status != http.StatusOK && strings.Contains(err.Error(), "holds no line")) {
				t.Errorf("%s of %s ended with %v, want %q", name, tt.what, err, tt.want)
			}
		}
	}
}

func TestSearchTimesClassesALineOfServerLogAsItsWholeLine(t *testing.T) {
	var whole []string
	add := func(status int, marks string) {
		at := winStart.Add(time.Duration(len(whole)+1) * time.Second)
		whole = append(whole, requestLineAt(at, "GET", "/api/v1/search", status, 5)+marks)
	}
	for _, row := range searchClassTable {
		marks := ""
		if row.degraded != "" {
			marks += " search_degraded=" + row.degraded
		}
		if row.shape != "" {
			marks += " search_shape=" + strings.Replace(row.shape, "*", "every", 1)
		}
		if row.fallback != "" {
			marks += " search_fallback=" + row.fallback
		}
		add(http.StatusOK, marks)
		add(http.StatusServiceUnavailable, marks)
	}
	add(http.StatusOK, ` search_degraded="" search_shape=keyword-busy`)
	add(http.StatusOK, markGraphCold)
	add(http.StatusOK, markIndexesBuilding)
	add(http.StatusOK, "")
	classes := map[string]bool{}
	x := searchExtracts{run: "i0001-1", start: winStart.Unix()}
	var built []string
	for _, text := range whole {
		line, ok := parseRequestLine(time.Time{}, text)
		if !ok {
			t.Fatalf("%s does not read", text)
		}
		extract, unlisted := x.next(line)
		if len(unlisted) > 0 {
			t.Fatalf("%s: %s is on no list", text, unlisted)
		}
		again, ok := parseRequestLine(time.Time{}, extract)
		if !ok || again.degradedClass() != line.degradedClass() {
			t.Errorf("%s has the class %q, and its built line %s has %q (read: %t)", text, line.degradedClass(), extract, again.degradedClass(), ok)
		}
		classes[line.degradedClass()] = true
		built = append(built, extract)
	}
	for _, class := range append(slices.Clone(searchClasses), "") {
		if !classes[class] {
			t.Errorf("no line of this test has the class %q", class)
		}
	}
	rows := func(lines []string) (string, string) {
		srv := httptest.NewServer(&fakeJobLogging{maxPage: 3, at: winStart, lines: lines})
		defer srv.Close()
		step := searchTimesStep(t)
		var out strings.Builder
		if err := searchTimesCommand(t.Context(), []string{"-step", step, "-project", "example-project", "-view", mixTestView, "-namespace", "example", "-pod-prefix", "example-run-",
			"-logging-api", srv.URL}, &out, cloudsqlTestTokens, loggingPacing{}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(step, searchTimesFile))
		if err != nil {
			t.Fatal(err)
		}
		return string(b), out.String()
	}
	fromWhole, said := rows(whole)
	if strings.Contains(said, "numbered") {
		t.Errorf("of whole lines, which have no number, the command says %q", said)
	}
	fromBuilt, _ := rows(built)
	if fromWhole != fromBuilt {
		t.Errorf("the rows of the built lines are\n%s\nwant the whole lines' rows\n%s", fromBuilt, fromWhole)
	}
	if _, said := rows(slices.Delete(slices.Clone(built), 4, 7)); !strings.Contains(said, fmt.Sprintf("the servers numbered %d search answers from the first to the last line read of each, and %d of them were read", len(built), len(built)-3)) {
		t.Errorf("with three lines lost, the command says %q", said)
	}
}

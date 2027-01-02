package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logging"
)

const serverLogTestRun = "i0001-7"

var serverLogTestStart = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

var searchExtractLine = regexp.MustCompile(`^time=[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,9})?Z level=INFO msg="dispatch: request" extract=request/2 run=i[0-9]{4,5}-[0-9]{1,6} start=[0-9]{10} seq=[0-9]{1,12} (method=GET route=(/api/v1/projects/[{]key[}]/related|/api/v1/search|/api/v2/search-results|/api/v1/search/results)|method=POST route=(/api/v1/projects/[{]key[}]/related|/api/v2/projects/[{]key[}]/related-searches)) status=[1-5][0-9]{2} elapsed_ms=[0-9]{1,9} search_degraded=(""|embedder_unavailable|meaning_timeout|indexes_building|meaning_partial|unlisted|unmarked)( search_meaning_partial=(graph_missing|graph_cold|reach_failed|graph_held|filter_budget|unlisted))?( search_shape=(none|issue-key|unlisted|keyword(-degraded|-busy)?|meaning-(every|scoped|joined|as-of|as-of-scoped)([+]vectors)?))?( search_fallback=(keyword|keyword-cancelled|unlisted))?$`)

var serverLogPlanted = []string{"example-document-name", "example-login", "Example Title Of A Page", "zyxgloop", "example-branch"}

func serverRequestLine(t *testing.T, method, route, target string, note func(context.Context)) string {
	t.Helper()
	var line bytes.Buffer
	h := accesslog.HandlerOn(route, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		note(r.Context())
		_, _ = io.WriteString(w, "{}")
	}), nil, slog.New(logging.NewCloudHandler(&line)), nil)
	r := httptest.NewRequest(method, target, http.NoBody)
	r.Header.Set("User-Agent", "zyxgloop/1.0 (example-login)")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if !strings.Contains(line.String(), accesslog.Message) {
		t.Fatalf("the server's own handler wrote %q, no request line", line.String())
	}
	return line.String()
}

func serverLogOf(t *testing.T, input string, change func(*serverLogConfig)) (status int, output, dir string, err error) {
	t.Helper()
	dir = t.TempDir()
	from := filepath.Join(t.TempDir(), "lines")
	if err := os.WriteFile(from, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := serverLogConfig{dir: dir, run: serverLogTestRun, segmentBytes: 1 << 20, limit: 1 << 30, queueBytes: 1 << 20, stuckAfter: 20 * time.Second,
		command: []string{"cat", from}, stdout: &out, create: createServerLogFile}
	if change != nil {
		change(&c)
	}
	status, err = serveServerLog(c)
	return status, out.String(), dir, err
}

func readServerLogOf(t *testing.T, o serverLogReadOptions) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := readServerLog(o, &out)
	return out.String(), err
}

func wholeServerLog() serverLogReadOptions { return serverLogReadOptions{from: -1, tail: -1} }

func extractsOf(output string) []string {
	var out []string
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, "time=") {
			out = append(out, strings.TrimSuffix(line, "\n"))
		}
	}
	return out
}

// TestServerLogPrintsOneBuiltLineForEachSearchAnswerAndKeepsEveryLine: the lines are the ones that the
// server's own handler writes, and one with the same fields as text.
func TestServerLogPrintsOneBuiltLineForEachSearchAnswerAndKeepsEveryLine(t *testing.T) {
	t.Parallel()
	target := "/api/v1/search?q=Example+Title+Of+A+Page+zyxgloop&doc=example-document-name"
	var input strings.Builder
	var want []string
	for i, m := range familyMounts(familySearch) {
		input.WriteString(serverRequestLine(t, m.Method, m.Pattern, target, func(ctx context.Context) {
			accesslog.NoteSearch(ctx, "zyxgloop", "meaning-every+vectors")
			accesslog.NoteSearchFallback(ctx, "keyword")
			accesslog.NoteSearchDegraded(ctx, "meaning_partial", "graph_cold")
		}))
		want = append(want, fmt.Sprintf(" seq=%d method=%s route=%s status=200 elapsed_ms=0 search_degraded=meaning_partial search_meaning_partial=graph_cold search_shape=meaning-every+vectors search_fallback=keyword", i+1, m.Method, m.Pattern))
	}
	for _, other := range []string{
		serverRequestLine(t, http.MethodGet, "/api/v1/issues/{key}", "/api/v1/issues/example-document-name", func(context.Context) {}),
		"time=2026-12-21T10:00:00Z level=INFO msg=\"dispatch: opened example-document-name\" by=example-login title=\"Example Title Of A Page\" branch=example-branch\n",
		`{"time":"2026-12-21T10:00:00Z","severity":"ERROR","message":"zyxgloop","error":"example-branch: dispatch: request refused"}` + "\n",
		"panic: zyxgloop example-login\n\ngoroutine 1 [running]:\n\texample-document-name.go:1 example-branch\n",
		"time=2026-12-21T10:00:00Z level=INFO msg=\"dispatch: example-login\n",
		`{"time":"2026-12-21T10:00:00Z","message":"zyxgloop` + "\n",
	} {
		input.WriteString(other)
	}
	input.WriteString(`time=2026-12-21T10:00:01.5Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search path=/example-document-name caller=example-login user_agent="Example Title Of A Page route=/zyxgloop" status=503 elapsed_ms=2501 search_degraded="" branch=example-branch`)
	want = append(want, fmt.Sprintf(` seq=%d method=GET route=/api/v1/search status=503 elapsed_ms=2501 search_degraded=""`, len(want)+1))

	status, output, dir, err := serverLogOf(t, input.String(), nil)
	if status != 0 || err != nil {
		t.Fatalf("the filter ended with %d, %v", status, err)
	}
	for _, planted := range serverLogPlanted {
		if !strings.Contains(input.String(), planted) {
			t.Fatalf("the server's output does not hold %q, so this test plants nothing", planted)
		}
		if strings.Contains(output, planted) {
			t.Errorf("the output holds %q", planted)
		}
	}
	got := extractsOf(output)
	if len(got) != len(want) {
		t.Fatalf("the output holds %d lines of answers, want %d:\n%s", len(got), len(want), output)
	}
	for i, line := range got {
		if !searchExtractLine.MatchString(line) {
			t.Errorf("line %d does not have the form: %s", i+1, line)
		}
		_, rest, _ := strings.Cut(line, " seq=")
		if rest = regexp.MustCompile(`elapsed_ms=[0-9] `).ReplaceAllString(rest, "elapsed_ms=0 "); " seq="+rest != want[i] {
			t.Errorf("line %d ends in %q, want %q", i+1, " seq="+rest, want[i])
		}
	}
	if others := strings.Count(output, "\n") - len(got); others != 1 || !strings.Contains(output, "loadtest: server log ended lines=") {
		t.Errorf("the output holds %d lines beside the answers', want the one that counts:\n%s", others, output)
	}
	o := wholeServerLog()
	o.dir = dir
	if kept, err := readServerLogOf(t, o); err != nil || kept != input.String() {
		t.Errorf("the log holds %d bytes (%v), want the server's %d unchanged", len(kept), err, input.Len())
	}
}

func TestServerLogTakesTheRunOfAnIssueOfFourOrFiveDigits(t *testing.T) {
	t.Parallel()
	for run, want := range map[string]string{
		"i0001-7": "name the server's command", "i10253-11": "name the server's command",
		"i425-1": "does not have the form", "i102530-1": "does not have the form",
	} {
		err := runServerLog([]string{"-dir", t.TempDir(), "-limit-bytes", "1073741824", "-run", run})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("-run %s with no command: %v, want %q", run, err, want)
		}
	}
}

func TestServerLogGivesEachAnswerALineThatSaysWhetherItWasDegradedAndHidesAValueOnNoList(t *testing.T) {
	t.Parallel()
	line := func(marks string) string {
		return `time=2026-12-21T10:00:00Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=200 elapsed_ms=5` + marks + "\n"
	}
	answers := []struct{ marks, want string }{
		{" search_shape=zyxgloop search_fallback=zyxgloop", ` search_degraded="" search_shape=unlisted search_fallback=unlisted`},
		{" search_shape=zyxgloop", ` search_degraded="" search_shape=unlisted`},
		{" search_degraded=zyxgloop", " search_degraded=unlisted"},
		{" search_degraded=meaning_timeout search_shape=keyword", " search_degraded=meaning_timeout search_shape=keyword"},
		{" search_shape=keyword-busy", " search_degraded=unmarked search_shape=keyword-busy"},
		{" search_shape=issue-key", ` search_degraded="" search_shape=issue-key`},
	}
	var input strings.Builder
	for _, answer := range answers {
		input.WriteString(line(answer.marks))
	}
	_, output, _, err := serverLogOf(t, input.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := extractsOf(output)
	if len(got) != len(answers) {
		t.Fatalf("the output holds %d lines of answers, want %d:\n%s", len(got), len(answers), output)
	}
	for i, answer := range answers {
		want := fmt.Sprintf(" seq=%d method=GET route=/api/v1/search status=200 elapsed_ms=5%s", i+1, answer.want)
		if !searchExtractLine.MatchString(got[i]) || !strings.HasSuffix(got[i], want) {
			t.Errorf("the line of%s is %q, want the form and the end %q", answer.marks, got[i], want)
		}
	}
	for _, field := range []string{searchDegradedField, searchShapeField, searchFallbackField} {
		if n := strings.Count(output, "a search answer's "+field+" is on no list"); n != 1 {
			t.Errorf("the output names %s %d times, want once:\n%s", field, n, output)
		}
	}
	if strings.Contains(output, "zyxgloop") {
		t.Errorf("the output holds the value:\n%s", output)
	}
}

func TestServerLogStopsTheServerAtARequestLineInAFormItDoesNotKnow(t *testing.T) {
	t.Parallel()
	for name, line := range map[string]string{
		"another name of the message": `{"time":"2026-12-21T10:00:00Z","level":"INFO","event":"dispatch: request","method":"GET","route":"/api/v1/search","status":200,"elapsed_ms":4,"caller":"zyxgloop"}`,
		"a status in words":           `time=2026-12-21T10:00:00Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=zyxgloop elapsed_ms=4`,
		"a quote that does not close": `time=2026-12-21T10:00:00Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=200 elapsed_ms=4 caller="zyxgloop`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			status, output, dir, err := serverLogOf(t, line+"\n", func(c *serverLogConfig) {
				c.command = []string{"sh", "-c", `cat "$1"; exec sleep 60`, "sh", c.command[1]}
			})
			if status != serverLogStoppedExit || err == nil || !strings.Contains(err.Error(), serverLogStops[serverLogStopForm]) {
				t.Errorf("the filter ended with %d, %v, want %d and the sentence of an unknown form", status, err, serverLogStoppedExit)
			}
			if strings.Contains(output+fmt.Sprint(err), "zyxgloop") {
				t.Errorf("the output or the error holds the line's value:\n%s\n%v", output, err)
			}
			o := wholeServerLog()
			o.dir = dir
			kept, err := readServerLogOf(t, o)
			var with exitStatusError
			if kept != line+"\n" || !errors.As(err, &with) || with.status != serverLogReadStopped {
				t.Errorf("the reader gave %q and %v, want the line and exit %d", kept, err, serverLogReadStopped)
			}
		})
	}
}

func TestServerLogEndsWithTheServersStatusAndPassesItsSignals(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, script string
		signal       os.Signal
		status       int
		kept         string
	}{
		{"its exit status", `echo last; exit 3`, nil, 3, "last\n"},
		{"the signal that ended it", `echo last; kill -KILL $$`, nil, 137, "last\n"},
		{"a termination that it handles", `trap 'echo final; exit 7' TERM; echo up; while :; do sleep 0.05; done`, syscall.SIGTERM, 7, "up\nfinal\n"},
		{"a termination that it does not handle", `echo up; exec sleep 60`, syscall.SIGTERM, 143, "up\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			signals := make(chan os.Signal, 1)
			status, _, kept, _ := serverLogOf(t, "", func(c *serverLogConfig) {
				dir := c.dir
				c.command, c.signals = []string{"sh", "-c", tt.script}, signals
				if tt.signal != nil {
					go func() {
						for !strings.Contains(keptServerLog(dir), "up\n") {
							time.Sleep(10 * time.Millisecond)
						}
						signals <- tt.signal
					}()
				}
			})
			if status != tt.status {
				t.Errorf("the filter ended with %d, want %d", status, tt.status)
			}
			if kept := keptServerLog(kept); kept != tt.kept {
				t.Errorf("the log holds %q, want %q", kept, tt.kept)
			}
		})
	}
}

func keptServerLog(dir string) string {
	var all strings.Builder
	paths, _ := filepath.Glob(filepath.Join(dir, "*", "*"+serverLogSuffix))
	for _, path := range paths {
		b, _ := os.ReadFile(path)
		all.Write(b)
	}
	return all.String()
}

type stuckWriter struct{}

func (stuckWriter) Write([]byte) (int, error) { select {} }

func TestServerLogStopsTheServerWhereItCannotKeepALine(t *testing.T) {
	t.Parallel()
	const longRun = `echo $$ >"$1"; i=0; while [ $i -lt 1000000 ]; do i=$((i+1)); echo "time=2026-12-21T10:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/search status=200 elapsed_ms=5"; done`
	for _, tt := range []struct {
		name, word string
		change     func(*testing.T, *serverLogConfig)
	}{
		{"a full disk", serverLogStopDisk, func(_ *testing.T, c *serverLogConfig) {
			files := 0
			c.create = func(path string) (*os.File, error) {
				if files++; files == 3 {
					return os.OpenFile("/dev/full", os.O_WRONLY, 0)
				}
				return createServerLogFile(path)
			}
		}},
		{"a reader that stays behind", serverLogStopLimit, func(t *testing.T, c *serverLogConfig) {
			c.limit = 5 * c.segmentBytes
			c.create = func(path string) (*os.File, error) {
				if filepath.Base(path) == fmt.Sprintf("%020d%s", 0, serverLogSuffix) {
					reader, err := openServerLogReader(filepath.Dir(path), 0)
					if err != nil {
						return nil, err
					}
					t.Cleanup(func() { _ = reader.mark.Close() })
				}
				return createServerLogFile(path)
			}
		}},
		{"an output that nobody takes", serverLogStopStuck, func(_ *testing.T, c *serverLogConfig) {
			c.stdout, c.stuckAfter = stuckWriter{}, time.Second
		}},
		{"an output that does not take the one answer of a quiet server", serverLogStopStuck, func(_ *testing.T, c *serverLogConfig) {
			c.stdout, c.stuckAfter = stuckWriter{}, time.Second
			c.command[2] = `echo $$ >"$1"; echo 'time=2026-12-21T10:00:00Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=200 elapsed_ms=5'; exec sleep 40`
		}},
		{"an output that is closed", serverLogStopOut, func(t *testing.T, c *serverLogConfig) {
			from, to, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			_ = from.Close()
			c.stdout = to
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pid := filepath.Join(t.TempDir(), "pid")
			status, _, dir, err := serverLogOf(t, "", func(c *serverLogConfig) {
				c.command, c.segmentBytes = []string{"sh", "-c", longRun, "sh", pid}, 1<<16
				tt.change(t, c)
			})
			if status != serverLogStoppedExit || err == nil || !strings.Contains(err.Error(), serverLogStops[tt.word]) {
				t.Fatalf("the filter ended with %d, %v, want %d and %q", status, err, serverLogStoppedExit, serverLogStops[tt.word])
			}
			if processRuns(t, pid) {
				t.Error("the server still runs")
			}
			started := filepath.Join(t.TempDir(), "started")
			c := serverLogConfig{dir: dir, segmentBytes: 1 << 16, limit: 1 << 20, queueBytes: 1 << 16, stuckAfter: time.Second, command: []string{"touch", started}, stdout: io.Discard, create: createServerLogFile}
			status, err = serveServerLog(c)
			if _, ran := os.Stat(started); status != serverLogStoppedExit || err == nil || !strings.Contains(err.Error(), serverLogStops[tt.word]) || ran == nil {
				t.Errorf("a second start ended with %d, %v (the server ran: %t), want the same sentence and no server", status, err, ran == nil)
			}
		})
	}
	t.Run("the control: a disk and an output that take each line", func(t *testing.T) {
		t.Parallel()
		status, output, _, err := serverLogOf(t, strings.Repeat(`time=2026-12-21T10:00:00Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=200 elapsed_ms=5`+"\n", 5000), func(c *serverLogConfig) { c.segmentBytes = 1 << 16 })
		if status != 0 || err != nil || len(extractsOf(output)) != 5000 {
			t.Errorf("the filter ended with %d, %v and %d lines, want 0 and 5000", status, err, len(extractsOf(output)))
		}
	})
}

func processRuns(t *testing.T, pidFile string) bool {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	_, rest, _ := strings.Cut(string(stat), ") ")
	return !strings.HasPrefix(rest, "Z")
}

// TestServerLogKilledEndsItsServer: the control is the same server under a shell, which outlives it.
func TestServerLogKilledEndsItsServer(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runs := func(t *testing.T, command ...string) bool {
		pid := filepath.Join(t.TempDir(), "pid")
		server := `echo $$ >"$1.new"; mv "$1.new" "$1"; exec sleep 30`
		cmd := exec.Command(command[0], append(command[1:], "sh", "-c", server, "sh", pid)...)
		cmd.Env = append(os.Environ(), testLoadgenEnv+"=1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(pid); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the server did not start")
			}
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		for range 100 {
			if !processRuns(t, pid) {
				return false
			}
			time.Sleep(20 * time.Millisecond)
		}
		b, _ := os.ReadFile(pid)
		left, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		_ = syscall.Kill(left, syscall.SIGKILL)
		return true
	}
	if runs(t, binary, "server-log", "-dir", t.TempDir(), "-limit-bytes", strconv.Itoa(4*serverLogSegmentBytes), "--") {
		t.Error("the server runs on after its filter was killed")
	}
	if !runs(t, "sh", "-c", `"$@" & wait`, "sh") {
		t.Error("the control's server ended with its shell, so this test cannot see a server that runs on")
	}
}

func TestServerLogReadBeginsWhereItIsAskedAndSaysWhatIsGone(t *testing.T) {
	t.Parallel()
	var input strings.Builder
	at := func(i int) string { return serverLogTestStart.Add(time.Duration(i) * time.Second).Format(time.RFC3339) }
	line := func(i int) string { return fmt.Sprintf("time=%s level=INFO msg=line n=%04d\n", at(i), i) }
	for i := range 1000 {
		input.WriteString(line(i))
	}
	width := int64(len(line(0)))
	_, _, dir, err := serverLogOf(t, input.String(), func(c *serverLogConfig) { c.segmentBytes = 10 * width })
	if err != nil {
		t.Fatal(err)
	}
	lines := func(from, to int) string { return input.String()[int64(from)*width : int64(to)*width] }
	for name, tt := range map[string]struct {
		change func(*serverLogReadOptions)
		want   string
	}{
		"the whole log":        {func(*serverLogReadOptions) {}, input.String()},
		"a time":               {func(o *serverLogReadOptions) { o.since = serverLogTestStart.Add(503*time.Second - time.Millisecond) }, lines(503, 1000)},
		"a time before all":    {func(o *serverLogReadOptions) { o.since = serverLogTestStart.Add(-time.Hour) }, input.String()},
		"a time after all":     {func(o *serverLogReadOptions) { o.since = serverLogTestStart.Add(time.Hour) }, ""},
		"the last lines":       {func(o *serverLogReadOptions) { o.tail = 25 }, lines(975, 1000)},
		"more than all lines":  {func(o *serverLogReadOptions) { o.tail = 2500 }, input.String()},
		"a position":           {func(o *serverLogReadOptions) { o.from = 990 * width }, lines(990, 1000)},
		"no more than a bound": {func(o *serverLogReadOptions) { o.limitBytes = 12*width + 5 }, lines(0, 12)},
		"positions and times": {func(o *serverLogReadOptions) { o.tail, o.positions, o.timestamps = 1, true, true },
			fmt.Sprintf("%d %s %s", 999*width, at(999), line(999))},
	} {
		o := wholeServerLog()
		o.dir = dir
		tt.change(&o)
		if got, err := readServerLogOf(t, o); err != nil || got != tt.want {
			t.Errorf("%s: the reader gave %d bytes and %v, want %d", name, len(got), err, len(tt.want))
		}
	}

	_, _, dir, err = serverLogOf(t, input.String(), func(c *serverLogConfig) { c.segmentBytes, c.limit = 10*width, 100*width })
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		change func(*serverLogReadOptions)
		want   string
		gone   bool
	}{
		"the whole log":      {func(*serverLogReadOptions) {}, lines(0, 10), true},
		"a time that went":   {func(o *serverLogReadOptions) { o.since = serverLogTestStart.Add(400 * time.Second) }, "", true},
		"a time still held":  {func(o *serverLogReadOptions) { o.since = serverLogTestStart.Add(950 * time.Second) }, lines(950, 1000), false},
		"the server's start": {func(o *serverLogReadOptions) { o.limitBytes = 5 * width }, lines(0, 5), false},
	} {
		o := wholeServerLog()
		o.dir = dir
		tt.change(&o)
		got, err := readServerLogOf(t, o)
		var with exitStatusError
		if gone := errors.As(err, &with) && with.status == serverLogReadDropped; got != tt.want || gone != tt.gone {
			t.Errorf("%s of a log past its limit: the reader gave %d bytes and %v, want %d and gone %t", name, len(got), err, len(tt.want), tt.gone)
		}
	}
}

func TestServerLogReadFollowsToTheServersEnd(t *testing.T) {
	t.Parallel()
	type result struct {
		text string
		err  error
	}
	read := make(chan result, 1)
	status, _, _, err := serverLogOf(t, "", func(c *serverLogConfig) {
		c.command = []string{"sh", "-c", `i=0; while [ $i -lt 200 ]; do echo "line $i"; i=$((i+1)); sleep 0.002; done; printf 'final without an end'`}
		c.segmentBytes = 256
		dir := c.dir
		go func() {
			for {
				if lives, err := serverLogLives(dir); err == nil && len(lives) > 0 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
			o := wholeServerLog()
			o.dir, o.follow = dir, true
			var out bytes.Buffer
			err := readServerLog(o, &out)
			read <- result{out.String(), err}
		}()
	})
	if status != 0 || err != nil {
		t.Fatalf("the filter ended with %d, %v", status, err)
	}
	var want strings.Builder
	for i := range 200 {
		fmt.Fprintf(&want, "line %d\n", i)
	}
	select {
	case got := <-read:
		var with exitStatusError
		if !errors.As(got.err, &with) || with.status != 5 || got.text != want.String()+"final without an end" {
			t.Errorf("the follow gave %d bytes and %v, want all %d to the last and the status 5 that cluster.sh takes for the server's end", len(got.text), got.err, want.Len()+20)
		}
	default:
		t.Error("the filter ended before its reader had printed the last line")
	}
}

func TestServerLogHoldsItsEndForAReaderThatComesLater(t *testing.T) {
	t.Parallel()
	for _, reads := range []bool{true, false} {
		began := time.Now()
		_, _, _, err := serverLogOf(t, "last\n", func(c *serverLogConfig) {
			c.holdUnread = 2 * time.Second
			dir := c.dir
			if reads {
				go func() {
					for !strings.Contains(keptServerLog(dir), "last") {
						time.Sleep(time.Millisecond)
					}
					o := wholeServerLog()
					o.dir, o.follow = dir, true
					_ = readServerLog(o, io.Discard)
				}()
			}
		})
		if took := time.Since(began); err != nil || (took < 2*time.Second) != reads {
			t.Errorf("read %t: the filter ended after %s with %v, want it to end at the read, else after its 2 s", reads, took, err)
		}
	}
}

func TestServerLogLosesNothingAtThreeTimesTheRunsRate(t *testing.T) {
	t.Parallel()
	runServerLogRate(t, serverLogRate{LinesPerSecond: 10020, For: 3 * time.Second})
}

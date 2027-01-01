package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

func stubMergeWindowSHA(n int) string { return strings.Repeat(fmt.Sprintf("%x", n%16), 40) }

// TestStubMergeWindowAnswersTheServersOwnClient: the merge window's own client
// (conflicts.Client) asks the stand-in what the evaluator asks production's worker and decodes an
// answer for each question and pair, in order, echoing it, clean, at the worker's method version,
// after the answer time; it chunks pairs past 64 into two requests as it does for the worker; and
// the stand-in refuses what the worker refuses, by the worker's own rules.
func TestStubMergeWindowAnswersTheServersOwnClient(t *testing.T) {
	t.Parallel()
	const latency = 50 * time.Millisecond
	server := httptest.NewServer(&stubMergeWindow{latency: latency, lg: log.New(io.Discard, "", 0)})
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	ctx := context.Background()

	questions := make([]conflicts.Question, stubMergeWindowMaxQuestions)
	for i := range questions {
		questions[i] = conflicts.Question{Head: stubMergeWindowSHA(i), Protected: stubMergeWindowSHA(i + 1)}
		if i%2 == 0 {
			questions[i].Below = stubMergeWindowSHA(i + 2)
		}
	}
	started := time.Now()
	res, err := client.Conflicts(ctx, conflicts.Request{Repo: "acme/widgets", FetchToken: "token", Base: stubMergeWindowSHA(15), Questions: questions})
	if err != nil {
		t.Fatalf("the client's Conflicts of the stand-in: %v", err)
	}
	if elapsed := time.Since(started); elapsed < latency {
		t.Errorf("the stand-in answered after %s, before its answer time %s", elapsed, latency)
	}
	for i, a := range res.Answers {
		if a.Question != questions[i] || a.Verdict != conflicts.VerdictClean || a.Method != conflicts.MethodVersion || a.Files == nil || a.Error != "" {
			t.Errorf("answer %d is %+v, want question %+v answered clean at method %d with no files", i, a, questions[i], conflicts.MethodVersion)
		}
	}

	pairs := make([]conflicts.ForwardMergePair, stubMergeWindowMaxQuestions+1)
	for i := range pairs {
		pairs[i] = conflicts.ForwardMergePair{From: stubMergeWindowSHA(i), To: stubMergeWindowSHA(i + 3)}
	}
	forward, err := client.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: "acme/widgets", FetchToken: "token", Base: stubMergeWindowSHA(15), Pairs: pairs})
	if err != nil || len(forward.Answers) != len(pairs) {
		t.Fatalf("the client's ForwardMerges of %d pairs gave %d answers and error %v, want %d and none", len(pairs), len(forward.Answers), err, len(pairs))
	}
	for i, a := range forward.Answers {
		if a.Pair != pairs[i] || !a.ForwardMergeOnly || !a.BaseMergesOnly || a.ConflictMerges == nil || a.Error != "" {
			t.Errorf("forward-merge answer %d is %+v, want pair %+v merging the base alone with no conflict merge", i, a, pairs[i])
		}
	}

	for _, tc := range []struct {
		name string
		req  conflicts.Request
	}{
		{"more than 64 questions", conflicts.Request{Repo: "acme/widgets", Base: stubMergeWindowSHA(15), Questions: append(questions, questions[0])}},
		{"a repository that is no owner/name", conflicts.Request{Repo: "acme", Base: stubMergeWindowSHA(15), Questions: questions[:1]}},
		{"an abbreviated head", conflicts.Request{Repo: "acme/widgets", Base: stubMergeWindowSHA(15), Questions: []conflicts.Question{{Head: "abc1234", Protected: stubMergeWindowSHA(1)}}}},
	} {
		if _, err := client.Conflicts(ctx, tc.req); err == nil || !strings.Contains(err.Error(), "400") {
			t.Errorf("a request with %s was answered, or refused otherwise than 400: %v", tc.name, err)
		}
	}
	if _, err := client.Stage(ctx, conflicts.StageRequest{}); err == nil || !strings.Contains(err.Error(), "501") {
		t.Errorf("the stand-in answered the merge bot's staging, or refused it otherwise than 501: %v", err)
	}
	for _, repo := range []string{"acme/widgets", "owner_name/repo", "a/b.git", ".x/y", "-a/b", "a/-b", strings.Repeat("a", 40) + "/x", "a/" + strings.Repeat("b", 101)} {
		if got, want := stubMergeWindowRepoRule.MatchString(repo), conflicts.CheckRepo(repo) == nil; got != want {
			t.Errorf("the stand-in takes repository %q: %v, and the worker: %v", repo, got, want)
		}
	}
}

// TestStubMergeWindowAnswersWhetherAFileListStillHolds: the merge window's own client asks the
// stand-in whether each pull's stored file list still holds on the live base, past 64 pulls in two
// requests, and decodes for each that its merge base is the same, so the server keeps its lists and
// does not read them from GitHub again. The stand-in refuses what the worker refuses.
func TestStubMergeWindowAnswersWhetherAFileListStillHolds(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(&stubMergeWindow{lg: log.New(io.Discard, "", 0)})
	t.Cleanup(server.Close)
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), "file://"+t.TempDir(), 1))
	t.Cleanup(worker.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	pulls := make([]conflicts.FileListBasePair, stubMergeWindowMaxQuestions+1)
	for i := range pulls {
		pulls[i] = conflicts.FileListBasePair{Base: stubMergeWindowSHA(i), Head: stubMergeWindowSHA(i + 3)}
	}
	good := conflicts.FileListBaseRequest{Repo: "acme/widgets", LiveBase: stubMergeWindowSHA(15), Pulls: pulls}
	statuses, err := client.FileListBases(t.Context(), good)
	if err != nil || len(statuses) != len(pulls) {
		t.Fatalf("the client's FileListBases of %d pulls gave %d answers and error %v, want %d and none", len(pulls), len(statuses), err, len(pulls))
	}
	for i, status := range statuses {
		if status != conflicts.FileListBaseSame {
			t.Errorf("pull %d is answered %s, want %s", i, status, conflicts.FileListBaseSame)
		}
	}
	for _, tc := range []struct {
		name string
		req  conflicts.FileListBaseRequest
	}{
		{"no pull", conflicts.FileListBaseRequest{Repo: good.Repo, LiveBase: good.LiveBase}},
		{"more than 64 pulls", good},
		{"a repository that is no owner/name", conflicts.FileListBaseRequest{Repo: "acme", LiveBase: good.LiveBase, Pulls: pulls[:1]}},
		{"an abbreviated live base", conflicts.FileListBaseRequest{Repo: good.Repo, LiveBase: "abc1234", Pulls: pulls[:1]}},
		{"an abbreviated head", conflicts.FileListBaseRequest{Repo: good.Repo, LiveBase: good.LiveBase, Pulls: []conflicts.FileListBasePair{{Base: good.LiveBase, Head: "abc1234"}}}},
	} {
		body, err := json.Marshal(tc.req)
		if err != nil {
			t.Fatal(err)
		}
		for name, url := range map[string]string{"the stand-in": server.URL, "the worker": worker.URL} {
			res, err := server.Client().Post(url+stubMergeWindowFileListBasesRoute, "application/json", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != http.StatusBadRequest {
				t.Errorf("%s answers a request with %s with HTTP %d, want 400", name, tc.name, res.StatusCode)
			}
		}
	}
}

// TestStubMergeWindowArgs: with no sample the answer time is the fallback, the chosen second or
// -latency, and says why; a negative -latency, an argument and -latency beside -sample are refused.
func TestStubMergeWindowArgs(t *testing.T) {
	t.Parallel()
	opts, err := stubMergeWindowArgs(nil)
	if err != nil || opts.listen != "127.0.0.1:8780" || opts.latency != stubMergeWindowLatencyDefault || opts.delays != nil {
		t.Fatalf("no flags gave %+v and %v, want 127.0.0.1:8780, %s, no sample and no error", opts, err, stubMergeWindowLatencyDefault)
	}
	if opts.answerTime.AnswerTime != "fallback" || opts.answerTime.Latency != "1s" || !strings.Contains(opts.answerTime.Why, "no sample") {
		t.Errorf("no sample gave the answer time %+v, want the fallback 1s and why", opts.answerTime)
	}
	if opts, err := stubMergeWindowArgs([]string{"-listen", ":8780", "-latency", "250ms"}); err != nil || opts.latency != 250*time.Millisecond || opts.answerTime.Latency != "250ms" {
		t.Errorf("-latency 250ms gave %+v and %v", opts, err)
	}
	sample := writeStubSample(t, "2026-12-01", "a test", stubMergeWindowLine{Time: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), Message: "merge window: answered conflict questions", Duration: "1s"})
	for _, args := range [][]string{{"-latency", "-1s"}, {"extra"}, {"-sample", sample, "-latency", "2s"}} {
		if _, err := stubMergeWindowArgs(args); err == nil {
			t.Errorf("stub-merge-window %v was taken", args)
		}
	}
}

func writeStubSample(t *testing.T, day, source string, lines ...any) string {
	t.Helper()
	b, err := json.Marshal(stubSample{Day: day, Source: source, Lines: mustRaw(t, lines...)})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sample.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestStubMergeWindowReadsTheWorkersOwnLines: the real worker's handler, logging through the
// logging package's Cloud handler as cmd/merge-window does, writes the lines a sample holds, once
// each keeps only the fields the stand-in reads (the worker names the repository, which the
// stand-in refuses); the stand-in reads their durations by route, gives the answer time its count,
// p50 and p95, draws a request's time from its own route's durations, or from all where its route
// has none, and waits it before it answers the server's client.
//
//nolint:paralleltest // it swaps slog's default logger for the worker's lines (logtest.SetDefault).
func TestStubMergeWindowReadsTheWorkersOwnLines(t *testing.T) {
	var logged bytes.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), "file://"+t.TempDir(), 1))
	t.Cleanup(worker.Close)
	_, _ = conflicts.NewClient(worker.URL, worker.Client()).Conflicts(context.Background(), conflicts.Request{
		Repo: "acme/widgets", FetchToken: "token", Base: stubMergeWindowSHA(15),
		Questions: []conflicts.Question{{Head: stubMergeWindowSHA(1), Protected: stubMergeWindowSHA(2)}},
	})
	var lines, kept []any
	for _, text := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var line, keptLine map[string]any
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("the worker logged %q, which is no JSON line: %v", text, err)
		}
		_ = json.Unmarshal([]byte(text), &keptLine)
		if line["message"] == "merge window: answered conflict questions" {
			maps.DeleteFunc(keptLine, func(key string, _ any) bool { return !slices.Contains(stubMergeWindowSampleFields, key) })
			lines, kept = append(lines, line), append(kept, keptLine)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the worker logged %d lines of an answered request, want 1: %s", len(lines), logged.String())
	}
	today := time.Now().UTC().Format(time.DateOnly)
	if _, _, err := stubMergeWindowSample(stubSample{Day: today, Source: "the test's worker", Lines: mustRaw(t, lines...)}); err == nil ||
		!strings.Contains(err.Error(), "which the stand-in does not read") {
		t.Errorf("the stand-in took the worker's line as logged, naming its repository, or refused it otherwise: %v", err)
	}
	if _, _, err := stubMergeWindowSample(stubSample{Day: today, Source: "the test's worker", Lines: mustRaw(t, kept...)}); err != nil {
		t.Fatalf("the stand-in does not read the worker's own line: %v", err)
	}

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	conflict := func(d string) stubMergeWindowLine {
		return stubMergeWindowLine{Time: at, Message: "merge window: answered conflict questions", Duration: d}
	}
	sample := writeStubSample(t, "2026-12-01", "Cloud Logging, the worker's container, read by a test",
		conflict("60ms"), conflict("80ms"), conflict("100ms"), conflict("120ms"), conflict("1.5s"))
	opts, err := stubMergeWindowArgs([]string{"-sample", sample})
	if err != nil {
		t.Fatal(err)
	}
	want := standIn{AnswerTime: "sample", Day: "2026-12-01", Source: "Cloud Logging, the worker's container, read by a test", Answers: 5}
	got := opts.answerTime
	if got.AnswerTime != want.AnswerTime || got.Day != want.Day || got.Source != want.Source || got.Answers != want.Answers ||
		got.P50Seconds != 0.1 || got.P95Seconds != 1.5 {
		t.Errorf("the answer time is %+v, want %+v with p50 0.1 and p95 1.5", got, want)
	}
	described, err := json.Marshal(got)
	if err != nil || string(described) != `{"answer_time":"sample","day":"2026-12-01","source":"Cloud Logging, the worker's container, read by a test","answers":5,"p50_seconds":0.1,"p95_seconds":1.5}` {
		t.Errorf("-describe prints %s (%v)", described, err)
	}
	drawn := map[time.Duration]bool{}
	for range 200 {
		drawn[opts.delays.draw(stubMergeWindowConflictsRoute)] = true
		drawn[opts.delays.draw(stubMergeWindowForwardMergesRoute)] = true
	}
	if len(drawn) != 5 {
		t.Errorf("200 draws of each route took %d of the sample's 5 times: %v", len(drawn), drawn)
	}

	opts, err = stubMergeWindowArgs([]string{"-sample", writeStubSample(t, "2026-12-01", "a test", conflict("70ms"),
		stubMergeWindowLine{Time: at, Message: "merge window: answered forward-merge questions", Duration: "5ms"})})
	if err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if d := opts.delays.draw(stubMergeWindowConflictsRoute); d != 70*time.Millisecond {
			t.Fatalf("a conflicts request drew %s, which is not its route's 70ms", d)
		}
	}
	server := httptest.NewServer(&stubMergeWindow{delays: opts.delays, lg: log.New(io.Discard, "", 0)})
	t.Cleanup(server.Close)
	started := time.Now()
	if _, err := conflicts.NewClient(server.URL, server.Client()).Conflicts(context.Background(), conflicts.Request{
		Repo: "acme/widgets", FetchToken: "token", Base: stubMergeWindowSHA(15),
		Questions: []conflicts.Question{{Head: stubMergeWindowSHA(1), Protected: stubMergeWindowSHA(2)}},
	}); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed < 70*time.Millisecond {
		t.Errorf("the stand-in answered after %s, before the 70ms its sample gives the route", elapsed)
	}
}

func mustRaw(t *testing.T, values ...any) []json.RawMessage {
	t.Helper()
	raw := make([]json.RawMessage, len(values))
	for i, v := range values {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		raw[i] = b
	}
	return raw
}

// TestStubMergeWindowRefusesASampleItCannotRead: a sample with no day, no source or no line, a line
// of another day, a line that is not the worker's, and a duration that is none are each refused by
// what they lack.
func TestStubMergeWindowRefusesASampleItCannotRead(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	good := stubMergeWindowLine{Time: at, Message: "merge window: answered conflict questions", Duration: "1s"}
	for _, tc := range []struct {
		day, source string
		lines       []any
		want        string
	}{
		{"12/01/2026", "a test", []any{good}, "is not YYYY-MM-DD"},
		{"2026-12-01", "", []any{good}, "names no source"},
		{"2026-12-01", "a test", nil, "holds no line"},
		{"2026-12-02", "a test", []any{good}, "line 1 was logged on 2026-12-01, not on the sample's day 2026-12-02"},
		{"2026-12-01", "a test", []any{good, stubMergeWindowLine{Time: at, Message: "merge window: a conflict question has no answer", Duration: "1s"}}, "line 2 says"},
		{"2026-12-01", "a test", []any{stubMergeWindowLine{Time: at, Message: good.Message, Duration: "soon"}}, `duration "soon"`},
		{"2026-12-01", "a test", []any{stubMergeWindowLine{Message: good.Message, Duration: "1s"}}, "line 1 holds no time"},
	} {
		_, err := stubMergeWindowArgs([]string{"-sample", writeStubSample(t, tc.day, tc.source, tc.lines...)})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("a sample of day %q, source %q and %d lines gave %v, want an error saying %q", tc.day, tc.source, len(tc.lines), err, tc.want)
		}
	}
}

// The stand-in's refusal reaches the log of the server that asked, so it names neither the
// repository nor a commit's text: it says which of the request's commits is none.
func TestStubMergeWindowRefusesWithoutTheRequestsText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		repo   string
		commit string
		want   string
	}{
		{"plover", stubMergeWindowSHA(1), "the request's repository is not a GitHub owner/name"},
		{"acme/widgets", "plover", "commit 2 of the request is not a full commit SHA"},
	} {
		err := stubMergeWindowCheck(row.repo, 1, []string{stubMergeWindowSHA(2), row.commit})
		if err == nil || !strings.Contains(err.Error(), row.want) || strings.Contains(err.Error(), "plover") {
			t.Errorf("the stand-in refused %+v with %v, want %q alone", row, err, row.want)
		}
	}
}

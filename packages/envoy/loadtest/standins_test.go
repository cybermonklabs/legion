package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestAStandInThatCannotTakeItsPortWritesNoCertificate: stub-chat and stub-embed take their port
// before they write their certificate, so a stand-in that cannot bind leaves no certificate for
// cluster.sh's wait to find, and that wait never passes a stand-in that does not serve.
func TestAStandInThatCannotTakeItsPortWritesNoCertificate(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })
	dir := t.TempDir()
	lg := log.New(io.Discard, "", 0)
	chatCert := filepath.Join(dir, "chat.pem")
	if _, err := newStubChatServer(stubChatOptions{listen: taken.Addr().String(), certOut: chatCert, token: "t", latency: time.Second, gatewayLatency: time.Second, lg: lg}); err == nil {
		t.Fatal("stub-chat took a port another listener holds")
	}
	embedCert := filepath.Join(dir, "embed.pem")
	if _, err := newStubEmbed(stubEmbedOptions{listen: taken.Addr().String(), certOut: embedCert, key: "k", lg: lg}); err == nil {
		t.Fatal("stub-embed took a port another listener holds")
	}
	for _, cert := range []string{chatCert, embedCert} {
		if _, err := os.Stat(cert); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a stand-in that could not take its port wrote %s (%v), which tells cluster.sh it serves", cert, err)
		}
	}
}

// TestEachStandInCountsWhatItServed: a stand-in counts each answer and each refusal by its
// stand-ins.json key, logs each refusal, and answers the counts at standInServedRoute, every key it
// serves named even before it has served one; the count route is no answer of its own.
func TestEachStandInCountsWhatItServed(t *testing.T) {
	var logged bytes.Buffer
	broker := &stubBroker{token: "dispatch-account", latency: time.Millisecond, lg: log.New(&logged, "", 0)}
	server := httptest.NewServer(broker.handler())
	t.Cleanup(server.Close)
	served := func() map[string]standInServed {
		t.Helper()
		response, err := http.Get(server.URL + standInServedRoute)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		var out map[string]standInServed
		if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := served(); got[stubBrokerKey] != (standInServed{Alive: true}) {
		t.Errorf("a stand-in that served nothing answers %+v, want its key with no answer and no refusal", got)
	}
	call := func(token string) {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/pending?approver=ada", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	call("dispatch-account")
	call("dispatch-account")
	call("another")
	if got := served(); got[stubBrokerKey] != (standInServed{Alive: true, Answered: 2, Refused: 1}) {
		t.Errorf("after two answers and one refusal the stand-in answers %+v", got)
	}
	if !strings.Contains(logged.String(), "refused GET /v1/pending (secrets_broker): HTTP 401") {
		t.Errorf("the refusal left no line in the stand-in's log:\n%s", logged.String())
	}
}

// TestAStandInCountsAnAnswerBeforeItsClientHasIt: an answer is counted when its status is sent,
// so a client that has read an answer reads counts that hold it, even while the handler still runs
// past its last byte; an answer whose handler writes nothing is counted when the handler returns.
func TestAStandInCountsAnAnswerBeforeItsClientHasIt(t *testing.T) {
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/empty" {
			return
		}
		_, _ = w.Write([]byte("an answer"))
		w.(http.Flusher).Flush()
		<-release
	})
	server := httptest.NewServer(countStandIn(handler, log.New(io.Discard, "", 0), func(*http.Request) string { return "k" }, "k"))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	served := func() standInServed {
		t.Helper()
		response, err := http.Get(server.URL + standInServedRoute)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		var out map[string]standInServed
		if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out["k"]
	}
	response, err := http.Get(server.URL + "/answer")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body := make([]byte, len("an answer"))
	if _, err := io.ReadFull(response.Body, body); err != nil || string(body) != "an answer" {
		t.Fatalf("read %q, %v; want the answer", body, err)
	}
	if got := served(); got != (standInServed{Alive: true, Answered: 1}) {
		t.Errorf("after the client read the answer, the stand-in answers %+v, want the answer counted", got)
	}
	empty, err := http.Get(server.URL + "/empty")
	if err != nil {
		t.Fatal(err)
	}
	_ = empty.Body.Close()
	if got := served(); got != (standInServed{Alive: true, Answered: 2}) {
		t.Errorf("after an empty answer, the stand-in answers %+v, want two answers", got)
	}
}

// TestAStandInRefusesATimeOfNothing: a fallback of no time is refused by every stand-in that runs
// on the copy, and so is a sample whose p50 is no time; a sample of answers under a millisecond
// keeps their times, so a positive time never reads as 0.
func TestAStandInRefusesATimeOfNothing(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]func() error{
		"stub-merge-window -latency 0": func() error { _, err := stubMergeWindowArgs([]string{"-latency", "0s"}); return err },
		"stub-chat -latency 0":         func() error { _, err := stubChatArgs([]string{"-token-file", tokenFile, "-latency", "0s"}); return err },
		"stub-chat -gateway-latency 0": func() error {
			_, err := stubChatArgs([]string{"-token-file", tokenFile, "-gateway-latency", "0s"})
			return err
		},
		"stub-broker -latency 0": func() error {
			_, err := stubBrokerArgs([]string{"-token-file", tokenFile, "-latency", "0s"})
			return err
		},
	} {
		if err := args(); err == nil || !strings.Contains(err.Error(), "must be more than 0") {
			t.Errorf("%s gave %v, want a refusal of a time of nothing", name, err)
		}
	}
	line := func(took string) map[string]any {
		return map[string]any{"time": "2026-12-01T10:00:00Z", "message": "merge window: answered conflict questions", "duration": took}
	}
	if _, err := stubMergeWindowArgs([]string{"-sample", writeStubSample(t, "2026-12-01", "a test", line("0s"), line("0s"), line("2s"))}); err == nil || !strings.Contains(err.Error(), "took no time") {
		t.Errorf("a sample whose p50 is no time gave %v, want it refused", err)
	}
	opts, err := stubMergeWindowArgs([]string{"-sample", writeStubSample(t, "2026-12-01", "a test", line("400µs"), line("700µs"))})
	if err != nil {
		t.Fatal(err)
	}
	if opts.answerTime.P50Seconds != 0.0004 || opts.answerTime.P95Seconds != 0.0007 {
		t.Errorf("answers of 400µs and 700µs read as p50 %g s and p95 %g s, want them whole", opts.answerTime.P50Seconds, opts.answerTime.P95Seconds)
	}
	if why := opts.answerTime.refusal(); why != "" {
		t.Errorf("the report refuses the sample's answer time: %s", why)
	}
}

// TestAStandInFallsBackOnTheWordsOfAMissingRecord: -no-record's words, which state why production's
// record lacks the day, are the fallback's reason, and neither -no-record nor -latency is taken beside
// a sample.
func TestAStandInFallsBackOnTheWordsOfAMissingRecord(t *testing.T) {
	opts, err := stubMergeWindowArgs([]string{"-no-record", "the worker's log holds no line of 2026-11-30", "-latency", "2s"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.answerTime != (standIn{AnswerTime: standInFallback, Latency: "2s", Why: "the worker's log holds no line of 2026-11-30"}) {
		t.Errorf("-no-record gave %+v", opts.answerTime)
	}
	sample := writeStubSample(t, "2026-12-01", "a test", map[string]any{"time": "2026-12-01T10:00:00Z", "message": "merge window: answered conflict questions", "duration": "1s"})
	if _, err := stubMergeWindowArgs([]string{"-sample", sample, "-no-record", "none"}); err == nil {
		t.Error("-no-record beside -sample was taken")
	}
}

// TestAStandInReadsTheNamedDaysWindow: a sample that states its named day's window (from, to: the
// mix's day, 2026-11-30T04:00Z to 2026-12-01T04:00Z) takes a line logged at 2026-12-01T03:00Z and
// refuses one logged at 2026-11-30T03:00Z; a window that is not one day starting on the sample's day,
// or half a window, is refused.
func TestAStandInReadsTheNamedDaysWindow(t *testing.T) {
	line := func(at string) map[string]any {
		return map[string]any{"time": at, "message": "merge window: answered conflict questions", "duration": "1s"}
	}
	sample := func(day, from, to string, lines ...any) string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"day": day, "from": from, "to": to, "source": "a test", "lines": lines})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "sample.json")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const day, from, to = "2026-11-30", "2026-11-30T04:00:00Z", "2026-12-01T04:00:00Z"
	opts, err := stubMergeWindowArgs([]string{"-sample", sample(day, from, to, line("2026-11-30T04:00:00Z"), line("2026-12-01T03:00:00Z"))})
	if err != nil {
		t.Fatalf("a sample of the named day's window refused its lines: %v", err)
	}
	if opts.answerTime.Answers != 2 {
		t.Errorf("the sample's answer time counts %d answers, want both of the window's", opts.answerTime.Answers)
	}
	for name, c := range map[string]struct {
		path, refusal string
	}{
		"a line before the window":   {sample(day, from, to, line("2026-11-30T03:00:00Z")), "line 1 was logged at 2026-11-30T03:00:00Z, outside the sample's named day, 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z"},
		"a line at the window's end": {sample(day, from, to, line("2026-12-01T04:00:00Z")), "line 1 was logged at 2026-12-01T04:00:00Z, outside the sample's named day"},
		"a window of two days":       {sample(day, from, "2026-12-02T04:00:00Z", line("2026-11-30T05:00:00Z")), "is no day"},
		"a window of another day":    {sample("2026-11-29", from, to, line("2026-11-30T05:00:00Z")), "does not start on the sample's day 2026-11-29"},
		"half a window":              {sample(day, from, "", line("2026-11-30T05:00:00Z")), "states from without to"},
	} {
		if _, err := stubMergeWindowArgs([]string{"-sample", c.path}); err == nil || !strings.Contains(err.Error(), c.refusal) {
			t.Errorf("%s gave %v, want %q", name, err, c.refusal)
		}
	}
}

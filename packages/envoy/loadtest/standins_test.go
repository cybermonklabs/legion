package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestAStandInThatCannotTakeItsPortWritesNoCertificate: stub-chat and stub-embed take their port
// before they write their certificate, so a stand-in that cannot bind leaves no certificate for
// cluster.sh's wait to find, and that wait never passes a stand-in that does not serve.
func TestAStandInThatCannotTakeItsPortWritesNoCertificate(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	var logged bytes.Buffer
	broker := &stubBroker{token: "dispatch-account", latency: time.Millisecond, lg: log.New(&logged, "", 0)}
	server := httptest.NewServer(broker.handler())
	t.Cleanup(server.Close)
	served := func() map[string]standInServed {
		t.Helper()
		response, err := server.Client().Get(server.URL + standInServedRoute)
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
		response, err := server.Client().Do(request)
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
// past its last byte.
func TestAStandInCountsAnAnswerBeforeItsClientHasIt(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("an answer"))
		w.(http.Flusher).Flush()
		<-release
	})
	server := httptest.NewServer(countStandIn(handler, log.New(io.Discard, "", 0), func(*http.Request) string { return "k" }, "k"))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	response, err := server.Client().Get(server.URL + "/answer")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body := make([]byte, len("an answer"))
	if _, err := io.ReadFull(response.Body, body); err != nil || string(body) != "an answer" {
		t.Fatalf("read %q, %v; want the answer", body, err)
	}
	if got := standInServedAt(t, server)["k"]; got != (standInServed{Alive: true, Answered: 1}) {
		t.Errorf("after the client read the answer, the stand-in answers %+v, want the answer counted", got)
	}
}

// standInServedAt is what the stand-in behind server answers on its served route, asked through
// server's own client.
func standInServedAt(t *testing.T, server *httptest.Server) map[string]standInServed {
	t.Helper()
	response, err := server.Client().Get(server.URL + standInServedRoute)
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

// TestAStandInCountsACallItsCallerLeftAsAbandoned: a call whose handler returns with nothing written
// is abandoned, not answered: its caller left during the answer's wait (standInWait), before a
// streamed answer's end, or the handler wrote nothing at all; each is logged. A status past 400 that
// is the service's own answer (standInAnswer) counts as an answer, and any other as a refusal, and a
// call counted under another key (standInCountAs) counts there.
func TestAStandInCountsACallItsCallerLeftAsAbandoned(t *testing.T) {
	t.Parallel()
	var logged lockedBuffer
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wait":
			if standInWait(r, time.Minute) {
				_, _ = w.Write([]byte("late"))
			}
		case "/stream":
			stubMessagesStream(w, r, "m", "the answer", stubMessagesUsage{}, stubMessagesTime{first: 0, whole: time.Minute}, func() {})
		case "/service":
			standInAnswer(w)
			w.WriteHeader(http.StatusNotFound)
		case "/refuse":
			w.WriteHeader(http.StatusNotFound)
		case "/other":
			standInCountAs(w, "other")
			_, _ = w.Write([]byte("an answer"))
		}
	})
	server := httptest.NewServer(countStandIn(handler, log.New(&logged, "", 0), func(*http.Request) string { return "k" }, "k", "other"))
	t.Cleanup(server.Close)
	leave := func(path string, after func(*http.Response)) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
		if after == nil {
			time.AfterFunc(50*time.Millisecond, cancel)
		}
		response, err := server.Client().Do(request)
		if err == nil {
			if after != nil {
				after(response)
			}
			cancel()
			_ = response.Body.Close()
		}
		cancel()
	}
	leave("/wait", nil)
	leave("/stream", func(response *http.Response) {
		line, err := bufio.NewReader(response.Body).ReadString('\n')
		if err != nil || !strings.HasPrefix(line, "event: message_start") {
			t.Errorf("the stream began %q (%v), want its message_start at once", line, err)
		}
	})
	for _, path := range []string{"/empty", "/service", "/refuse", "/other"} {
		response, err := server.Client().Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	want := map[string]standInServed{"k": {Alive: true, Answered: 1, Refused: 1, Abandoned: 3}, "other": {Alive: true, Answered: 1}}
	deadline := time.Now().Add(5 * time.Second)
	for got := standInServedAt(t, server); !maps.Equal(got, want); got = standInServedAt(t, server) {
		if time.Now().After(deadline) {
			t.Fatalf("the stand-in served %+v, want %+v: the waited, streamed and empty calls abandoned, the service's 404 answered, the other 404 refused", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Count(logged.String(), "its caller left before an answer was written"); got != 3 {
		t.Errorf("the log names %d abandoned calls, want 3:\n%s", got, logged.String())
	}
}

// TestAStandInRefusesATimeOfNothing: a fallback of no time is refused by every stand-in that runs
// on the copy, and so is a sample whose p50 is no time; a sample of answers under a millisecond
// keeps their times, so a positive time never reads as 0.
func TestAStandInRefusesATimeOfNothing(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
// refuses one logged at 2026-11-30T03:00Z, and its answer time states the window; a window that is
// not one day starting on the sample's day, or half a window, is refused.
func TestAStandInReadsTheNamedDaysWindow(t *testing.T) {
	t.Parallel()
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
	if opts.answerTime.Answers != 2 || opts.answerTime.From != from || opts.answerTime.To != to {
		t.Errorf("the sample's answer time is %+v, want both of the window's answers and the window from %s to %s", opts.answerTime, from, to)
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

// TestAStandInRefusesASampleOverWhatAConfigMapCarries: a sample over 1 MiB, which no ConfigMap can
// carry into the run, is refused by the stand-in itself, before it is read.
func TestAStandInRefusesASampleOverWhatAConfigMapCarries(t *testing.T) {
	t.Parallel()
	line := map[string]any{"time": "2026-12-01T10:00:00Z", "message": "merge window: answered conflict questions", "duration": "1s"}
	lines := make([]any, stubSampleLimit/80)
	for i := range lines {
		lines[i] = line
	}
	big := writeStubSample(t, "2026-12-01", "a test", lines...)
	if info, err := os.Stat(big); err != nil || info.Size() <= stubSampleLimit {
		t.Fatalf("the sample is %v bytes (%v), want over %d", info, err, stubSampleLimit)
	}
	if _, err := stubMergeWindowArgs([]string{"-sample", big}); err == nil || !strings.Contains(err.Error(), "over the 1048576 a ConfigMap carries") {
		t.Errorf("a sample over 1 MiB gave %v, want it refused", err)
	}
	if _, err := stubMergeWindowArgs([]string{"-sample", writeStubSample(t, "2026-12-01", "a test", lines[:len(lines)/2]...)}); err != nil {
		t.Errorf("a sample under 1 MiB was refused: %v", err)
	}
}

// keepSampleLine is line, a text line as its process logged it, with only the fields read: the
// line a sample of production's record holds.
func keepSampleLine(t *testing.T, line string, read []string) string {
	t.Helper()
	fields, err := parseLineFields(line)
	if err != nil {
		t.Fatal(err)
	}
	return renderLineFields(slices.DeleteFunc(fields, func(f lineField) bool { return !slices.Contains(read, f.Key) }))
}

// TestAStandInsSampleHoldsOnlyTheFieldsItReads: each stand-in refuses a sample's line that holds a
// field it does not read, naming the line and the field, so no sample carries production's callers,
// addresses, peers or user agents into the copy's ConfigMap or runner.
func TestAStandInsSampleHoldsOnlyTheFieldsItReads(t *testing.T) {
	t.Parallel()
	const day, at = "2026-11-30", "2026-11-30T10:00:00Z"
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	request := func(method, route string, status int, more string) string {
		return "time=" + at + ` msg="dispatch: request" method=` + method + " route=" + route + " status=" + strconv.Itoa(status) +
			" elapsed_ms=150 db_ms=10 db_wait_ms=0 roster_wait_ms=0" + more
	}
	sample := func(line any) string { return writeStubSample(t, day, "a test", line) }
	for name, c := range map[string]struct {
		args  func(line any) error
		kept  any
		extra any
		field string
	}{
		"stub-broker": {
			args: func(line any) error {
				_, err := stubBrokerArgs([]string{"-token-file", tokenFile, "-sample", sample(line)})
				return err
			},
			kept:  request("GET", "/api/v1/credential-requests", 200, ""),
			extra: request("GET", "/api/v1/credential-requests", 200, " caller=ada@example.com"), field: "caller",
		},
		"stub-identity": {
			args: func(line any) error {
				_, err := stubIdentityArgs([]string{"-describe", "-sample", sample(line)})
				return err
			},
			kept:  request("GET", "/auth/callback", 302, ""),
			extra: request("GET", "/auth/callback", 302, " address=10.0.0.1"), field: "address",
		},
		"stub-embed": {
			args: func(line any) error {
				_, err := stubEmbedArgs([]string{"-describe", "-sample", sample(line)})
				return err
			},
			kept:  request("GET", "/api/v1/search", 200, " search_shape=meaning-every"),
			extra: request("GET", "/api/v1/search", 200, " search_shape=meaning-every user_agent=browser"), field: "user_agent",
		},
		"stub-file-store": {
			args: func(line any) error {
				_, err := stubFileStoreArgs([]string{"-describe", "-sample", sample(line)})
				return err
			},
			kept:  request("GET", "/api/v1/artifacts/{id}/versions/{number}", 200, ""),
			extra: request("GET", "/api/v1/artifacts/{id}/versions/{number}", 200, " peer=10.0.0.2"), field: "peer",
		},
		"stub-chat": {
			args: func(line any) error {
				_, err := stubChatArgs([]string{"-describe", "-sample", sample(line)})
				return err
			},
			kept:  "time=" + at + ` msg="going: the short answer's steps" steps="model 0-10 drew 5 spent 5"`,
			extra: "time=" + at + ` msg="going: the short answer's steps" steps="model 0-10 drew 5 spent 5" ended=answered`, field: "ended",
		},
		"stub-chat's gateway": {
			args: func(line any) error {
				_, err := stubChatArgs([]string{"-describe", "-gateway-sample", sample(line)})
				return err
			},
			kept:  "time=" + at + ` msg="dispatch: model aid run" aid=define first_text_ms=10 whole_ms=10 refined_ms=0`,
			extra: "time=" + at + ` msg="dispatch: model aid run" aid=define first_text_ms=10 whole_ms=10 refined_ms=0 person=ada@example.com`, field: "person",
		},
		"stub-merge-window": {
			args:  func(line any) error { _, err := stubMergeWindowArgs([]string{"-sample", sample(line)}); return err },
			kept:  map[string]any{"time": at, "message": "merge window: answered conflict questions", "duration": "1s"},
			extra: map[string]any{"time": at, "message": "merge window: answered conflict questions", "duration": "1s", "repo": "acme/private"}, field: "repo",
		},
		"stub-legion": {
			args: func(line any) error {
				_, err := stubLegionArgs([]string{"-describe", "-sample", sample(line)})
				return err
			},
			kept:  legionReadLine(at, "LGA", "5", "s0", 1000, "1s"),
			extra: legionReadLine(at, "LGA", "5", "s0", 1000, "1s") + " boundUrl=http://daemon.internal.example", field: "boundUrl",
		},
	} {
		if err := c.args(c.kept); err != nil {
			t.Errorf("%s refused a line of only the fields it reads: %v", name, err)
		}
		if err := c.args(c.extra); err == nil || !strings.Contains(err.Error(), "line 1 holds "+c.field+", which the stand-in does not read") {
			t.Errorf("%s took a line holding %s, or refused it for another reason: %v", name, c.field, err)
		}
	}
}

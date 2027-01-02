// Package slackposttest holds the fakes that test a Slack post through slackpost: a fake Slack
// Web API on a loopback port, which records each conversations.info read and each
// chat.postMessage call, and a fake agent-secrets, which records its arguments and releases
// Token into the poster child's environment as the broker's exec form does. envoy slack message
// send and envoy mcp serve's slack_post run the same cases through them.
package slackposttest

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Token is the bot token the fake broker releases, and SecretName the secret the cases name.
const (
	Token      = "xoxb-granted"
	SecretName = "ACME_SLACK_BOT_TOKEN"
)

// BrokerScript is the fake agent-secrets. FAKE_ARGS names the file it appends its arguments to,
// one a line, each call ended by "<end of call>". FAKE_BROKER chooses its answer: granted (the
// default) releases Token into the variable its NAME=VARIABLE argument names and runs the command
// after "--"; pending (exit 75), denied (exit 77) and unenrolled (exit 2) refuse as the broker's
// client does; retry-pending, retry-refused and retry-timeout log a retry first; timeout-after-inject
// and crash-after-inject stop after the release line; wrong-variable releases Token under another
// name; no-reply runs the poster with stdin from /dev/null.
const BrokerScript = `#!/bin/sh
{ printf '%s\n' "$@"; echo '<end of call>'; } >> "$FAKE_ARGS"
name=${1%%=*}
variable=${1#*=}
case "$FAKE_BROKER" in
  retry-*)
    echo '2026/12/21 11:36:20 WARN retrying after HTTP 503 POLICY_STALE operation="request a grant" retry=1 wait=1s' >&2 ;;
esac
case "$FAKE_BROKER" in
  pending|retry-pending)
    echo "agent-secrets: request req-1 is waiting for approval; waiting up to 0s" >&2
    echo "agent-secrets: request req-1 is still waiting for approval; nothing was run. Check it with: agent-secrets status req-1" >&2
    exit 75 ;;
  retry-refused)
    echo "agent-secrets: policy behind (POLICY_STALE); asked the broker AGENT_SECRETS_URL names (memory)" >&2
    exit 1 ;;
  retry-timeout)
    exec sleep 60 ;;
  denied)
    echo "agent-secrets: request req-1 was denied" >&2
    exit 77 ;;
  unenrolled)
    echo "agent-secrets: AGENT_SECRETS_URL is required" >&2
    exit 2 ;;
esac
while [ "$1" != "--" ]; do shift; done
shift
echo "agent-secrets: $name from the broker AGENT_SECRETS_URL names (GCP Secret Manager)" >&2
if [ "$FAKE_BROKER" = timeout-after-inject ]; then
  exec sleep 60
fi
if [ "$FAKE_BROKER" = crash-after-inject ]; then
  echo "the poster's private stderr" >&2
  exit 1
fi
if [ "$FAKE_BROKER" = wrong-variable ]; then
  exec env -u "$name" "OTHER_SECRET=` + Token + `" "$@"
fi
if [ "$FAKE_BROKER" = no-reply ]; then
  exec env -u "$name" "$variable=` + Token + `" "$@" < /dev/null
fi
exec env -u "$name" "$variable=` + Token + `" "$@"
`

// Broker is a fake agent-secrets in a directory of its own: Dir holds agent-secrets, to put first on
// PATH, and Args is the file the fake appends its arguments to.
type Broker struct {
	Dir  string
	Args string
}

// NewBroker writes the fake into a new directory.
func NewBroker(t testing.TB) *Broker {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent-secrets"), []byte(BrokerScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Broker{Dir: dir, Args: filepath.Join(dir, "args")}
}

// Env is the environment of a caller whose broker answers in mode and whose Slack API is apiURL
// (no SLACK_POST_API_URL when empty). It names no secret: add SLACK_POST_SECRET_NAME.
func (b *Broker) Env(mode, apiURL string) []string {
	env := []string{"PATH=" + b.Dir + ":/usr/bin:/bin", "FAKE_ARGS=" + b.Args, "FAKE_BROKER=" + mode}
	if apiURL != "" {
		env = append(env, "SLACK_POST_API_URL="+apiURL)
	}
	return env
}

// Calls are the argument lists of each call of the fake, oldest first; none when it never ran.
func (b *Broker) Calls(t testing.TB) [][]string {
	t.Helper()
	data, err := os.ReadFile(b.Args)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for _, call := range strings.Split(string(data), "<end of call>\n") {
		if call != "" {
			calls = append(calls, strings.Split(strings.TrimSuffix(call, "\n"), "\n"))
		}
	}
	return calls
}

// Asked is the fake's one call split at "--": what it was asked, and the command it was to run.
func (b *Broker) Asked(t testing.TB) (asked, command []string) {
	t.Helper()
	calls := b.Calls(t)
	if len(calls) != 1 {
		t.Fatalf("agent-secrets ran %d times, want once: %q", len(calls), calls)
	}
	at := slices.Index(calls[0], "--")
	if at < 0 {
		t.Fatalf("agent-secrets was not given --: %q", calls[0])
	}
	return calls[0][:at], calls[0][at+1:]
}

// Answer is one answer of the fake Slack. Drop closes the connection with no answer.
type Answer struct {
	Status int
	Header map[string]string
	Body   string
	Drop   bool
}

// JSON is a 200 answer whose body is value in JSON.
func JSON(value any) Answer {
	body, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return Answer{Status: http.StatusOK, Header: map[string]string{"Content-Type": "application/json"}, Body: string(body)}
}

// ChannelInfo is conversations.info's answer for a private channel, C00000000.
func ChannelInfo() Answer {
	return JSON(map[string]any{"ok": true, "channel": map[string]any{
		"id": "C00000000", "is_channel": true, "is_private": true, "is_im": false, "is_mpim": false,
	}})
}

// Posted is chat.postMessage's answer for a post to C00000000 with ts 1700000000.000200.
func Posted() Answer {
	return JSON(map[string]any{"ok": true, "channel": "C00000000", "ts": "1700000000.000200"})
}

// Fixed answers every call with answer.
func Fixed(answer Answer) func(authorization string) Answer {
	return func(string) Answer { return answer }
}

// Call is one chat.postMessage call.
type Call struct {
	Method        string
	Path          string
	Authorization string
	ContentType   string
	Body          []byte
}

// Read is one conversations.info read.
type Read struct {
	Authorization string
	Channel       string
	RawQuery      string
}

// Slack is the fake Slack Web API; URL is the API's base, as SLACK_POST_API_URL names it.
type Slack struct {
	URL string

	mu    sync.Mutex
	calls []Call
	reads []Read
	post  func(string) Answer
	info  func(string) Answer
}

// InfoPath and PostPath are the paths the fake serves, under URL.
const (
	InfoPath = "/api/conversations.info"
	PostPath = "/api/chat.postMessage"
)

// NewSlack starts the fake. post answers chat.postMessage and info answers conversations.info,
// each given the call's Authorization header; a nil info answers ChannelInfo.
func NewSlack(t testing.TB, post, info func(authorization string) Answer) *Slack {
	t.Helper()
	if info == nil {
		info = Fixed(ChannelInfo())
	}
	s := &Slack{post: post, info: info}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	s.URL = server.URL + "/api"
	return s
}

func (s *Slack) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	authorization := r.Header.Get("Authorization")
	var answer Answer
	s.mu.Lock()
	switch r.URL.Path {
	case InfoPath:
		s.reads = append(s.reads, Read{authorization, r.URL.Query().Get("channel"), r.URL.RawQuery})
		answer = s.info(authorization)
	default:
		s.calls = append(s.calls, Call{r.Method, r.URL.Path, authorization, r.Header.Get("Content-Type"), body})
		answer = s.post(authorization)
	}
	s.mu.Unlock()
	if answer.Drop {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	for name, value := range answer.Header {
		w.Header().Set(name, value)
	}
	w.WriteHeader(max(answer.Status, http.StatusOK))
	_, _ = io.WriteString(w, answer.Body)
}

// Calls are the chat.postMessage calls, oldest first.
func (s *Slack) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Reads are the conversations.info reads, oldest first.
func (s *Slack) Reads() []Read {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reads)
}

// RefusedURL is an API base on a loopback port nothing listens on.
func RefusedURL(t testing.TB) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + address + "/api"
}

// Lookup reads env, a list in os.Environ's form; the last entry of a name wins.
func Lookup(env []string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, found := "", false
		for _, entry := range env {
			if key, v, ok := strings.Cut(entry, "="); ok && key == name {
				value, found = v, true
			}
		}
		return value, found
	}
}

// Lines splits text into lines, for reading a child's output.
func Lines(text string) []string {
	var lines []string
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines
}

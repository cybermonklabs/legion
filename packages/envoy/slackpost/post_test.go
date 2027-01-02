package slackpost_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/slackpost"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

const posterVar = "SLACKPOST_TEST_POSTER"

func TestMain(m *testing.M) {
	if os.Getenv(posterVar) == "1" {
		_ = slackpost.Serve(context.Background(), os.LookupEnv, "slackpost-test", os.Stdin, os.Stdout)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const asked = slackposttest.SecretName + "=SLACK_POST_BOT_TOKEN"

var reply = slackpost.Request{Channel: "C00000000", Thread: "1700000000.000100", Text: "Filed as ACME-12."}

func poster(t *testing.T) string {
	t.Helper()
	if err := posterCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func posterCopyRefusal() error {
	if value, ok := os.LookupEnv(posterVar); ok {
		return fmt.Errorf("this process has %s=%s, so a test started it as the poster, but it runs the tests: this build of the tests has no TestMain that runs the poster, and a copy started here would run the tests again", posterVar, value)
	}
	return nil
}

func withSecret(env []string, name string) []string {
	return append(slices.Clone(env), "SLACK_POST_SECRET_NAME="+name)
}

func post(t *testing.T, env []string, request slackpost.Request, timeout time.Duration) (slackpost.Posted, error) {
	t.Helper()
	env = append(slices.Clone(env), posterVar+"=1")
	return slackpost.Post(t.Context(), slackpost.Environment{
		Lookup: slackposttest.Lookup(env), Environ: env, Poster: []string{poster(t)}, Timeout: timeout,
	}, request)
}

func refusal(t *testing.T, err error) *slackpost.Error {
	t.Helper()
	var refused *slackpost.Error
	if !errors.As(err, &refused) {
		t.Fatalf("error %v (%T) is not a *slackpost.Error", err, err)
	}
	return refused
}

func outcome(t *testing.T, env []string, request slackpost.Request, timeout time.Duration) (string, *slackpost.Error) {
	t.Helper()
	posted, err := post(t, env, request, timeout)
	if err == nil {
		data, _ := json.Marshal(posted)
		return string(data), nil
	}
	refused := refusal(t, err)
	if refused.Error() != refused.Detail {
		t.Errorf("Error() = %q, want the detail %q", refused.Error(), refused.Detail)
	}
	return refused.Detail, refused
}

func wantClass(t *testing.T, refused *slackpost.Error, code slackpost.Code, outcome slackpost.Outcome) {
	t.Helper()
	if refused == nil {
		t.Fatalf("posted, want %s", code)
	}
	if refused.Code != code || refused.Outcome != outcome {
		t.Errorf("code %s, outcome %d, want %s, %d (%s)", refused.Code, refused.Outcome, code, outcome, refused.Detail)
	}
	wantExit := 1
	if outcome == slackpost.MayHavePosted {
		wantExit = 75
	}
	if refused.ExitCode() != wantExit || refused.MayHavePosted() != (outcome == slackpost.MayHavePosted) {
		t.Errorf("exit %d, may have posted %v, want %d", refused.ExitCode(), refused.MayHavePosted(), wantExit)
	}
	if strings.Contains(refused.Detail, slackposttest.Token) {
		t.Errorf("the refusal holds the token: %q", refused.Detail)
	}
}

func setup(t *testing.T, mode string, slack *slackposttest.Slack) (*slackposttest.Broker, []string) {
	t.Helper()
	broker := slackposttest.NewBroker(t)
	return broker, withSecret(broker.Env(mode, slack.URL), slackposttest.SecretName)
}

func wantBody(t *testing.T, call slackposttest.Call, want map[string]string) {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal(call.Body, &got); err != nil {
		t.Fatalf("chat.postMessage body %q: %v", call.Body, err)
	}
	if !equalMaps(got, want) {
		t.Errorf("chat.postMessage body %v, want %v", got, want)
	}
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestPostRepliesWithTheNamedSecretsToken(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	broker, env := setup(t, "granted", slack)

	posted, err := post(t, env, reply, 0)
	if err != nil {
		t.Fatal(err)
	}

	if want := (slackpost.Posted{Channel: "C00000000", TS: "1700000000.000200", Thread: "1700000000.000100"}); posted != want {
		t.Errorf("posted %+v, want %+v", posted, want)
	}
	calls := slack.Calls()
	if len(calls) != 1 || calls[0].Method != http.MethodPost || calls[0].Path != slackposttest.PostPath || calls[0].Authorization != "Bearer "+slackposttest.Token ||
		calls[0].ContentType != "application/json; charset=utf-8" {
		t.Fatalf("calls %+v", calls)
	}
	wantBody(t, calls[0], map[string]string{"channel": "C00000000", "thread_ts": "1700000000.000100", "text": "Filed as ACME-12."})
	if reads := slack.Reads(); len(reads) != 1 || reads[0].Authorization != "Bearer "+slackposttest.Token || reads[0].Channel != "C00000000" {
		t.Errorf("reads %+v", reads)
	}
	gotAsked, command := broker.Asked(t)
	if want := []string{asked, "--reason", "slack_post: reply in Slack channel C00000000, thread 1700000000.000100", "--wait", "0s"}; !slices.Equal(gotAsked, want) {
		t.Errorf("agent-secrets was asked %q, want %q", gotAsked, want)
	}
	if want := []string{poster(t)}; !slices.Equal(command, want) {
		t.Errorf("agent-secrets ran %q, want %q", command, want)
	}
	if data, _ := json.Marshal(posted); string(data) != `{"channel":"C00000000","ts":"1700000000.000200","thread_ts":"1700000000.000100"}` {
		t.Errorf("Posted in JSON %s", data)
	}
}

func TestPostNewMessageWhenNoThreadIsNamed(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	broker, env := setup(t, "granted", slack)

	posted, err := post(t, env, slackpost.Request{Channel: "C00000000", Text: "Filed as ACME-12."}, 0)
	if err != nil {
		t.Fatal(err)
	}

	calls := slack.Calls()
	if len(calls) != 1 {
		t.Fatalf("calls %+v", calls)
	}
	wantBody(t, calls[0], map[string]string{"channel": "C00000000", "text": "Filed as ACME-12."})
	if want := (slackpost.Posted{Channel: "C00000000", TS: "1700000000.000200"}); posted != want {
		t.Errorf("posted %+v, want %+v", posted, want)
	}
	if data, _ := json.Marshal(posted); string(data) != `{"channel":"C00000000","ts":"1700000000.000200"}` {
		t.Errorf("Posted in JSON %s", data)
	}
	gotAsked, _ := broker.Asked(t)
	if want := []string{asked, "--reason", "slack_post: new message in Slack channel C00000000", "--wait", "0s"}; !slices.Equal(gotAsked, want) {
		t.Errorf("agent-secrets was asked %q, want %q", gotAsked, want)
	}
}

func TestPostAsksForTheSecretTheVariableNamesAndNoOther(t *testing.T) {
	for _, name := range []string{"LEGION_SLACK_BOT_TOKEN", "OTHER_SLACK_TOKEN", "A", "X9_Y2", "SLACK_POST_API_URL", "SLACK_POST_BOT_TOKEN"} {
		t.Run(name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
			broker := slackposttest.NewBroker(t)

			posted, err := post(t, withSecret(broker.Env("granted", slack.URL), name), reply, 0)
			if err != nil {
				t.Fatal(err)
			}

			if posted.TS != "1700000000.000200" {
				t.Errorf("ts %q", posted.TS)
			}
			if calls := slack.Calls(); len(calls) != 1 || calls[0].Authorization != "Bearer "+slackposttest.Token {
				t.Errorf("calls %+v", calls)
			}
			gotAsked, _ := broker.Asked(t)
			var names []string
			for _, arg := range gotAsked {
				if len(arg) > 0 && arg[0] >= 'A' && arg[0] <= 'Z' && !strings.ContainsAny(strings.SplitN(arg, "=", 2)[0], " -:") {
					names = append(names, arg)
				}
			}
			if want := []string{name + "=SLACK_POST_BOT_TOKEN"}; gotAsked[0] != want[0] || !slices.Equal(names, want) {
				t.Errorf("agent-secrets was asked %q, want only %q", gotAsked, want)
			}
		})
	}
}

func TestPostDeniedGrantNamesTheSecret(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.JSON(map[string]any{"ok": true, "ts": "1.2"})), nil)
	broker := slackposttest.NewBroker(t)

	said, refused := outcome(t, withSecret(broker.Env("denied", slack.URL), "OTHER_SLACK_TOKEN"), reply, 0)

	if want := "the secrets broker denied OTHER_SLACK_TOKEN (agent-secrets: request req-1 was denied); nothing was posted"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.GrantDenied, slackpost.NotPosted)
	if calls := slack.Calls(); len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}
}

func TestPostRefusesASecretNameThatNamesNoSecret(t *testing.T) {
	unset := "SLACK_POST_SECRET_NAME is unset or empty: slack_post posts with the secrets broker's Slack bot token that this variable names, and this session's deployment named none; post with the Slack tool your deployment's instructions name; nothing was posted"
	malformed := "SLACK_POST_SECRET_NAME must name a secrets broker secret, in capital letters and digits joined by single underscores, such as ACME_SLACK_BOT_TOKEN; its value is not quoted here, in case it holds a token; post with the Slack tool your deployment's instructions name; nothing was posted"
	for _, row := range []struct {
		name  string
		value *string
		want  string
		code  slackpost.Code
	}{
		{"unset", nil, unset, slackpost.SecretNameUnset},
		{"empty", new(""), unset, slackpost.SecretNameUnset},
		{"lower case", new("acme_slack_bot_token"), malformed, slackpost.SecretNameInvalid},
		{"a leading digit", new("1SLACK_TOKEN"), malformed, slackpost.SecretNameInvalid},
		{"a leading underscore", new("_SLACK_TOKEN"), malformed, slackpost.SecretNameInvalid},
		{"a trailing underscore", new("SLACK_TOKEN_"), malformed, slackpost.SecretNameInvalid},
		{"a doubled underscore", new("SLACK__TOKEN"), malformed, slackpost.SecretNameInvalid},
		{"a hyphen", new("SLACK-TOKEN"), malformed, slackpost.SecretNameInvalid},
		{"two names", new("SLACK_TOKEN OTHER_TOKEN"), malformed, slackpost.SecretNameInvalid},
		{"a trailing newline", new("SLACK_TOKEN\n"), malformed, slackpost.SecretNameInvalid},
		{"a flag of the broker's client", new("--help"), malformed, slackpost.SecretNameInvalid},
		{"a token in place of a name", new("xoxb-1234-abcd"), malformed, slackpost.SecretNameInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
			broker := slackposttest.NewBroker(t)
			env := broker.Env("granted", slack.URL)
			if row.value != nil {
				env = withSecret(env, *row.value)
			}

			said, refused := outcome(t, env, reply, 0)

			if said != row.want {
				t.Errorf("said %q, want %q", said, row.want)
			}
			wantClass(t, refused, row.code, slackpost.NotPosted)
			if row.value != nil && *row.value != "" && strings.Contains(said, *row.value) {
				t.Errorf("said %q quotes the value", said)
			}
			if calls := broker.Calls(t); calls != nil {
				t.Errorf("agent-secrets ran: %q", calls)
			}
			if calls := slack.Calls(); len(calls) != 0 {
				t.Errorf("calls %+v", calls)
			}
		})
	}
}

func TestPostPendingGrantNamesTheBrokersState(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	_, env := setup(t, "pending", slack)

	said, refused := outcome(t, env, reply, 0)

	want := "the secrets broker has not granted " + slackposttest.SecretName + ": its request is waiting for approval (agent-secrets: request req-1 is waiting for approval; waiting up to 0s agent-secrets: request req-1 is still waiting for approval; nothing was run. Check it with: agent-secrets status req-1); nothing was posted"
	if said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.GrantPending, slackpost.NotPosted)
	if calls := slack.Calls(); len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}
}

func TestPostRetryLogDoesNotHideTheBrokersFinalAnswer(t *testing.T) {
	for _, row := range []struct {
		mode, want, diagnostic string
		code                   slackpost.Code
	}{
		{"retry-refused", "did not release " + slackposttest.SecretName, "agent-secrets: policy behind", slackpost.BrokerRefused},
		{"retry-pending", "its request is waiting for approval", "agent-secrets: request req-1", slackpost.GrantPending},
	} {
		t.Run(row.mode, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
			_, env := setup(t, row.mode, slack)

			said, refused := outcome(t, env, reply, 0)

			for _, part := range []string{row.want, row.diagnostic, "nothing was posted"} {
				if !strings.Contains(said, part) {
					t.Errorf("said %q, want it to hold %q", said, part)
				}
			}
			if strings.Contains(said, "may have been posted") {
				t.Errorf("said %q", said)
			}
			wantClass(t, refused, row.code, slackpost.NotPosted)
			if calls := slack.Calls(); len(calls) != 0 {
				t.Errorf("calls %+v", calls)
			}
		})
	}
}

func TestPostTimeoutDuringABrokerRetrySaysNothingWasPosted(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	_, env := setup(t, "retry-timeout", slack)

	said, refused := outcome(t, env, reply, time.Second)

	for _, part := range []string{"did not release " + slackposttest.SecretName + " within 1 s", "retrying after HTTP 503 POLICY_STALE", "nothing was posted"} {
		if !strings.Contains(said, part) {
			t.Errorf("said %q, want it to hold %q", said, part)
		}
	}
	wantClass(t, refused, slackpost.BrokerTimeout, slackpost.NotPosted)
	if calls := slack.Calls(); len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}
}

func TestPostTimeoutAfterTheInjectionLineIsAnUnknownOutcome(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	_, env := setup(t, "timeout-after-inject", slack)

	said, refused := outcome(t, env, reply, time.Second)

	if want := "slack_post got no answer within 1 s: the message may have been posted, and posting it again may post it twice"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.PosterTimeout, slackpost.MayHavePosted)
}

func TestPostCanceledContextStopsTheBroker(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	broker, env := setup(t, "retry-timeout", slack)
	env = append(env, posterVar+"=1")
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	started := time.Now()

	_, err := slackpost.Post(ctx, slackpost.Environment{Lookup: slackposttest.Lookup(env), Environ: env, Poster: []string{poster(t)}}, reply)

	refused := refusal(t, err)
	wantClass(t, refused, slackpost.BrokerTimeout, slackpost.NotPosted)
	if !strings.HasPrefix(refused.Detail, "the secrets broker did not release ") || strings.Contains(refused.Detail, " within ") {
		t.Errorf("said %q; want today's broker refusal with no timeout of some seconds", refused.Detail)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Errorf("Post returned %s after the context ended", elapsed)
	}
	if calls := broker.Calls(t); len(calls) != 1 {
		t.Errorf("agent-secrets calls %q", calls)
	}
}

func TestPostBrokerThatExitsBeforeReadingReportsItsState(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	_, env := setup(t, "pending", slack)

	said, refused := outcome(t, env, slackpost.Request{Channel: reply.Channel, Thread: reply.Thread, Text: strings.Repeat("x", 1<<20)}, 0)

	if !strings.HasPrefix(said, "the secrets broker has not granted "+slackposttest.SecretName+": its request is waiting for approval") {
		t.Errorf("said %q", said)
	}
	wantClass(t, refused, slackpost.GrantPending, slackpost.NotPosted)
}

func TestPostPosterWithoutTheGrantedSecretSaysNothingWasPosted(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	_, env := setup(t, "wrong-variable", slack)

	said, refused := outcome(t, env, reply, 0)

	if want := "slack_post's poster did not call Slack: the poster's environment carries no SLACK_POST_BOT_TOKEN, the token of " + slackposttest.SecretName + "; nothing was posted"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.PosterUnsent, slackpost.NotPosted)
	if calls := slack.Calls(); len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}
}

func TestPostPosterThatCannotReadTheReplySaysNothingWasPosted(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	_, env := setup(t, "no-reply", slack)

	said, refused := outcome(t, env, reply, 0)

	if want := "slack_post's poster did not call Slack: the poster could not read the reply to post; nothing was posted"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.PosterUnsent, slackpost.NotPosted)
	if calls := slack.Calls(); len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}
}

func TestPostPosterThatDiesAfterTheInjectionLineMayHavePosted(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	_, env := setup(t, "crash-after-inject", slack)

	said, refused := outcome(t, env, reply, 0)

	if want := "slack_post's poster exited 1 without an answer: the message may have been posted, and posting it again may post it twice"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.PosterNoAnswer, slackpost.MayHavePosted)
}

func TestPostOtherBrokerFailureQuotesTheClient(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	_, env := setup(t, "unenrolled", slack)

	said, refused := outcome(t, env, reply, 0)

	if want := "the secrets broker did not release " + slackposttest.SecretName + " (agent-secrets: AGENT_SECRETS_URL is required); nothing was posted"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.BrokerRefused, slackpost.NotPosted)
}

func TestPostRefusesALinkInsideTheCluster(t *testing.T) {
	const internal = "dispatch.example-ns.svc.cluster.local"
	elsewhere := map[string]string{"DISPATCH_URL": "http://dispatch.example-ns:8766", "DISPATCH_PUBLIC_URL": "https://dispatch.example.org"}
	oneLabel := map[string]string{"DISPATCH_URL": "http://dispatch:8766", "DISPATCH_PUBLIC_URL": "https://dispatch.example.org"}
	for _, row := range []struct {
		name, text, link string
		extra            map[string]string
	}{
		{"an FQDN Service link", "Filed as ACME-12: http://" + internal + ":8766/issues/ACME-12", "http://" + internal + ":8766/issues/ACME-12", nil},
		{"upper case", "See HTTP://" + strings.ToUpper(internal) + ":8766/issues/ACME-12", "HTTP://" + strings.ToUpper(internal) + ":8766/issues/ACME-12", nil},
		{"Slack's link form", "Filed as <http://" + internal + ":8766/issues/ACME-12|ACME-12>", "http://" + internal + ":8766/issues/ACME-12", nil},
		{"Slack's link form on a .svc host", "Filed as <http://dispatch.example-ns.svc:8766/issues/ACME-12|ACME-12>", "http://dispatch.example-ns.svc:8766/issues/ACME-12", nil},
		{"userinfo", "See http://u:p@" + internal + "/issues/ACME-12", "http://u:p@" + internal + "/issues/ACME-12", nil},
		{"Slack-escaped angle brackets", "See &lt;http://" + internal + ":8766/issues/ACME-12&gt;", "http://" + internal + ":8766/issues/ACME-12", nil},
		{"a trailing-dot FQDN", "See http://" + internal + ".:8766/issues/ACME-12", "http://" + internal + ".:8766/issues/ACME-12", nil},
		{"a ClusterIP", "See http://10.96.12.34:8766/issues/ACME-12", "http://10.96.12.34:8766/issues/ACME-12", nil},
		{"an IPv6 literal", "See http://[fd00:10:96::1234]:8766/issues/ACME-12", "http://[fd00:10:96::1234]:8766/issues/ACME-12", nil},
		{"a loopback address", "See http://127.0.0.1:8766/issues/ACME-12", "http://127.0.0.1:8766/issues/ACME-12", nil},
		{"a single-label Service name", "See http://dispatch:8766/issues/ACME-12", "http://dispatch:8766/issues/ACME-12", nil},
		{"percent-encoded dots", "See http://dispatch%2Eexample-ns%2Esvc%2Ecluster%2Elocal:8766/issues/ACME-12", "http://dispatch%2Eexample-ns%2Esvc%2Ecluster%2Elocal:8766/issues/ACME-12", nil},
		{"a bare origin ending a sentence", "Dispatch is at http://" + internal + ":8766.", "http://" + internal + ":8766", nil},
		{"a bare origin in parentheses", "Dispatch (http://" + internal + ":8766) has it.", "http://" + internal + ":8766", nil},
		{"a bare origin before a query", "See http://" + internal + ":8766?x=1", "http://" + internal + ":8766?x=1", nil},
		{"a bare origin before a fragment", "See http://" + internal + ":8766#top", "http://" + internal + ":8766#top", nil},
		{"a custom cluster domain", "See http://dispatch.example-ns.svc.corp.internal/issues/ACME-12", "http://dispatch.example-ns.svc.corp.internal/issues/ACME-12", nil},
		{"a host with no scheme", "See " + internal + ":8766/issues/ACME-12", internal + ":8766", nil},
		{"DISPATCH_URL's short <svc>.<ns> host while the dashboard is elsewhere", "See http://dispatch.example-ns:8766/issues/ACME-12", "http://dispatch.example-ns:8766/issues/ACME-12", elsewhere},
		{"an IPv4-mapped ClusterIP", "See http://[::ffff:10.96.12.34]:8766/issues/ACME-12", "http://[::ffff:10.96.12.34]:8766/issues/ACME-12", nil},
		{"an IPv4-mapped loopback address", "See http://[::ffff:127.0.0.1]:8766/issues/ACME-12", "http://[::ffff:127.0.0.1]:8766/issues/ACME-12", nil},
		{"a two-label Service host with no scheme", "See dispatch.svc:8766/issues/ACME-12", "dispatch.svc:8766", nil},
		{"a parenthesized .svc link before a full stop", "See (http://dispatch.example-ns.svc).", "http://dispatch.example-ns.svc", nil},
		{"DISPATCH_URL's two-label host with no scheme while the dashboard is elsewhere", "See dispatch.example-ns:8766/issues/ACME-12", "dispatch.example-ns:8766", elsewhere},
		{"DISPATCH_URL's host in parentheses before a full stop while the dashboard is elsewhere", "See (http://dispatch.example-ns).", "http://dispatch.example-ns", elsewhere},
		{"DISPATCH_URL's single-label host with no scheme while the dashboard is elsewhere", "See dispatch:8766/issues/ACME-12", "dispatch:8766", oneLabel},
		{"a ClusterIP with no scheme", "See 10.96.12.34:8766/issues/ACME-12", "10.96.12.34:8766", nil},
		{"a bracketed IPv6 literal with no scheme", "See [fd00:10:96::1234]:8766/issues/ACME-12", "[fd00:10:96::1234]:8766", nil},
		{"a mapped IPv6 literal with no scheme", "See [::ffff:10.96.12.34]:8766/issues/ACME-12", "[::ffff:10.96.12.34]:8766", nil},
		{"loopback in IPv4 shorthand", "See http://127.1:8766/issues/ACME-12", "http://127.1:8766/issues/ACME-12", nil},
		{"loopback as one hex number", "See http://0x7f000001:8766/issues/ACME-12", "http://0x7f000001:8766/issues/ACME-12", nil},
		{"the unspecified IPv6 address", "See http://[::]:8766/issues/ACME-12", "http://[::]:8766/issues/ACME-12", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
			broker, env := setup(t, "granted", slack)
			for name, value := range row.extra {
				env = append(env, name+"="+value)
			}

			said, refused := outcome(t, env, slackpost.Request{Channel: reply.Channel, Thread: reply.Thread, Text: row.text}, 0)

			if want := "the reply links " + row.link + ", an address inside the cluster nobody in Slack can open; link Dispatch's dashboard instead (dispatch prints it when DISPATCH_PUBLIC_URL is set); nothing was posted"; said != want {
				t.Errorf("said %q, want %q", said, want)
			}
			wantClass(t, refused, slackpost.LinkInsideCluster, slackpost.NotPosted)
			if calls := broker.Calls(t); calls != nil {
				t.Errorf("agent-secrets ran: %q", calls)
			}
			if calls := slack.Calls(); len(calls) != 0 {
				t.Errorf("calls %+v", calls)
			}
		})
	}
}

func TestPostPostsALinkOutsideTheCluster(t *testing.T) {
	oneLabel := map[string]string{"DISPATCH_URL": "http://dispatch:8766", "DISPATCH_PUBLIC_URL": "https://dispatch.example.org"}
	for _, row := range []struct {
		name, text string
		extra      map[string]string
	}{
		{"the public dashboard", "Filed as ACME-12: https://dispatch.example.org/issues/ACME-12", nil},
		{"a path that merely ends in .svc", "See http://example.org/docs.svc", nil},
		{"a dotted word in prose", "Fixed in README.md, e.g. the setup section.", nil},
		{"DISPATCH_URL's host when it is the dashboard too", "See https://dispatch.example.org/issues/ACME-12", map[string]string{"DISPATCH_URL": "https://dispatch.example.org"}},
		{"a fraction of a CPU", "Each pod asks for 0.5 CPU.", nil},
		{"a duration in minutes", "CI ran for 10.5 minutes on ACME-12.", nil},
		{"a latency", "Median wait was 127.3 ms.", nil},
		{"a price", "It costs $0.42 a run.", nil},
		{"a p-value", "The difference holds, p < 0.05.", nil},
		{"a package version", "pi-envoy 0.31.0 is installed.", nil},
		{"Legion's own version", "This deployment runs Legion 10.4.0.", nil},
		{"a tagged version", "Released as v10.4.1.", nil},
		{"two dotted numbers", "The prefix 192.168 is private.", nil},
		{"a dispatch:// reference", "Tracked in dispatch://ACME-12.", nil},
		{"the word Dispatch before a colon while DISPATCH_URL is one label", "Dispatch: filed ACME-12, https://dispatch.example.org/issues/ACME-12", oneLabel},
		{"the word Dispatch before a slash while DISPATCH_URL is one label", "Dispatch/Legion tracks it as ACME-12.", oneLabel},
		{"a public IPv4-mapped address", "See http://[::ffff:8.8.8.8]/", nil},
		{"a public IPv6 address", "See http://[2001:db8::1]/", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
			_, env := setup(t, "granted", slack)
			for name, value := range row.extra {
				env = append(env, name+"="+value)
			}

			posted, err := post(t, env, slackpost.Request{Channel: reply.Channel, Thread: reply.Thread, Text: row.text}, 0)
			if err != nil {
				t.Fatal(err)
			}

			if posted.TS != "1700000000.000200" || len(slack.Calls()) != 1 {
				t.Errorf("posted %+v, calls %d", posted, len(slack.Calls()))
			}
		})
	}
}

func TestPostRefusesAConversationThatIsNotAChannel(t *testing.T) {
	person := "is a person, and Slack delivers a post to a person as a direct message"
	for _, row := range []struct{ channel, what string }{
		{"D0123ABCD", "is a direct message conversation"},
		{"U0123ABCD", person},
		{"W0123ABCD", person},
		{"G0123ABCD", "starts with G, which Slack gives a group direct message"},
		{"#general", "is not a Slack channel id"},
		{"@someone", "is not a Slack channel id"},
		{"c0123abcd", "is not a Slack channel id"},
		{"C0123ABCD,U0123ABCD", "is not a Slack channel id"},
	} {
		t.Run(row.channel, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
			broker, env := setup(t, "granted", slack)

			said, refused := outcome(t, env, slackpost.Request{Channel: row.channel, Thread: reply.Thread, Text: reply.Text}, 0)

			quoted, _ := json.Marshal(row.channel)
			if want := string(quoted) + " " + row.what + ": Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message. Name a channel by its id, which starts with C (a mention's channel_id); nothing was posted"; said != want {
				t.Errorf("said %q, want %q", said, want)
			}
			wantClass(t, refused, slackpost.NotAChannel, slackpost.NotPosted)
			if len(slack.Calls()) != 0 || len(slack.Reads()) != 0 {
				t.Errorf("Slack was called")
			}
			if calls := broker.Calls(t); calls != nil {
				t.Errorf("agent-secrets ran: %q", calls)
			}
		})
	}
}

func TestPostPostsToACChannel(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.JSON(map[string]any{"ok": true, "channel": "C0123ABCD", "ts": "1700000000.000200"})), nil)
	_, env := setup(t, "granted", slack)

	posted, err := post(t, env, slackpost.Request{Channel: "C0123ABCD", Thread: reply.Thread, Text: reply.Text}, 0)
	if err != nil {
		t.Fatal(err)
	}

	if want := (slackpost.Posted{Channel: "C0123ABCD", TS: "1700000000.000200", Thread: reply.Thread}); posted != want {
		t.Errorf("posted %+v, want %+v", posted, want)
	}
	if reads := slack.Reads(); len(reads) != 1 || reads[0].Channel != "C0123ABCD" || reads[0].Authorization != "Bearer "+slackposttest.Token {
		t.Errorf("reads %+v", reads)
	}
	if len(slack.Calls()) != 1 {
		t.Errorf("calls %+v", slack.Calls())
	}
}

func TestPostReadsTheConversationTypeFirst(t *testing.T) {
	for _, row := range []struct {
		name         string
		conversation map[string]any
		what         string
	}{
		{"a group direct message with a C id", map[string]any{"id": "C00000000", "is_im": false, "is_mpim": true}, "a group direct message"},
		{"a direct message with a C id", map[string]any{"id": "C00000000", "is_im": true, "is_mpim": false}, "a direct message"},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), slackposttest.Fixed(slackposttest.JSON(map[string]any{"ok": true, "channel": row.conversation})))
			_, env := setup(t, "granted", slack)

			said, refused := outcome(t, env, reply, 0)

			if want := "Slack says C00000000 is " + row.what + ": Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message; nothing was posted"; said != want {
				t.Errorf("said %q, want %q", said, want)
			}
			wantClass(t, refused, slackpost.DirectMessage, slackpost.NotPosted)
			if len(slack.Reads()) != 1 || len(slack.Calls()) != 0 {
				t.Errorf("reads %d, calls %d", len(slack.Reads()), len(slack.Calls()))
			}
		})
	}
}

func TestPostPrivateProjectsGrantStillPosts(t *testing.T) {
	limited := slackposttest.Answer{Status: http.StatusForbidden, Header: map[string]string{"Cipher-Proxy-Code": "CHANNEL_NOT_ALLOWED", "Cipher-Proxy-Forwarded": "false"},
		Body: "airlock: a private project's grant of this secret posts only with POST /api/chat.postMessage"}
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), slackposttest.Fixed(limited))
	_, env := setup(t, "granted", slack)

	posted, err := post(t, env, reply, 0)
	if err != nil {
		t.Fatal(err)
	}

	if posted.TS != "1700000000.000200" || len(slack.Reads()) != 1 || len(slack.Calls()) != 1 {
		t.Errorf("posted %+v, reads %d, calls %d", posted, len(slack.Reads()), len(slack.Calls()))
	}
}

func TestPostUnreadConversationPostsNothing(t *testing.T) {
	airlockRefused := slackposttest.Answer{Status: http.StatusForbidden, Header: map[string]string{"Cipher-Proxy-Code": "DIRECT_MESSAGE_REFUSED", "Cipher-Proxy-Forwarded": "false"}, Body: "airlock: refused"}
	unknownForwarded := slackposttest.Answer{Status: http.StatusForbidden, Header: map[string]string{"Cipher-Proxy-Code": "CHANNEL_NOT_ALLOWED", "Cipher-Proxy-Forwarded": "unknown"}, Body: "airlock: refused"}
	for _, row := range []struct {
		name string
		info slackposttest.Answer
		why  string
	}{
		{"Slack's refusal", slackposttest.JSON(map[string]any{"ok": false, "error": "channel_not_found"}), "channel_not_found"},
		{"an error code slack_post does not pass on", slackposttest.JSON(map[string]any{"ok": false, "error": "made_up"}), "an error code slack_post does not pass on"},
		{"an answer naming no type", slackposttest.JSON(map[string]any{"ok": true, "channel": map[string]any{"id": "C00000000"}}), "an answer that does not say whether the conversation is a direct message"},
		{"another refusal of the airlock", airlockRefused, "HTTP 403 with a body that is not Slack's JSON"},
		{"CHANNEL_NOT_ALLOWED that may have been forwarded", unknownForwarded, "HTTP 403 with a body that is not Slack's JSON"},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), slackposttest.Fixed(row.info))
			_, env := setup(t, "granted", slack)

			said, refused := outcome(t, env, reply, 0)

			if want := "slack_post could not read from Slack's conversations.info whether C00000000 is a channel (" + row.why + "), and posts only to a conversation it read as one; nothing was posted"; said != want {
				t.Errorf("said %q, want %q", said, want)
			}
			wantClass(t, refused, slackpost.ChannelUnread, slackpost.NotPosted)
			if len(slack.Calls()) != 0 {
				t.Errorf("calls %+v", slack.Calls())
			}
		})
	}
}

func TestPostSlackThatDoesNotAnswerTheReadPostsNothing(t *testing.T) {
	broker := slackposttest.NewBroker(t)
	env := withSecret(broker.Env("granted", slackposttest.RefusedURL(t)), slackposttest.SecretName)

	said, refused := outcome(t, env, reply, 0)

	if want := "slack_post could not read from Slack's conversations.info whether C00000000 is a channel (Slack did not answer), and posts only to a conversation it read as one; nothing was posted"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.ChannelUnread, slackpost.NotPosted)
}

func TestPostAirlocksRefusalOfThePost(t *testing.T) {
	said := "airlock: Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message: Slack's conversations.info says the channel is a group direct message (answer a-1)"
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Answer{Status: http.StatusForbidden,
		Header: map[string]string{"Cipher-Proxy-Code": "DIRECT_MESSAGE_REFUSED", "Cipher-Proxy-Forwarded": "false"}, Body: said + "\n"}), nil)
	_, env := setup(t, "granted", slack)

	got, refused := outcome(t, env, reply, 0)

	if want := "the secrets broker's airlock refused chat.postMessage (DIRECT_MESSAGE_REFUSED: " + said + "); nothing was posted"; got != want {
		t.Errorf("said %q, want %q", got, want)
	}
	wantClass(t, refused, slackpost.AirlockRefused, slackpost.NotPosted)
	if len(slack.Calls()) != 1 {
		t.Errorf("calls %d", len(slack.Calls()))
	}
}

func TestPostSlacksRefusalComesBackVerbatim(t *testing.T) {
	for _, code := range []string{"not_in_channel", "channel_not_found", "is_archived", "ratelimited", "invalid_auth"} {
		t.Run(code, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.JSON(map[string]any{"ok": false, "error": code})), nil)
			_, env := setup(t, "granted", slack)

			said, refused := outcome(t, env, reply, 0)

			if want := "Slack refused chat.postMessage: " + code; said != want {
				t.Errorf("said %q, want %q", said, want)
			}
			wantClass(t, refused, slackpost.SlackRefused, slackpost.NotPosted)
			if refused.SlackError != code || len(slack.Calls()) != 1 {
				t.Errorf("slack error %q, calls %d", refused.SlackError, len(slack.Calls()))
			}
		})
	}
}

func TestPostSlackThatDoesNotAnswerThePostMayHavePosted(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Answer{Drop: true}), nil)
	_, env := setup(t, "granted", slack)

	said, refused := outcome(t, env, reply, 0)

	if want := "Slack did not answer chat.postMessage: the message may have been posted, and posting it again may post it twice"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.SlackUnanswered, slackpost.MayHavePosted)
}

func TestPostRefusesAnAPIOverrideOffHTTPSOrLoopback(t *testing.T) {
	for _, override := range []string{"http://slack.example/api", "ftp://127.0.0.1/api", "http://127.0.0.2/api", "not a URL", "https://exa mple.org/api", "http://localhost:99999/api"} {
		t.Run(override, func(t *testing.T) {
			broker := slackposttest.NewBroker(t)
			env := withSecret(broker.Env("granted", override), slackposttest.SecretName)

			said, refused := outcome(t, env, reply, 0)

			if want := "SLACK_POST_API_URL must be an https URL, or http on a loopback host; nothing was posted"; said != want {
				t.Errorf("said %q, want %q", said, want)
			}
			wantClass(t, refused, slackpost.APIURLInvalid, slackpost.NotPosted)
			if calls := broker.Calls(t); calls != nil {
				t.Errorf("agent-secrets ran: %q", calls)
			}
		})
	}
}

func TestPostAcceptsTheAPIOverridesItAllows(t *testing.T) {
	for _, override := range []string{"https://slack.example/api", "http://localhost/api", "http://[::1]:1/api", "http://127.1/api", "HTTP://LOCALHOST/api"} {
		t.Run(override, func(t *testing.T) {
			env := []string{"PATH=" + t.TempDir(), "SLACK_POST_SECRET_NAME=" + slackposttest.SecretName, "SLACK_POST_API_URL=" + override}

			_, refused := outcome(t, env, reply, 0)

			wantClass(t, refused, slackpost.BrokerClientMissing, slackpost.NotPosted)
		})
	}
}

func TestPostWithoutTheBrokersClientPostsNothing(t *testing.T) {
	env := []string{"PATH=" + t.TempDir(), "SLACK_POST_SECRET_NAME=" + slackposttest.SecretName}

	said, refused := outcome(t, env, reply, 0)

	if want := "agent-secrets is not on PATH: slack_post takes the bot token from the secrets broker, which this session is not enrolled with; nothing was posted"; said != want {
		t.Errorf("said %q, want %q", said, want)
	}
	wantClass(t, refused, slackpost.BrokerClientMissing, slackpost.NotPosted)
}

func TestPostNeedsAPosterCommand(t *testing.T) {
	broker := slackposttest.NewBroker(t)
	env := withSecret(broker.Env("granted", "https://slack.example/api"), slackposttest.SecretName)

	_, err := slackpost.Post(t.Context(), slackpost.Environment{Lookup: slackposttest.Lookup(env), Environ: env}, reply)

	wantClass(t, refusal(t, err), slackpost.PosterMissing, slackpost.NotPosted)
	if calls := broker.Calls(t); calls != nil {
		t.Errorf("agent-secrets ran: %q", calls)
	}
}

func TestPostNeverHandsBackTheTokenAnAnswerCarries(t *testing.T) {
	for _, row := range []struct {
		name   string
		answer func(string) slackposttest.Answer
		want   string
		code   slackpost.Code
		class  slackpost.Outcome
	}{
		{"in an error page", func(a string) slackposttest.Answer {
			return slackposttest.Answer{Status: http.StatusBadGateway, Body: "<html>bad gateway " + a + "</html>"}
		}, "chat.postMessage answered HTTP 502 with a body that is not Slack's JSON: the message may have been posted, and posting it again may post it twice", slackpost.InvalidAnswer, slackpost.MayHavePosted},
		{"as Slack's error code", func(a string) slackposttest.Answer {
			return slackposttest.JSON(map[string]any{"ok": false, "error": a})
		}, "Slack refused chat.postMessage with an error code slack_post does not pass on", slackpost.SlackRefused, slackpost.NotPosted},
		{"as the posted ts", func(a string) slackposttest.Answer {
			return slackposttest.JSON(map[string]any{"ok": true, "channel": "C00000000", "ts": a})
		}, "chat.postMessage answered ok with a ts or channel that is not Slack's: the message may have been posted, and posting it again may post it twice", slackpost.InvalidAnswer, slackpost.MayHavePosted},
		{"as the posted channel", func(a string) slackposttest.Answer {
			return slackposttest.JSON(map[string]any{"ok": true, "channel": a, "ts": "1700000000.000200"})
		}, "chat.postMessage answered ok with a ts or channel that is not Slack's: the message may have been posted, and posting it again may post it twice", slackpost.InvalidAnswer, slackpost.MayHavePosted},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, row.answer, nil)
			_, env := setup(t, "granted", slack)

			said, refused := outcome(t, env, reply, 0)

			if said != row.want {
				t.Errorf("said %q, want %q", said, row.want)
			}
			wantClass(t, refused, row.code, row.class)
			if len(slack.Calls()) != 1 {
				t.Errorf("calls %d", len(slack.Calls()))
			}
		})
	}
	for _, row := range []struct {
		name string
		info func(string) slackposttest.Answer
		want string
	}{
		{"in the read's error page", func(a string) slackposttest.Answer {
			return slackposttest.Answer{Status: http.StatusBadGateway, Body: "<html>bad gateway " + a + "</html>"}
		}, "(HTTP 502 with a body that is not Slack's JSON)"},
		{"as the read's error code", func(a string) slackposttest.Answer {
			return slackposttest.JSON(map[string]any{"ok": false, "error": a})
		}, "(an error code slack_post does not pass on)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.JSON(map[string]any{"ok": true, "ts": "1.2"})), row.info)
			_, env := setup(t, "granted", slack)

			said, refused := outcome(t, env, reply, 0)

			if !strings.Contains(said, row.want) || !strings.HasSuffix(said, "nothing was posted") {
				t.Errorf("said %q, want it to hold %q", said, row.want)
			}
			wantClass(t, refused, slackpost.ChannelUnread, slackpost.NotPosted)
			if len(slack.Calls()) != 0 {
				t.Errorf("calls %d", len(slack.Calls()))
			}
		})
	}
}

func TestPostTokenStaysInThePoster(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	broker, env := setup(t, "granted", slack)

	if _, err := post(t, env, reply, 0); err != nil {
		t.Fatal(err)
	}

	for _, call := range broker.Calls(t) {
		for _, arg := range call {
			if strings.Contains(arg, slackposttest.Token) {
				t.Errorf("agent-secrets was given the token in its arguments: %q", call)
			}
		}
	}
	if _, ok := os.LookupEnv(slackpost.TokenVar); ok {
		t.Errorf("this process holds %s", slackpost.TokenVar)
	}
}

package slackpost_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/slackpost"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func serve(t *testing.T, env map[string]string, stdin string) string {
	t.Helper()
	var out bytes.Buffer
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	if err := slackpost.Serve(t.Context(), lookup, "slackpost-test", strings.NewReader(stdin), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	return out.String()
}

func input(api string, thread *string, text string) string {
	value := map[string]any{"api": api, "channel": "C00000000", "text": text}
	if thread != nil {
		value["thread_ts"] = *thread
	}
	data, _ := json.Marshal(value)
	return string(data)
}

func granted() map[string]string {
	return map[string]string{slackpost.TokenVar: slackposttest.Token, slackpost.SecretNameVar: slackposttest.SecretName}
}

func TestServeWritesExactlyOneLineOfEachShape(t *testing.T) {
	notJSON := slackposttest.Answer{Status: http.StatusBadGateway, Body: "<html>bad gateway</html>"}
	airlock := func(body string) slackposttest.Answer {
		return slackposttest.Answer{Status: http.StatusForbidden, Header: map[string]string{"Cipher-Proxy-Code": "DIRECT_MESSAGE_REFUSED", "Cipher-Proxy-Forwarded": "false"}, Body: body}
	}
	for _, row := range []struct {
		name       string
		post, info slackposttest.Answer
		want       string
		calls      int
	}{
		{"posted", slackposttest.Posted(), slackposttest.ChannelInfo(), `{"ts":"1700000000.000200","channel":"C00000000"}`, 1},
		{"posted with no channel in the answer", slackposttest.JSON(map[string]any{"ok": true, "ts": "1700000000.000200"}), slackposttest.ChannelInfo(), `{"ts":"1700000000.000200","channel":"C00000000"}`, 1},
		{"a direct message", slackposttest.Posted(), slackposttest.JSON(map[string]any{"ok": true, "channel": map[string]any{"is_im": true, "is_mpim": false}}), `{"direct":"im"}`, 0},
		{"a group direct message", slackposttest.Posted(), slackposttest.JSON(map[string]any{"ok": true, "channel": map[string]any{"is_im": true, "is_mpim": true}}), `{"direct":"mpim"}`, 0},
		{"an unread conversation", slackposttest.Posted(), notJSON, `{"unread":"HTTP 502 with a body that is not Slack's JSON"}`, 0},
		{"a read Slack refused", slackposttest.Posted(), slackposttest.JSON(map[string]any{"ok": false, "error": "channel_not_found"}), `{"unread":"channel_not_found"}`, 0},
		{"a read refused with an unknown code", slackposttest.Posted(), slackposttest.JSON(map[string]any{"ok": false, "error": "made_up"}), `{"unread":"an error code slack_post does not pass on"}`, 0},
		{"a read naming no type", slackposttest.Posted(), slackposttest.JSON(map[string]any{"ok": true, "channel": map[string]any{"is_im": false}}), `{"unread":"an answer that does not say whether the conversation is a direct message"}`, 0},
		{"a read whose channel is null", slackposttest.Posted(), slackposttest.JSON(map[string]any{"ok": true, "channel": nil}), `{"unread":"an answer that does not say whether the conversation is a direct message"}`, 0},
		{"a read whose ok is a string", slackposttest.Posted(), slackposttest.JSON(map[string]any{"ok": "true"}), `{"unread":"HTTP 200 with a body that is not Slack's JSON"}`, 0},
		{"a read that is an array", slackposttest.Posted(), slackposttest.Answer{Body: `[true]`}, `{"unread":"HTTP 200 with a body that is not Slack's JSON"}`, 0},
		{"the airlock refuses the post", airlock("  airlock: no\nsecond line"), slackposttest.ChannelInfo(), `{"airlock":"DIRECT_MESSAGE_REFUSED","said":"airlock: no"}`, 1},
		{"the airlock's code is not a code", slackposttest.Answer{Status: http.StatusForbidden, Header: map[string]string{"Cipher-Proxy-Code": "not-a-code", "Cipher-Proxy-Forwarded": "false"}, Body: "airlock: no"}, slackposttest.ChannelInfo(), `{"invalid":"HTTP 403 with a body that is not Slack's JSON"}`, 1},
		{"the airlock forwarded", slackposttest.Answer{Status: http.StatusForbidden, Header: map[string]string{"Cipher-Proxy-Code": "DIRECT_MESSAGE_REFUSED", "Cipher-Proxy-Forwarded": "true"}, Body: "airlock: no"}, slackposttest.ChannelInfo(), `{"invalid":"HTTP 403 with a body that is not Slack's JSON"}`, 1},
		{"Slack refuses", slackposttest.JSON(map[string]any{"ok": false, "error": "not_in_channel"}), slackposttest.ChannelInfo(), `{"refused":"not_in_channel"}`, 1},
		{"Slack refuses with an unknown code", slackposttest.JSON(map[string]any{"ok": false, "error": "made_up"}), slackposttest.ChannelInfo(), `{"refused":null}`, 1},
		{"Slack refuses with no code", slackposttest.JSON(map[string]any{"ok": false}), slackposttest.ChannelInfo(), `{"refused":null}`, 1},
		{"Slack does not answer the post", slackposttest.Answer{Drop: true}, slackposttest.ChannelInfo(), `{"unanswered":true}`, 1},
		{"Slack answers with no JSON", notJSON, slackposttest.ChannelInfo(), `{"invalid":"HTTP 502 with a body that is not Slack's JSON"}`, 1},
		{"Slack answers a bad ts", slackposttest.JSON(map[string]any{"ok": true, "ts": "1700000000.0002000000"}), slackposttest.ChannelInfo(), `{"invalid":"ok with a ts or channel that is not Slack's"}`, 1},
		{"Slack answers a null channel", slackposttest.JSON(map[string]any{"ok": true, "ts": "1.2", "channel": nil}), slackposttest.ChannelInfo(), `{"invalid":"ok with a ts or channel that is not Slack's"}`, 1},
		{"Slack answers a D channel", slackposttest.JSON(map[string]any{"ok": true, "ts": "1.2", "channel": "D1"}), slackposttest.ChannelInfo(), `{"ts":"1.2","channel":"D1"}`, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(row.post), slackposttest.Fixed(row.info))

			got := serve(t, granted(), input(slack.URL, nil, "hello"))

			if got != row.want+"\n" {
				t.Errorf("line %q, want %q", got, row.want+"\n")
			}
			if calls := slack.Calls(); len(calls) != row.calls {
				t.Errorf("calls %d, want %d", len(calls), row.calls)
			}
			if reads := slack.Reads(); len(reads) != 1 || reads[0].Authorization != "Bearer "+slackposttest.Token || reads[0].RawQuery != "channel=C00000000" {
				t.Errorf("reads %+v", reads)
			}
		})
	}
}

func TestServeLinesThatCallNoSlack(t *testing.T) {
	refused := slackposttest.RefusedURL(t)
	for _, row := range []struct {
		name  string
		env   map[string]string
		stdin string
		want  string
	}{
		{"no token", map[string]string{slackpost.SecretNameVar: slackposttest.SecretName}, input(refused, nil, "x"),
			`{"unsent":"the poster's environment carries no SLACK_POST_BOT_TOKEN, the token of ACME_SLACK_BOT_TOKEN"}`},
		{"an empty token", map[string]string{slackpost.TokenVar: "", slackpost.SecretNameVar: slackposttest.SecretName}, input(refused, nil, "x"),
			`{"unsent":"the poster's environment carries no SLACK_POST_BOT_TOKEN, the token of ACME_SLACK_BOT_TOKEN"}`},
		{"no token and no secret name", map[string]string{}, input(refused, nil, "x"),
			`{"unsent":"the poster's environment carries no SLACK_POST_BOT_TOKEN, the token of the secret SLACK_POST_SECRET_NAME names"}`},
		{"no token and a malformed secret name", map[string]string{slackpost.SecretNameVar: "xoxb-1"}, input(refused, nil, "x"),
			`{"unsent":"the poster's environment carries no SLACK_POST_BOT_TOKEN, the token of the secret SLACK_POST_SECRET_NAME names"}`},
		{"no input", granted(), "", `{"unsent":"the poster could not read the reply to post"}`},
		{"input that is not JSON", granted(), "{", `{"unsent":"the poster could not read the reply to post"}`},
		{"input that is null", granted(), "null", `{"unsent":"the poster could not read the reply to post"}`},
		{"no input and no token", map[string]string{}, "", `{"unsent":"the poster could not read the reply to post"}`},
		{"a Slack that does not answer the read", granted(), input(refused, nil, "x"), `{"unread":"Slack did not answer"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := serve(t, row.env, row.stdin); got != row.want+"\n" {
				t.Errorf("line %q, want %q", got, row.want+"\n")
			}
		})
	}
}

func TestServeRedactsTheTokenInItsLine(t *testing.T) {
	for _, row := range []struct {
		name string
		post slackposttest.Answer
		want string
	}{
		{"in the airlock's words", slackposttest.Answer{Status: http.StatusForbidden, Header: map[string]string{"Cipher-Proxy-Code": "SLACK_TOKEN", "Cipher-Proxy-Forwarded": "false"},
			Body: "token " + slackposttest.Token + " refused"}, `{"airlock":"SLACK_TOKEN","said":"token [redacted] refused"}`},
		{"across the airlock's 600-unit cut", slackposttest.Answer{Status: http.StatusForbidden, Header: map[string]string{"Cipher-Proxy-Code": "SLACK_TOKEN", "Cipher-Proxy-Forwarded": "false"},
			Body: strings.Repeat("a", 595) + slackposttest.Token + " refused"}, `{"airlock":"SLACK_TOKEN","said":"` + strings.Repeat("a", 595) + `[reda"}`},
		{"as Slack's error code", slackposttest.JSON(map[string]any{"ok": false, "error": slackposttest.Token}), `{"refused":null}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(row.post), nil)
			if got := serve(t, granted(), input(slack.URL, nil, "x")); got != row.want+"\n" {
				t.Errorf("line %q, want %q", got, row.want+"\n")
			}
		})
	}
}

func TestServeWritesTheAirlocksWordsAsJavaScriptDoes(t *testing.T) {
	long := strings.Repeat("a", 599) + "\U0001F600" + "tail"
	for _, row := range []struct {
		name, body, want string
	}{
		{"HTML and line separators stay as they are", "<b>&</b>\u2028\u2029 \u00e9", `"<b>&</b>` + "\u2028\u2029" + ` é"`},
		{"control characters are escaped in lower case", "a\x01b\x1fc\x7fd\te\"f\\g", `"a\u0001b\u001fc` + "\x7f" + `d\te\"f\\g"`},
		{"JavaScript's whitespace is trimmed", "\ufeff\u00a0\u3000 said \u2003\r\n", `"said"`},
		{"the first line only", "first\r\nsecond", `"first\r"`},
		{"600 UTF-16 units, cutting a surrogate pair", long, `"` + strings.Repeat("a", 599) + `\ud83d"`},
		{"invalid UTF-8 becomes replacement characters", "a\xffb\xe2\x82c", `"a` + "\ufffd" + `b` + "\ufffd" + `c"`},
		{"a byte order mark is dropped", "\xef\xbb\xbfsaid", `"said"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Answer{Status: http.StatusForbidden,
				Header: map[string]string{"Cipher-Proxy-Code": "X", "Cipher-Proxy-Forwarded": "false"}, Body: row.body}), nil)
			want := `{"airlock":"X","said":` + row.want + "}\n"
			if got := serve(t, granted(), input(slack.URL, nil, "x")); got != want {
				t.Errorf("line %q, want %q", got, want)
			}
		})
	}
}

func TestServeSendsTheReplyItWasGiven(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	thread := "1700000000.000100"

	serve(t, granted(), input(slack.URL+"//", &thread, "<hello> & \u2028"))
	serve(t, granted(), input(slack.URL, nil, "new"))

	calls := slack.Calls()
	if len(calls) != 2 {
		t.Fatalf("calls %+v", calls)
	}
	if calls[0].Method != http.MethodPost || calls[1].Method != http.MethodPost || calls[0].Path != slackposttest.PostPath || calls[0].Authorization != "Bearer "+slackposttest.Token || calls[0].ContentType != "application/json; charset=utf-8" {
		t.Errorf("call %+v", calls[0])
	}
	if got, want := string(calls[0].Body), `{"channel":"C00000000","thread_ts":"1700000000.000100","text":"<hello> & `+"\u2028"+`"}`; got != want {
		t.Errorf("body %s, want %s", got, want)
	}
	if got, want := string(calls[1].Body), `{"channel":"C00000000","text":"new"}`; got != want {
		t.Errorf("body %s, want %s", got, want)
	}
}

func TestServeEncodesTheChannelAsTheBunPosterSendsIt(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	stdin, _ := json.Marshal(map[string]any{"api": slack.URL, "channel": "C0 1&x=y/é!'()*~", "text": "x"})

	serve(t, granted(), string(stdin))

	if reads := slack.Reads(); len(reads) != 1 || reads[0].RawQuery != "channel=C0%201%26x%3Dy%2F%C3%A9!%27()*~" {
		t.Errorf("reads %+v", reads)
	}
}

func TestServeUsesTheProxyItsEnvironmentNames(t *testing.T) {
	tunnels := make(chan string, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnels <- r.Method + " " + r.Host
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	env := granted()
	env["HTTPS_PROXY"] = proxy.URL
	env["HTTP_PROXY"] = proxy.URL
	env["NO_PROXY"] = ""

	got := serve(t, env, input("https:slack.invalid/api", nil, "x"))

	if got != "{\"unread\":\"Slack did not answer\"}\n" {
		t.Errorf("line %q", got)
	}
	select {
	case tunnel := <-tunnels:
		if tunnel != "CONNECT slack.invalid:443" {
			t.Errorf("proxy request %q", tunnel)
		}
	default:
		t.Error("the HTTPS proxy received no connection request")
	}

	got = serve(t, env, input("http://slack.invalid/api", nil, "x"))
	if got != "{\"unsent\":\"the poster could not read the reply to post\"}\n" {
		t.Errorf("line %q, want an unsent post", got)
	}
	select {
	case request := <-tunnels:
		t.Errorf("plain HTTP made a proxy request %q", request)
	default:
	}
}

func TestServeStopsAtSlackRedirects(t *testing.T) {
	redirected := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	t.Run("conversation lookup", func(t *testing.T) {
		redirect := slackposttest.Answer{
			Status: http.StatusTemporaryRedirect,
			Header: map[string]string{"Location": redirected.URL + "/conversations.info"},
			Body:   `{"ok":true,"channel":{"is_im":false,"is_mpim":false}}`,
		}
		slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), slackposttest.Fixed(redirect))
		if got := serve(t, granted(), input(slack.URL, nil, "hello")); got != "{\"unread\":\"Slack did not answer\"}\n" {
			t.Errorf("line %q, want an unread conversation", got)
		}
		if reads, posts := slack.Reads(), slack.Calls(); len(reads) != 1 || len(posts) != 0 {
			t.Errorf("Slack got %d reads and %d posts, want one read and no posts", len(reads), len(posts))
		}
	})
	t.Run("post", func(t *testing.T) {
		redirect := slackposttest.Answer{
			Status: http.StatusTemporaryRedirect,
			Header: map[string]string{"Location": redirected.URL + "/chat.postMessage"},
			Body:   `{"ok":true,"ts":"1.2"}`,
		}
		slack := slackposttest.NewSlack(t, slackposttest.Fixed(redirect), nil)
		if got := serve(t, granted(), input(slack.URL, nil, "hello")); got != "{\"unanswered\":true}\n" {
			t.Errorf("line %q, want an unknown outcome", got)
		}
		if reads, posts := slack.Reads(), slack.Calls(); len(reads) != 1 || len(posts) != 1 {
			t.Errorf("Slack got %d reads and %d posts, want one each", len(reads), len(posts))
		}
	})
	if reads, posts := redirected.Reads(), redirected.Calls(); len(reads) != 0 || len(posts) != 0 {
		t.Errorf("the redirect target got %d reads and %d posts, want zero", len(reads), len(posts))
	}
}

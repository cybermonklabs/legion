package slackpost

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/net/http/httpproxy"
)

const slackAnswerTimeout = 10 * time.Second

var slackErrorCodes = map[string]bool{}

func init() {
	for _, code := range strings.Fields(`access_denied accesslimited account_inactive agent_prompt_display_not_allowed
		app_access_restricted as_user_not_supported attachment_payload_limit_exceeded cannot_reply_to_message
		channel_not_found deprecated_endpoint draft_already_deleted draft_already_sent draft_has_conflict
		draft_not_found duplicate_channel_not_found duplicate_message_not_found ekm_access_denied
		enterprise_is_restricted fatal_error internal_error invalid_arg_name invalid_arguments invalid_array_arg
		invalid_auth invalid_blocks invalid_blocks_format invalid_charset invalid_form_data invalid_metadata_format
		invalid_metadata_schema invalid_post_type is_archived markdown_text_conflict message_limit_exceeded
		messages_tab_disabled metadata_must_be_sent_from_app metadata_too_large method_deprecated missing_file_data
		missing_post_type missing_scope msg_blocks_too_long no_permission no_text not_allowed_token_type not_authed
		not_in_channel org_login_required rate_limited ratelimited request_timeout restricted_action
		restricted_action_non_threadable_channel restricted_action_read_only_channel restricted_action_thread_locked
		restricted_action_thread_only_channel send_on_behalf_not_allowed service_unavailable
		slack_connect_canvas_sharing_blocked slack_connect_file_link_sharing_blocked slack_connect_lists_sharing_blocked
		team_access_not_granted team_added_to_org team_not_found token_expired token_revoked too_many_attachments
		too_many_contact_cards two_factor_setup_required`) {
		slackErrorCodes[code] = true
	}
}

var (
	airlockCode  = regexp.MustCompile(`^[A-Z_]{1,64}$`)
	slackTS      = regexp.MustCompile(`^[0-9]{1,12}\.[0-9]{1,8}$`)
	slackChannel = regexp.MustCompile(`^[CDG][A-Z0-9]{1,30}$`)
)

const couldNotRead = "the poster could not read the reply to post"

func serve(ctx context.Context, lookup func(string) (string, bool), userAgent string, stdin io.Reader, stdout io.Writer) error {
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	token, _ := lookup(TokenVar)
	line := answer(ctx, lookup, token, userAgent, stdin)
	if token != "" {
		line = strings.ReplaceAll(line, token, "[redacted]")
	}
	_, err := io.WriteString(stdout, line+"\n")
	return err
}

func unsentLine(why string) string { return `{"unsent":` + jsQuote(why) + `}` }

func unreadLine(why string) string { return `{"unread":` + jsQuote(why) + `}` }

func invalidLine(why string) string { return `{"invalid":` + jsQuote(why) + `}` }

func notSlackJSON(status int) string {
	return "HTTP " + strconv.Itoa(status) + " with a body that is not Slack's JSON"
}

func answer(ctx context.Context, lookup func(string) (string, bool), token, userAgent string, stdin io.Reader) string {
	data, err := io.ReadAll(stdin)
	if err != nil {
		return unsentLine(couldNotRead)
	}
	input, ok := parseJSON(decodeUTF8(data))
	if !ok {
		return unsentLine(couldNotRead)
	}
	if token == "" {
		secret := "the secret " + SecretNameVar + " names"
		if name, _ := lookup(SecretNameVar); brokerSecretName.MatchString(name) {
			secret = name
		}
		return unsentLine("the poster's environment carries no " + TokenVar + ", the token of " + secret)
	}
	api, channel, text, thread := input.get("api"), input.get("channel"), input.get("text"), input.get("thread_ts")
	if api.kind != jsString || channel.kind != jsString || text.kind != jsString || thread.defined() && thread.kind != jsString {
		return unsentLine(couldNotRead)
	}
	base, ok := apiBase(api.s)
	if !ok || ctx.Err() != nil {
		return unsentLine(couldNotRead)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	proxy := (&httpproxy.Config{
		HTTPProxy:  proxyVariable(lookup, "http_proxy", "HTTP_PROXY"),
		HTTPSProxy: proxyVariable(lookup, "https_proxy", "HTTPS_PROXY"),
		NoProxy:    proxyVariable(lookup, "no_proxy", "NO_PROXY"),
	}).ProxyFunc()
	transport.Proxy = func(r *http.Request) (*url.URL, error) { return proxy(r.URL) }
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	query := strings.ReplaceAll(encodeURIComponent(channel.String()), "'", "%27")
	read, ok := call(ctx, client, http.MethodGet, base+"/conversations.info?channel="+query, token, userAgent, nil)
	if !ok {
		return unreadLine("Slack did not answer")
	}
	limited := read.status == http.StatusForbidden && header(read.header, "Cipher-Proxy-Code") == "CHANNEL_NOT_ALLOWED" &&
		header(read.header, "Cipher-Proxy-Forwarded") == "false"
	if !limited {
		info, _ := parseJSON(read.raw)
		if !info.truthy() || !info.isObject() || info.get("ok").kind != jsBool {
			return unreadLine(notSlackJSON(read.status))
		}
		if !info.get("ok").b {
			if code := info.get("error"); code.kind == jsString && slackErrorCodes[code.s] {
				return unreadLine(code.s)
			}
			return unreadLine("an error code slack_post does not pass on")
		}
		conversation := info.get("channel")
		im, mpim := conversation.get("is_im"), conversation.get("is_mpim")
		if !conversation.truthy() || !conversation.isObject() || im.kind != jsBool || mpim.kind != jsBool {
			return unreadLine("an answer that does not say whether the conversation is a direct message")
		}
		if mpim.b {
			return `{"direct":"mpim"}`
		}
		if im.b {
			return `{"direct":"im"}`
		}
	}

	var body []string
	for _, name := range []string{"channel", "thread_ts", "text"} {
		if value := input.get(name); value.defined() {
			body = append(body, jsQuote(name)+":"+jsQuote(value.s))
		}
	}
	posted, ok := call(ctx, client, http.MethodPost, base+"/chat.postMessage", token, userAgent, []byte("{"+strings.Join(body, ",")+"}"))
	if !ok {
		return `{"unanswered":true}`
	}
	if code := header(posted.header, "Cipher-Proxy-Code"); code != "" && airlockCode.MatchString(code) &&
		header(posted.header, "Cipher-Proxy-Forwarded") == "false" {
		said, _, _ := strings.Cut(jsTrim(posted.raw), "\n")
		units := utf16.Encode([]rune(strings.ReplaceAll(said, token, "[redacted]")))
		return `{"airlock":` + jsQuote(code) + `,"said":` + jsQuoteUnits(units[:min(len(units), 600)]) + `}`
	}
	reply, _ := parseJSON(posted.raw)
	if !reply.truthy() || !reply.isObject() || reply.get("ok").kind != jsBool {
		return invalidLine(notSlackJSON(posted.status))
	}
	if !reply.get("ok").b {
		if code := reply.get("error"); code.kind == jsString && slackErrorCodes[code.s] {
			return `{"refused":` + jsQuote(code.s) + `}`
		}
		return `{"refused":null}`
	}
	ts, answered := reply.get("ts"), reply.get("channel")
	if ts.kind != jsString || !slackTS.MatchString(ts.s) ||
		answered.defined() && (answered.kind != jsString || !slackChannel.MatchString(answered.s)) {
		return invalidLine("ok with a ts or channel that is not Slack's")
	}
	if !answered.defined() {
		answered = channel
	}
	if !answered.defined() {
		return `{"ts":` + jsQuote(ts.s) + `}`
	}
	return `{"ts":` + jsQuote(ts.s) + `,"channel":` + jsQuote(answered.s) + `}`
}

func proxyVariable(lookup func(string) (string, bool), lower, upper string) string {
	if value, ok := lookup(lower); ok {
		return value
	}
	value, _ := lookup(upper)
	return value
}

func header(h http.Header, name string) string { return strings.Join(h.Values(name), ", ") }

type slackAnswer struct {
	status int
	header http.Header
	raw    string
}

func call(ctx context.Context, client *http.Client, method, target, token, userAgent string, body []byte) (slackAnswer, bool) {
	ctx, cancel := context.WithTimeout(ctx, slackAnswerTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil || request.URL.User != nil {
		return slackAnswer{}, false
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("User-Agent", userAgent)
	if body != nil {
		request.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	response, err := client.Do(request)
	if err != nil {
		return slackAnswer{}, false
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return slackAnswer{}, false
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return slackAnswer{}, false
	}
	return slackAnswer{status: response.StatusCode, header: response.Header, raw: decodeUTF8(data)}, true
}

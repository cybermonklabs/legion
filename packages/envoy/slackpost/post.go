package slackpost

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	brokerSecretName = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)
	slackChannelID   = regexp.MustCompile(`^C[A-Z0-9]+$`)
	slackGroupID     = regexp.MustCompile(`^G[A-Z0-9]+$`)
	slackDirectID    = regexp.MustCompile(`^D[A-Z0-9]+$`)
	slackPersonID    = regexp.MustCompile(`^[UW][A-Z0-9]+$`)
)

const (
	channelsOnly  = "Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message"
	mayHavePosted = "the message may have been posted, and posting it again may post it twice"
	nothingPosted = "; nothing was posted"
	// posterWaitDelay bounds the wait for the broker's output pipes after it exits or is killed,
	// in case a process it started still holds them.
	posterWaitDelay = 5 * time.Second
)

func refuse(code Code, detail string) *Error {
	return &Error{Code: code, Outcome: NotPosted, Detail: detail}
}

func unknown(code Code, detail string) *Error {
	return &Error{Code: code, Outcome: MayHavePosted, Detail: detail}
}

func post(ctx context.Context, env Environment, request Request) (Posted, error) {
	lookup := env.Lookup
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	if detail, ok := notAChannel(request.Channel); !ok {
		return Posted{}, refuse(NotAChannel, detail)
	}
	if link, found := linkInsideCluster(request.Text, lookup); found {
		return Posted{}, refuse(LinkInsideCluster, "the reply links "+link+", an address inside the cluster nobody in Slack can open; link Dispatch's dashboard instead (dispatch prints it when DISPATCH_PUBLIC_URL is set)"+nothingPosted)
	}
	secretName, _ := lookup(SecretNameVar)
	if secretName == "" {
		return Posted{}, refuse(SecretNameUnset, SecretNameVar+" is unset or empty: slack_post posts with the secrets broker's Slack bot token that this variable names, and this session's deployment named none; post with the Slack tool your deployment's instructions name"+nothingPosted)
	}
	if !brokerSecretName.MatchString(secretName) {
		return Posted{}, refuse(SecretNameInvalid, SecretNameVar+" must name a secrets broker secret, in capital letters and digits joined by single underscores, such as ACME_SLACK_BOT_TOKEN; its value is not quoted here, in case it holds a token; post with the Slack tool your deployment's instructions name"+nothingPosted)
	}
	api := DefaultAPIURL
	if override, _ := lookup(APIURLVar); override != "" {
		if !allowedAPIURL(override) {
			return Posted{}, refuse(APIURLInvalid, APIURLVar+" must be an https URL, or http on a loopback host"+nothingPosted)
		}
		api = override
	}
	searchPath, _ := lookup("PATH")
	client := lookPath("agent-secrets", searchPath)
	if client == "" {
		return Posted{}, refuse(BrokerClientMissing, "agent-secrets is not on PATH: slack_post takes the bot token from the secrets broker, which this session is not enrolled with"+nothingPosted)
	}
	if len(env.Poster) == 0 || env.Poster[0] == "" {
		return Posted{}, refuse(PosterMissing, "slackpost was given no poster command to run after agent-secrets"+nothingPosted)
	}
	reason := "slack_post: new message in Slack channel " + request.Channel
	if request.Thread != "" {
		reason = "slack_post: reply in Slack channel " + request.Channel + ", thread " + request.Thread
	}
	timeout := env.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	run, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	args := append([]string{secretName + "=" + TokenVar, "--reason", reason, "--wait", "0s", "--"}, env.Poster...)
	cmd := exec.CommandContext(run, client, args...)
	cmd.Env = env.Environ
	cmd.Stdin = strings.NewReader(posterRequest(api, request))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = posterWaitDelay
	err := cmd.Run()
	if cmd.ProcessState == nil {
		if ctx.Err() != nil {
			return Posted{}, refuse(BrokerTimeout, "the secrets broker did not release "+secretName+" before the post was canceled"+nothingPosted)
		}
		return Posted{}, refuse(BrokerClientMissing, "agent-secrets did not start ("+err.Error()+")"+nothingPosted)
	}
	line, ok := posterLine(decodeUTF8(stdout.Bytes()))
	if !ok {
		return Posted{}, noAnswer(ctx, cmd.ProcessState, decodeUTF8(stderr.Bytes()), secretName, timeout)
	}
	return answered(line, request)
}

// noAnswer reads a poster that wrote no answer line from agent-secrets' stderr and exit: the
// broker's refusal, a timeout, or a poster that died after the broker released the token.
func noAnswer(ctx context.Context, state *os.ProcessState, stderr, secretName string, timeout time.Duration) error {
	var lines []string
	for _, line := range strings.Split(jsTrim(stderr), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	injectedAt := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "agent-secrets: "+secretName+" from ") {
			injectedAt = i
			break
		}
	}
	before := strings.Join(lines, " ")
	if injectedAt >= 0 {
		before = strings.Join(lines[:injectedAt], " ")
	}
	detail := ""
	if before != "" {
		detail = " (" + before + ")"
	}
	code, killed := state.ExitCode(), false
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code, killed = 128+int(status.Signal()), status.Signal() == syscall.SIGKILL
	}
	if killed {
		within := "within " + jsNumberString(float64(timeout)/float64(time.Second)) + " s"
		if ctx.Err() != nil {
			within = "before the post was canceled"
		}
		if injectedAt < 0 {
			return refuse(BrokerTimeout, "the secrets broker did not release "+secretName+" "+within+detail+nothingPosted)
		}
		return unknown(PosterTimeout, "slack_post got no answer "+within+": "+mayHavePosted)
	}
	if injectedAt < 0 && len(lines) > 0 && strings.HasPrefix(lines[len(lines)-1], "agent-secrets:") {
		switch code {
		case 75:
			return refuse(GrantPending, "the secrets broker has not granted "+secretName+": its request is waiting for approval ("+before+")"+nothingPosted)
		case 77:
			return refuse(GrantDenied, "the secrets broker denied "+secretName+" ("+before+")"+nothingPosted)
		}
		return refuse(BrokerRefused, "the secrets broker did not release "+secretName+" ("+before+")"+nothingPosted)
	}
	return unknown(PosterNoAnswer, "slack_post's poster exited "+strconv.Itoa(code)+" without an answer"+detail+": "+mayHavePosted)
}

// answered reads the poster's answer line.
func answered(line jsValue, request Request) (Posted, error) {
	if unsent := line.get("unsent"); unsent.defined() {
		return Posted{}, refuse(PosterUnsent, "slack_post's poster did not call Slack: "+unsent.String()+nothingPosted)
	}
	if direct := line.get("direct"); direct.defined() {
		what := "direct message"
		if direct.kind == jsString && direct.s == "mpim" {
			what = "group direct message"
		}
		return Posted{}, refuse(DirectMessage, "Slack says "+request.Channel+" is a "+what+": "+channelsOnly+nothingPosted)
	}
	if unread := line.get("unread"); unread.defined() {
		return Posted{}, refuse(ChannelUnread, "slack_post could not read from Slack's conversations.info whether "+request.Channel+" is a channel ("+unread.String()+"), and posts only to a conversation it read as one"+nothingPosted)
	}
	if airlock := line.get("airlock"); airlock.defined() {
		said := ""
		if value := line.get("said"); !value.nullish() {
			said = value.String()
		}
		return Posted{}, refuse(AirlockRefused, "the secrets broker's airlock refused chat.postMessage ("+airlock.String()+": "+said+")"+nothingPosted)
	}
	switch refused := line.get("refused"); refused.kind {
	case jsUndefined:
	case jsNull:
		return Posted{}, refuse(SlackRefused, "Slack refused chat.postMessage with an error code slack_post does not pass on")
	default:
		err := refuse(SlackRefused, "Slack refused chat.postMessage: "+refused.String())
		if refused.kind == jsString {
			err.SlackError = refused.s
		}
		return Posted{}, err
	}
	if line.get("unanswered").defined() {
		return Posted{}, unknown(SlackUnanswered, "Slack did not answer chat.postMessage: "+mayHavePosted)
	}
	ts := line.get("ts")
	if !ts.defined() {
		invalid := "nothing"
		if value := line.get("invalid"); !value.nullish() {
			invalid = value.String()
		}
		return Posted{}, unknown(InvalidAnswer, "chat.postMessage answered "+invalid+": "+mayHavePosted)
	}
	channel := request.Channel
	if value := line.get("channel"); !value.nullish() {
		channel = value.String()
	}
	return Posted{Channel: channel, TS: ts.String(), Thread: request.Thread}, nil
}

// posterRequest is the poster's stdin, JSON.stringify({api, channel, thread_ts, text}).
func posterRequest(api string, request Request) string {
	thread := ""
	if request.Thread != "" {
		thread = `,"thread_ts":` + jsQuote(request.Thread)
	}
	return `{"api":` + jsQuote(api) + `,"channel":` + jsQuote(request.Channel) + thread + `,"text":` + jsQuote(request.Text) + `}`
}

func notAChannel(channel string) (string, bool) {
	if slackChannelID.MatchString(channel) {
		return "", true
	}
	quoted := jsQuote(channel)
	what := quoted + " is not a Slack channel id"
	switch {
	case slackDirectID.MatchString(channel):
		what = quoted + " is a direct message conversation"
	case slackPersonID.MatchString(channel):
		what = quoted + " is a person, and Slack delivers a post to a person as a direct message"
	case slackGroupID.MatchString(channel):
		what = quoted + " starts with G, which Slack gives a group direct message"
	}
	return what + ": " + channelsOnly + ". Name a channel by its id, which starts with C (a mention's channel_id)" + nothingPosted, false
}

// posterLine is the poster's answer: its last line of stdout, when that is a JSON object.
func posterLine(stdout string) (jsValue, bool) {
	lines := strings.Split(jsTrim(stdout), "\n")
	last := lines[len(lines)-1]
	if last == "" {
		return jsValue{}, false
	}
	value, ok := parseJSON(last)
	return value, ok && value.isObject()
}

func allowedAPIURL(value string) bool {
	scheme, host, ok := parseURL(value)
	if !ok {
		return false
	}
	return scheme == "https" || scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "[::1]")
}

// lookPath is Bun.which(name, {PATH: searchPath}): the first executable file named name in a
// directory of searchPath, or "" when there is none.
func lookPath(name, searchPath string) string {
	for _, dir := range filepath.SplitList(searchPath) {
		if dir == "" {
			continue
		}
		candidate := strings.TrimSuffix(dir, string(filepath.Separator)) + string(filepath.Separator) + name
		if found, err := exec.LookPath(candidate); err == nil {
			return found
		}
	}
	return ""
}

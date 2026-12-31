// Package slackpost posts one message to a Slack channel with the bot token in the secrets broker
// secret that SLACK_POST_SECRET_NAME names, as Legion's slack_post tool does.
//
// The token never reaches the caller's process. Post runs the broker's client as
// "agent-secrets NAME=SLACK_POST_BOT_TOKEN --reason ... --wait 0s -- POSTER...", so the broker
// releases the token into the environment of the poster child alone, and the airlock proxy on the
// broker's side sees every call the child makes. The poster child is the program that runs Serve:
// for Envoy, "envoy slack-poster serve" (PosterCommand). Serve reads one JSON object from stdin,
// {"api","channel","thread_ts","text"}, takes the token from SLACK_POST_BOT_TOKEN, reads Slack's
// conversations.info to refuse a direct message, posts with chat.postMessage, and writes exactly
// one JSON line to stdout with the token replaced by [redacted]: {"ts","channel"}, {"unsent"},
// {"unread"}, {"direct"}, {"airlock","said"}, {"refused"}, {"unanswered":true} or {"invalid"}.
// That is the protocol of the Bun poster in packages/envoy-client/src/slack-post.ts, so either
// parent can run either child.
//
// Post refuses before asking the broker anything when the channel is not a Slack channel id (C...),
// when the text links an address inside the cluster, when SLACK_POST_SECRET_NAME is unset or not an
// upper-case broker secret name, when SLACK_POST_API_URL is neither https nor http on a loopback
// host, or when agent-secrets is not on PATH. Every refusal is an *Error: NotPosted when nothing
// was posted, MayHavePosted when the post may have landed and posting again may post twice.
//
// The package reads no process environment and prints nothing: the caller passes the lookup and
// the poster child's environment.
package slackpost

import (
	"context"
	"io"
	"time"
)

// The variables the package reads.
const (
	// SecretNameVar names the broker secret that holds the bot token.
	SecretNameVar = "SLACK_POST_SECRET_NAME"
	// APIURLVar replaces DefaultAPIURL: an https URL, or http on a loopback host.
	APIURLVar = "SLACK_POST_API_URL"
	// TokenVar is the poster child's variable the broker puts the token in.
	TokenVar = "SLACK_POST_BOT_TOKEN"
)

// DefaultAPIURL is Slack's Web API.
const DefaultAPIURL = "https://slack.com/api"

// DefaultTimeout bounds the broker's client and the poster child together.
const DefaultTimeout = 30 * time.Second

// Request is one message: Channel is a Slack channel id (C...), Thread the ts of the message to
// reply to (empty: a new message in the channel), Text the message.
type Request struct {
	Channel string
	Thread  string
	Text    string
}

// Posted is Slack's answer to a post: the channel, the posted message's ts, and the thread it
// replied in (empty for a new message).
type Posted struct {
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	Thread  string `json:"thread_ts,omitempty"`
}

// Environment is what Post reads and what it runs.
type Environment struct {
	// Lookup reads the caller's environment: SLACK_POST_SECRET_NAME, SLACK_POST_API_URL, PATH (to
	// find agent-secrets), DISPATCH_URL and DISPATCH_PUBLIC_URL (to recognise a link inside the
	// cluster). A nil Lookup reads nothing.
	Lookup func(name string) (value string, ok bool)
	// Environ is the whole environment of agent-secrets and so of the poster child, in
	// os.Environ's form; nil gives them this process's environment.
	Environ []string
	// Poster is the poster child's command: an absolute program path and its arguments, run by
	// agent-secrets after its "--". It must not be empty.
	Poster []string
	// Timeout bounds agent-secrets and the poster child together; zero is DefaultTimeout.
	Timeout time.Duration
}

// PosterCommand is the poster child of the envoy program at the path envoy: envoy slack-poster
// serve.
func PosterCommand(envoy string) []string { return []string{envoy, "slack-poster", "serve"} }

// Outcome says whether a refused post may have landed.
type Outcome int

const (
	// NotPosted means nothing was posted.
	NotPosted Outcome = iota + 1
	// MayHavePosted means the post may have landed, and posting again may post it twice.
	MayHavePosted
)

// Code says why Post did not post, or could not tell whether it did.
type Code string

// The codes of Error. Each refusal before the broker is asked, and each answer of the broker or
// of Slack that says nothing was posted, is NotPosted; PosterNoAnswer, PosterTimeout,
// SlackUnanswered and InvalidAnswer are MayHavePosted.
const (
	NotAChannel         Code = "NOT_A_CHANNEL"
	LinkInsideCluster   Code = "LINK_INSIDE_CLUSTER"
	SecretNameUnset     Code = "SECRET_NAME_UNSET"
	SecretNameInvalid   Code = "SECRET_NAME_INVALID"
	APIURLInvalid       Code = "API_URL_INVALID"
	BrokerClientMissing Code = "BROKER_CLIENT_MISSING"
	PosterMissing       Code = "POSTER_MISSING"
	GrantPending        Code = "GRANT_PENDING"
	GrantDenied         Code = "GRANT_DENIED"
	BrokerRefused       Code = "BROKER_REFUSED"
	BrokerTimeout       Code = "BROKER_TIMEOUT"
	PosterUnsent        Code = "POSTER_UNSENT"
	DirectMessage       Code = "DIRECT_MESSAGE"
	ChannelUnread       Code = "CHANNEL_UNREAD"
	AirlockRefused      Code = "AIRLOCK_REFUSED"
	SlackRefused        Code = "SLACK_REFUSED"
	SlackUnanswered     Code = "SLACK_UNANSWERED"
	InvalidAnswer       Code = "INVALID_ANSWER"
	PosterNoAnswer      Code = "POSTER_NO_ANSWER"
	PosterTimeout       Code = "POSTER_TIMEOUT"
)

// Error is a post that did not happen, or whose outcome is unknown. Detail says it in
// slack-post.ts's words and holds no token and no secret value; SlackError is the error code
// Slack named, when it is one slack_post passes on.
type Error struct {
	Code       Code
	Outcome    Outcome
	Detail     string
	SlackError string
}

func (e *Error) Error() string { return e.Detail }

// MayHavePosted reports whether the post may have landed.
func (e *Error) MayHavePosted() bool { return e.Outcome == MayHavePosted }

// ExitCode is the exit status of a command that reports e: 75 when the post may have landed, else 1.
func (e *Error) ExitCode() int {
	if e.MayHavePosted() {
		return 75
	}
	return 1
}

// Post posts request through agent-secrets and the poster child, and returns Slack's answer or an
// *Error.
func Post(ctx context.Context, env Environment, request Request) (Posted, error) {
	return Posted{}, &Error{Code: PosterMissing, Outcome: NotPosted, Detail: "slackpost.Post is not built in this step; nothing was posted"}
}

// Serve is the poster child: it reads the request object from stdin, posts it with the token
// that lookup gives for SLACK_POST_BOT_TOKEN, and writes its one answer line to stdout. Its only
// error is a failed write of that line; the child exits 0 either way.
func Serve(ctx context.Context, lookup func(name string) (value string, ok bool), stdin io.Reader, stdout io.Writer) error {
	_, err := io.WriteString(stdout, `{"unsent":"the poster is not built in this step"}`+"\n")
	return err
}

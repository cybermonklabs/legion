package sessionmail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natsurl"
	"github.com/nats-io/nats.go"
)

const requestWait = 15 * time.Second

// Client is the operator's only access to session mail. It takes one call at a time: the hub's refusal
// of a request names its subject alone, so of two calls on one subject either could be the refused one.
type Client struct {
	request func(context.Context, string, []byte) ([]byte, error)
	close   func()
}

// NewClient creates a client over a request transport. An error of request that is no *Failure
// counts as no answer, since the request can have gone out.
func NewClient(request func(context.Context, string, []byte) ([]byte, error)) *Client {
	return &Client{request: request, close: func() {}}
}

// Hub names the hub's servers and the file that holds the operator's identity token.
type Hub struct {
	Servers   []string
	TokenFile string
}

// NamesHub reports whether servers names at least one server, each by a nats, tls, ws or wss URL with
// a host. For a server without a host nats.go dials this machine, with the operator's token.
func NamesHub(servers []string) bool {
	return len(servers) != 0 && !slices.ContainsFunc(natsurl.Named(servers), func(server string) bool {
		parsed, err := url.Parse(server)
		return err != nil || parsed.Hostname() == "" || !slices.Contains([]string{"nats", "tls", "ws", "wss"}, parsed.Scheme)
	})
}

// Open connects to the hub as the operator and confines replies to the operator's catch-up inboxes.
// A request goes out only once the hub has accepted its reply subscription: one whose answer cannot
// come back could still take effect. From its publish on only the hub's refusal of that publish shows
// that it reached nobody, since nats.go can fail in the middle of a write.
func Open(hub Hub) (*Client, error) {
	if !NamesHub(hub.Servers) {
		return nil, errors.New("the server list names no host of the hub")
	}
	token, err := natscred.ServiceFile(hub.TokenFile, "--token-file").Read()
	if err != nil {
		return nil, errors.New("--token-file names an operator token that could not be read")
	}
	denied, deny := context.WithCancel(context.Background())
	nc, err := natsconn.Connect(strings.Join(hub.Servers, ","), nats.UserInfo(natscred.ServiceUser, token), nats.Name("envoy-admin"), nats.CustomInboxPrefix(natsgrant.CatchupOperatorInbox), nats.IgnoreDiscoveredServers(), nats.Timeout(requestWait), nats.NoReconnect(), nats.ReconnectBufSize(-1), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			deny()
		}
	}))
	if err != nil {
		deny()
		return nil, fmt.Errorf("connect: %s", natsconn.ConnectionClass(err))
	}
	client := NewClient(func(ctx context.Context, subject string, raw []byte) ([]byte, error) {
		return requestOn(ctx, nc, denied, subject, raw)
	})
	client.close = func() { nc.Close(); deny() }
	return client, nil
}

// Close ends the client's connection to the hub.
func (c *Client) Close() { c.close() }

func requestOn(ctx context.Context, nc *nats.Conn, denied context.Context, subject string, raw []byte) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(denied, cancel)()
	before := nc.LastError()
	sub, err := nc.SubscribeSync(nc.NewInbox())
	if err != nil {
		return nil, &Failure{Kind: NotSent}
	}
	defer sub.Unsubscribe()
	flushed := nc.FlushWithContext(ctx)
	refusal := nc.LastError()
	if refusal != before && errors.Is(refusal, nats.ErrPermissionViolation) {
		return nil, &Failure{Kind: Denied}
	}
	if flushed != nil || refusal != before || ctx.Err() != nil {
		return nil, &Failure{Kind: NotSent}
	}
	var reply *nats.Msg
	if err = nc.PublishRequest(subject, sub.Subject, raw); err == nil {
		reply, err = sub.NextMsgWithContext(ctx)
	}
	switch {
	case err == nil && reply.Header.Get("Status") != "503":
		return reply.Data, nil
	case kvpublish.GrantRefusal(nc, before, subject) != nil:
		return nil, &Failure{Kind: Denied}
	default:
		return nil, &Failure{Kind: NoAnswer}
	}
}

// Report reads what waits for a session and why.
func (c *Client) Report(ctx context.Context, session string) (Report, error) {
	var result Report
	if !native.ValidNativeSessionID(session) {
		return result, &Failure{Kind: NotSent}
	}
	requestID := id.New()
	if err := c.ask(ctx, native.CatchupOperatorReportSubject, requestID, struct {
		RequestID string `json:"request_id"`
		Session   string `json:"session"`
	}{requestID, session}, &result); err != nil {
		return Report{}, err
	}
	switch result.Status {
	case "not_known_here":
		return result, nil
	case "report":
	default:
		return Report{}, &Failure{Kind: Later, Code: result.Status}
	}
	if string(result.Session) != session || result.At == nil || *result.At == 0 || result.Unread == nil || result.Reasons == nil || !validReport(result) {
		return Report{}, &Failure{Kind: Invalid}
	}
	return result, nil
}

// GiveAgain marks one stretch and then reads the session's report.
func (c *Client) GiveAgain(ctx context.Context, request GiveRequest) (Outcome, error) {
	mark, err := c.mark(ctx, request)
	if err != nil {
		return Outcome{}, err
	}
	outcome := Outcome{Mark: mark}
	if mark.Status == "marked" {
		outcome.Report, outcome.ReportErr = c.Report(ctx, request.Session)
	}
	return outcome, nil
}

func (c *Client) mark(ctx context.Context, request GiveRequest) (Given, error) {
	var result Given
	if !ValidRequestID(request.RequestID) || !native.ValidNativeSessionID(request.Session) || request.Since == 0 || request.Since > native.JSONSequenceMax || request.Mailbox != "" && !native.ValidNativeSessionID(request.Mailbox) {
		return result, &Failure{Kind: NotSent}
	}
	if err := c.ask(ctx, native.CatchupOperatorGiveAgainSubject, request.RequestID, request, &result); err != nil {
		return Given{}, err
	}
	switch result.Status {
	case "marked":
		if result.GivenAt == nil || *result.GivenAt == 0 || result.From == nil || *result.From == 0 || result.To == nil || *result.To < *result.From || result.EndsOpen == nil {
			return Given{}, &Failure{Kind: Invalid}
		}
	case "replaced":
		if result.By == "" {
			return Given{}, &Failure{Kind: Invalid}
		}
	case "nothing", "not_known_here", "old_path", "not_replaced":
	default:
		return Given{}, &Failure{Kind: Later, Code: result.Status}
	}
	return result, nil
}

// SetPlace asks the read service to repair a wrong place. A repeat needs no pending request id: a place that is right by
// then stays as it is.
func (c *Client) SetPlace(ctx context.Context, requestID, session string) (PlaceSet, error) {
	var result PlaceSet
	if !ValidRequestID(requestID) || !native.ValidNativeSessionID(session) {
		return result, &Failure{Kind: NotSent}
	}
	if err := c.ask(ctx, native.CatchupOperatorSetPlaceSubject, requestID, struct {
		RequestID string `json:"request_id"`
		Session   string `json:"session"`
	}{requestID, session}, &result); err != nil {
		return PlaceSet{}, err
	}
	switch result.Status {
	case "set", "right":
		if result.Place == nil || result.Place.Seq == nil || result.Place.LogSeq == nil {
			return PlaceSet{}, &Failure{Kind: Invalid}
		}
	case "not_there", "not_known_here":
	default:
		return PlaceSet{}, &Failure{Kind: Later, Code: result.Status}
	}
	return result, nil
}

// ValidRequestID accepts the wire's 32 lowercase hexadecimal digits.
func ValidRequestID(id string) bool { return noticePattern.MatchString(id) }

func (c *Client) ask(ctx context.Context, subject, requestID string, request, result any) error {
	raw, err := json.Marshal(request)
	if err != nil {
		return &Failure{Kind: NotSent}
	}
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	answer, err := c.request(ctx, subject, raw)
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) {
			return failure
		}
		return &Failure{Kind: NoAnswer}
	}
	var envelope struct {
		RequestID string          `json:"request_id"`
		Result    json.RawMessage `json:"result"`
		Refusal   *struct {
			Code         Word    `json:"code"`
			RetryAfterMS *Number `json:"retry_after_ms"`
		} `json:"refusal"`
	}
	decoder := json.NewDecoder(bytes.NewReader(answer))
	if err := decoder.Decode(&envelope); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return &Failure{Kind: Cut}
		}
		return &Failure{Kind: Invalid}
	}
	if decoder.Decode(new(any)) != io.EOF || envelope.RequestID != requestID {
		return &Failure{Kind: Invalid}
	}
	hasResult := len(envelope.Result) != 0 && !bytes.Equal(envelope.Result, []byte("null"))
	if hasResult == (envelope.Refusal != nil) {
		return &Failure{Kind: Invalid}
	}
	if refusal := envelope.Refusal; refusal != nil {
		if refusal.Code == "" || refusal.Code == "unavailable" && (refusal.RetryAfterMS == nil || *refusal.RetryAfterMS == 0) {
			return &Failure{Kind: Invalid}
		}
		return &Failure{Kind: Refusal, Code: refusal.Code, RetryAfterMS: refusal.RetryAfterMS}
	}
	var status struct {
		Status Word `json:"status"`
	}
	if json.Unmarshal(envelope.Result, &status) != nil || status.Status == "" || json.Unmarshal(envelope.Result, result) != nil {
		return &Failure{Kind: Invalid}
	}
	return nil
}

func validReport(report Report) bool {
	if len(report.Mailboxes) > native.SessionMaxMailboxes || len(report.AtHost) > 256 {
		return false
	}
	for _, reason := range report.Reasons {
		if reason.Code == "" {
			return false
		}
	}
	for _, mailbox := range report.Mailboxes {
		if mailbox.Session == "" || mailbox.Waiting != nil && mailbox.WaitingIsLeast == nil {
			return false
		}
		if mailbox.Place != nil && (mailbox.Place.Seq == nil || mailbox.Place.LogSeq == nil) {
			return false
		}
		if mailbox.Oldest.Value != nil && !validCopy(*mailbox.Oldest.Value) {
			return false
		}
	}
	for _, copy := range report.AtHost {
		if copy.Session == "" || !validCopy(copy) {
			return false
		}
	}
	for _, refused := range report.RefusedAbovePlace {
		if refused.Seq == nil || *refused.Seq == 0 || refused.Notice == "" {
			return false
		}
	}
	for _, gap := range report.Gaps {
		if gap.Kind == "" || gap.Session == "" || gap.MailboxID == "" || gap.Since == nil || gap.Noted == nil {
			return false
		}
	}
	for _, progress := range report.GivenAgain {
		if progress.Session == "" || progress.Since == nil || progress.GivenAt == nil || progress.Next == nil || progress.To == nil {
			return false
		}
	}
	for _, slice := range report.Fanout {
		if slice.Slice == nil || len(slice.Sessions) == 0 || slice.Passed == nil || slice.LogLast == nil || slice.WrittenAt == nil {
			return false
		}
	}
	return true
}

func validCopy(copy Copy) bool { return copy.Seq != nil && *copy.Seq > 0 }

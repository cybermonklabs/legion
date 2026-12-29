package sessionmail

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const replyPrefix = "_INBOX_envoy._operator.catchup."
const requestWait = 15 * time.Second
const reportSubject = "envoy.catchup.v1.report.operator"
const giveSubject = "envoy.catchup.v1.give_again.operator"

type client struct {
	request func(context.Context, string, []byte) ([]byte, error)
}

// NewClient creates a client over a request transport.
func NewClient(request func(context.Context, string, []byte) ([]byte, error)) Service {
	return &client{request: request}
}

// NewNATS confines replies to the operator's catch-up inboxes. A canceled denied
// context ends a request when the hub refuses its publish or subscription.
func NewNATS(nc *nats.Conn, denied context.Context) Service {
	return NewClient(func(ctx context.Context, subject string, raw []byte) ([]byte, error) {
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		if denied != nil {
			stop := context.AfterFunc(denied, func() { cancel(context.Cause(denied)) })
			defer stop()
		}
		sub, err := nc.SubscribeSync(replyPrefix + nats.NewInbox()[len("_INBOX."):])
		if err != nil {
			return nil, err
		}
		defer sub.Unsubscribe()
		if err = nc.PublishRequest(subject, sub.Subject, raw); err != nil {
			return nil, err
		}
		reply, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			if errors.Is(context.Cause(ctx), ErrDenied) {
				return nil, ErrDenied
			}
			return nil, err
		}
		if reply.Header.Get("Status") == "503" {
			return nil, ErrNoAnswer
		}
		return reply.Data, nil
	})
}

func (c *client) Report(ctx context.Context, session string) (Report, error) {
	var result Report
	if !native.ValidNativeSessionID(session) {
		return result, &Failure{Kind: "invalid"}
	}
	if err := c.ask(ctx, reportSubject, struct {
		Session string `json:"session"`
	}{session}, &result); err != nil {
		return Report{}, err
	}
	switch result.Status {
	case "not_known_here":
		return result, nil
	case "report":
	default:
		return Report{}, &Failure{Kind: "later", Code: result.Status}
	}
	if string(result.Session) != session || result.At == nil || *result.At == 0 || result.Unread == nil || result.Reasons == nil || !validReport(result) {
		return Report{}, &Failure{Kind: "invalid"}
	}
	return result, nil
}

func (c *client) GiveAgain(ctx context.Context, request GiveRequest) (Given, error) {
	var result Given
	if !ValidRequestID(request.RequestID) || !native.ValidNativeSessionID(request.Session) || request.Since == 0 || request.Since > native.JSONSequenceMax || request.Mailbox != "" && !native.ValidNativeSessionID(request.Mailbox) {
		return result, &Failure{Kind: "invalid"}
	}
	if err := c.ask(ctx, giveSubject, request, &result); err != nil {
		return Given{}, err
	}
	switch result.Status {
	case "marked":
		if result.GivenAt == nil || *result.GivenAt == 0 || result.From == nil || *result.From == 0 || result.To == nil || *result.To < *result.From || result.EndsOpen == nil {
			return Given{}, &Failure{Kind: "invalid"}
		}
	case "replaced":
		if result.By == "" {
			return Given{}, &Failure{Kind: "invalid"}
		}
	case "nothing", "not_known_here", "old_path", "not_replaced":
	default:
		return Given{}, &Failure{Kind: "later", Code: result.Status}
	}
	return result, nil
}

// NewRequestID gives each new operator wish its own random id.
func NewRequestID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", &Failure{}
	}
	return hex.EncodeToString(id[:]), nil
}

// ValidRequestID accepts the wire's 32 lowercase hexadecimal digits.
func ValidRequestID(id string) bool { return noticePattern.MatchString(id) }

func (c *client) ask(ctx context.Context, subject string, request any, result any) error {
	raw, err := json.Marshal(request)
	if err != nil {
		return &Failure{}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return &Failure{}
	}
	var requestID string
	if id, ok := fields["request_id"]; ok {
		if json.Unmarshal(id, &requestID) != nil || !ValidRequestID(requestID) {
			return &Failure{Kind: "invalid"}
		}
	} else {
		requestID, err = NewRequestID()
		if err != nil {
			return err
		}
		fields["request_id"], _ = json.Marshal(requestID)
	}
	raw, _ = json.Marshal(fields)
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	answer, err := c.request(ctx, subject, raw)
	if err != nil {
		switch {
		case errors.Is(err, ErrDenied):
			return ErrDenied
		case errors.Is(err, ErrNoAnswer), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), errors.Is(err, nats.ErrTimeout), errors.Is(err, nats.ErrNoResponders):
			return ErrNoAnswer
		default:
			return &Failure{}
		}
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
			return &Failure{Kind: "cut"}
		}
		return &Failure{Kind: "invalid"}
	}
	if decoder.Decode(new(any)) != io.EOF || envelope.RequestID != requestID {
		return &Failure{Kind: "invalid"}
	}
	hasResult := len(envelope.Result) != 0 && !bytes.Equal(envelope.Result, []byte("null"))
	if hasResult == (envelope.Refusal != nil) {
		return &Failure{Kind: "invalid"}
	}
	if refusal := envelope.Refusal; refusal != nil {
		if refusal.Code == "" || refusal.Code == "unavailable" && (refusal.RetryAfterMS == nil || *refusal.RetryAfterMS == 0) {
			return &Failure{Kind: "invalid"}
		}
		return &Failure{Kind: "refusal", Code: refusal.Code, RetryAfterMS: refusal.RetryAfterMS}
	}
	var status struct {
		Status Word `json:"status"`
	}
	if json.Unmarshal(envelope.Result, &status) != nil || status.Status == "" || json.Unmarshal(envelope.Result, result) != nil {
		return &Failure{Kind: "invalid"}
	}
	return nil
}

func validReport(report Report) bool {
	if len(report.Mailboxes) > 64 || len(report.AtHost) > 256 {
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

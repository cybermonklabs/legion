package programcalls

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/listenerwire"
)

type senderLimit struct {
	perMinute int
	burst     int
	counts    *ratelimit.Keyed
	now       func() time.Time
}

func newSenderLimit(perMinute, burst int, now func() time.Time) *senderLimit {
	return &senderLimit{
		perMinute: perMinute, burst: burst, now: now,
		counts: ratelimit.NewKeyed(ratelimit.Limit{Every: time.Minute / time.Duration(perMinute), Burst: burst}),
	}
}

func describeSenderLimit(l *senderLimit) string {
	if l == nil {
		return "listener sender limit: none"
	}
	return fmt.Sprintf("listener sender limit: %s a minute, %d at once, for each agent session in this process", quantity(l.perMinute, "message", "messages"), l.burst)
}

// admit counts one message of sender, and refuses it where sender has none left. The caller settles the
// charge, which gives the message back where nothing of it was stored.
func (l *senderLimit) admit(caller Caller, item contracts.Envelope, sender string) (*senderCharge, error) {
	sender = strings.TrimSpace(sender)
	if caller.Broker && caller.Token.Session != "" {
		sender = caller.Token.Session
	}
	if l == nil || item.Source != "agent" || caller.Daemon || sender == "" {
		return nil, nil
	}
	now := l.now()
	giveBackAt, ok := l.counts.TakeAt(sender, now)
	if !ok {
		return nil, l.refusal(sender, ratelimit.RetryAfterSeconds(l.counts.WaitAt(sender, now)))
	}
	return &senderCharge{sender: sender, giveBack: func() { giveBackAt(l.now()) }}, nil
}

func (l *senderLimit) refusal(sender string, retryAfterSeconds int) *senderRefused {
	text := fmt.Sprintf("Your sending is rate limited. This message was not sent. This listener lets one session send %s a minute and %d at once. You can send it again after %s.",
		quantity(l.perMinute, "message", "messages"), l.burst, quantity(retryAfterSeconds, "second", "seconds"))
	return &senderRefused{sender: sender, refused: rateLimited(listenerwire.SenderRateLimited{
		Error: text, RetryAfterSeconds: retryAfterSeconds, MessagesPerMinute: l.perMinute, Burst: l.burst,
	})}
}

func rateLimited(answer listenerwire.SenderRateLimited) *refused {
	answer.Reason = string(outcomeSenderRateLimited)
	return &refused{
		status: http.StatusTooManyRequests, outcome: outcomeSenderRateLimited, text: answer.Error, body: answer,
		retryAfter: strconv.Itoa(answer.RetryAfterSeconds),
	}
}

type senderRefused struct {
	*refused
	sender string
}

func (e *senderRefused) Unwrap() error { return e.refused }

type senderCharge struct {
	sender   string
	giveBack func()
	spent    bool
}

func (c *senderCharge) stored() {
	if c != nil {
		c.spent = true
	}
}

func (c *senderCharge) published(ack bus.StoredAck, err error) {
	if mayHaveStored(err) || err == nil && (!ack.Duplicate || ack.Resent) {
		c.stored()
	}
}

func (c *senderCharge) counted() string {
	if c != nil && c.spent {
		return c.sender
	}
	return ""
}

func (c *senderCharge) settle() {
	if c != nil && !c.spent {
		c.giveBack()
	}
}

func quantity(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

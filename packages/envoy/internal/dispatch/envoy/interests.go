package envoy

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/listenerwire"
)

// ListInterests returns persisted topic subscriptions, live or not. An empty subject asks for
// every row. A non-empty subject asks the listener for the rows with a topic that delivers a
// message published on subject, each narrowed to those topics, but older listeners return every
// row whole. Its failures are Sessions'.
func (c *Client) ListInterests(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	call := c.newCall(http.MethodGet, "/v1/interests/")
	interests, err := call.listener().Interests(ctx, subject)
	refusal, err := call.outcome(err)
	switch {
	case err != nil:
		return nil, err
	case refusal != nil:
		return nil, keepCanceled(listFailure(refusal), ctx.Err())
	}
	for index := range interests {
		if interests[index].Topics == nil {
			interests[index].Topics = []string{}
		}
	}
	return interests, nil
}

// Interest returns one session's persisted topic subscriptions, or ErrNotFound if the listener
// holds no interest record for it: a 404, or a session id the listener refuses as a KV key (a 400
// for one outside nats.go's key alphabet or holding an empty token, a 413 for one too long), under
// which no read finds a record. A subscriber removal names whatever id the dashboard listed, and
// the listener lists an interest a direct bucket write stored under such a key until an operator
// purges it. The read asks for the record's topics that deliver a message published on subject,
// by the rule of ListInterests, and the record then answers no topic where none does; an older
// listener answers every topic whole.
func (c *Client) Interest(ctx context.Context, sessionID, subject string) (listenerwire.InterestRow, error) {
	var interest listenerwire.InterestRow
	refusal, err := c.get(ctx, "/v1/interests/"+url.PathEscape(sessionID), "?subject="+url.QueryEscape(subject), &interest)
	if err != nil {
		return listenerwire.InterestRow{}, err
	}
	if refusal != nil {
		switch refusal.Status {
		case http.StatusNotFound, http.StatusBadRequest, http.StatusRequestEntityTooLarge:
			return listenerwire.InterestRow{}, ErrNotFound
		}
		return listenerwire.InterestRow{}, unavailableGetStatus(refusal)
	}
	if interest.Topics == nil {
		interest.Topics = []string{}
	}
	return interest, nil
}

// CodeStreamRefused is the code of the 409 a send, a publish or a store write gets from a listener
// that tells the stream's refusal apart, the only listener that answers it, when the message bus
// stream refuses the message itself, however often it is sent: a message or headers past the
// stream's maxima, a message too large for the store, a sealed stream, with no send of it that may
// have stored it. A store write gets it for a sealed bucket, headers past the stream's maximum or
// the store's refusal; a value past its bucket's largest value is that listener's 413 instead
// (bus.ErrTooLarge). A caller reads the refusal by this code, never by the error's words.
const CodeStreamRefused = "stream_refused"

// Unsubscribe removes topics from a session's persisted interests and
// returns the topics the listener actually removed. The asker goes nowhere: the listener's route
// has no field for it. A 409 stream_refused
// (CodeStreamRefused: the stream refuses the write however often it is sent) is the
// listener's refusal, its words alone, as Send reads it (listenerResponseError), never
// ErrUnavailable: asking again only repeats it until an operator changes the stream.
func (c *Client) Unsubscribe(ctx context.Context, sessionID string, topics []string, _ Asker) ([]string, error) {
	call := c.newCall(http.MethodPost, "/v1/interests/unsubscribe")
	removed, err := call.listener().Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: sessionID, Topics: topics})
	refusal, err := call.outcome(err)
	switch {
	case err != nil:
		return nil, err
	case refusal != nil:
		var refused listenerwire.APIError
		if refusal.Status == http.StatusConflict && decodeRefusal(refusal, &refused) == nil &&
			refused.Code == CodeStreamRefused && refused.Error != "" {
			return nil, listenerRefusal(refusal, refused.Error)
		}
		return nil, unavailableStatus(refusal.Status,
			fmt.Errorf("%w: %s returned %d", ErrUnavailable, refusal.Route, refusal.Status))
	case removed == nil:
		return []string{}, nil
	}
	return removed, nil
}

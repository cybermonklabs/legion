package envoy

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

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

// KnownSessionLastSeen answers when the listener last registered a session it knows, including a
// stopped one: the later of the answer's last_seen and updated_at, or the zero time where the
// listener names neither.
func (c *Client) KnownSessionLastSeen(ctx context.Context, sessionID string) (time.Time, error) {
	info, err := c.readSessionInfo(ctx, sessionID, includeUnresponsiveAndStopped, listFailure)
	if err != nil {
		return time.Time{}, err
	}
	return lastSeenTime(max(info.LastSeen, info.UpdatedAt)), nil
}

func lastSeenTime(unixMilli int64) time.Time {
	if unixMilli <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(unixMilli)
}

// Unsubscribe removes topics from a session's persisted interests and
// returns the topics the listener actually removed. The asker goes nowhere: the listener's route
// has no field for it.
func (c *Client) Unsubscribe(ctx context.Context, sessionID string, topics []string, _ Asker) ([]string, error) {
	removed := []string{}
	for group := range slices.Chunk(topics, listenerwire.UnfollowTopicsMax) {
		ended, err := c.unsubscribe(ctx, sessionID, group)
		if err != nil {
			return nil, err
		}
		removed = append(removed, ended...)
	}
	return removed, nil
}

func (c *Client) unsubscribe(ctx context.Context, sessionID string, topics []string) ([]string, error) {
	call := c.newCall(http.MethodPost, "/v1/interests/unsubscribe")
	removed, err := call.listener().Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: sessionID, Topics: topics})
	refusal, err := call.outcome(err)
	switch {
	case err != nil:
		return nil, err
	case refusal != nil:
		return nil, unavailableStatus(refusal.Status,
			fmt.Errorf("%w: %s returned %d", ErrUnavailable, refusal.Route, refusal.Status))
	}
	return removed, nil
}

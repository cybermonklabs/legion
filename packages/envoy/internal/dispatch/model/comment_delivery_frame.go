package model

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
)

// PostSendKey is the idempotency key of a send of post to target in mode. form is the key form the
// post records: SendKeyFormMessage takes a message's key, one for each mode, and SendKeyFormComment
// or no form takes a comment's, one for the mention, whose recorded mode is mentionMode.
func PostSendKey(post, target, mode, mentionMode, form string) string {
	if form == SendKeyFormMessage {
		return MessageIdempotencyKey(post, mode)
	}
	return CommentMentionIdempotencyKey(post, target, mentionMode)
}

// DeliveryTextVersion spells the version of a comment's text that a send carries: the microseconds
// from the Unix epoch to its edit, or nothing for a text that was never edited.
func DeliveryTextVersion(version *time.Time) string {
	if version == nil {
		return ""
	}
	return strconv.FormatInt(version.UnixMicro(), 10)
}

// CommentDeliveryMembers makes the delivery part of a comment's send. attempt is the comment's own
// number at target, and firstEvent the stored event of the target's first attempt. A nil firstEvent
// leaves the send unmarked: it gets the first four members, whatever the other arguments say.
//
// personRetry says that a person's Retry opened or resumed the attempt. Only then does the send get
// a retry key and retryNumber, which need not equal attempt. Dispatch builds that serve one
// database make the same ids for one attempt, since each part of an id is an argument.
func CommentDeliveryMembers(
	commentID, target string, attempt int, mode string,
	firstEvent *Event, personRetry bool, retryNumber *int, textVersion *time.Time,
) (contracts.DispatchCommentDelivery, error) {
	if attempt < 1 {
		return contracts.DispatchCommentDelivery{}, fmt.Errorf("comment delivery attempt %d is not positive", attempt)
	}
	delivery := contracts.DispatchCommentDelivery{Attempt: attempt, Mode: mode, CommentID: commentID, Target: target}
	if firstEvent == nil {
		return delivery, nil
	}
	if firstEvent.ID < 1 {
		return contracts.DispatchCommentDelivery{}, fmt.Errorf("comment delivery first event id %d is not positive", firstEvent.ID)
	}
	if commentID == "" || target == "" || !utf8.ValidString(commentID) || !utf8.ValidString(target) {
		return contracts.DispatchCommentDelivery{}, fmt.Errorf("comment delivery names comment %q and target %q", commentID, target)
	}
	switch mode {
	case "aside", "btw", "steer":
	default:
		return contracts.DispatchCommentDelivery{}, fmt.Errorf("comment delivery mode %q is not a delivery mode", mode)
	}
	version := DeliveryTextVersion(textVersion)
	eventID, err := deliveryTupleID(contracts.DispatchCommentEventIDPrefix, commentID, target, attempt, mode, version)
	if err != nil {
		return contracts.DispatchCommentDelivery{}, err
	}
	delivery.EventKey, delivery.EventID = "dispatch-"+strconv.FormatInt(firstEvent.ID, 10), eventID
	if !personRetry {
		return delivery, nil
	}
	if retryNumber != nil && *retryNumber < 1 {
		return contracts.DispatchCommentDelivery{}, fmt.Errorf("comment delivery retry number %d is not positive", *retryNumber)
	}
	retryKey, err := deliveryTupleID(contracts.DispatchCommentRetryKeyPrefix, delivery.EventKey, target, mode, version, retryNumber)
	if err != nil {
		return contracts.DispatchCommentDelivery{}, err
	}
	delivery.Retry, delivery.RetryKey = true, retryKey
	if retryNumber != nil {
		number := *retryNumber
		delivery.RetryNumber = &number
	}
	return delivery, nil
}

// CommentDeliveryEventVersion reads the version of the text from the event id of a marked send, in
// UTC, or nil for a text that was never edited. It refuses each id that CommentDeliveryMembers does
// not make.
func CommentDeliveryEventVersion(eventID string) (*time.Time, error) {
	encoded, marked := strings.CutPrefix(eventID, contracts.DispatchCommentEventIDPrefix)
	if !marked {
		return nil, fmt.Errorf("event id %q is not a marked comment send's", eventID)
	}
	tuple, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode comment send event id %q: %w", eventID, err)
	}
	var commentID, target, mode, text string
	var attempt int
	if err := json.Unmarshal(tuple, &[]any{&commentID, &target, &attempt, &mode, &text}); err != nil {
		return nil, fmt.Errorf("read the parts of comment send event id %q: %w", eventID, err)
	}
	var version *time.Time
	if text != "" {
		micros, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read the text version of comment send event id %q: %w", eventID, err)
		}
		version = new(time.UnixMicro(micros).UTC())
	}
	made, err := deliveryTupleID(contracts.DispatchCommentEventIDPrefix, commentID, target, attempt, mode, DeliveryTextVersion(version))
	if err != nil {
		return nil, err
	}
	if commentID == "" || target == "" || !utf8.ValidString(commentID) || !utf8.ValidString(target) || attempt < 1 || made != eventID {
		return nil, fmt.Errorf("event id %q is not the canonical id of a marked comment send", eventID)
	}
	switch mode {
	case "aside", "btw", "steer":
	default:
		return nil, fmt.Errorf("event id %q holds unknown delivery mode %q", eventID, mode)
	}
	return version, nil
}

// CommentDeliveryFrame encodes the frame of a comment's send: event as the caller finished it, and
// delivery beside it. The event keeps its own id, which is not the send's (delivery.EventID).
func CommentDeliveryFrame(event Event, delivery contracts.DispatchCommentDelivery) ([]byte, error) {
	frame, err := json.Marshal(struct {
		Event    Event                             `json:"event"`
		Delivery contracts.DispatchCommentDelivery `json:"delivery"`
	}{event, delivery})
	if err != nil {
		return nil, fmt.Errorf("encode comment delivery frame: %w", err)
	}
	return frame, nil
}

func deliveryTupleID(prefix string, parts ...any) (string, error) {
	tuple, err := json.Marshal(parts)
	if err != nil {
		return "", fmt.Errorf("encode the parts of a %s id: %w", prefix, err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(tuple), nil
}
